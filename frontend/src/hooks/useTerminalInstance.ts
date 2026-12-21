import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react';
import { Terminal, type ILinkHandler } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { SearchAddon } from '@xterm/addon-search';
import { WebLinksAddon } from '@xterm/addon-web-links';
import { Unicode11Addon } from '@xterm/addon-unicode11';
import type { WebglAddon } from '@xterm/addon-webgl';
import type { AppSettings, SessionRecord, TabProgressState } from '../types/shell';
import { getTerminalTheme } from '../lib/themes';
import { resolveTerminalFontFamily } from '../lib/terminalFont';
import { TerminalHighlighter } from '../lib/terminalHighlight';
import { decodeBase64, terminalBus, UTF8_DECODER, type FitOptions } from '../lib/terminalBus';
import { copyToClipboard, openExternalURL, readFromClipboard } from '../lib/bridge';
import { isAppShortcutEvent } from '../lib/shortcuts';
import type { PendingPasteState } from '../components/terminal/MultilinePasteDialog';
import { useLatestRef } from './useLatestRef';

const MAX_OSC52_BYTES = 512 * 1024;
const DIRECT_WRITE_MAX_BYTES = 4096;
const HIGHLIGHT_BURST_BYPASS_BYTES = 64 * 1024;

// Cancel incomplete escapes and preserve the cursor if the primary buffer is already active.
const RECONNECT_MODE_RESET =
  '\x18\x1b7\x1b[?1049l\x1b[!p' +
  '\x1b[?2004l\x1b[?1004l' +
  '\x1b[?9l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1016l' +
  '\x1b[0m\x1b[?25h';

let webglAddonPromise: Promise<typeof import('@xterm/addon-webgl')['WebglAddon']> | null = null;
function loadWebglAddon() {
  if (!webglAddonPromise) {
    webglAddonPromise = import('@xterm/addon-webgl')
      .then((m) => m.WebglAddon)
      .catch((err) => {
        webglAddonPromise = null;
        throw err;
      });
  }
  return webglAddonPromise;
}

function isSafeExternalUri(raw: string): boolean {
  try {
    const u = new URL(raw);
    return u.protocol === 'http:' || u.protocol === 'https:' || u.protocol === 'mailto:';
  } catch {
    return false;
  }
}

function truncateLinkUrl(uri: string, maxLen = 64): string {
  if (uri.length <= maxLen) return uri;
  const head = Math.floor(maxLen * 0.65);
  const tail = maxLen - head - 1;
  return `${uri.slice(0, head)}…${uri.slice(-tail)}`;
}

interface AppliedOptionsSnapshot {
  paneKey: string;
  fontFamily: string;
  fontSize: number;
  lineHeight: number;
  cursorStyle: AppSettings['cursorStyle'];
  cursorBlink: boolean;
  scrollback: number;
  themeKey: string;
}

interface UseTerminalInstanceOptions {
  tabId: string;
  paneId: string;
  paneKey: string;
  session: SessionRecord;
  settings: AppSettings;
  isAppDark: boolean;
  visible: boolean;
  focused: boolean;
  isZoomed: boolean;
  showConnectOverlay: boolean;
  hadConnectedEverRef: RefObject<boolean>;
  wrapRef: RefObject<HTMLDivElement | null>;
  hostRef: RefObject<HTMLDivElement | null>;
  onPaneInput: (tabId: string, paneId: string, sessionId: string, data: string | Uint8Array) => void;
  onPaneResize: (sessionId: string, cols: number, rows: number) => void;
  onPaneCwdChange?: (sessionId: string, dir: string) => void;
  onTerminalProgress?: (sessionId: string, progress: TabProgressState | null) => void;
  onTerminalBell?: (sessionId: string) => void;
  onTerminalTitle?: (sessionId: string, title: string) => void;
  onReconnectPane: (tabId: string, paneId: string, sessionId: string) => void;
  onOpenSearch: () => void;
  onFontZoom: (delta: number) => void;
}

export function useTerminalInstance({
  tabId,
  paneId,
  paneKey,
  session,
  settings,
  isAppDark,
  visible,
  focused,
  isZoomed,
  showConnectOverlay,
  hadConnectedEverRef,
  wrapRef,
  hostRef,
  onPaneInput,
  onPaneResize,
  onPaneCwdChange,
  onTerminalProgress,
  onTerminalBell,
  onTerminalTitle,
  onReconnectPane,
  onOpenSearch,
  onFontZoom,
}: UseTerminalInstanceOptions) {
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<((options?: FitOptions) => void) | null>(null);
  const flushWritesRef = useRef<(() => void) | null>(null);
  const highlighterRef = useRef<TerminalHighlighter | null>(null);
  const lastAppliedOptionsRef = useRef<AppliedOptionsSnapshot | null>(null);
  const boundSessionIdRef = useRef<string | null>(null);
  const pasteEpochRef = useRef(0);
  const pendingReconnectBannerRef = useRef(false);
  const prevStateRef = useRef(session.state);

  const tabIdRef = useLatestRef(tabId);
  const paneIdRef = useLatestRef(paneId);
  const sessionIdRef = useLatestRef(session.id);
  const inputRef = useLatestRef(onPaneInput);
  const resizeRef = useLatestRef(onPaneResize);
  const cwdRef = useLatestRef(onPaneCwdChange);
  const progressRef = useLatestRef(onTerminalProgress);
  const bellRef = useLatestRef(onTerminalBell);
  const titleRef = useLatestRef(onTerminalTitle);
  const settingsRef = useLatestRef(settings);
  const zoomRef = useLatestRef(onFontZoom);
  const searchOpenRef = useLatestRef(onOpenSearch);
  const reconnectRef = useLatestRef(onReconnectPane);
  const stateRef = useLatestRef(session.state);
  const visibleRef = useLatestRef(visible);
  const focusedRef = useLatestRef(focused);

  const [pendingPaste, setPendingPaste] = useState<PendingPasteState | null>(null);
  const [linkTooltip, setLinkTooltip] = useState<{ url: string; left: number; top: number } | null>(null);
  const linkTooltipOpenRef = useRef(false);
  const clearLinkTooltip = useCallback(() => {
    if (!linkTooltipOpenRef.current) return;
    linkTooltipOpenRef.current = false;
    setLinkTooltip(null);
  }, []);

  const [scrollState, setScrollState] = useState<{ scrolledUp: boolean; hasUnread: boolean }>({
    scrolledUp: false,
    hasUnread: false,
  });
  const scrolledUpRef = useRef(false);
  const hasUnreadRef = useRef(false);

  const restoreTerminalFocus = useCallback(() => {
    requestAnimationFrame(() => {
      if (document.querySelector('.modal-backdrop, .spotlight-backdrop, dialog[open]')) return;
      if (document.activeElement?.closest('.term-search-pill')) return;
      termRef.current?.focus();
    });
  }, []);

  const needsPasteConfirm = (text: string): boolean => {
    if (!text) return false;
    const stripped = text.replace(/[\r\n]+$/, '');
    if (/[\r\n]/.test(stripped)) return true;
    if (/[\r\n]/.test(text) && !termRef.current?.modes.bracketedPasteMode) return true;
    return false;
  };
  const needsPasteConfirmRef = useLatestRef(needsPasteConfirm);

  const requestPaste = (text: string): boolean => {
    if (!text) return false;
    if (settingsRef.current.confirmMultilinePaste !== false && needsPasteConfirm(text)) {
      setPendingPaste({
        sessionId: sessionIdRef.current,
        text,
        bracketed: Boolean(termRef.current?.modes.bracketedPasteMode),
      });
      return true;
    }
    (termRef.current ?? terminalBus.get(sessionIdRef.current)?.term)?.paste(text);
    return false;
  };
  const requestPasteRef = useLatestRef(requestPaste);

  const pasteFromClipboard = useCallback(
    async (restoreFocus = false) => {
      if (stateRef.current !== 'connected') return;
      const epoch = pasteEpochRef.current;
      const sessionId = sessionIdRef.current;
      const text = await readFromClipboard();
      if (
        epoch !== pasteEpochRef.current ||
        sessionId !== sessionIdRef.current ||
        stateRef.current !== 'connected'
      ) {
        return;
      }
      const openedPrompt = text ? requestPasteRef.current(text) : false;
      if (restoreFocus && !openedPrompt) restoreTerminalFocus();
    },
    [requestPasteRef, restoreTerminalFocus, sessionIdRef, stateRef],
  );
  const pasteFromClipboardRef = useLatestRef(pasteFromClipboard);

  const scrollToBottom = useCallback(() => {
    const t = termRef.current;
    if (t) {
      t.scrollToBottom();
      t.focus();
    }
    scrolledUpRef.current = false;
    hasUnreadRef.current = false;
    setScrollState({ scrolledUp: false, hasUnread: false });
  }, []);

  const clearTerminal = useCallback(() => {
    (termRef.current ?? terminalBus.get(sessionIdRef.current)?.term)?.clear();
    scrolledUpRef.current = false;
    hasUnreadRef.current = false;
    setScrollState({ scrolledUp: false, hasUnread: false });
  }, [sessionIdRef]);

  const dismissPendingPaste = useCallback(() => {
    setPendingPaste(null);
    if (document.hasFocus()) {
      restoreTerminalFocus();
    }
  }, [restoreTerminalFocus]);

  const confirmPendingPaste = useCallback(
    (textToPaste: string) => {
      const cur = pendingPaste;
      setPendingPaste(null);
      if (!cur || cur.sessionId !== sessionIdRef.current || stateRef.current !== 'connected') return;
      const t = termRef.current ?? terminalBus.get(sessionIdRef.current)?.term;
      t?.paste(textToPaste);
      t?.focus();
    },
    [pendingPaste, sessionIdRef, stateRef],
  );

  // Key xterm lifecycle on paneKey so reconnects preserve the Terminal instance and scrollback buffer.
  useEffect(() => {
    const container = hostRef.current;
    if (!container) return;

    const initDark =
      settingsRef.current.theme === 'dark' ||
      (settingsRef.current.theme === 'system' &&
        (window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false));

    const showLinkTooltip = (event: MouseEvent, uri: string) => {
      const wrap = wrapRef.current;
      if (!wrap) return;
      const rect = wrap.getBoundingClientRect();
      const relX = event.clientX - rect.left;
      const relY = event.clientY - rect.top;
      const maxW = Math.min(360, Math.max(180, rect.width - 20));
      const left = Math.max(8, Math.min(relX, rect.width - maxW - 8));
      const placeBelow = relY < 48;
      const top = placeBelow ? Math.min(rect.height - 34, relY + 18) : Math.max(8, relY - 36);
      linkTooltipOpenRef.current = true;
      setLinkTooltip({ url: truncateLinkUrl(uri, 64), left, top });
    };

    const activateLink = (event: MouseEvent, uri: string) => {
      if (!(event.ctrlKey || event.metaKey)) return;
      if (!isSafeExternalUri(uri)) return;
      event.preventDefault();
      void openExternalURL(uri);
    };
    const hoverLink = (event: MouseEvent, uri: string) => {
      if (!isSafeExternalUri(uri)) return;
      showLinkTooltip(event, uri);
    };
    const leaveLink = () => {
      clearLinkTooltip();
    };

    const linkHandler: ILinkHandler = {
      allowNonHttpProtocols: true,
      activate: activateLink,
      hover: hoverLink,
      leave: leaveLink,
    };

    const initFontFamily = resolveTerminalFontFamily(settingsRef.current.fontFamily);
    const initThemeKey = `${settingsRef.current.terminalTheme}:${initDark ? 'dark' : 'light'}`;
    const term = new Terminal({
      fontFamily: initFontFamily,
      fontSize: settingsRef.current.fontSize,
      fontWeight: '400',
      fontWeightBold: '500',
      lineHeight: settingsRef.current.lineHeight,
      cursorStyle: settingsRef.current.cursorStyle,
      cursorBlink: settingsRef.current.cursorBlink,
      scrollback: settingsRef.current.scrollback,
      theme: getTerminalTheme(settingsRef.current.terminalTheme, initDark).theme,
      minimumContrastRatio: 4.5,
      customGlyphs: true,
      rescaleOverlappingGlyphs: true,
      drawBoldTextInBrightColors: true,
      allowProposedApi: true,
      macOptionIsMeta: true,
      linkHandler,
    });
    termRef.current = term;
    lastAppliedOptionsRef.current = {
      paneKey,
      fontFamily: initFontFamily,
      fontSize: settingsRef.current.fontSize,
      lineHeight: settingsRef.current.lineHeight,
      cursorStyle: settingsRef.current.cursorStyle,
      cursorBlink: settingsRef.current.cursorBlink,
      scrollback: settingsRef.current.scrollback,
      themeKey: initThemeKey,
    };

    const fit = new FitAddon();
    const search = new SearchAddon();
    const links = new WebLinksAddon(activateLink, {
      hover: hoverLink,
      leave: leaveLink,
    });
    const unicode11 = new Unicode11Addon();

    term.loadAddon(fit);
    term.loadAddon(search);
    term.loadAddon(links);
    term.loadAddon(unicode11);
    term.unicode.activeVersion = '11';

    term.open(container);
    const xtermEl = term.element ?? (container.querySelector('.xterm') as HTMLElement | null);

    const onCapturePaste = (ev: ClipboardEvent) => {
      if (stateRef.current !== 'connected' || settingsRef.current.confirmMultilinePaste === false) return;
      const text = ev.clipboardData?.getData('text') ?? '';
      if (text && needsPasteConfirmRef.current(text)) {
        ev.preventDefault();
        ev.stopPropagation();
        requestPasteRef.current(text);
      }
    };
    container.addEventListener('paste', onCapturePaste, true);

    const onContainerMouseLeave = () => {
      clearLinkTooltip();
    };
    container.addEventListener('mouseleave', onContainerMouseLeave);

    let resizeTimer: number | null = null;
    let settleAnim: Animation | null = null;
    let lastCols = 0;
    let lastRows = 0;
    const doFit = (options?: FitOptions) => {
      if (!visibleRef.current) return;
      if (container.clientWidth < 40 || container.clientHeight < 30) return;
      try {
        const prevCols = term.cols;
        const prevRows = term.rows;
        const wasAtBottom = term.buffer.active.viewportY >= term.buffer.active.baseY;
        fit.fit();
        if (wasAtBottom) {
          term.scrollToBottom();
        }
        if (
          options?.animateSettle &&
          (term.cols !== prevCols || term.rows !== prevRows) &&
          !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
        ) {
          const targetEl = xtermEl ?? term.element;
          if (targetEl && typeof targetEl.animate === 'function') {
            settleAnim?.cancel();
            settleAnim = targetEl.animate([{ opacity: 0.9 }, { opacity: 1 }], {
              duration: 140,
              easing: 'cubic-bezier(0.22, 1, 0.36, 1)',
            });
            settleAnim.onfinish = () => {
              settleAnim = null;
            };
          }
        }
      } catch {
        // Ignore transient layout measurements while hidden
      }
    };
    fitRef.current = doFit;

    const debouncedFit = () => {
      if (terminalBus.isLayoutTransitioning()) {
        if (resizeTimer !== null) {
          window.clearTimeout(resizeTimer);
          resizeTimer = null;
        }
        return;
      }
      if (resizeTimer !== null) window.clearTimeout(resizeTimer);
      resizeTimer = window.setTimeout(() => {
        resizeTimer = null;
        if (!terminalBus.isLayoutTransitioning()) {
          doFit();
        }
      }, 50);
    };

    const observer = new ResizeObserver(debouncedFit);
    observer.observe(container);

    const dataDisp = term.onData((d) => inputRef.current(tabIdRef.current, paneIdRef.current, sessionIdRef.current, d));
    const binDisp = term.onBinary((d) =>
      inputRef.current(
        tabIdRef.current,
        paneIdRef.current,
        sessionIdRef.current,
        Uint8Array.from(d, (c) => c.charCodeAt(0)),
      ),
    );
    const resizeDisp = term.onResize(({ cols, rows }) => {
      if (cols === lastCols && rows === lastRows) return;
      lastCols = cols;
      lastRows = rows;
      resizeRef.current(sessionIdRef.current, cols, rows);
    });

    const syncScrollState = (fromWrite: boolean) => {
      const buf = term.buffer.active;
      const isScrolledUp = buf.type === 'normal' && buf.baseY - buf.viewportY > 2;
      let nextUnread = hasUnreadRef.current;
      if (!isScrolledUp) {
        nextUnread = false;
      } else if (fromWrite) {
        nextUnread = true;
      }
      if (isScrolledUp !== scrolledUpRef.current || nextUnread !== hasUnreadRef.current) {
        scrolledUpRef.current = isScrolledUp;
        hasUnreadRef.current = nextUnread;
        setScrollState({ scrolledUp: isScrolledUp, hasUnread: nextUnread });
      }
    };
    const scrollDisp = term.onScroll(() => {
      clearLinkTooltip();
      syncScrollState(false);
    });
    const writeParsedDisp = term.onWriteParsed(() => syncScrollState(true));
    const bellDisp = term.onBell(() => bellRef.current?.(sessionIdRef.current));
    const titleDisp = term.onTitleChange((title) => titleRef.current?.(sessionIdRef.current, title));

    const osc7Disp = term.parser.registerOscHandler(7, (data) => {
      try {
        const u = new URL(data);
        if (u.protocol === 'file:' && u.pathname) {
          const decoded = decodeURIComponent(u.pathname);
          const winDrive = /^\/([A-Za-z]:\/.*)$/.exec(decoded);
          cwdRef.current?.(sessionIdRef.current, winDrive ? winDrive[1].replace(/\//g, '\\') : decoded);
        }
      } catch {
        // Ignore non-URI OSC 7 payloads
      }
      return false;
    });

    const osc9Disp = term.parser.registerOscHandler(9, (data) => {
      if (data.startsWith('9;')) {
        const rawPath = data.slice(2).replace(/^"(.*)"$/, '$1').trim();
        if (rawPath) {
          cwdRef.current?.(sessionIdRef.current, rawPath);
        }
        return true;
      }
      if (data === '4') {
        progressRef.current?.(sessionIdRef.current, null);
        return true;
      }
      if (data.startsWith('4;')) {
        const parts = data.slice(2).split(';');
        const st = Number.parseInt(parts[0] ?? '', 10);
        if (st === 0) {
          progressRef.current?.(sessionIdRef.current, null);
          return true;
        }
        if (st === 1 || st === 2 || st === 3 || st === 4) {
          const rawStr = (parts[1] ?? '').trim();
          const defaultPct = st === 2 ? 100 : 0;
          const parsed = rawStr ? Number.parseInt(rawStr, 10) : defaultPct;
          const progress = st === 3 ? 0 : Number.isFinite(parsed) ? Math.max(0, Math.min(100, parsed)) : defaultPct;
          progressRef.current?.(sessionIdRef.current, { state: st, progress });
          return true;
        }
      }
      return false;
    });

    const osc52Disp = term.parser.registerOscHandler(52, (data) => {
      if (!visibleRef.current || !focusedRef.current) return true;
      const sep = data.indexOf(';');
      if (sep < 0) return true;
      const payload = data.slice(sep + 1).trim();
      if (!payload || payload === '?') return true;
      const cleanB64 = payload.replace(/\s+/g, '');
      if (!cleanB64) return true;
      if (Math.floor((cleanB64.length * 3) / 4) > MAX_OSC52_BYTES + 3) return true;
      try {
        const padded = cleanB64.length % 4 === 0 ? cleanB64 : cleanB64 + '='.repeat(4 - (cleanB64.length % 4));
        const bytes = decodeBase64(padded);
        if (bytes.length > MAX_OSC52_BYTES) return true;
        const text = UTF8_DECODER.decode(bytes);
        if (text) {
          void copyToClipboard(text);
        }
      } catch {
        // Ignore malformed base64 OSC 52 payloads
      }
      return true;
    });

    // Defer copyOnSelect until pointer release so drag-selecting does not hammer Win32 clipboard at 60Hz.
    let pointerDown = false;
    let lastCopied = '';
    const copyCurrentSelection = () => {
      if (!settingsRef.current.copyOnSelect || !term.hasSelection()) return;
      const text = term.getSelection();
      if (text && text !== lastCopied) {
        lastCopied = text;
        void copyToClipboard(text);
      }
    };
    const onPointerDown = () => {
      pointerDown = true;
    };
    const onWindowMouseUp = () => {
      if (!pointerDown) return;
      pointerDown = false;
      copyCurrentSelection();
    };
    const onWindowBlur = () => {
      pointerDown = false;
    };
    container.addEventListener('mousedown', onPointerDown, true);
    window.addEventListener('mouseup', onWindowMouseUp, true);
    window.addEventListener('blur', onWindowBlur);

    const selDisp = term.onSelectionChange(() => {
      if (!settingsRef.current.copyOnSelect) return;
      if (!term.hasSelection()) {
        lastCopied = '';
        return;
      }
      if (!pointerDown) {
        copyCurrentSelection();
      }
    });

    term.attachCustomKeyEventHandler((e) => {
      if (e.type !== 'keydown' && e.type !== 'keypress') return true;
      const isKeyDown = e.type === 'keydown';
      const mod = e.ctrlKey || e.metaKey;

      // Open terminal search directly on Ctrl/Cmd+Shift+F before deferring other app chords to window.
      if (mod && e.shiftKey && !e.altKey && (e.code === 'KeyF' || e.key.toLowerCase() === 'f')) {
        if (isKeyDown) {
          e.preventDefault();
          e.stopPropagation();
          searchOpenRef.current();
        }
        return false;
      }

      // Return false for all app-level chords so xterm never emits stray control bytes.
      if (isAppShortcutEvent(e)) {
        return false;
      }

      if (!isKeyDown) return true;

      if (
        stateRef.current === 'closed' &&
        e.key === 'Enter' &&
        !e.ctrlKey &&
        !e.altKey &&
        !e.metaKey &&
        !e.shiftKey
      ) {
        e.preventDefault();
        reconnectRef.current(tabIdRef.current, paneIdRef.current, sessionIdRef.current);
        return false;
      }
      if (
        e.ctrlKey &&
        !e.shiftKey &&
        !e.altKey &&
        !e.metaKey &&
        e.code === 'KeyC' &&
        settingsRef.current.ctrlCCopyOnSelection &&
        term.hasSelection()
      ) {
        e.preventDefault();
        const sel = term.getSelection();
        if (sel) {
          void copyToClipboard(sel);
        }
        term.clearSelection();
        return false;
      }
      if (
        (e.ctrlKey && e.shiftKey && !e.altKey && e.code === 'KeyC') ||
        (e.ctrlKey && !e.shiftKey && !e.altKey && !e.metaKey && (e.key === 'Insert' || e.code === 'Insert'))
      ) {
        e.preventDefault();
        if (term.hasSelection()) {
          void copyToClipboard(term.getSelection());
        }
        return false;
      }
      if (
        (e.ctrlKey && e.shiftKey && !e.altKey && e.code === 'KeyV') ||
        (e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey && (e.key === 'Insert' || e.code === 'Insert'))
      ) {
        e.preventDefault();
        void pasteFromClipboardRef.current();
        return false;
      }
      if (e.ctrlKey && !e.shiftKey && !e.altKey && (e.key === '=' || e.key === '+')) {
        e.preventDefault();
        zoomRef.current(1);
        return false;
      }
      if (e.ctrlKey && !e.shiftKey && !e.altKey && e.key === '-') {
        e.preventDefault();
        zoomRef.current(-1);
        return false;
      }
      if (e.ctrlKey && !e.shiftKey && !e.altKey && e.key === '0') {
        e.preventDefault();
        zoomRef.current(0);
        return false;
      }
      return true;
    });

    const getTranscript = (): string => {
      const buf = term.buffer.active;
      const lines: string[] = [];
      for (let i = 0; i < buf.length; i++) {
        const line = buf.getLine(i);
        if (line) lines.push(line.translateToString(true));
      }
      while (lines.length && !lines[lines.length - 1].trim()) lines.pop();
      return lines.join('\n') + '\n';
    };

    const highlighter = new TerminalHighlighter();
    highlighterRef.current = highlighter;
    const decoder = new TextDecoder('utf-8');
    let wasHighlightEnabled = settingsRef.current.syntaxHighlight !== false;
    let writeFlushFrame: number | null = null;
    const pendingChunks: Uint8Array[] = [];
    let pendingBytes = 0;

    const flushHighlightTail = () => {
      if (!wasHighlightEnabled) return;
      const tailText = decoder.decode();
      if (tailText) {
        const highlighted = highlighter.process(tailText);
        if (highlighted) term.write(highlighted);
      }
      const pending = highlighter.flush();
      if (pending) term.write(pending);
      highlighter.reset();
      wasHighlightEnabled = false;
    };

    const deliverBytes = (bytes: Uint8Array) => {
      const highlightOn = settingsRef.current.syntaxHighlight !== false;
      if (highlightOn) {
        if (!wasHighlightEnabled) {
          highlighter.reset();
          wasHighlightEnabled = true;
        }
        const text = decoder.decode(bytes, { stream: true });
        if (text) {
          const highlighted = highlighter.process(text, bytes.byteLength <= HIGHLIGHT_BURST_BYPASS_BYTES);
          if (highlighted) term.write(highlighted);
        }
      } else {
        flushHighlightTail();
        term.write(bytes);
      }
    };

    const flushPendingWrites = () => {
      if (writeFlushFrame !== null) {
        cancelAnimationFrame(writeFlushFrame);
        writeFlushFrame = null;
      }
      if (pendingChunks.length === 0) return;
      let merged: Uint8Array;
      if (pendingChunks.length === 1) {
        merged = pendingChunks[0];
      } else {
        merged = new Uint8Array(pendingBytes);
        let offset = 0;
        for (const chunk of pendingChunks) {
          merged.set(chunk, offset);
          offset += chunk.byteLength;
        }
      }
      pendingChunks.length = 0;
      pendingBytes = 0;
      deliverBytes(merged);
    };
    flushWritesRef.current = flushPendingWrites;

    const initialSessionId = sessionIdRef.current;
    boundSessionIdRef.current = initialSessionId;
    terminalBus.register(initialSessionId, {
      term,
      search,
      fit: doFit,
      focus: () => term.focus(),
      writeData: (bytes) => {
        if (bytes.byteLength === 0) return;
        if (pendingChunks.length === 0 && bytes.byteLength <= DIRECT_WRITE_MAX_BYTES) {
          deliverBytes(bytes);
          return;
        }
        pendingChunks.push(bytes);
        pendingBytes += bytes.byteLength;
        if (writeFlushFrame === null) {
          writeFlushFrame = requestAnimationFrame(flushPendingWrites);
        }
      },
      writeln: (line) => {
        flushPendingWrites();
        term.writeln(line);
      },
      getSelection: () => term.getSelection(),
      getTranscript,
      clear: () => term.clear(),
    });

    doFit();
    const initialFrame = requestAnimationFrame(() => {
      doFit();
      resizeRef.current(sessionIdRef.current, term.cols, term.rows);
      if (focusedRef.current) {
        term.focus();
      }
    });

    return () => {
      pasteEpochRef.current++;
      cancelAnimationFrame(initialFrame);
      if (writeFlushFrame !== null) {
        cancelAnimationFrame(writeFlushFrame);
        writeFlushFrame = null;
      }
      pendingChunks.length = 0;
      pendingBytes = 0;
      if (flushWritesRef.current === flushPendingWrites) {
        flushWritesRef.current = null;
      }
      settleAnim?.cancel();
      container.removeEventListener('paste', onCapturePaste, true);
      container.removeEventListener('mouseleave', onContainerMouseLeave);
      container.removeEventListener('mousedown', onPointerDown, true);
      window.removeEventListener('mouseup', onWindowMouseUp, true);
      window.removeEventListener('blur', onWindowBlur);
      if (resizeTimer !== null) window.clearTimeout(resizeTimer);
      observer.disconnect();
      dataDisp.dispose();
      binDisp.dispose();
      resizeDisp.dispose();
      scrollDisp.dispose();
      writeParsedDisp.dispose();
      bellDisp.dispose();
      titleDisp.dispose();
      osc7Disp.dispose();
      osc9Disp.dispose();
      osc52Disp.dispose();
      selDisp.dispose();
      highlighter.reset();
      if (highlighterRef.current === highlighter) {
        highlighterRef.current = null;
      }
      const registeredId = boundSessionIdRef.current ?? initialSessionId;
      boundSessionIdRef.current = null;
      termRef.current = null;
      fitRef.current = null;
      scrolledUpRef.current = false;
      hasUnreadRef.current = false;
      setScrollState({ scrolledUp: false, hasUnread: false });
      clearLinkTooltip();
      terminalBus.unregister(registeredId);
      term.dispose();
    };
  }, [
    bellRef,
    clearLinkTooltip,
    cwdRef,
    focusedRef,
    hostRef,
    inputRef,
    needsPasteConfirmRef,
    paneIdRef,
    paneKey,
    pasteFromClipboardRef,
    progressRef,
    reconnectRef,
    requestPasteRef,
    resizeRef,
    searchOpenRef,
    sessionIdRef,
    settingsRef,
    stateRef,
    tabIdRef,
    titleRef,
    visibleRef,
    wrapRef,
    zoomRef,
  ]);

  // Rebind an existing mounted Terminal when session.id changes on reconnect, preserving scrollback.
  useLayoutEffect(() => {
    const prevId = boundSessionIdRef.current;
    if (!prevId || prevId === session.id) return;
    pasteEpochRef.current++;
    setPendingPaste(null);
    flushWritesRef.current?.();
    highlighterRef.current?.reset();
    const term = termRef.current;
    term?.write(RECONNECT_MODE_RESET);
    if (term && hadConnectedEverRef.current) {
      if (stateRef.current === 'connecting') {
        term.write('\r\n\x1b[90m── 正在重新连接… ──\x1b[0m\r\n');
        pendingReconnectBannerRef.current = true;
      } else if (stateRef.current === 'connected') {
        term.write('\r\n\x1b[90m── 已重新连接 ──\x1b[0m\r\n');
        pendingReconnectBannerRef.current = false;
      }
    }
    terminalBus.rebind(prevId, session.id);
    boundSessionIdRef.current = session.id;
    if (term) {
      fitRef.current?.();
      resizeRef.current(session.id, term.cols, term.rows);
    }
  }, [hadConnectedEverRef, paneKey, resizeRef, session.id, stateRef]);

  // Emit subtle ANSI connected divider and reset highlighter parser state across reconnect state transitions.
  useLayoutEffect(() => {
    const prevState = prevStateRef.current;
    prevStateRef.current = session.state;
    if (session.state === 'connecting') {
      highlighterRef.current?.reset();
      if (prevState === 'closed' && hadConnectedEverRef.current && !pendingReconnectBannerRef.current) {
        termRef.current?.write('\r\n\x1b[90m── 正在重新连接… ──\x1b[0m\r\n');
        pendingReconnectBannerRef.current = true;
      }
    } else if (session.state === 'connected') {
      if (pendingReconnectBannerRef.current) {
        pendingReconnectBannerRef.current = false;
        termRef.current?.write('\r\n\x1b[90m── 已重新连接 ──\x1b[0m\r\n');
      }
    } else if (session.state === 'closed') {
      pendingReconnectBannerRef.current = false;
    }
  }, [hadConnectedEverRef, session.state, session.id]);

  // Live-toggle WebGL renderer without reconnecting and release contexts when hidden.
  useEffect(() => {
    const term = termRef.current;
    if (!term || !settings.webglEnabled || !visible) return;
    let webgl: WebglAddon | null = null;
    let contextLossDisp: { dispose: () => void } | null = null;
    let disposed = false;

    void loadWebglAddon()
      .then((WebglAddonCtor) => {
        if (disposed || termRef.current !== term) return;
        try {
          webgl = new WebglAddonCtor();
          contextLossDisp = webgl.onContextLoss(() => {
            if (disposed) return;
            disposed = true;
            contextLossDisp?.dispose();
            contextLossDisp = null;
            try {
              webgl?.dispose();
            } catch {
              // Ignore double-dispose errors
            }
            webgl = null;
            if (termRef.current === term && term.rows > 0) {
              try {
                term.refresh(0, term.rows - 1);
              } catch {
                // Ignore refresh errors if terminal already disposed
              }
            }
          });
          term.loadAddon(webgl);
        } catch {
          contextLossDisp?.dispose();
          contextLossDisp = null;
          webgl = null;
        }
      })
      .catch(() => {
        // Keep default renderer if WebGL chunk cannot be loaded
      });

    return () => {
      if (disposed) return;
      disposed = true;
      contextLossDisp?.dispose();
      contextLossDisp = null;
      if (termRef.current === term && webgl) {
        try {
          webgl.dispose();
        } catch {
          // Ignore dispose errors
        }
        webgl = null;
        if (term.rows > 0) {
          try {
            term.refresh(0, term.rows - 1);
          } catch {
            // Ignore refresh errors
          }
        }
      }
    };
  }, [paneKey, settings.webglEnabled, visible]);

  // Re-fit crisply when a hidden tab or zoomed pane becomes visible.
  useEffect(() => {
    if (!visible) {
      clearLinkTooltip();
      return;
    }
    const frame = requestAnimationFrame(() => {
      fitRef.current?.();
    });
    return () => cancelAnimationFrame(frame);
  }, [visible, isZoomed, clearLinkTooltip]);

  // Focus xterm crisply right as the connection succeeds or focus enters this pane.
  useEffect(() => {
    if (!focused || !visible || showConnectOverlay) return;
    if (document.querySelector('.modal-backdrop, .spotlight-backdrop, dialog[open]')) return;
    if (document.activeElement?.closest('.term-search-pill')) return;
    if (session.state === 'connected') {
      (termRef.current ?? terminalBus.get(session.id)?.term)?.focus();
    }
  }, [session.id, session.state, focused, visible, showConnectOverlay]);

  // Allow pressing Enter on the initial connection error overlay to trigger reconnect immediately.
  useEffect(() => {
    if (!showConnectOverlay || session.state !== 'closed' || !focused) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Enter' || e.ctrlKey || e.altKey || e.metaKey || e.shiftKey) return;
      if (e.defaultPrevented) return;
      const target = e.target as HTMLElement | null;
      if (
        target &&
        target.closest('button, a, input, textarea, select, [contenteditable="true"], [role="dialog"], .modal-backdrop') &&
        !target.classList.contains('xterm-helper-textarea')
      ) {
        return;
      }
      if (document.querySelector('.modal-backdrop, [role="dialog"]')) return;
      e.preventDefault();
      reconnectRef.current(tabIdRef.current, paneIdRef.current, sessionIdRef.current);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [showConnectOverlay, session.state, focused, paneIdRef, reconnectRef, sessionIdRef, tabIdRef]);

  // Live-update xterm options when user changes appearance settings (single unified diff).
  useEffect(() => {
    const term = termRef.current ?? terminalBus.get(sessionIdRef.current)?.term;
    if (!term) return;
    const nextSnapshot: AppliedOptionsSnapshot = {
      paneKey,
      fontFamily: resolveTerminalFontFamily(settings.fontFamily),
      fontSize: settings.fontSize,
      lineHeight: settings.lineHeight,
      cursorStyle: settings.cursorStyle,
      cursorBlink: settings.cursorBlink,
      scrollback: settings.scrollback,
      themeKey: `${settings.terminalTheme}:${isAppDark ? 'dark' : 'light'}`,
    };
    const prev = lastAppliedOptionsRef.current;
    const isSamePane = Boolean(prev && prev.paneKey === paneKey);
    let geometryChanged = !isSamePane;

    if (!isSamePane || prev!.fontFamily !== nextSnapshot.fontFamily) {
      term.options.fontFamily = nextSnapshot.fontFamily;
      geometryChanged = true;
    }
    if (!isSamePane || prev!.fontSize !== nextSnapshot.fontSize) {
      term.options.fontSize = nextSnapshot.fontSize;
      geometryChanged = true;
    }
    if (!isSamePane || prev!.lineHeight !== nextSnapshot.lineHeight) {
      term.options.lineHeight = nextSnapshot.lineHeight;
      geometryChanged = true;
    }
    if (!isSamePane || prev!.cursorStyle !== nextSnapshot.cursorStyle) {
      term.options.cursorStyle = nextSnapshot.cursorStyle;
    }
    if (!isSamePane || prev!.cursorBlink !== nextSnapshot.cursorBlink) {
      term.options.cursorBlink = nextSnapshot.cursorBlink;
    }
    if (!isSamePane || prev!.scrollback !== nextSnapshot.scrollback) {
      term.options.scrollback = nextSnapshot.scrollback;
    }
    if (!isSamePane || prev!.themeKey !== nextSnapshot.themeKey) {
      term.options.theme = getTerminalTheme(settings.terminalTheme, isAppDark).theme;
    }
    lastAppliedOptionsRef.current = nextSnapshot;

    if (!geometryChanged) return;
    const frame = requestAnimationFrame(() => fitRef.current?.());
    return () => cancelAnimationFrame(frame);
  }, [
    paneKey,
    sessionIdRef,
    settings.fontFamily,
    settings.fontSize,
    settings.lineHeight,
    settings.cursorStyle,
    settings.cursorBlink,
    settings.scrollback,
    settings.terminalTheme,
    isAppDark,
  ]);

  return {
    termRef,
    linkTooltip,
    scrollState,
    scrollToBottom,
    clearTerminal,
    restoreTerminalFocus,
    pasteFromClipboard,
    pendingPaste,
    dismissPendingPaste,
    confirmPendingPaste,
  };
}
