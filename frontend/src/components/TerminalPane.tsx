import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Terminal, type ILinkHandler } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { SearchAddon } from '@xterm/addon-search';
import { WebLinksAddon } from '@xterm/addon-web-links';
import { Unicode11Addon } from '@xterm/addon-unicode11';
import type { WebglAddon } from '@xterm/addon-webgl';
import '@xterm/xterm/css/xterm.css';
import {
  Activity,
  ArrowDown,
  ArrowRight,
  ArrowUpRight,
  Check,
  Clipboard,
  Copy,
  Download,
  Eraser,
  FolderOpen,
  FolderSync,
  Loader2,
  Maximize2,
  Minimize2,
  Pencil,
  RotateCw,
  Search,
  SplitSquareHorizontal,
  SplitSquareVertical,
  TextSelect,
  X,
} from 'lucide-react';
import type { AppSettings, ConnectStage, Profile, SessionRecord, TabProgressState } from '../types/shell';
import type { PaneSource } from '../lib/paneLayout';
import { getTerminalTheme, profileColorHex } from '../lib/themes';
import { resolveTerminalFontFamily } from '../lib/terminalFont';
import { formatConnectError } from '../lib/connectError';
import { TerminalHighlighter } from '../lib/terminalHighlight';
import { useClampedMenuPos } from '../lib/menuPosition';
import { decodeBase64, terminalBus, UTF8_DECODER, type FitOptions } from '../lib/terminalBus';
import { copyToClipboard, openExternalURL, readFromClipboard } from '../lib/bridge';
import { useDismissibleLayer } from '../hooks/useDismissibleLayer';
import { formatHostDisplay, resolveHostDisplayName } from '../lib/utils';
import { HostIcon } from './HostIcon';

type MilestoneStage = Exclude<ConnectStage, 'error'>;
type MilestoneState = 'pending' | 'active' | 'done' | 'error';

const MAX_OSC52_BYTES = 512 * 1024;
const DIRECT_WRITE_MAX_BYTES = 4096;
const HIGHLIGHT_BURST_BYPASS_BYTES = 64 * 1024;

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

const ConnectElapsedTimer: React.FC<{ startedAt: number }> = React.memo(({ startedAt }) => {
  const [elapsedMs, setElapsedMs] = useState(() => Math.max(0, Date.now() - startedAt));
  useEffect(() => {
    const update = () => setElapsedMs(Math.max(0, Date.now() - startedAt));
    update();
    const id = window.setInterval(update, 100);
    return () => window.clearInterval(id);
  }, [startedAt]);
  return <span className="pane-connect-elapsed mono tabular">{(elapsedMs / 1000).toFixed(1)}s</span>;
});

// Cancel incomplete escapes and preserve the cursor if the primary buffer is already active.
const RECONNECT_MODE_RESET =
  '\x18\x1b7\x1b[?1049l\x1b[!p' +
  '\x1b[?2004l\x1b[?1004l' +
  '\x1b[?9l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1016l' +
  '\x1b[0m\x1b[?25h';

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

const MILESTONE_META: Record<
  MilestoneStage,
  { label: string; activeText: string; doneText: string; errorText: string }
> = {
  jump: { label: '跳板机隧道', activeText: '连接中', doneText: '已连通', errorText: '失败' },
  dial: { label: '建立网络连接', activeText: '连接中', doneText: '已连通', errorText: '失败' },
  auth: { label: '指纹校验与认证', activeText: '认证中', doneText: '已通过', errorText: '失败' },
  shell: { label: '启动交互终端', activeText: '启动中', doneText: '已就绪', errorText: '失败' },
};

function buildConnectMilestones(
  session: SessionRecord,
  hasJump: boolean,
): { stage: MilestoneStage; label: string; status: MilestoneState; badge: string }[] {
  const order: MilestoneStage[] = hasJump ? ['jump', 'dial', 'auth', 'shell'] : ['dial', 'auth', 'shell'];
  const recorded = session.connectSteps ?? [];
  const byStage = new Map<MilestoneStage, 'active' | 'done' | 'error'>();
  let lastStageIdx = 0;

  for (const step of recorded) {
    if (step.stage === 'error') continue;
    byStage.set(step.stage, step.status);
    const idx = order.indexOf(step.stage);
    if (idx >= lastStageIdx) lastStageIdx = idx;
  }

  const isFailed = session.state === 'closed';
  let errorIdx = -1;
  if (isFailed) {
    const explicitErrIdx = order.findIndex((st) => byStage.get(st) === 'error');
    errorIdx = explicitErrIdx >= 0 ? explicitErrIdx : lastStageIdx;
  }

  const items = order.map((stage, idx) => {
    const meta = MILESTONE_META[stage];
    let status: MilestoneState;
    if (isFailed) {
      if (idx < errorIdx) status = 'done';
      else if (idx === errorIdx) status = 'error';
      else status = 'pending';
    } else {
      const rec = byStage.get(stage);
      if (rec === 'done' || idx < lastStageIdx) status = 'done';
      else if (idx === lastStageIdx) status = 'active';
      else status = 'pending';
    }
    const badge =
      status === 'done'
        ? meta.doneText
        : status === 'active'
          ? meta.activeText
          : status === 'error'
            ? meta.errorText
            : '等待';
    return { stage, label: meta.label, status, badge };
  });

  return isFailed ? items.slice(0, Math.max(1, errorIdx + 1)) : items;
}

interface TerminalPaneProps {
  tabId: string;
  paneId: string;
  onDragPane: (e: React.DragEvent, pane: PaneSource) => void;
  session: SessionRecord;
  jumpHostName?: string;
  settings: AppSettings;
  visible?: boolean;
  focused: boolean;
  multiPane: boolean;
  isZoomed?: boolean;
  onToggleZoomPane?: (paneId: string) => void;
  onFocusPane: (tabId: string, paneId: string) => void;
  onPaneInput: (tabId: string, paneId: string, sessionId: string, data: string | Uint8Array) => void;
  onPaneResize: (sessionId: string, cols: number, rows: number) => void;
  onPaneCwdChange?: (sessionId: string, dir: string) => void;
  onSyncSftpCwd?: (dir: string) => void;
  onProbeSession?: (sessionId: string) => void;
  onTerminalProgress?: (sessionId: string, progress: TabProgressState | null) => void;
  onTerminalBell?: (sessionId: string) => void;
  onTerminalTitle?: (sessionId: string, title: string) => void;
  onReconnectPane: (tabId: string, paneId: string, sessionId: string) => void;
  onCancelAutoReconnect?: (sessionId: string) => void;
  onEditProfile?: (profile: Profile) => void;
  onClosePane: (tabId: string, paneId: string) => void;
  onDetachPane?: (tabId: string, paneId: string) => void;
  onSplitPane: (tabId: string, paneId: string, dir: 'horizontal' | 'vertical') => void;
  onOpenSearch: () => void;
  onOpenSFTP: () => void;
  onExportLog: (session: SessionRecord, content: string) => void;
  onFontZoom: (delta: number) => void;
}

export const TerminalPane: React.FC<TerminalPaneProps> = React.memo(({
  tabId,
  paneId,
  onDragPane,
  session,
  jumpHostName,
  settings,
  visible = true,
  focused,
  multiPane,
  isZoomed = false,
  onToggleZoomPane,
  onFocusPane,
  onPaneInput,
  onPaneResize,
  onPaneCwdChange,
  onSyncSftpCwd,
  onProbeSession,
  onTerminalProgress,
  onTerminalBell,
  onTerminalTitle,
  onReconnectPane,
  onCancelAutoReconnect,
  onEditProfile,
  onClosePane,
  onDetachPane,
  onSplitPane,
  onOpenSearch,
  onOpenSFTP,
  onExportLog,
  onFontZoom,
}) => {
  const paneKey = paneId || session.id;
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<((options?: FitOptions) => void) | null>(null);
  const flushWritesRef = useRef<(() => void) | null>(null);
  const highlighterRef = useRef<TerminalHighlighter | null>(null);
  const lastAppliedOptionsRef = useRef<{
    paneKey: string;
    fontFamily: string;
    fontSize: number;
    lineHeight: number;
    cursorStyle: AppSettings['cursorStyle'];
    cursorBlink: boolean;
    scrollback: number;
    themeKey: string;
  } | null>(null);

  const tabIdRef = useRef(tabId);
  const paneIdRef = useRef(paneId);
  const sessionIdRef = useRef(session.id);
  const boundSessionIdRef = useRef<string | null>(null);
  const inputRef = useRef(onPaneInput);
  const resizeRef = useRef(onPaneResize);
  const cwdRef = useRef(onPaneCwdChange);
  const progressRef = useRef(onTerminalProgress);
  const bellRef = useRef(onTerminalBell);
  const titleRef = useRef(onTerminalTitle);
  const settingsRef = useRef(settings);
  const zoomRef = useRef(onFontZoom);
  const searchOpenRef = useRef(onOpenSearch);
  const reconnectRef = useRef(onReconnectPane);
  const stateRef = useRef(session.state);
  const visibleRef = useRef(visible);
  const focusedRef = useRef(focused);
  const pasteEpochRef = useRef(0);
  const fallbackStartRef = useRef(Date.now());

  tabIdRef.current = tabId;
  paneIdRef.current = paneId;
  sessionIdRef.current = session.id;
  inputRef.current = onPaneInput;
  resizeRef.current = onPaneResize;
  cwdRef.current = onPaneCwdChange;
  progressRef.current = onTerminalProgress;
  bellRef.current = onTerminalBell;
  titleRef.current = onTerminalTitle;
  settingsRef.current = settings;
  zoomRef.current = onFontZoom;
  searchOpenRef.current = onOpenSearch;
  reconnectRef.current = onReconnectPane;
  stateRef.current = session.state;
  visibleRef.current = visible;
  focusedRef.current = focused;

  const prevPaneKeyRef = useRef(paneKey);
  const hadConnectedEverRef = useRef<boolean>(Boolean(session.hasConnected || session.state === 'connected'));
  if (prevPaneKeyRef.current !== paneKey) {
    prevPaneKeyRef.current = paneKey;
    hadConnectedEverRef.current = Boolean(session.hasConnected || session.state === 'connected');
  } else if (session.hasConnected || session.state === 'connected') {
    hadConnectedEverRef.current = true;
  }
  const hadConnectedEver = hadConnectedEverRef.current;

  const pendingReconnectBannerRef = useRef(false);
  const prevStateRef = useRef(session.state);

  const [ctxMenu, setCtxMenu] = useState<{ x: number; y: number; selection: string } | null>(null);
  const ctxMenuRef = useRef<HTMLDivElement | null>(null);
  const ctxMenuPos = useClampedMenuPos(ctxMenu, ctxMenuRef);
  const [copiedErr, setCopiedErr] = useState(false);
  const [pendingPaste, setPendingPaste] = useState<{ sessionId: string; text: string; bracketed: boolean } | null>(null);
  const [reconnectLeftSec, setReconnectLeftSec] = useState(0);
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
    requestAnimationFrame(() => termRef.current?.focus());
  }, []);

  const needsPasteConfirm = (text: string): boolean => {
    if (!text) return false;
    const stripped = text.replace(/[\r\n]+$/, '');
    if (/[\r\n]/.test(stripped)) return true;
    // Also catch single-line pastes ending with \n/\r when terminal is not in bracketed paste mode
    if (/[\r\n]/.test(text) && !termRef.current?.modes.bracketedPasteMode) return true;
    return false;
  };
  const needsPasteConfirmRef = useRef(needsPasteConfirm);
  needsPasteConfirmRef.current = needsPasteConfirm;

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
  const requestPasteRef = useRef(requestPaste);
  requestPasteRef.current = requestPaste;

  const pasteFromClipboard = async (restoreFocus = false) => {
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
  };

  const isAppDark =
    settings.theme === 'dark' ||
    (settings.theme === 'system' && (window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false));
  const preset = getTerminalTheme(settings.terminalTheme, isAppDark);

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
      inputRef.current(tabIdRef.current, paneIdRef.current, sessionIdRef.current, Uint8Array.from(d, (c) => c.charCodeAt(0))),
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

    const bellDisp = term.onBell(() => {
      bellRef.current?.(sessionIdRef.current);
    });
    const titleDisp = term.onTitleChange((title) => {
      titleRef.current?.(sessionIdRef.current, title);
    });

    // Track OSC 7 working directory updates emitted by modern shells (bash/zsh/fish) so SFTP opens directly in CWD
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

    // Track OSC 9;9 CWD updates and OSC 9;4 task progress updates (\x1b]9;4;<state>[;<pct>]\x07)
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

    // OSC 52 remote clipboard (write-only, max 512 KiB decoded UTF-8, explicitly ignoring '?' read queries)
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
        const padded =
          cleanB64.length % 4 === 0 ? cleanB64 : cleanB64 + '='.repeat(4 - (cleanB64.length % 4));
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

      // Return false for all app-level chords so xterm never emits stray control bytes (e.g. Ctrl+4 -> SIGQUIT)
      // and chords never double-fire.
      if (e.ctrlKey && !e.altKey && !e.metaKey && e.key === 'Tab') {
        return false;
      }
      if (
        (e.ctrlKey && !e.altKey && !e.metaKey && !e.shiftKey) ||
        (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey)
      ) {
        if (/^Digit[1-9]$/.test(e.code) || /^[1-9]$/.test(e.key)) {
          return false;
        }
      }
      if (
        e.altKey &&
        !e.ctrlKey &&
        !e.metaKey &&
        !e.shiftKey &&
        (e.key === 'ArrowLeft' || e.key === 'ArrowRight' || e.key === 'ArrowUp' || e.key === 'ArrowDown')
      ) {
        return false;
      }
      if (mod && !e.altKey && !e.shiftKey) {
        if (
          e.key === ',' ||
          e.code === 'Comma' ||
          e.code === 'KeyK' ||
          e.code === 'KeyB' ||
          e.code === 'KeyN'
        ) {
          return false;
        }
      }
      if (mod && e.shiftKey && !e.altKey) {
        if (
          e.code === 'KeyT' ||
          e.code === 'KeyD' ||
          e.code === 'KeyE' ||
          e.code === 'KeyW' ||
          e.key === 'Enter' ||
          e.code === 'Enter'
        ) {
          return false;
        }
        if (e.code === 'KeyF') {
          if (isKeyDown) {
            e.preventDefault();
            e.stopPropagation();
            searchOpenRef.current();
          }
          return false;
        }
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
        void pasteFromClipboard();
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
    let wasHighlightEnabled =
      (settingsRef.current as AppSettings & { syntaxHighlight?: boolean }).syntaxHighlight !== false;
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
      const highlightOn =
        (settingsRef.current as AppSettings & { syntaxHighlight?: boolean }).syntaxHighlight !== false;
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

    // Fit synchronously if layout is already painted so initial SSH RequestPty receives exact viewport geometry.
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
  }, [paneKey, clearLinkTooltip]);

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
  }, [paneKey, session.id]);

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
        termRef.current?.write('\x1b[90m── 已重新连接 ──\x1b[0m\r\n');
      }
    } else if (session.state === 'closed') {
      pendingReconnectBannerRef.current = false;
    }
  }, [session.state, session.id]);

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

  const isLocal = session.kind === 'local';
  const showConnectOverlay = !isLocal && !hadConnectedEver && !session.hasConnected && session.state !== 'connected';

  useEffect(() => {
    if (!copiedErr) return;
    const id = window.setTimeout(() => setCopiedErr(false), 1500);
    return () => window.clearTimeout(id);
  }, [copiedErr]);

  useEffect(() => {
    if (!session.reconnectAt || session.state !== 'closed') {
      setReconnectLeftSec(0);
      return;
    }
    const tick = () => {
      const left = Math.max(0, Math.ceil(((session.reconnectAt ?? 0) - Date.now()) / 1000));
      setReconnectLeftSec(left);
    };
    tick();
    const id = window.setInterval(tick, 250);
    return () => window.clearInterval(id);
  }, [session.reconnectAt, session.state]);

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
  }, [showConnectOverlay, session.state, focused]);

  // Live-update xterm options when user changes appearance settings (diffing against applied snapshot).
  useEffect(() => {
    const term = termRef.current ?? terminalBus.get(sessionIdRef.current)?.term;
    if (!term) return;
    const nextFontFamily = resolveTerminalFontFamily(settings.fontFamily);
    const nextThemeKey = `${settings.terminalTheme}:${isAppDark ? 'dark' : 'light'}`;
    const prev = lastAppliedOptionsRef.current;

    if (prev && prev.paneKey === paneKey) {
      let geometryChanged = false;
      if (prev.fontFamily !== nextFontFamily) {
        term.options.fontFamily = nextFontFamily;
        geometryChanged = true;
      }
      if (prev.fontSize !== settings.fontSize) {
        term.options.fontSize = settings.fontSize;
        geometryChanged = true;
      }
      if (prev.lineHeight !== settings.lineHeight) {
        term.options.lineHeight = settings.lineHeight;
        geometryChanged = true;
      }
      if (prev.cursorStyle !== settings.cursorStyle) {
        term.options.cursorStyle = settings.cursorStyle;
      }
      if (prev.cursorBlink !== settings.cursorBlink) {
        term.options.cursorBlink = settings.cursorBlink;
      }
      if (prev.scrollback !== settings.scrollback) {
        term.options.scrollback = settings.scrollback;
      }
      if (prev.themeKey !== nextThemeKey) {
        term.options.theme = getTerminalTheme(settings.terminalTheme, isAppDark).theme;
      }
      lastAppliedOptionsRef.current = {
        paneKey,
        fontFamily: nextFontFamily,
        fontSize: settings.fontSize,
        lineHeight: settings.lineHeight,
        cursorStyle: settings.cursorStyle,
        cursorBlink: settings.cursorBlink,
        scrollback: settings.scrollback,
        themeKey: nextThemeKey,
      };
      if (!geometryChanged) return;
      const frame = requestAnimationFrame(() => fitRef.current?.());
      return () => cancelAnimationFrame(frame);
    }

    term.options.fontFamily = nextFontFamily;
    term.options.fontSize = settings.fontSize;
    term.options.lineHeight = settings.lineHeight;
    term.options.cursorStyle = settings.cursorStyle;
    term.options.cursorBlink = settings.cursorBlink;
    term.options.scrollback = settings.scrollback;
    term.options.theme = getTerminalTheme(settings.terminalTheme, isAppDark).theme;
    lastAppliedOptionsRef.current = {
      paneKey,
      fontFamily: nextFontFamily,
      fontSize: settings.fontSize,
      lineHeight: settings.lineHeight,
      cursorStyle: settings.cursorStyle,
      cursorBlink: settings.cursorBlink,
      scrollback: settings.scrollback,
      themeKey: nextThemeKey,
    };
    const frame = requestAnimationFrame(() => fitRef.current?.());
    return () => cancelAnimationFrame(frame);
  }, [
    paneKey,
    settings.fontFamily,
    settings.fontSize,
    settings.lineHeight,
    settings.cursorStyle,
    settings.cursorBlink,
    settings.scrollback,
    settings.terminalTheme,
    isAppDark,
  ]);

  const dismissPendingPaste = useCallback(() => {
    setPendingPaste(null);
    if (document.hasFocus()) {
      restoreTerminalFocus();
    }
  }, [restoreTerminalFocus]);

  useDismissibleLayer(pendingPaste !== null, dismissPendingPaste, {
    closeOnOutsideClick: false,
    closeOnResize: false,
    closeOnWindowBlur: false,
    closeOnEscape: true,
  });

  const dismissCtxMenu = useCallback(() => {
    setCtxMenu(null);
    if (document.hasFocus()) {
      restoreTerminalFocus();
    }
  }, [restoreTerminalFocus]);

  useDismissibleLayer(Boolean(ctxMenu), dismissCtxMenu, {
    closeOnOutsideClick: false,
    closeOnResize: true,
    closeOnWindowBlur: true,
    closeOnEscape: true,
  });

  const handleContextMenu = (e: React.MouseEvent) => {
    if (showConnectOverlay) return;
    e.preventDefault();
    onFocusPane(tabId, paneId);
    const ctrl = terminalBus.get(session.id);
    const sel = termRef.current?.getSelection() ?? ctrl?.getSelection() ?? '';
    // Allow Shift+RightClick as an escape hatch to open the context menu even when rightClickPaste is enabled.
    if (settings.rightClickPaste && !e.shiftKey) {
      if (sel) {
        void copyToClipboard(sel);
        (termRef.current ?? ctrl?.term)?.clearSelection();
      } else {
        void pasteFromClipboard();
      }
      return;
    }
    setCtxMenu({ x: e.clientX, y: e.clientY, selection: sel });
  };

  const hideHostIp = Boolean(settings.hideHostIp);
  const localCwd = isLocal && session.dir && session.dir !== '.' ? session.dir : '';
  const sshSyncCwd = !isLocal ? session.termCwd || session.dir : '';
  const hasProfileColor = Boolean(session.profile.color);
  const paneDisplayName = isLocal
    ? session.localShell?.name || session.profile.name || '本地终端'
    : resolveHostDisplayName(session.profile, hideHostIp);

  const showClosedBar =
    !showConnectOverlay &&
    (session.state === 'closed' || (session.state === 'connecting' && hadConnectedEver));

  const showCtxReconnect = session.state === 'closed' || !isLocal;
  const showCtxProbe = !isLocal && session.state === 'connected' && Boolean(onProbeSession);
  const showCtxSftp = !isLocal && session.state === 'connected';
  const showCtxSyncSftp = !isLocal && session.state === 'connected' && Boolean(sshSyncCwd) && Boolean(onSyncSftpCwd);
  const hasCtxSessionSection = showCtxReconnect || showCtxProbe || showCtxSftp || showCtxSyncSftp;

  return (
    <div
      data-pane-id={paneId}
      data-session-id={session.id}
      className={`pane-box ${multiPane ? 'multi-pane' : ''} ${focused ? 'focused' : ''}`}
      onMouseDown={() => onFocusPane(tabId, paneId)}
      onContextMenu={handleContextMenu}
    >
      {multiPane && (
        <div
          className={`pane-mini-bar ${hasProfileColor ? 'has-color' : ''}`.trim()}
          style={
            hasProfileColor
              ? ({ '--host-accent-color': profileColorHex(session.profile.color) } as React.CSSProperties)
              : undefined
          }
          draggable
          onDragStart={(e) => onDragPane(e, { tabId, paneId })}
          onClick={(e) => {
            if (!(e.target as HTMLElement).closest('button')) {
              termRef.current?.focus();
            }
          }}
          title="拖动此会话到终端边缘分屏"
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
            <span className={`tab-dot ${session.state}`} />
            <span
              className="mono"
              style={{
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
                display: 'inline-flex',
                alignItems: 'center',
                minWidth: 0,
              }}
            >
              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', flexShrink: isLocal && localCwd ? 0 : 1 }}>
                {paneDisplayName}
              </span>
              {isLocal ? (
                localCwd ? (
                  <span
                    style={{
                      marginLeft: 6,
                      color: 'var(--ink-tertiary)',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                    title={localCwd}
                  >
                    {localCwd}
                  </span>
                ) : null
              ) : (
                <span
                  className={`ip-inline-collapsible ${hideHostIp ? 'is-hidden' : ''}`}
                  data-ip-hidden={hideHostIp ? 'true' : undefined}
                >
                  {hideHostIp ? '' : ` (${session.profile.user}@${formatHostDisplay(session.profile.host, session.profile.port)})`}
                </span>
              )}
            </span>
            {isZoomed && <span className="pane-zoom-badge">已缩放</span>}
          </div>
          <div className="pane-mini-actions">
            {onToggleZoomPane && (
              <button
                type="button"
                className="host-action-btn"
                style={{ width: 20, height: 20 }}
                title={isZoomed ? '恢复分屏 (Ctrl+Shift+Enter)' : '放大此分屏 (Ctrl+Shift+Enter)'}
                aria-label={isZoomed ? '恢复分屏' : '放大此分屏'}
                aria-pressed={isZoomed}
                onClick={(e) => {
                  e.stopPropagation();
                  onToggleZoomPane(paneId);
                }}
              >
                {isZoomed ? <Minimize2 size={11.5} /> : <Maximize2 size={11.5} />}
              </button>
            )}
            {onDetachPane && (
              <button
                type="button"
                className="host-action-btn"
                style={{ width: 20, height: 20 }}
                title="移出为独立标签页"
                aria-label="移出为独立标签页"
                onClick={(e) => {
                  e.stopPropagation();
                  onDetachPane(tabId, paneId);
                }}
              >
                <ArrowUpRight size={11.5} />
              </button>
            )}
            <button
              type="button"
              className="host-action-btn"
              style={{ width: 20, height: 20 }}
              title="关闭此分屏"
              aria-label="关闭此分屏"
              onClick={(e) => {
                e.stopPropagation();
                onClosePane(tabId, paneId);
              }}
            >
              <X size={11} />
            </button>
          </div>
        </div>
      )}

      <div
        ref={wrapRef}
        className="pane-xterm-wrap"
        style={{ background: preset.theme.background ?? '#161B22', position: 'relative' }}
        onMouseDown={(e) => {
          if (
            !showConnectOverlay &&
            (e.target === e.currentTarget || e.target === hostRef.current)
          ) {
            restoreTerminalFocus();
          }
        }}
      >
        <div ref={hostRef} className={`pane-xterm-host ${showConnectOverlay ? 'is-hidden' : ''}`} />

        {linkTooltip && !showConnectOverlay && (
          <div
            className="term-link-tooltip xterm-hover"
            style={{ left: linkTooltip.left, top: linkTooltip.top }}
            role="tooltip"
          >
            <span className="term-link-tooltip-hint">Ctrl + 点击打开链接</span>
            <span className="term-link-tooltip-url mono">{linkTooltip.url}</span>
          </div>
        )}

        {scrollState.scrolledUp && !showConnectOverlay && (
          <button
            type="button"
            className={`term-scroll-bottom-btn ${scrollState.hasUnread ? 'has-unread' : ''}`.trim()}
            title="回到底部"
            aria-label="回到底部"
            onClick={(e) => {
              e.stopPropagation();
              const t = termRef.current;
              if (t) {
                t.scrollToBottom();
                t.focus();
              }
              scrolledUpRef.current = false;
              hasUnreadRef.current = false;
              setScrollState({ scrolledUp: false, hasUnread: false });
            }}
          >
            <ArrowDown size={12.5} />
            <span>回到底部</span>
          </button>
        )}

        {showConnectOverlay && (() => {
          const hasJump = Boolean(
            session.profile.jumpHostId ||
              jumpHostName ||
              session.connectSteps?.some((s) => s.stage === 'jump'),
          );
          const milestones = buildConnectMilestones(session, hasJump);
          const isFailed = session.state === 'closed';
          const errInfo = isFailed ? formatConnectError(session.endMessage || '连接失败') : null;
          return (
            <div className="pane-connect-trace" role="status" aria-live="polite">
              <div className={`pane-connect-card ${isFailed ? 'is-error' : ''}`}>
                <div className="pane-connect-head">
                  <HostIcon profile={session.profile} size="md" />
                  <div className="pane-connect-ident">
                    <div className="pane-connect-title">{paneDisplayName}</div>
                    <div className="pane-connect-sub">
                      {jumpHostName && (
                        <span className="pane-connect-hop">
                          <span>{jumpHostName}</span>
                          <ArrowRight size={10.5} strokeWidth={2} />
                        </span>
                      )}
                      {!hideHostIp ? (
                        <span className="pane-connect-target mono">
                          {session.profile.user}@{formatHostDisplay(session.profile.host, session.profile.port)}
                        </span>
                      ) : (
                        <span className="pane-connect-target">
                          {jumpHostName ? '跳板安全会话' : 'SSH 安全会话'}
                        </span>
                      )}
                    </div>
                  </div>
                  {isFailed ? (
                    <span className="pane-connect-pill error">连接失败</span>
                  ) : (
                    <ConnectElapsedTimer startedAt={session.startedAt || fallbackStartRef.current} />
                  )}
                </div>

                <div className="pane-connect-divider" />

                <div className="pane-connect-steps">
                  {milestones.map((step, idx) => (
                    <div
                      key={step.stage}
                      className={`pane-connect-step is-${step.status} ${idx === milestones.length - 1 ? 'is-last' : ''}`}
                    >
                      <span className={`pane-connect-node is-${step.status}`} aria-hidden="true">
                        {step.status === 'done' && <Check size={10.5} strokeWidth={2.6} className="pane-step-icon done" />}
                        {step.status === 'active' && <Loader2 size={11.5} strokeWidth={2.2} className="pane-step-icon active" />}
                        {step.status === 'error' && <X size={10.5} strokeWidth={2.6} className="pane-step-icon error" />}
                        {step.status === 'pending' && <span className="pane-step-dot" />}
                      </span>
                      <span className="pane-connect-step-label">{step.label}</span>
                      <span className={`pane-connect-step-badge is-${step.status}`}>{step.badge}</span>
                    </div>
                  ))}
                </div>

                {errInfo && (
                  <>
                    <div className="pane-connect-error">
                      <div className="pane-connect-error-row">
                        <div className="pane-connect-error-title">{errInfo.title}</div>
                        {errInfo.detail && (
                          <button
                            type="button"
                            className="pane-connect-copy"
                            title={copiedErr ? '已复制错误详情' : '复制错误详情'}
                            aria-label="复制错误详情"
                            onClick={() => {
                              void copyToClipboard(errInfo.detail || errInfo.title);
                              setCopiedErr(true);
                            }}
                          >
                            {copiedErr ? <Check size={12} /> : <Copy size={12} />}
                          </button>
                        )}
                      </div>
                      {errInfo.detail && <div className="pane-connect-raw mono">{errInfo.detail}</div>}
                    </div>
                    <div className="pane-connect-actions">
                      {session.reconnectAt && reconnectLeftSec > 0 && onCancelAutoReconnect && (
                        <button
                          type="button"
                          className="btn btn-sm tabular"
                          onClick={() => onCancelAutoReconnect(session.id)}
                        >
                          取消自动重连 ({reconnectLeftSec}s)
                        </button>
                      )}
                      {errInfo.canEditProfile && onEditProfile && session.profile.id && (
                        <button type="button" className="btn btn-sm" onClick={() => onEditProfile(session.profile)}>
                          <Pencil size={12.5} />
                          编辑配置
                        </button>
                      )}
                      <button
                        type="button"
                        className="btn btn-primary btn-sm"
                        onClick={() => onReconnectPane(tabId, paneId, session.id)}
                      >
                        <RotateCw size={12.5} />
                        {session.reconnectAt ? '立即重连' : '重新连接'}
                      </button>
                    </div>
                  </>
                )}
              </div>
            </div>
          );
        })()}
      </div>

      {showClosedBar && (() => {
        if (session.state === 'connecting') {
          const activeStep = [...(session.connectSteps ?? [])].reverse().find((s) => s.status === 'active');
          const msg =
            activeStep?.text ||
            ((session.reconnectAttempt ?? 0) > 0
              ? `正在自动重连 (${session.reconnectAttempt}/3)…`
              : '正在重新连接…');
          return (
            <div className="pane-closed-bar" role="status" aria-live="polite">
              <Loader2 size={13} className="pane-step-icon active" style={{ flexShrink: 0 }} aria-hidden="true" />
              <span title={msg}>{msg}</span>
              {onCancelAutoReconnect && (session.reconnectAt || (session.reconnectAttempt ?? 0) > 0) && (
                <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
                  <button type="button" className="btn btn-sm" onClick={() => onCancelAutoReconnect(session.id)}>
                    取消自动重连
                  </button>
                </div>
              )}
            </div>
          );
        }
        const msg =
          session.reconnectAt && reconnectLeftSec > 0
            ? `${session.endMessage || '连接中断'} · ${reconnectLeftSec}s 后自动重连 (${session.reconnectAttempt ?? 1}/3)`
            : session.endMessage || (isLocal ? '本地终端已退出' : '会话已断开');
        return (
          <div className="pane-closed-bar">
            <span className={session.reconnectAt && reconnectLeftSec > 0 ? 'tabular' : undefined} title={msg}>
              {msg}
            </span>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
              {session.reconnectAt && onCancelAutoReconnect && (
                <button type="button" className="btn btn-sm" onClick={() => onCancelAutoReconnect(session.id)}>
                  取消自动重连
                </button>
              )}
              {!isLocal && !session.reconnectAt && onEditProfile && session.profile.id && (
                <button type="button" className="btn btn-sm" onClick={() => onEditProfile(session.profile)}>
                  编辑配置
                </button>
              )}
              <button
                type="button"
                className="btn btn-primary btn-sm"
                onClick={() => onReconnectPane(tabId, paneId, session.id)}
              >
                {isLocal ? '重新打开' : session.reconnectAt ? '立即重连' : '重新连接'}
              </button>
            </div>
          </div>
        );
      })()}

      {pendingPaste !== null && (() => {
        const strippedTrailing = pendingPaste.text.replace(/[\r\n]+$/, '');
        const hasTrailingNewline = strippedTrailing !== pendingPaste.text;
        const lineCount = strippedTrailing ? strippedTrailing.split(/\r\n|\r|\n/).length : 1;
        const isSingleLineTrailing = lineCount === 1 && hasTrailingNewline;
        const dismissPaste = () => {
          setPendingPaste(null);
          restoreTerminalFocus();
        };
        const executePaste = (textToPaste: string) => {
          setPendingPaste(null);
          if (pendingPaste.sessionId !== sessionIdRef.current || stateRef.current !== 'connected') return;
          const t = termRef.current ?? terminalBus.get(sessionIdRef.current)?.term;
          t?.paste(textToPaste);
          t?.focus();
        };
        return createPortal(
          <div className="modal-backdrop" onClick={dismissPaste}>
            <form
              id="multilinePasteDialog"
              className="modal-sheet"
              role="dialog"
              aria-modal="true"
              aria-label={isSingleLineTrailing ? '确认粘贴含末尾换行的命令' : '确认粘贴多行文本'}
              style={{ maxWidth: 480 }}
              onClick={(e) => e.stopPropagation()}
              onSubmit={(e) => {
                e.preventDefault();
                executePaste(pendingPaste.text);
              }}
            >
              <div className="modal-header">
                <h2>
                  {isSingleLineTrailing
                    ? '确认粘贴含末尾换行的命令'
                    : `确认粘贴多行文本 · 共 ${lineCount} 行`}
                </h2>
                <button type="button" className="icon-btn" aria-label="关闭" onClick={dismissPaste}>
                  <X size={15} />
                </button>
              </div>
              <div className="modal-body">
                <div
                  style={{
                    fontSize: 12,
                    color: 'var(--ink-secondary)',
                    marginBottom: 8,
                    lineHeight: 1.5,
                  }}
                >
                  {pendingPaste.bracketed
                    ? '终端已启用括号粘贴模式（Bracketed Paste），粘贴内容通常不会自动执行。'
                    : '当前终端未启用括号粘贴模式，包含的换行符可能会立即执行命令。'}
                </div>
                <div className="code-block paste-preview-box">{pendingPaste.text}</div>
              </div>
              <div className="modal-footer">
                <button type="button" className="btn" onClick={dismissPaste}>
                  取消
                </button>
                {hasTrailingNewline && strippedTrailing.length > 0 && (
                  <button
                    type="button"
                    className="btn"
                    onClick={() => executePaste(strippedTrailing)}
                  >
                    去除末尾换行粘贴
                  </button>
                )}
                <button type="submit" className="btn btn-primary" autoFocus>
                  直接粘贴
                </button>
              </div>
            </form>
          </div>,
          document.body,
        );
      })()}

      {ctxMenu && createPortal(
        <>
          <div
            style={{ position: 'fixed', inset: 0, zIndex: 139 }}
            onClick={() => {
              setCtxMenu(null);
              restoreTerminalFocus();
            }}
            onContextMenu={(e) => {
              e.preventDefault();
              setCtxMenu(null);
              restoreTerminalFocus();
            }}
          />
          <div
            ref={ctxMenuRef}
            className="context-menu"
            role="menu"
            style={{
              left: ctxMenuPos?.left ?? ctxMenu.x,
              top: ctxMenuPos?.top ?? ctxMenu.y,
              visibility: ctxMenuPos ? 'visible' : 'hidden',
            }}
          >
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              disabled={!ctxMenu.selection}
              onClick={() => {
                if (ctxMenu.selection) {
                  void copyToClipboard(ctxMenu.selection);
                }
                setCtxMenu(null);
                restoreTerminalFocus();
              }}
            >
              <Copy size={13} />
              复制选区
            </button>
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              disabled={session.state !== 'connected'}
              onClick={() => {
                setCtxMenu(null);
                void pasteFromClipboard(true);
              }}
            >
              <Clipboard size={13} />
              粘贴
            </button>
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                termRef.current?.selectAll();
                setCtxMenu(null);
                restoreTerminalFocus();
              }}
            >
              <TextSelect size={13} />
              全选
            </button>
            <div className="context-menu-sep" />
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                onOpenSearch();
                setCtxMenu(null);
              }}
            >
              <Search size={13} />
              搜索输出
            </button>
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                (termRef.current ?? terminalBus.get(session.id)?.term)?.clear();
                scrolledUpRef.current = false;
                hasUnreadRef.current = false;
                setScrollState({ scrolledUp: false, hasUnread: false });
                setCtxMenu(null);
                restoreTerminalFocus();
              }}
            >
              <Eraser size={13} />
              清屏
            </button>
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                const text = terminalBus.get(session.id)?.getTranscript() ?? '';
                onExportLog(session, text);
                setCtxMenu(null);
                restoreTerminalFocus();
              }}
            >
              <Download size={13} />
              导出终端日志
            </button>
            <div className="context-menu-sep" />
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                onSplitPane(tabId, paneId, 'horizontal');
                setCtxMenu(null);
                restoreTerminalFocus();
              }}
            >
              <SplitSquareHorizontal size={13} />
              向右分屏
            </button>
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                onSplitPane(tabId, paneId, 'vertical');
                setCtxMenu(null);
                restoreTerminalFocus();
              }}
            >
              <SplitSquareVertical size={13} />
              向下分屏
            </button>
            {multiPane && onDetachPane && (
              <button
                type="button"
                role="menuitem"
                className="context-menu-item"
                onClick={() => {
                  onDetachPane(tabId, paneId);
                  setCtxMenu(null);
                  restoreTerminalFocus();
                }}
              >
                <ArrowUpRight size={13} />
                移出为独立标签页
              </button>
            )}
            {hasCtxSessionSection && <div className="context-menu-sep" />}
            {showCtxReconnect && (
              <button
                type="button"
                role="menuitem"
                className="context-menu-item"
                onClick={() => {
                  onReconnectPane(tabId, paneId, session.id);
                  setCtxMenu(null);
                  restoreTerminalFocus();
                }}
              >
                <RotateCw size={13} />
                重新连接
              </button>
            )}
            {showCtxProbe && onProbeSession && (
              <button
                type="button"
                role="menuitem"
                className="context-menu-item"
                onClick={() => {
                  onProbeSession(session.id);
                  setCtxMenu(null);
                  restoreTerminalFocus();
                }}
              >
                <Activity size={13} />
                探测连接
              </button>
            )}
            {showCtxSftp && (
              <button
                type="button"
                role="menuitem"
                className="context-menu-item"
                onClick={() => {
                  onOpenSFTP();
                  setCtxMenu(null);
                  restoreTerminalFocus();
                }}
              >
                <FolderOpen size={13} />
                打开 SFTP 文件
              </button>
            )}
            {showCtxSyncSftp && onSyncSftpCwd && (
              <button
                type="button"
                role="menuitem"
                className="context-menu-item"
                onClick={() => {
                  onSyncSftpCwd(sshSyncCwd);
                  setCtxMenu(null);
                  restoreTerminalFocus();
                }}
              >
                <FolderSync size={13} />
                同步当前目录到 SFTP
              </button>
            )}
          </div>
        </>,
        document.body,
      )}
    </div>
  );
});
