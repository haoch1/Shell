import { Compartment, EditorState, type Extension } from '@codemirror/state';
import {
  EditorView,
  crosshairCursor,
  drawSelection,
  dropCursor,
  highlightActiveLine,
  highlightActiveLineGutter,
  highlightSpecialChars,
  keymap,
  lineNumbers,
  rectangularSelection,
} from '@codemirror/view';
import { defaultKeymap, history, historyKeymap, indentWithTab } from '@codemirror/commands';
import {
  HighlightStyle,
  bracketMatching,
  foldGutter,
  foldKeymap,
  indentOnInput,
  syntaxHighlighting,
} from '@codemirror/language';
import {
  closeSearchPanel,
  highlightSelectionMatches,
  openSearchPanel,
  search,
  searchKeymap,
  searchPanelOpen,
} from '@codemirror/search';
import { tags } from '@lezer/highlight';
import {
  EDITOR_LANGUAGES,
  applyLineEnding,
  detectLanguageId,
  detectLineEnding,
  indentFoldService,
  loadLanguageExtension,
  normalizeToLF,
  type EditorLanguageId,
  type EditorLanguageOption,
  type LineEnding,
} from './editorLang';

export function createEditorChrome(isDark: boolean): Extension {
  const accentVar = isDark ? 'var(--accent-text)' : 'var(--accent)';
  return EditorView.theme(
    {
      '&': {
        color: 'var(--ink-primary)',
        backgroundColor: 'var(--bg-app)',
      },
      '.cm-content': {
        caretColor: accentVar,
      },
      '.cm-cursor, .cm-dropCursor': {
        borderLeftColor: accentVar,
        borderLeftWidth: '1.8px',
      },
      '&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection':
        {
          backgroundColor: `color-mix(in srgb, ${accentVar} ${isDark ? '22%' : '18%'}, transparent)`,
        },
      '.cm-activeLine': {
        backgroundColor: `color-mix(in srgb, var(--ink-primary) ${isDark ? '4.2%' : '4%'}, transparent)`,
      },
      '.cm-gutters': {
        backgroundColor: isDark ? 'var(--bg-titlebar)' : 'var(--bg-surface-subtle)',
        color: 'var(--ink-tertiary)',
        borderRight: '1px solid var(--border-hairline)',
      },
      '.cm-activeLineGutter': {
        backgroundColor: 'var(--bg-hover)',
        color: 'var(--ink-primary)',
      },
      '.cm-selectionMatch': {
        backgroundColor: `color-mix(in srgb, ${accentVar} ${isDark ? '18%' : '13%'}, transparent)`,
        borderRadius: '2px',
      },
      '.cm-searchMatch': {
        backgroundColor: 'color-mix(in srgb, var(--orange) 24%, transparent)',
        outline: `1px solid color-mix(in srgb, var(--orange) ${isDark ? '52%' : '50%'}, transparent)`,
        borderRadius: '2px',
      },
      '.cm-searchMatch.cm-searchMatch-selected': {
        backgroundColor: `color-mix(in srgb, var(--orange) ${isDark ? '44%' : '42%'}, transparent)`,
        outline: '1px solid var(--orange)',
      },
      '&.cm-focused .cm-matchingBracket, &.cm-focused .cm-nonmatchingBracket': {
        backgroundColor: `color-mix(in srgb, ${accentVar} ${isDark ? '18%' : '16%'}, transparent)`,
        outline: `1px solid color-mix(in srgb, ${accentVar} ${isDark ? '46%' : '45%'}, transparent)`,
        borderRadius: '2px',
      },
    },
    { dark: isDark },
  );
}

const AUTO_CLOSE_PAIRS: Readonly<Record<string, string>> = {
  '(': ')',
  '[': ']',
  '{': '}',
  '"': '"',
  "'": "'",
  '`': '`',
};

const AUTO_CLOSE_CLOSERS = new Set(Object.values(AUTO_CLOSE_PAIRS));

const lightweightCloseBrackets: Extension = [
  EditorView.inputHandler.of((view, from, to, text) => {
    if (from !== to || text.length !== 1 || view.state.selection.ranges.length !== 1) return false;
    const next = view.state.doc.sliceString(to, to + 1);
    if (AUTO_CLOSE_CLOSERS.has(text) && next === text && (text !== AUTO_CLOSE_PAIRS[text] || from > 0)) {
      view.dispatch({ selection: { anchor: to + 1 }, scrollIntoView: true });
      return true;
    }
    const closer = AUTO_CLOSE_PAIRS[text];
    if (!closer || (next && !/[\s)\]},;:]/.test(next))) return false;
    view.dispatch({
      changes: { from, to, insert: text + closer },
      selection: { anchor: from + 1 },
      scrollIntoView: true,
    });
    return true;
  }),
  keymap.of([
    {
      key: 'Backspace',
      run(view) {
        const sel = view.state.selection.main;
        if (!sel.empty || sel.from === 0 || view.state.selection.ranges.length !== 1) return false;
        const prev = view.state.doc.sliceString(sel.from - 1, sel.from);
        const next = view.state.doc.sliceString(sel.from, sel.from + 1);
        if (AUTO_CLOSE_PAIRS[prev] === next) {
          view.dispatch({ changes: { from: sel.from - 1, to: sel.from + 1 } });
          return true;
        }
        return false;
      },
    },
  ]),
];

const zhPhrases = EditorState.phrases.of({
  Find: '查找',
  Replace: '替换',
  next: '下一个',
  previous: '上一个',
  all: '全选',
  'match case': '区分大小写',
  regexp: '正则',
  'by word': '全字匹配',
  replace: '替换',
  'replace all': '全部替换',
  close: '关闭',
  'Go to line': '跳转到行',
  go: '跳转',
});

const paletteHighlightStyle = HighlightStyle.define([
  { tag: [tags.comment, tags.lineComment, tags.blockComment, tags.docComment], color: 'var(--syn-comment)', fontStyle: 'italic' },
  { tag: [tags.keyword, tags.controlKeyword, tags.definitionKeyword, tags.moduleKeyword, tags.modifier], color: 'var(--syn-keyword)' },
  { tag: [tags.operator, tags.operatorKeyword, tags.derefOperator], color: 'var(--syn-operator)' },
  { tag: [tags.string, tags.docString, tags.character, tags.attributeValue], color: 'var(--syn-string)' },
  { tag: [tags.regexp, tags.escape, tags.special(tags.string)], color: 'var(--syn-regexp)' },
  { tag: [tags.number, tags.integer, tags.float, tags.bool, tags.null, tags.atom, tags.unit], color: 'var(--syn-number)' },
  { tag: [tags.variableName, tags.self], color: 'var(--ink-primary)' },
  { tag: [tags.definition(tags.variableName), tags.function(tags.variableName), tags.function(tags.propertyName)], color: 'var(--syn-func)' },
  { tag: [tags.propertyName, tags.attributeName], color: 'var(--syn-prop)' },
  { tag: [tags.typeName, tags.className, tags.namespace, tags.macroName], color: 'var(--syn-type)' },
  { tag: [tags.tagName], color: 'var(--syn-tag)' },
  { tag: [tags.labelName, tags.meta, tags.annotation, tags.processingInstruction], color: 'var(--syn-label)' },
  { tag: [tags.punctuation, tags.separator, tags.bracket], color: 'var(--ink-secondary)' },
  { tag: [tags.heading], color: 'var(--syn-func)', fontWeight: '600' },
  { tag: [tags.strong], fontWeight: '600', color: 'var(--ink-primary)' },
  { tag: [tags.emphasis], fontStyle: 'italic', color: 'var(--ink-primary)' },
  { tag: [tags.link, tags.url], color: 'var(--accent-text)', textDecoration: 'underline' },
  { tag: [tags.inserted], color: 'var(--syn-inserted)', backgroundColor: 'color-mix(in srgb, var(--syn-inserted) 14%, transparent)' },
  { tag: [tags.deleted], color: 'var(--syn-deleted)', backgroundColor: 'color-mix(in srgb, var(--syn-deleted) 14%, transparent)' },
  { tag: [tags.changed], color: 'var(--syn-changed)', backgroundColor: 'color-mix(in srgb, var(--syn-changed) 14%, transparent)' },
  { tag: [tags.invalid], color: 'var(--syn-invalid)', textDecoration: 'underline wavy' },
]);

const paletteSyntaxExt = syntaxHighlighting(paletteHighlightStyle);

export interface CodeMirrorRuntime {
  Compartment: typeof Compartment;
  EditorState: typeof EditorState;
  EditorView: typeof EditorView;
  crosshairCursor: typeof crosshairCursor;
  drawSelection: typeof drawSelection;
  dropCursor: typeof dropCursor;
  highlightActiveLine: typeof highlightActiveLine;
  highlightActiveLineGutter: typeof highlightActiveLineGutter;
  highlightSpecialChars: typeof highlightSpecialChars;
  keymap: typeof keymap;
  lineNumbers: typeof lineNumbers;
  rectangularSelection: typeof rectangularSelection;
  defaultKeymap: typeof defaultKeymap;
  history: typeof history;
  historyKeymap: typeof historyKeymap;
  indentWithTab: typeof indentWithTab;
  bracketMatching: typeof bracketMatching;
  foldGutter: typeof foldGutter;
  foldKeymap: typeof foldKeymap;
  indentOnInput: typeof indentOnInput;
  syntaxHighlighting: typeof syntaxHighlighting;
  HighlightStyle: typeof HighlightStyle;
  highlightSelectionMatches: typeof highlightSelectionMatches;
  openSearchPanel: typeof openSearchPanel;
  closeSearchPanel: typeof closeSearchPanel;
  searchPanelOpen: typeof searchPanelOpen;
  search: typeof search;
  searchKeymap: typeof searchKeymap;
  tags: typeof tags;
  loadLanguageExtension: (langId: EditorLanguageId) => Extension;
  indentFoldService: Extension;
  createEditorChrome: (isDark: boolean) => Extension;
  baseExtensions: Extension[];
  darkThemeExt: Extension;
  lightThemeExt: Extension;
  editorLanguages: readonly EditorLanguageOption[];
  detectLanguageId: (remotePath: string) => EditorLanguageId;
  detectLineEnding: (text: string) => LineEnding;
  normalizeToLF: (text: string) => string;
  applyLineEnding: (text: string, eol: LineEnding) => string;
}

let cachedRuntime: CodeMirrorRuntime | null = null;

export function getCodeMirrorRuntime(): CodeMirrorRuntime {
  if (!cachedRuntime) {
    cachedRuntime = {
      Compartment,
      EditorState,
      EditorView,
      crosshairCursor,
      drawSelection,
      dropCursor,
      highlightActiveLine,
      highlightActiveLineGutter,
      highlightSpecialChars,
      keymap,
      lineNumbers,
      rectangularSelection,
      defaultKeymap,
      history,
      historyKeymap,
      indentWithTab,
      bracketMatching,
      foldGutter,
      foldKeymap,
      indentOnInput,
      syntaxHighlighting,
      HighlightStyle,
      highlightSelectionMatches,
      openSearchPanel,
      closeSearchPanel,
      searchPanelOpen,
      search,
      searchKeymap,
      tags,
      loadLanguageExtension,
      indentFoldService,
      createEditorChrome,
      baseExtensions: [
        zhPhrases,
        lineNumbers(),
        highlightActiveLineGutter(),
        highlightSpecialChars(),
        history(),
        indentFoldService,
        foldGutter({
          openText: '▾',
          closedText: '▸',
        }),
        drawSelection(),
        dropCursor(),
        EditorState.allowMultipleSelections.of(true),
        indentOnInput(),
        bracketMatching(),
        lightweightCloseBrackets,
        rectangularSelection(),
        crosshairCursor(),
        highlightActiveLine(),
        highlightSelectionMatches(),
        search({ top: true }),
      ],
      darkThemeExt: [createEditorChrome(true), paletteSyntaxExt],
      lightThemeExt: [createEditorChrome(false), paletteSyntaxExt],
      editorLanguages: EDITOR_LANGUAGES,
      detectLanguageId,
      detectLineEnding,
      normalizeToLF,
      applyLineEnding,
    };
  }
  return cachedRuntime;
}

export function loadCodeMirrorRuntime(): Promise<CodeMirrorRuntime> {
  return Promise.resolve(getCodeMirrorRuntime());
}
