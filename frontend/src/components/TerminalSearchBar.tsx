import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ISearchOptions } from '@xterm/addon-search';
import { ChevronDown, ChevronUp, X } from 'lucide-react';
import { terminalBus } from '../lib/terminalBus';

interface TerminalSearchBarProps {
  sessionId: string;
  focusNonce?: number;
  themeIsDark?: boolean;
  onClose: () => void;
}

type SearchDecorationOptions = NonNullable<ISearchOptions['decorations']>;

const DARK_DECORATIONS: SearchDecorationOptions = {
  matchBackground: '#3B3318',
  matchBorder: '#8A6D2F',
  matchOverviewRuler: '#B08A38',
  activeMatchBackground: '#8C5B12',
  activeMatchBorder: '#E3B341',
  activeMatchColorOverviewRuler: '#E3B341',
};

const LIGHT_DECORATIONS: SearchDecorationOptions = {
  matchBackground: '#FEF0B3',
  matchBorder: '#D4A72C',
  matchOverviewRuler: '#D4A72C',
  activeMatchBackground: '#F6C152',
  activeMatchBorder: '#B07219',
  activeMatchColorOverviewRuler: '#B07219',
};

function isHexDark(hex?: string): boolean | null {
  if (!hex) return null;
  const m = /^#([0-9a-f]{6})$/i.exec(hex.trim());
  if (!m) return null;
  const n = parseInt(m[1], 16);
  const r = (n >> 16) & 0xff;
  const g = (n >> 8) & 0xff;
  const b = n & 0xff;
  return 0.299 * r + 0.587 * g + 0.114 * b < 128;
}

function readDomDark(): boolean {
  if (typeof document === 'undefined') return true;
  return document.documentElement.dataset.theme === 'dark';
}

export const TerminalSearchBar: React.FC<TerminalSearchBarProps> = ({
  sessionId,
  focusNonce = 0,
  themeIsDark,
  onClose,
}) => {
  const [term, setTerm] = useState('');
  const [caseSensitive, setCaseSensitive] = useState(false);
  const [wholeWord, setWholeWord] = useState(false);
  const [regex, setRegex] = useState(false);
  const [domDark, setDomDark] = useState<boolean>(readDomDark);
  const [results, setResults] = useState<{ resultIndex: number; resultCount: number } | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const termRef = useRef(term);
  termRef.current = term;

  useEffect(() => {
    if (themeIsDark !== undefined || typeof document === 'undefined') return;
    const root = document.documentElement;
    const sync = () => setDomDark(root.dataset.theme === 'dark');
    sync();
    const observer = new MutationObserver(sync);
    observer.observe(root, { attributes: true, attributeFilter: ['data-theme'] });
    return () => observer.disconnect();
  }, [themeIsDark]);

  const effectiveDark = useMemo(() => {
    if (themeIsDark !== undefined) return themeIsDark;
    const termBg = terminalBus.get(sessionId)?.term.options.theme?.background;
    const bgDark = isHexDark(termBg);
    return bgDark !== null ? bgDark : domDark;
  }, [themeIsDark, sessionId, domDark]);

  const decorations = useMemo<SearchDecorationOptions>(
    () => (effectiveDark ? DARK_DECORATIONS : LIGHT_DECORATIONS),
    [effectiveDark],
  );
  const searchOptions = useMemo<ISearchOptions>(
    () => ({ caseSensitive, wholeWord, regex, decorations }),
    [caseSensitive, wholeWord, regex, decorations],
  );

  const regexInvalid = useMemo(() => {
    if (!regex || !term) return false;
    try {
      new RegExp(term);
      return false;
    } catch {
      return true;
    }
  }, [regex, term]);

  // Prefill from a short single-line selection when opening with an empty query, and focus input.
  useEffect(() => {
    const ctrl = terminalBus.get(sessionId);
    if (!termRef.current && ctrl?.getSelection) {
      const sel = ctrl.getSelection().trim();
      if (sel && sel.length <= 120 && !/[\r\n]/.test(sel)) {
        setTerm(sel);
        termRef.current = sel;
        inputRef.current?.focus();
        const frame = requestAnimationFrame(() => {
          inputRef.current?.focus();
          inputRef.current?.select();
        });
        return () => cancelAnimationFrame(frame);
      }
    }
    inputRef.current?.focus();
    inputRef.current?.select();
  }, [sessionId, focusNonce]);

  // Subscribe to search result counts before running searches so the initial match count is never missed.
  useEffect(() => {
    const search = terminalBus.get(sessionId)?.search;
    if (!search) {
      setResults(null);
      return;
    }
    const disp = search.onDidChangeResults((ev) => {
      setResults({ resultIndex: ev.resultIndex, resultCount: ev.resultCount });
    });
    return () => {
      disp.dispose();
      search.clearDecorations();
    };
  }, [sessionId]);

  const handleClose = useCallback(() => {
    onClose();
    requestAnimationFrame(() => terminalBus.get(sessionId)?.focus());
  }, [onClose, sessionId]);

  const runSearch = (dir: 'next' | 'prev') => {
    const ctrl = terminalBus.get(sessionId);
    if (!ctrl || !term || regexInvalid) return;
    try {
      if (dir === 'next') ctrl.search.findNext(term, searchOptions);
      else ctrl.search.findPrevious(term, searchOptions);
    } catch {
      // Ignore invalid regex errors
    }
  };

  useEffect(() => {
    const search = terminalBus.get(sessionId)?.search;
    if (!search) {
      setResults(null);
      return;
    }
    // xterm can reuse cached results when only the options change.
    search.clearDecorations();
    if (!term || regexInvalid) {
      setResults(null);
      return;
    }
    try {
      search.findNext(term, searchOptions);
    } catch {
      search.clearDecorations();
      setResults(null);
    }
  }, [term, regexInvalid, sessionId, searchOptions]);

  const countDisplay = useMemo<{ text: string; isEmpty: boolean } | null>(() => {
    if (!term || regexInvalid || results === null) return null;
    const { resultIndex, resultCount } = results;
    if (resultCount === 0) {
      return { text: '无匹配', isEmpty: true };
    }
    if (resultCount === -1 || resultCount >= 1000) {
      return {
        text: resultIndex >= 0 ? `${resultIndex + 1} / 999+` : '999+',
        isEmpty: false,
      };
    }
    return {
      text: resultIndex >= 0 ? `${resultIndex + 1} / ${resultCount}` : `${resultCount}`,
      isEmpty: false,
    };
  }, [term, regexInvalid, results]);

  return (
    <div
      className={`term-search-pill ${regexInvalid ? 'is-invalid' : ''}`.trim()}
      onKeyDown={(e) => {
        if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          handleClose();
        }
      }}
    >
      <input
        ref={inputRef}
        aria-label="在终端中搜索"
        placeholder="在终端中搜索…"
        value={term}
        onChange={(e) => setTerm(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault();
            runSearch(e.shiftKey ? 'prev' : 'next');
          }
        }}
      />
      {countDisplay && (
        <span
          className={`term-search-count ${countDisplay.isEmpty ? 'is-empty' : ''}`.trim()}
          aria-live="polite"
        >
          {countDisplay.text}
        </span>
      )}
      <button
        type="button"
        className={`icon-btn ${caseSensitive ? 'active' : ''}`}
        style={{ height: 24, minWidth: 24, fontSize: 11 }}
        title="区分大小写"
        aria-label="区分大小写"
        aria-pressed={caseSensitive}
        onClick={() => setCaseSensitive((v) => !v)}
      >
        Aa
      </button>
      <button
        type="button"
        className={`icon-btn ${wholeWord ? 'active' : ''}`}
        style={{ height: 24, minWidth: 24, fontSize: 11 }}
        title="全词匹配"
        aria-label="全词匹配"
        aria-pressed={wholeWord}
        onClick={() => setWholeWord((v) => !v)}
      >
        Ab
      </button>
      <button
        type="button"
        className={`icon-btn ${regex ? 'active' : ''}`}
        style={{ height: 24, minWidth: 24, fontSize: 11 }}
        title="正则表达式"
        aria-label="正则表达式"
        aria-pressed={regex}
        onClick={() => setRegex((v) => !v)}
      >
        .*
      </button>
      <button
        type="button"
        className="icon-btn"
        style={{ height: 24, minWidth: 24 }}
        title="上一个 (Shift+Enter)"
        aria-label="上一个匹配"
        disabled={!term || regexInvalid}
        onClick={() => runSearch('prev')}
      >
        <ChevronUp size={14} />
      </button>
      <button
        type="button"
        className="icon-btn"
        style={{ height: 24, minWidth: 24 }}
        title="下一个 (Enter)"
        aria-label="下一个匹配"
        disabled={!term || regexInvalid}
        onClick={() => runSearch('next')}
      >
        <ChevronDown size={14} />
      </button>
      <button
        type="button"
        className="icon-btn"
        style={{ height: 24, minWidth: 24 }}
        title="关闭 (Esc)"
        aria-label="关闭搜索"
        onClick={handleClose}
      >
        <X size={13} />
      </button>
    </div>
  );
};
