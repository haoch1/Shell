import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import '@xterm/xterm/css/xterm.css';
import {
  Activity,
  ArrowDown,
  ArrowUpRight,
  Clipboard,
  Copy,
  Download,
  Eraser,
  FolderOpen,
  FolderSync,
  Loader2,
  Maximize2,
  Minimize2,
  RotateCw,
  Search,
  SplitSquareHorizontal,
  SplitSquareVertical,
  TextSelect,
  X,
} from 'lucide-react';
import type { AppSettings, Profile, SessionRecord, TabProgressState } from '../types/shell';
import type { PaneSource } from '../lib/paneLayout';
import { getTerminalTheme, profileColorHex } from '../lib/themes';
import { terminalBus } from '../lib/terminalBus';
import { copyToClipboard } from '../lib/bridge';
import { formatHostDisplay, resolveHostDisplayName } from '../lib/utils';
import { useTerminalInstance } from '../hooks/useTerminalInstance';
import { ContextMenu, type ContextMenuItem } from './ui/ContextMenu';
import { TerminalConnectOverlay } from './terminal/TerminalConnectOverlay';
import { MultilinePasteDialog } from './terminal/MultilinePasteDialog';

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

  const prevPaneKeyRef = useRef(paneKey);
  const hadConnectedEverRef = useRef<boolean>(Boolean(session.hasConnected || session.state === 'connected'));
  if (prevPaneKeyRef.current !== paneKey) {
    prevPaneKeyRef.current = paneKey;
    hadConnectedEverRef.current = Boolean(session.hasConnected || session.state === 'connected');
  } else if (session.hasConnected || session.state === 'connected') {
    hadConnectedEverRef.current = true;
  }
  const hadConnectedEver = hadConnectedEverRef.current;

  const isLocal = session.kind === 'local';
  const showConnectOverlay = !isLocal && !hadConnectedEver && !session.hasConnected && session.state !== 'connected';

  const isAppDark =
    settings.theme === 'dark' ||
    (settings.theme === 'system' && (window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false));
  const preset = getTerminalTheme(settings.terminalTheme, isAppDark);

  const {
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
  } = useTerminalInstance({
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
  });

  const [ctxMenu, setCtxMenu] = useState<{ x: number; y: number; selection: string } | null>(null);
  const [reconnectLeftSec, setReconnectLeftSec] = useState(0);
  const focusRestoreRafRef = useRef<number | null>(null);

  const cancelScheduledFocusRestore = useCallback(() => {
    if (focusRestoreRafRef.current !== null) {
      cancelAnimationFrame(focusRestoreRafRef.current);
      focusRestoreRafRef.current = null;
    }
  }, []);

  const scheduleFocusRestore = useCallback(() => {
    cancelScheduledFocusRestore();
    focusRestoreRafRef.current = requestAnimationFrame(() => {
      focusRestoreRafRef.current = null;
      restoreTerminalFocus();
    });
  }, [cancelScheduledFocusRestore, restoreTerminalFocus]);

  useEffect(() => cancelScheduledFocusRestore, [cancelScheduledFocusRestore]);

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

  const handleCloseCtxMenu = useCallback(() => {
    setCtxMenu(null);
    if (document.hasFocus()) {
      scheduleFocusRestore();
    }
  }, [scheduleFocusRestore]);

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

  const ctxMenuItems = useMemo<ContextMenuItem[]>(() => {
    if (!ctxMenu) return [];
    const items: ContextMenuItem[] = [
      {
        kind: 'item',
        id: 'copy',
        label: '复制选区',
        icon: <Copy size={13} />,
        disabled: !ctxMenu.selection,
        onSelect: () => {
          if (ctxMenu.selection) {
            void copyToClipboard(ctxMenu.selection);
          }
        },
      },
      {
        kind: 'item',
        id: 'paste',
        label: '粘贴',
        icon: <Clipboard size={13} />,
        disabled: session.state !== 'connected',
        onSelect: () => {
          cancelScheduledFocusRestore();
          void pasteFromClipboard(true);
        },
      },
      {
        kind: 'item',
        id: 'select-all',
        label: '全选',
        icon: <TextSelect size={13} />,
        onSelect: () => {
          termRef.current?.selectAll();
        },
      },
      { kind: 'sep', id: 'sep-edit' },
      {
        kind: 'item',
        id: 'search',
        label: '搜索输出',
        icon: <Search size={13} />,
        onSelect: () => {
          cancelScheduledFocusRestore();
          onOpenSearch();
        },
      },
      {
        kind: 'item',
        id: 'clear',
        label: '清屏',
        icon: <Eraser size={13} />,
        onSelect: () => {
          clearTerminal();
        },
      },
      {
        kind: 'item',
        id: 'export-log',
        label: '导出终端日志',
        icon: <Download size={13} />,
        onSelect: () => {
          const text = terminalBus.get(session.id)?.getTranscript() ?? '';
          onExportLog(session, text);
        },
      },
      { kind: 'sep', id: 'sep-split' },
      {
        kind: 'item',
        id: 'split-h',
        label: '向右分屏',
        icon: <SplitSquareHorizontal size={13} />,
        onSelect: () => {
          cancelScheduledFocusRestore();
          onSplitPane(tabId, paneId, 'horizontal');
        },
      },
      {
        kind: 'item',
        id: 'split-v',
        label: '向下分屏',
        icon: <SplitSquareVertical size={13} />,
        onSelect: () => {
          cancelScheduledFocusRestore();
          onSplitPane(tabId, paneId, 'vertical');
        },
      },
    ];

    if (multiPane && onDetachPane) {
      items.push({
        kind: 'item',
        id: 'detach',
        label: '移出为独立标签页',
        icon: <ArrowUpRight size={13} />,
        onSelect: () => {
          onDetachPane(tabId, paneId);
        },
      });
    }

    const showCtxReconnect = session.state === 'closed' || !isLocal;
    const showCtxProbe = !isLocal && session.state === 'connected' && Boolean(onProbeSession);
    const showCtxSftp = !isLocal && session.state === 'connected';
    const showCtxSyncSftp = !isLocal && session.state === 'connected' && Boolean(sshSyncCwd) && Boolean(onSyncSftpCwd);

    if (showCtxReconnect || showCtxProbe || showCtxSftp || showCtxSyncSftp) {
      items.push({ kind: 'sep', id: 'sep-session' });
    }
    if (showCtxReconnect) {
      items.push({
        kind: 'item',
        id: 'reconnect',
        label: isLocal ? '重新打开' : '重新连接',
        icon: <RotateCw size={13} />,
        onSelect: () => {
          onReconnectPane(tabId, paneId, session.id);
        },
      });
    }
    if (showCtxProbe && onProbeSession) {
      items.push({
        kind: 'item',
        id: 'probe',
        label: '探测连接',
        icon: <Activity size={13} />,
        onSelect: () => {
          onProbeSession(session.id);
        },
      });
    }
    if (showCtxSftp) {
      items.push({
        kind: 'item',
        id: 'sftp',
        label: '打开 SFTP 文件',
        icon: <FolderOpen size={13} />,
        onSelect: () => {
          onOpenSFTP();
        },
      });
    }
    if (showCtxSyncSftp && onSyncSftpCwd) {
      items.push({
        kind: 'item',
        id: 'sync-sftp',
        label: '同步当前目录到 SFTP',
        icon: <FolderSync size={13} />,
        onSelect: () => {
          onSyncSftpCwd(sshSyncCwd);
        },
      });
    }

    return items;
  }, [
    cancelScheduledFocusRestore,
    clearTerminal,
    ctxMenu,
    isLocal,
    multiPane,
    onDetachPane,
    onExportLog,
    onOpenSFTP,
    onOpenSearch,
    onProbeSession,
    onReconnectPane,
    onSplitPane,
    onSyncSftpCwd,
    paneId,
    pasteFromClipboard,
    session,
    sshSyncCwd,
    tabId,
    termRef,
  ]);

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
              scrollToBottom();
            }}
          >
            <ArrowDown size={12.5} />
            <span>回到底部</span>
          </button>
        )}

        {showConnectOverlay && (
          <TerminalConnectOverlay
            session={session}
            paneDisplayName={paneDisplayName}
            jumpHostName={jumpHostName}
            hideHostIp={hideHostIp}
            reconnectLeftSec={reconnectLeftSec}
            onCancelAutoReconnect={onCancelAutoReconnect}
            onEditProfile={onEditProfile}
            onReconnect={() => onReconnectPane(tabId, paneId, session.id)}
          />
        )}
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

      <MultilinePasteDialog
        pendingPaste={pendingPaste}
        onDismiss={dismissPendingPaste}
        onConfirm={confirmPendingPaste}
      />

      <ContextMenu
        open={Boolean(ctxMenu)}
        x={ctxMenu?.x ?? 0}
        y={ctxMenu?.y ?? 0}
        items={ctxMenuItems}
        onClose={handleCloseCtxMenu}
      />
    </div>
  );
});
