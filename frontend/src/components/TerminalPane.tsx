import React, { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { SearchAddon } from '@xterm/addon-search';
import { WebLinksAddon } from '@xterm/addon-web-links';
import { Unicode11Addon } from '@xterm/addon-unicode11';
import { WebglAddon } from '@xterm/addon-webgl';
import '@xterm/xterm/css/xterm.css';
import {
  ArrowRight,
  ArrowUpRight,
  Check,
  Clipboard,
  Copy,
  Download,
  Eraser,
  FolderOpen,
  Loader2,
  Pencil,
  RotateCw,
  Search,
  SplitSquareHorizontal,
  SplitSquareVertical,
  X,
} from 'lucide-react';
import type { AppSettings, ConnectStage, SessionRecord } from '../types/shell';
import { getTerminalTheme } from '../lib/themes';
import { resolveTerminalFontFamily } from '../lib/terminalFont';
import { formatConnectError } from '../lib/connectError';
import { TerminalHighlighter } from '../lib/terminalHighlight';
import { useClampedMenuPos } from '../lib/menuPosition';
import { terminalBus, type FitOptions } from '../lib/terminalBus';
import { copyToClipboard, openExternalURL, readFromClipboard } from '../lib/bridge';
import { subscribeWindowDismiss } from '../lib/windowFocusGuard';
import { formatHostDisplay } from '../lib/utils';
import { HostIcon } from './HostIcon';

type MilestoneStage = Exclude<ConnectStage, 'error'>;
type MilestoneState = 'pending' | 'active' | 'done' | 'error';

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
  paneId: string;
  onDragPane: (e: React.DragEvent) => void;
  session: SessionRecord;
  jumpHostName?: string;
  settings: AppSettings;
  focused: boolean;
  multiPane: boolean;
  onFocus: () => void;
  onInput: (data: string | Uint8Array) => void;
  onResize: (cols: number, rows: number) => void;
  onCwdChange?: (dir: string) => void;
  onReconnect: () => void;
  onCancelAutoReconnect?: () => void;
  onEditProfile?: () => void;
  onClosePane: () => void;
  onDetachPane?: () => void;
  onSplit: (dir: 'horizontal' | 'vertical') => void;
  onOpenSearch: () => void;
  onOpenSFTP: () => void;
  onExportLog: (content: string) => void;
  onFontZoom: (delta: number) => void;
  onToast: (msg: string) => void;
}

export const TerminalPane: React.FC<TerminalPaneProps> = React.memo(({
  paneId,
  onDragPane,
  session,
  jumpHostName,
  settings,
  focused,
  multiPane,
  onFocus,
  onInput,
  onResize,
  onCwdChange,
  onReconnect,
  onCancelAutoReconnect,
  onEditProfile,
  onClosePane,
  onDetachPane,
  onSplit,
  onOpenSearch,
  onOpenSFTP,
  onExportLog,
  onFontZoom,
}) => {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const highlighterRef = useRef<TerminalHighlighter | null>(null);
  const inputRef = useRef(onInput);
  const resizeRef = useRef(onResize);
  const cwdRef = useRef(onCwdChange);
  const settingsRef = useRef(settings);
  const zoomRef = useRef(onFontZoom);
  const searchOpenRef = useRef(onOpenSearch);
  const reconnectRef = useRef(onReconnect);
  const stateRef = useRef(session.state);
  inputRef.current = onInput;
  resizeRef.current = onResize;
  cwdRef.current = onCwdChange;
  settingsRef.current = settings;
  zoomRef.current = onFontZoom;
  searchOpenRef.current = onOpenSearch;
  reconnectRef.current = onReconnect;
  stateRef.current = session.state;

  const [ctxMenu, setCtxMenu] = useState<{ x: number; y: number; selection: string } | null>(null);
  const ctxMenuRef = useRef<HTMLDivElement | null>(null);
  const ctxMenuPos = useClampedMenuPos(ctxMenu, ctxMenuRef);
  const [connectElapsedMs, setConnectElapsedMs] = useState(0);
  const [copiedErr, setCopiedErr] = useState(false);
  const [pendingPaste, setPendingPaste] = useState<string | null>(null);
  const [reconnectLeftSec, setReconnectLeftSec] = useState(0);

  const isMultilinePaste = (text: string) => {
    if (!text) return false;
    const stripped = text.replace(/\r?\n$/, '');
    return /[\r\n]/.test(stripped);
  };

  const requestPaste = (text: string) => {
    if (!text) return;
    if (settingsRef.current.confirmMultilinePaste !== false && isMultilinePaste(text)) {
      setPendingPaste(text);
      return;
    }
    terminalBus.get(session.id)?.term.paste(text);
  };
  const requestPasteRef = useRef(requestPaste);
  requestPasteRef.current = requestPaste;

  const isAppDark =
    settings.theme === 'dark' ||
    (settings.theme === 'system' && (window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false));
  const preset = getTerminalTheme(settings.terminalTheme, isAppDark);

  useEffect(() => {
    const container = hostRef.current;
    if (!container) return;

    const initDark =
      settingsRef.current.theme === 'dark' ||
      (settingsRef.current.theme === 'system' &&
        (window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false));
    const term = new Terminal({
      fontFamily: resolveTerminalFontFamily(settingsRef.current.fontFamily),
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
    });

    const fit = new FitAddon();
    const search = new SearchAddon();
    const links = new WebLinksAddon((_ev, uri) => openExternalURL(uri));
    const unicode11 = new Unicode11Addon();

    term.loadAddon(fit);
    term.loadAddon(search);
    term.loadAddon(links);
    term.loadAddon(unicode11);
    term.unicode.activeVersion = '11';

    term.open(container);

    const onCapturePaste = (ev: ClipboardEvent) => {
      if (stateRef.current !== 'connected' || settingsRef.current.confirmMultilinePaste === false) return;
      const text = ev.clipboardData?.getData('text') ?? '';
      if (text && /[\r\n]/.test(text.replace(/\r?\n$/, ''))) {
        ev.preventDefault();
        ev.stopPropagation();
        requestPasteRef.current(text);
      }
    };
    container.addEventListener('paste', onCapturePaste, true);

    let webgl: WebglAddon | null = null;
    if (settingsRef.current.webglEnabled) {
      try {
        webgl = new WebglAddon();
        webgl.onContextLoss(() => {
          webgl?.dispose();
          webgl = null;
        });
        term.loadAddon(webgl);
      } catch {
        webgl = null;
      }
    }

    let resizeTimer: number | null = null;
    let settleAnim: Animation | null = null;
    let lastCols = 0;
    let lastRows = 0;
    const doFit = (options?: FitOptions) => {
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
          const xtermEl = container.querySelector('.xterm') as HTMLElement | null;
          if (xtermEl && typeof xtermEl.animate === 'function') {
            settleAnim?.cancel();
            settleAnim = xtermEl.animate([{ opacity: 0.78 }, { opacity: 1 }], {
              duration: 150,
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

    const dataDisp = term.onData((d) => inputRef.current(d));
    const binDisp = term.onBinary((d) => inputRef.current(Uint8Array.from(d, (c) => c.charCodeAt(0))));
    const resizeDisp = term.onResize(({ cols, rows }) => {
      if (cols === lastCols && rows === lastRows) return;
      lastCols = cols;
      lastRows = rows;
      resizeRef.current(cols, rows);
    });
    // Track OSC 7 working directory updates emitted by modern shells (bash/zsh/fish) so SFTP opens directly in CWD
    const osc7Disp = term.parser.registerOscHandler(7, (data) => {
      try {
        const u = new URL(data);
        if (u.protocol === 'file:' && u.pathname) {
          const decoded = decodeURIComponent(u.pathname);
          const winDrive = /^\/([A-Za-z]:\/.*)$/.exec(decoded);
          cwdRef.current?.(winDrive ? winDrive[1].replace(/\//g, '\\') : decoded);
        }
      } catch {
        // Ignore non-URI OSC 7 payloads
      }
      return false;
    });
    // Track Windows Terminal standard OSC 9;9 working directory updates (\x1b]9;9;<cwd>\x07)
    const osc9Disp = term.parser.registerOscHandler(9, (data) => {
      if (data.startsWith('9;')) {
        const rawPath = data.slice(2).replace(/^"(.*)"$/, '$1').trim();
        if (rawPath) {
          cwdRef.current?.(rawPath);
        }
        return true;
      }
      return false;
    });
    const selDisp = term.onSelectionChange(() => {
      if (settingsRef.current.copyOnSelect && term.hasSelection()) {
        const text = term.getSelection();
        if (text) {
          void copyToClipboard(text);
        }
      }
    });

    term.attachCustomKeyEventHandler((e) => {
      if (e.type !== 'keydown') return true;
      if (stateRef.current === 'closed' && e.key === 'Enter' && !e.ctrlKey && !e.altKey && !e.metaKey) {
        e.preventDefault();
        reconnectRef.current();
        return false;
      }
      if (e.ctrlKey && e.shiftKey && e.code === 'KeyC') {
        e.preventDefault();
        if (term.hasSelection()) {
          void copyToClipboard(term.getSelection());
        }
        return false;
      }
      if (e.ctrlKey && e.shiftKey && e.code === 'KeyV') {
        e.preventDefault();
        void readFromClipboard().then((t) => {
          if (t) requestPasteRef.current(t);
        });
        return false;
      }
      if (e.ctrlKey && e.shiftKey && e.code === 'KeyF') {
        e.preventDefault();
        searchOpenRef.current();
        return false;
      }
      if (e.ctrlKey && e.shiftKey && e.code === 'KeyT') {
        return false;
      }
      if (e.ctrlKey && !e.shiftKey && (e.key === '=' || e.key === '+')) {
        e.preventDefault();
        zoomRef.current(1);
        return false;
      }
      if (e.ctrlKey && !e.shiftKey && e.key === '-') {
        e.preventDefault();
        zoomRef.current(-1);
        return false;
      }
      if (e.ctrlKey && !e.shiftKey && e.key === '0') {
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

    terminalBus.register(session.id, {
      term,
      search,
      fit: doFit,
      focus: () => term.focus(),
      writeData: (bytes) => {
        const highlightOn =
          (settingsRef.current as AppSettings & { syntaxHighlight?: boolean }).syntaxHighlight !== false;
        if (highlightOn) {
          if (!wasHighlightEnabled) {
            highlighter.reset();
            wasHighlightEnabled = true;
          }
          const text = decoder.decode(bytes, { stream: true });
          if (text) {
            const highlighted = highlighter.process(text);
            if (highlighted) term.write(highlighted);
          }
        } else {
          if (wasHighlightEnabled) {
            const tailText = decoder.decode();
            if (tailText) {
              const highlighted = highlighter.process(tailText);
              if (highlighted) term.write(highlighted);
            }
            const pending = highlighter.flush();
            if (pending) term.write(pending);
            highlighter.reset();
            wasHighlightEnabled = false;
          }
          term.write(bytes);
        }
      },
      writeln: (line) => term.writeln(line),
      getSelection: () => term.getSelection(),
      getTranscript,
      clear: () => term.clear(),
    });

    // Fit synchronously if layout is already painted so initial SSH RequestPty receives exact viewport geometry.
    doFit();
    const initialFrame = requestAnimationFrame(() => {
      doFit();
      resizeRef.current(term.cols, term.rows);
      term.focus();
    });

    return () => {
      cancelAnimationFrame(initialFrame);
      settleAnim?.cancel();
      container.removeEventListener('paste', onCapturePaste, true);
      if (resizeTimer !== null) window.clearTimeout(resizeTimer);
      observer.disconnect();
      dataDisp.dispose();
      binDisp.dispose();
      resizeDisp.dispose();
      osc7Disp.dispose();
      osc9Disp.dispose();
      selDisp.dispose();
      webgl?.dispose();
      highlighter.reset();
      if (highlighterRef.current === highlighter) {
        highlighterRef.current = null;
      }
      terminalBus.unregister(session.id);
      term.dispose();
    };
  }, [session.id]);

  // Reset highlighter parser state on reconnect so stale alt-screen/SGR state never leaks across sessions.
  useEffect(() => {
    if (session.state === 'connecting') {
      highlighterRef.current?.reset();
    }
  }, [session.state]);

  const isLocal = session.kind === 'local';
  const showConnectOverlay = !isLocal && !session.hasConnected && session.state !== 'connected';

  useEffect(() => {
    if (!showConnectOverlay || session.state !== 'connecting') {
      return;
    }
    const start = session.startedAt || Date.now();
    setConnectElapsedMs(Math.max(0, Date.now() - start));
    const id = window.setInterval(() => {
      setConnectElapsedMs(Math.max(0, Date.now() - start));
    }, 100);
    return () => window.clearInterval(id);
  }, [showConnectOverlay, session.state, session.startedAt]);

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

  // Focus xterm crisply right as the connection succeeds while this pane is focused.
  useEffect(() => {
    if (session.state === 'connected' && focused) {
      terminalBus.get(session.id)?.focus();
    }
  }, [session.id, session.state, focused]);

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
      reconnectRef.current();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [showConnectOverlay, session.state, focused]);

  // Live-update xterm options when user changes appearance settings.
  useEffect(() => {
    const ctrl = terminalBus.get(session.id);
    if (!ctrl) return;
    ctrl.term.options.fontFamily = resolveTerminalFontFamily(settings.fontFamily);
    ctrl.term.options.fontSize = settings.fontSize;
    ctrl.term.options.fontWeight = '400';
    ctrl.term.options.fontWeightBold = '500';
    ctrl.term.options.lineHeight = settings.lineHeight;
    ctrl.term.options.cursorStyle = settings.cursorStyle;
    ctrl.term.options.cursorBlink = settings.cursorBlink;
    ctrl.term.options.scrollback = settings.scrollback;
    ctrl.term.options.theme = getTerminalTheme(settings.terminalTheme, isAppDark).theme;
    ctrl.term.options.minimumContrastRatio = 4.5;
    ctrl.term.options.customGlyphs = true;
    ctrl.term.options.rescaleOverlappingGlyphs = true;
    ctrl.term.options.drawBoldTextInBrightColors = true;
    requestAnimationFrame(() => ctrl.fit());
  }, [
    session.id,
    settings.theme,
    settings.fontFamily,
    settings.fontSize,
    settings.lineHeight,
    settings.cursorStyle,
    settings.cursorBlink,
    settings.scrollback,
    settings.terminalTheme,
    isAppDark,
  ]);

  useEffect(() => {
    if (pendingPaste === null) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        setPendingPaste(null);
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [pendingPaste]);

  useEffect(() => {
    if (!ctxMenu) return;
    const dismiss = () => setCtxMenu(null);
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        setCtxMenu(null);
      }
    };
    const offWindowDismiss = subscribeWindowDismiss(dismiss);
    window.addEventListener('keydown', onKeyDown, true);
    window.addEventListener('resize', dismiss);
    return () => {
      offWindowDismiss();
      window.removeEventListener('keydown', onKeyDown, true);
      window.removeEventListener('resize', dismiss);
    };
  }, [ctxMenu]);

  const handleContextMenu = (e: React.MouseEvent) => {
    if (showConnectOverlay) return;
    e.preventDefault();
    onFocus();
    const ctrl = terminalBus.get(session.id);
    const sel = ctrl?.getSelection() ?? '';
    if (settings.rightClickPaste) {
      if (sel) {
        void copyToClipboard(sel);
        ctrl?.term.clearSelection();
      } else {
        void readFromClipboard().then((t) => {
          if (t && session.state === 'connected') requestPaste(t);
        });
      }
      return;
    }
    setCtxMenu({ x: e.clientX, y: e.clientY, selection: sel });
  };

  const hideHostIp = Boolean(settings.hideHostIp);
  const localCwd = isLocal && session.dir && session.dir !== '.' ? session.dir : '';
  const paneDisplayName = isLocal
    ? session.localShell?.name || session.profile.name || '本地终端'
    : session.profile.name && (!hideHostIp || session.profile.name !== session.profile.host)
      ? session.profile.name
      : hideHostIp
        ? session.profile.user || 'SSH 主机'
        : formatHostDisplay(session.profile.host, session.profile.port);

  return (
    <div
      data-pane-id={paneId}
      data-session-id={session.id}
      className={`pane-box ${multiPane ? 'multi-pane' : ''} ${focused ? 'focused' : ''}`}
      onMouseDown={onFocus}
      onContextMenu={handleContextMenu}
    >
      {multiPane && (
        <div className="pane-mini-bar" draggable onDragStart={onDragPane} title="拖动此会话到终端边缘分屏">
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
            <span className={`tab-dot ${session.state}`} />
            <span className="mono" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', display: 'inline-flex', alignItems: 'center', minWidth: 0 }}>
              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', flexShrink: isLocal && localCwd ? 0 : 1 }}>{paneDisplayName}</span>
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
          </div>
          <div className="pane-mini-actions">
            {onDetachPane && (
              <button
                type="button"
                className="host-action-btn"
                style={{ width: 20, height: 20 }}
                title="移出为独立标签页"
                aria-label="移出为独立标签页"
                onClick={(e) => {
                  e.stopPropagation();
                  onDetachPane();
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
                onClosePane();
              }}
            >
              <X size={11} />
            </button>
          </div>
        </div>
      )}

      <div
        className="pane-xterm-wrap"
        style={{ background: preset.theme.background ?? '#161B22', position: 'relative' }}
      >
        <div ref={hostRef} className={`pane-xterm-host ${showConnectOverlay ? 'is-hidden' : ''}`} />
        {showConnectOverlay && (() => {
          const hasJump = Boolean(
            session.profile.jumpHostId ||
              jumpHostName ||
              session.connectSteps?.some((s) => s.stage === 'jump'),
          );
          const milestones = buildConnectMilestones(session, hasJump);
          const isFailed = session.state === 'closed';
          const errInfo = isFailed ? formatConnectError(session.endMessage || '连接失败') : null;
          const elapsedText = `${(connectElapsedMs / 1000).toFixed(1)}s`;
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
                    <span className="pane-connect-elapsed mono tabular">{elapsedText}</span>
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
                      {errInfo.canEditProfile && onEditProfile && session.profile.id && (
                        <button type="button" className="btn btn-sm" onClick={onEditProfile}>
                          <Pencil size={12.5} />
                          编辑配置
                        </button>
                      )}
                      <button type="button" className="btn btn-primary btn-sm" onClick={onReconnect}>
                        <RotateCw size={12.5} />
                        重新连接
                      </button>
                    </div>
                  </>
                )}
              </div>
            </div>
          );
        })()}
      </div>

      {!showConnectOverlay && session.state === 'closed' && (
        <div className="pane-closed-bar">
          <span>
            {session.reconnectAt && reconnectLeftSec > 0
              ? `${session.endMessage || '连接中断'} · ${reconnectLeftSec}s 后自动重连 (${session.reconnectAttempt ?? 1}/3)`
              : session.endMessage || (isLocal ? '本地终端已退出' : '会话已断开')}
          </span>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0 }}>
            {session.reconnectAt && onCancelAutoReconnect && (
              <button type="button" className="btn btn-sm" onClick={onCancelAutoReconnect}>
                取消自动重连
              </button>
            )}
            {!isLocal && !session.reconnectAt && onEditProfile && session.profile.id && (
              <button type="button" className="btn btn-sm" onClick={onEditProfile}>
                编辑配置
              </button>
            )}
            <button type="button" className="btn btn-primary btn-sm" onClick={onReconnect}>
              {isLocal ? '重新打开' : session.reconnectAt ? '立即重连' : '重新连接'}
            </button>
          </div>
        </div>
      )}

      {pendingPaste !== null && createPortal(
        <div className="modal-backdrop" onClick={() => setPendingPaste(null)}>
          <form
            id="multilinePasteDialog"
            className="modal-sheet"
            role="dialog"
            aria-modal="true"
            aria-label="确认粘贴多行文本"
            style={{ maxWidth: 460 }}
            onClick={(e) => e.stopPropagation()}
            onSubmit={(e) => {
              e.preventDefault();
              const text = pendingPaste;
              setPendingPaste(null);
              terminalBus.get(session.id)?.term.paste(text);
              terminalBus.get(session.id)?.focus();
            }}
          >
            <div className="modal-header">
              <h2>确认粘贴多行文本 · 共 {pendingPaste.replace(/\r?\n$/, '').split(/\r?\n/).length} 行</h2>
              <button type="button" className="icon-btn" aria-label="关闭" onClick={() => setPendingPaste(null)}>
                <X size={15} />
              </button>
            </div>
            <div className="modal-body">
              <div className="code-block paste-preview-box">{pendingPaste}</div>
            </div>
            <div className="modal-footer">
              <button type="button" className="btn" onClick={() => setPendingPaste(null)}>
                取消
              </button>
              <button type="submit" className="btn btn-primary" autoFocus>
                确认粘贴
              </button>
            </div>
          </form>
        </div>,
        document.body,
      )}

      {ctxMenu && createPortal(
        <>
          <div
            style={{ position: 'fixed', inset: 0, zIndex: 139 }}
            onClick={() => setCtxMenu(null)}
            onContextMenu={(e) => {
              e.preventDefault();
              setCtxMenu(null);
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
                void readFromClipboard().then((t) => {
                  if (t) requestPaste(t);
                });
                setCtxMenu(null);
              }}
            >
              <Clipboard size={13} />
              粘贴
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
                terminalBus.get(session.id)?.clear();
                setCtxMenu(null);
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
                onExportLog(text);
                setCtxMenu(null);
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
                onSplit('horizontal');
                setCtxMenu(null);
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
                onSplit('vertical');
                setCtxMenu(null);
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
                  onDetachPane();
                  setCtxMenu(null);
                }}
              >
                <ArrowUpRight size={13} />
                移出为独立标签页
              </button>
            )}
            {!isLocal && session.state === 'connected' && (
              <button
                type="button"
                role="menuitem"
                className="context-menu-item"
                onClick={() => {
                  onOpenSFTP();
                  setCtxMenu(null);
                }}
              >
                <FolderOpen size={13} />
                打开 SFTP 文件
              </button>
            )}
          </div>
        </>,
        document.body,
      )}
    </div>
  );
});
