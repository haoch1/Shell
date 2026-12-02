import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Activity,
  ArrowLeftRight,
  ArrowUpRight,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Code2,
  Columns2,
  Command,
  CopyPlus,
  FolderOpen,
  PanelLeft,
  Plus,
  Radio,
  RotateCw,
  Search,
  SplitSquareHorizontal,
  SplitSquareVertical,
  X,
} from 'lucide-react';
import type { DrawerMode, Profile, SessionRecord, TabProgressState, WorkspaceTab } from '../types/shell';
import { collectLeaves, formatHostDisplay } from '../lib/utils';
import { getRuntime } from '../lib/bridge';
import { useClampedMenuPos } from '../lib/menuPosition';
import { profileColorHex } from '../lib/themes';
import { subscribeWindowDismiss } from '../lib/windowFocusGuard';
import { HostIcon } from './HostIcon';
import { Tooltip } from './ui/Tooltip';
import type { usePaneDrag } from '../lib/usePaneDrag';

export interface TabVisualMeta {
  progress?: TabProgressState | null;
  hasBell?: boolean;
  hasPartialClosed?: boolean;
  dynamicTitle?: string;
}

function profileDisplayName(profile?: Profile, hideHostIp = false): string {
  if (!profile) return '';
  if (profile.name && (!hideHostIp || profile.name !== profile.host)) {
    return profile.name;
  }
  if (hideHostIp) {
    return profile.user || 'SSH 主机';
  }
  return formatHostDisplay(profile.host) || profile.name || profile.host;
}

interface TitlebarProps {
  paneDrag: ReturnType<typeof usePaneDrag>;
  sidebarOpen: boolean;
  onToggleSidebar: () => void;
  profiles: Profile[];
  tabs: WorkspaceTab[];
  activeTabId: string | null;
  sessions: Record<string, SessionRecord>;
  drawer: DrawerMode;
  hideHostIp?: boolean;
  onSelectTab: (tabId: string) => void;
  onCloseTab: (tabId: string) => void;
  onCloseOtherTabs: (tabId: string) => void;
  onCloseAllTabs: () => void;
  onCloneTab: (tabId: string) => void;
  onReconnectTab?: (tabId: string) => void;
  onProbeTab?: (tabId: string) => void;
  tabMetaById?: Record<string, TabVisualMeta>;
  onDetachPane: (tabId: string, paneId: string) => void;
  onNewConnection?: () => void;
  onSplit: (dir: 'horizontal' | 'vertical', tabId?: string) => void;
  onToggleBroadcast: () => void;
  onOpenSearch: () => void;
  onToggleDrawer: (mode: DrawerMode) => void;
  onOpenPalette: () => void;
}

export const Titlebar: React.FC<TitlebarProps> = ({
  paneDrag,
  sidebarOpen,
  onToggleSidebar,
  profiles,
  tabs,
  activeTabId,
  sessions,
  drawer,
  hideHostIp = false,
  onSelectTab,
  onCloseTab,
  onCloseOtherTabs,
  onCloseAllTabs,
  onCloneTab,
  onReconnectTab,
  onProbeTab,
  tabMetaById,
  onDetachPane,
  onNewConnection: _onNewConnection,
  onSplit,
  onToggleBroadcast,
  onOpenSearch,
  onToggleDrawer,
  onOpenPalette,
}) => {
  const [tabMenu, setTabMenu] = useState<{ x: number; y: number; tabId: string } | null>(null);
  const tabMenuRef = useRef<HTMLDivElement | null>(null);
  const tabMenuPos = useClampedMenuPos(tabMenu, tabMenuRef);
  const [allTabsMenu, setAllTabsMenu] = useState<{ x: number; y: number } | null>(null);
  const allTabsMenuRef = useRef<HTMLDivElement | null>(null);
  const allTabsMenuPos = useClampedMenuPos(allTabsMenu, allTabsMenuRef);
  const [tabFilter, setTabFilter] = useState('');
  const [maximised, setMaximised] = useState(false);
  const [canScrollLeft, setCanScrollLeft] = useState(false);
  const [canScrollRight, setCanScrollRight] = useState(false);
  const stripRef = useRef<HTMLDivElement>(null);
  const tabFilterRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (tabs.length === 0 && allTabsMenu) {
      setAllTabsMenu(null);
    }
  }, [tabs.length, allTabsMenu]);

  useEffect(() => {
    if (tabMenu && !tabs.some((t) => t.id === tabMenu.tabId)) {
      setTabMenu(null);
    }
  }, [tabs, tabMenu]);

  useEffect(() => {
    if (!allTabsMenu) {
      setTabFilter('');
      return;
    }
    const dismiss = () => setAllTabsMenu(null);
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation();
        setAllTabsMenu(null);
      }
    };
    const offWindowDismiss = subscribeWindowDismiss(dismiss);
    window.addEventListener('keydown', onKey);
    window.addEventListener('resize', dismiss);
    const frame = requestAnimationFrame(() => tabFilterRef.current?.focus());
    return () => {
      cancelAnimationFrame(frame);
      offWindowDismiss();
      window.removeEventListener('keydown', onKey);
      window.removeEventListener('resize', dismiss);
    };
  }, [allTabsMenu]);

  useEffect(() => {
    if (!tabMenu) return;
    const dismiss = () => setTabMenu(null);
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        setTabMenu(null);
      }
    };
    const offWindowDismiss = subscribeWindowDismiss(dismiss);
    window.addEventListener('keydown', onKey, true);
    window.addEventListener('resize', dismiss);
    return () => {
      offWindowDismiss();
      window.removeEventListener('keydown', onKey, true);
      window.removeEventListener('resize', dismiss);
    };
  }, [tabMenu]);

  const profileById = useMemo(() => {
    const map = new Map<string, Profile>();
    for (const p of profiles) map.set(p.id, p);
    return map;
  }, [profiles]);

  const activeTab = tabs.find((t) => t.id === activeTabId) ?? null;
  const activeLeaves = activeTab ? collectLeaves(activeTab.root) : [];
  const activeLeaf = activeLeaves.find((l) => l.paneId === activeTab?.activePaneId) ?? activeLeaves[0];
  const activeSession = activeLeaf ? sessions[activeLeaf.sessionId] : undefined;
  const isConnected = activeSession?.state === 'connected';
  const isLocalSession = activeSession?.kind === 'local';
  const isMultiPane = activeLeaves.length > 1;
  const rt = getRuntime();

  const updateScrollState = useCallback(() => {
    const el = stripRef.current;
    if (!el) {
      setCanScrollLeft(false);
      setCanScrollRight(false);
      return;
    }
    setCanScrollLeft(el.scrollLeft > 4);
    setCanScrollRight(el.scrollLeft + el.clientWidth < el.scrollWidth - 4);
  }, []);

  useEffect(() => {
    updateScrollState();
    const el = stripRef.current;
    if (!el) return;
    const ro = new ResizeObserver(updateScrollState);
    ro.observe(el);
    return () => ro.disconnect();
  }, [tabs.length, updateScrollState]);

  // Smoothly scroll the active tab into view whenever switching or opening a new tab.
  useEffect(() => {
    if (!activeTabId) return;
    const el = stripRef.current;
    if (!el) return;
    const node = el.querySelector<HTMLElement>(`[data-tab-id="${activeTabId}"]`);
    if (node) {
      node.scrollIntoView({ behavior: 'smooth', inline: 'nearest', block: 'nearest' });
    }
    const timer = window.setTimeout(updateScrollState, 160);
    return () => window.clearTimeout(timer);
  }, [activeTabId, tabs.length, updateScrollState]);

  const scrollTabsBy = (delta: number) => {
    const el = stripRef.current;
    if (!el) return;
    el.scrollBy({ left: delta, behavior: 'smooth' });
  };

  const toggleGuardUntilRef = useRef(0);
  const confirmTimerRef = useRef<number | null>(null);

  const syncMaximised = useCallback(
    (force = false) => {
      if (!rt?.WindowIsMaximised) return;
      if (!force && Date.now() < toggleGuardUntilRef.current) return;
      void rt
        .WindowIsMaximised()
        .then((val) => {
          if (!force && Date.now() < toggleGuardUntilRef.current) return;
          setMaximised(Boolean(val));
        })
        .catch(() => {});
    },
    [rt],
  );

  useEffect(() => {
    syncMaximised(true);
    let rafId: number | null = null;
    let trailingTimer: number | null = null;
    const onResize = () => {
      if (rafId !== null) cancelAnimationFrame(rafId);
      rafId = requestAnimationFrame(() => {
        rafId = null;
        if (Date.now() >= toggleGuardUntilRef.current) {
          syncMaximised();
        }
      });
      if (trailingTimer !== null) window.clearTimeout(trailingTimer);
      trailingTimer = window.setTimeout(() => {
        trailingTimer = null;
        syncMaximised(true);
      }, 180);
    };
    window.addEventListener('resize', onResize);
    return () => {
      if (rafId !== null) cancelAnimationFrame(rafId);
      if (trailingTimer !== null) window.clearTimeout(trailingTimer);
      if (confirmTimerRef.current !== null) window.clearTimeout(confirmTimerRef.current);
      window.removeEventListener('resize', onResize);
    };
  }, [syncMaximised]);

  const handleToggleMaximise = () => {
    toggleGuardUntilRef.current = Date.now() + 140;
    rt?.WindowToggleMaximise();
    setMaximised((v) => !v);
    if (confirmTimerRef.current !== null) {
      window.clearTimeout(confirmTimerRef.current);
    }
    confirmTimerRef.current = window.setTimeout(() => {
      confirmTimerRef.current = null;
      syncMaximised(true);
    }, 180);
  };

  const tabState = (tab: WorkspaceTab): 'connected' | 'connecting' | 'closed' => {
    const leaves = collectLeaves(tab.root);
    const states = leaves.map((l) => sessions[l.sessionId]?.state ?? 'closed');
    if (states.includes('connected')) return 'connected';
    if (states.includes('connecting')) return 'connecting';
    return 'closed';
  };

  const sessionProfile = (sessionId: string): Profile | undefined => {
    const sess = sessions[sessionId];
    if (!sess) return undefined;
    // Prefer latest profile from profiles state so auto-detected OS icons reflect immediately.
    return (sess.profile.id ? profileById.get(sess.profile.id) : undefined) ?? sess.profile;
  };

  const tabInfo = (tab: WorkspaceTab) => {
    const leaves = collectLeaves(tab.root);
    const activeLeafForTab = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
    const activeSessForTab = activeLeafForTab ? sessions[activeLeafForTab.sessionId] : undefined;
    const prof = activeLeafForTab ? sessionProfile(activeLeafForTab.sessionId) : undefined;
    const isLocal = activeSessForTab?.kind === 'local';
    const isSplit = leaves.length > 1;
    const title = isSplit
      ? leaves
          .map((l) => {
            const s = sessions[l.sessionId];
            if (s?.kind === 'local') return s.localShell?.name || s.profile.name || '本地终端';
            return profileDisplayName(sessionProfile(l.sessionId), hideHostIp) || '终端';
          })
          .join(' / ')
      : isLocal
        ? activeSessForTab?.localShell?.name || activeSessForTab?.profile.name || tab.title
        : profileDisplayName(prof, hideHostIp) || tab.title;
    return { leaves, prof, isLocal, isSplit, title };
  };

  const hasOverflow = canScrollLeft || canScrollRight;

  return (
    <header
      className="titlebar"
      onDoubleClick={(e) => {
        if ((e.target as HTMLElement).closest('button, [role="tab"]')) return;
        handleToggleMaximise();
      }}
    >
      <div className="titlebar-group">
        <Tooltip label="切换侧栏" shortcut="Ctrl+B" side="bottom">
          <button
            id="toggleSidebar"
            type="button"
            className="icon-btn"
            aria-label="切换侧栏"
            aria-pressed={sidebarOpen}
            onClick={onToggleSidebar}
          >
            <PanelLeft size={14} strokeWidth={1.7} />
          </button>
        </Tooltip>
        <div className="brand-pill">
          <span className="brand-icon">&gt;<span>_</span></span>
          <span>Shell</span>
        </div>
      </div>

      <div className="tab-bar-shell">
        {canScrollLeft && (
          <button
            type="button"
            className="tab-scroll-btn"
            title="向左滚动标签"
            aria-label="向左滚动标签"
            onClick={() => scrollTabsBy(-260)}
          >
            <ChevronLeft size={14} />
          </button>
        )}

        <div
          ref={stripRef}
          className="tab-strip"
          role="tablist"
          aria-label="会话标签"
          onScroll={updateScrollState}
          onWheel={(e) => {
            const el = stripRef.current;
            if (!el || el.scrollWidth <= el.clientWidth) return;
            if (Math.abs(e.deltaY) > Math.abs(e.deltaX)) {
              e.preventDefault();
              el.scrollLeft += e.deltaY;
              updateScrollState();
            }
          }}
        >
          {tabs.map((tab) => {
            const st = tabState(tab);
            const { leaves, prof, isLocal, isSplit, title } = tabInfo(tab);
            const active = tab.id === (paneDrag.hoverTab ?? activeTabId);
            const meta = tabMetaById?.[tab.id];
            const activeLeafForTab = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
            const activeSessForTab = activeLeafForTab ? sessions[activeLeafForTab.sessionId] : undefined;
            const progress =
              meta?.progress !== undefined
                ? meta.progress
                : leaves.map((l) => sessions[l.sessionId]?.tabProgress).find((p) => p && p.state !== 0) ?? null;
            const hasBell =
              meta?.hasBell !== undefined
                ? meta.hasBell
                : leaves.some((l) => Boolean(sessions[l.sessionId]?.hasBell));
            const hasPartialClosed =
              meta?.hasPartialClosed !== undefined
                ? meta.hasPartialClosed
                : isSplit && st === 'connected' && leaves.some((l) => (sessions[l.sessionId]?.state ?? 'closed') === 'closed');
            const dynamicTitle = meta?.dynamicTitle ?? activeSessForTab?.dynamicTitle;
            const localDynSuffix =
              isLocal && dynamicTitle && dynamicTitle.trim() && dynamicTitle.trim() !== title
                ? ` · ${dynamicTitle.trim()}`
                : '';
            const hasColor = Boolean(tab.color);
            const tabStyle = hasColor
              ? ({ '--host-accent-color': profileColorHex(tab.color) } as React.CSSProperties)
              : undefined;
            const progressPct = progress ? Math.max(0, Math.min(100, Math.round(progress.progress ?? 0))) : 0;
            const progressWidth =
              progress && progress.state !== 3
                ? progress.state === 2 && progressPct === 0
                  ? '100%'
                  : `${progressPct}%`
                : undefined;
            const progressFillClass = progress
              ? [
                  'tab-progress-fill',
                  progress.state === 2 ? 'is-error' : '',
                  progress.state === 3 ? 'is-indeterminate' : '',
                  progress.state === 4 ? 'is-paused' : '',
                ]
                  .filter(Boolean)
                  .join(' ')
              : '';
            const tooltip = isSplit
              ? `${title} (${leaves.length} 个分屏)${hasPartialClosed ? ' · 部分分屏已断开' : ''}\n拖动当前会话到终端边缘分屏`
              : isLocal
                ? `${title}${localDynSuffix} · 本地终端\n拖动当前会话到终端边缘分屏`
                : (prof && !hideHostIp ? `${title} (${prof.user}@${formatHostDisplay(prof.host, prof.port)})` : title) + '\n拖动当前会话到终端边缘分屏';
            return (
              <div
                key={tab.id}
                data-tab-id={tab.id}
                draggable
                onDragStart={(e) => paneDrag.start(e, {tabId: tab.id, paneId: tab.activePaneId})}
                onDragEnd={paneDrag.end}
                onDragOver={(e) => paneDrag.overTab(e, tab.id)}
                onDragLeave={e => paneDrag.leaveTab(e, tab.id)}
                role="tab"
                aria-selected={active}
                className={`tab-item state-${st} ${active ? 'active' : ''} ${isSplit ? 'split-tab' : ''} ${hasColor ? 'has-color' : ''}`.trim()}
                style={tabStyle}
                onClick={() => onSelectTab(tab.id)}
                onContextMenu={(e) => {
                  e.preventDefault();
                  setTabMenu({ x: e.clientX, y: e.clientY, tabId: tab.id });
                }}
                onMouseDown={(e) => {
                  if (e.button === 1) {
                    e.preventDefault();
                  }
                }}
                onAuxClick={(e) => {
                  if (e.button === 1) {
                    e.preventDefault();
                    onCloseTab(tab.id);
                  }
                }}
                title={tooltip}
              >
                {isSplit ? (
                  <Columns2 size={12} strokeWidth={1.8} className="tab-split-icon" aria-hidden="true" />
                ) : (
                  <HostIcon profile={prof} size="xs" />
                )}
                {st === 'connecting' && <span className="tab-connecting-dot" aria-hidden="true" />}
                {!active && hasBell && <span className="tab-bell-dot" aria-hidden="true" />}
                {hasPartialClosed && <span className="tab-partial-closed-dot" aria-hidden="true" />}
                <span className="tab-label">{title}</span>
                {isSplit && <span className="tab-split-count tabular">{leaves.length}</span>}
                <button
                  type="button"
                  className="tab-close"
                  title={`关闭 ${title}`}
                  aria-label={`关闭 ${title}`}
                  onClick={(e) => {
                    e.stopPropagation();
                    onCloseTab(tab.id);
                  }}
                >
                  <X size={12.5} strokeWidth={2} />
                </button>
                {progress && progress.state !== 0 && (
                  <span className="tab-progress-bar" aria-hidden="true">
                    <span className={progressFillClass} style={progressWidth ? { width: progressWidth } : undefined} />
                  </span>
                )}
              </div>
            );
          })}
        </div>

        {canScrollRight && (
          <button
            type="button"
            className="tab-scroll-btn"
            title="向右滚动标签"
            aria-label="向右滚动标签"
            onClick={() => scrollTabsBy(260)}
          >
            <ChevronRight size={14} />
          </button>
        )}

        {(hasOverflow || tabs.length >= 4) && (
          <button
            id="allTabsBtn"
            type="button"
            className={`tab-count-btn ${allTabsMenu ? 'active' : ''}`}
            title={`全部已打开会话 (${tabs.length}) · Ctrl+Tab 快速切换`}
            aria-label={`展开全部会话标签 (${tabs.length})`}
            onClick={(e) => {
              e.stopPropagation();
              if (allTabsMenu) {
                setAllTabsMenu(null);
                return;
              }
              const rect = e.currentTarget.getBoundingClientRect();
              const menuW = 276;
              setAllTabsMenu({
                x: Math.max(8, Math.min(rect.right - menuW, window.innerWidth - menuW - 8)),
                y: rect.bottom + 6,
              });
            }}
          >
            <span className="tabular">{tabs.length}</span>
            <ChevronDown size={12.5} strokeWidth={2} />
          </button>
        )}

        <Tooltip label="新建标签 / 命令面板" shortcut="Ctrl+K" side="bottom">
          <button
            id="newTabBtn"
            type="button"
            className="icon-btn tab-add"
            aria-label="新建标签或打开命令面板"
            onClick={onOpenPalette}
          >
            <Plus size={14} strokeWidth={1.8} />
          </button>
        </Tooltip>
      </div>

      <div className="titlebar-group">
        {activeTab && (
          <>
            <Tooltip label="终端内搜索" shortcut="Ctrl+Shift+F" side="bottom">
              <button
                type="button"
                className="icon-btn"
                aria-label="搜索终端"
                onClick={onOpenSearch}
              >
                <Search size={14} strokeWidth={1.75} />
              </button>
            </Tooltip>
            <Tooltip label="左右分屏" side="bottom">
              <button
                type="button"
                className="icon-btn"
                aria-label="左右分屏"
                onClick={() => onSplit('horizontal')}
              >
                <SplitSquareHorizontal size={14} strokeWidth={1.75} />
              </button>
            </Tooltip>
            <Tooltip label="上下分屏" side="bottom">
              <button
                type="button"
                className="icon-btn"
                aria-label="上下分屏"
                onClick={() => onSplit('vertical')}
              >
                <SplitSquareVertical size={14} strokeWidth={1.75} />
              </button>
            </Tooltip>
            {isMultiPane && (
              <Tooltip label="广播输入到所有分屏" side="bottom">
                <button
                  type="button"
                  className={`icon-btn ${activeTab.broadcast ? 'active' : ''}`}
                  aria-label="广播输入"
                  onClick={onToggleBroadcast}
                >
                  <Radio size={14} strokeWidth={1.75} />
                </button>
              </Tooltip>
            )}
            {!isLocalSession && (
              <>
                <span className="titlebar-divider" />
                <Tooltip label="SFTP 文件管理" side="bottom">
                  <button
                    id="sftpBtn"
                    type="button"
                    className={`icon-btn ${drawer === 'sftp' ? 'active' : ''}`}
                    disabled={!isConnected}
                    aria-label="SFTP 文件管理"
                    onClick={() => onToggleDrawer('sftp')}
                  >
                    <FolderOpen size={14} strokeWidth={1.75} />
                  </button>
                </Tooltip>

                <Tooltip label="端口转发隧道" side="bottom">
                  <button
                    id="tunnelsBtn"
                    type="button"
                    className={`icon-btn ${drawer === 'tunnels' ? 'active' : ''}`}
                    disabled={!isConnected}
                    aria-label="端口转发隧道"
                    onClick={() => onToggleDrawer('tunnels')}
                  >
                    <ArrowLeftRight size={14} strokeWidth={1.75} />
                  </button>
                </Tooltip>
              </>
            )}
          </>
        )}

        <Tooltip label="快捷命令片段" side="bottom">
          <button
            id="snippetsBtn"
            type="button"
            className={`icon-btn ${drawer === 'snippets' ? 'active' : ''}`}
            aria-label="快捷命令片段"
            onClick={() => onToggleDrawer('snippets')}
          >
            <Code2 size={14} strokeWidth={1.75} />
          </button>
        </Tooltip>

        <Tooltip label="命令面板" shortcut="Ctrl+K" side="bottom">
          <button
            id="paletteBtn"
            type="button"
            className="icon-btn"
            aria-label="命令面板"
            onClick={onOpenPalette}
          >
            <Command size={14} strokeWidth={1.75} />
          </button>
        </Tooltip>
      </div>

      <div className="win-controls">
        <button
          type="button"
          className="win-btn"
          title="最小化"
          aria-label="最小化"
          onClick={(e) => {
            e.currentTarget.blur();
            rt?.WindowMinimise();
          }}
        >
          <svg width="10" height="10" viewBox="0 0 10 10" fill="none" aria-hidden="true">
            <path d="M1 5H9" stroke="currentColor" strokeWidth="1.1" strokeLinecap="round" />
          </svg>
        </button>
        <button
          type="button"
          className="win-btn"
          title={maximised ? '向下还原' : '最大化'}
          aria-label={maximised ? '向下还原' : '最大化'}
          onClick={(e) => {
            e.currentTarget.blur();
            handleToggleMaximise();
          }}
        >
          <svg
            className={`win-max-icon ${maximised ? 'is-maximised' : ''}`}
            width="10"
            height="10"
            viewBox="0 0 10 10"
            fill="none"
            aria-hidden="true"
          >
            <path
              className="win-max-back"
              d="M3 2.5V1.8C3 1.36 3.36 1 3.8 1H8.2C8.64 1 9 1.36 9 1.8V6.2C9 6.64 8.64 7 8.2 7H7.5"
              stroke="currentColor"
              strokeWidth="1.1"
              strokeLinecap="round"
            />
            <rect
              className="win-max-front"
              x="1"
              y="1"
              width="8"
              height="8"
              rx="1.25"
              stroke="currentColor"
              strokeWidth="1.1"
            />
          </svg>
        </button>
        <button
          type="button"
          className="win-btn close"
          title="关闭"
          aria-label="关闭窗口"
          onClick={(e) => {
            e.currentTarget.blur();
            rt?.Quit();
          }}
        >
          <svg width="10" height="10" viewBox="0 0 10 10" fill="none" aria-hidden="true">
            <path d="M1.5 1.5L8.5 8.5M8.5 1.5L1.5 8.5" stroke="currentColor" strokeWidth="1.1" strokeLinecap="round" />
          </svg>
        </button>
      </div>

      {allTabsMenu && (() => {
        const q = tabFilter.trim().toLowerCase();
        const filteredTabs = tabs.filter((tab) => {
          if (!q) return true;
          const { prof, title } = tabInfo(tab);
          const hay = `${title} ${prof?.host ?? ''} ${prof?.group ?? ''}`.toLowerCase();
          return hay.includes(q);
        });
        return (
        <>
          <div
            style={{ position: 'fixed', inset: 0, zIndex: 139 }}
            onClick={() => setAllTabsMenu(null)}
            onContextMenu={(e) => {
              e.preventDefault();
              setAllTabsMenu(null);
            }}
          />
          <div
            ref={allTabsMenuRef}
            className="context-menu tabs-switcher-popover"
            style={{
              left: allTabsMenuPos?.left ?? allTabsMenu.x,
              top: allTabsMenuPos?.top ?? allTabsMenu.y,
              width: 276,
              maxHeight: 'calc(100vh - 56px)',
              visibility: allTabsMenuPos ? 'visible' : 'hidden',
            }}
          >
            <div className="tabs-switcher-header">
              <span className="tabs-switcher-title tabular">已打开会话 ({tabs.length})</span>
              {tabs.length > 1 && (
                <div style={{ display: 'flex', alignItems: 'center', gap: 2 }}>
                  {activeTabId && (
                    <button
                      type="button"
                      className="tabs-switcher-action"
                      onClick={() => {
                        onCloseOtherTabs(activeTabId);
                        setAllTabsMenu(null);
                      }}
                    >
                      关闭其他
                    </button>
                  )}
                  <button
                    type="button"
                    className="tabs-switcher-action danger"
                    onClick={() => {
                      onCloseAllTabs();
                      setAllTabsMenu(null);
                    }}
                  >
                    关闭全部
                  </button>
                </div>
              )}
            </div>
            {tabs.length >= 4 && (
              <div className="tabs-switcher-search">
                <Search size={12.5} strokeWidth={1.8} />
                <input
                  ref={tabFilterRef}
                  className="input"
                  placeholder="筛选已打开会话…"
                  value={tabFilter}
                  onChange={(e) => setTabFilter(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' && filteredTabs.length > 0) {
                      e.preventDefault();
                      onSelectTab(filteredTabs[0].id);
                      setAllTabsMenu(null);
                    }
                  }}
                />
              </div>
            )}
            <div className="tabs-switcher-list">
              {filteredTabs.length === 0 ? (
                <div className="tabs-switcher-empty">未找到匹配会话</div>
              ) : (
                filteredTabs.map((tab) => {
                  const st = tabState(tab);
                  const { leaves, prof, isLocal, isSplit, title } = tabInfo(tab);
                  const active = tab.id === activeTabId;
                  return (
                    <div
                      key={tab.id}
                      className={`tabs-switcher-row ${active ? 'active' : ''}`}
                      title={
                        isSplit
                          ? `${title} (${leaves.length} 个分屏)`
                          : isLocal
                            ? `${title} · 本地终端`
                            : prof && !hideHostIp
                              ? `${title} (${prof.user}@${formatHostDisplay(prof.host, prof.port)})`
                              : title
                      }
                      onClick={() => {
                        onSelectTab(tab.id);
                        setAllTabsMenu(null);
                      }}
                    >
                      <div className="tabs-switcher-main" style={{ opacity: st === 'closed' ? 0.55 : 1 }}>
                        {isSplit ? (
                          <Columns2 size={13} strokeWidth={1.8} className="tab-split-icon" aria-hidden="true" />
                        ) : (
                          <HostIcon profile={prof} size="xs" />
                        )}
                        <span className="tabs-switcher-name">{title}</span>
                        {isSplit && <span className="tab-split-count tabular">{leaves.length}</span>}
                        {st === 'connecting' && <span className="tab-connecting-dot" aria-hidden="true" />}
                        {st === 'connected' && <span className="tabs-switcher-live-dot" aria-hidden="true" />}
                      </div>
                      <button
                        type="button"
                        className="tabs-switcher-close"
                        title={`关闭 ${title}`}
                        aria-label={`关闭 ${title}`}
                        onClick={(e) => {
                          e.stopPropagation();
                          onCloseTab(tab.id);
                        }}
                      >
                        <X size={14} strokeWidth={2} />
                      </button>
                    </div>
                  );
                })
              )}
            </div>
          </div>
        </>
        );
      })()}

      {tabMenu && (() => {
        const menuTab = tabs.find((t) => t.id === tabMenu.tabId);
        const menuLeaves = menuTab ? collectLeaves(menuTab.root) : [];
        const menuActiveLeaf = menuLeaves.find((l) => l.paneId === menuTab?.activePaneId) ?? menuLeaves[0];
        const menuActiveSession = menuActiveLeaf ? sessions[menuActiveLeaf.sessionId] : undefined;
        const isMenuSSH = Boolean(menuActiveSession && menuActiveSession.kind !== 'local');
        const isMenuSSHConnected = isMenuSSH && menuActiveSession?.state === 'connected';
        return (
        <>
          <div
            style={{ position: 'fixed', inset: 0, zIndex: 139 }}
            onClick={() => setTabMenu(null)}
            onContextMenu={(e) => {
              e.preventDefault();
              setTabMenu(null);
            }}
          />
          <div
            ref={tabMenuRef}
            className="context-menu"
            role="menu"
            style={{
              left: tabMenuPos?.left ?? tabMenu.x,
              top: tabMenuPos?.top ?? tabMenu.y,
              visibility: tabMenuPos ? 'visible' : 'hidden',
            }}
          >
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                onCloneTab(tabMenu.tabId);
                setTabMenu(null);
              }}
            >
              <CopyPlus size={13} />
              复制新会话标签
            </button>
            {isMenuSSH && onReconnectTab && (
              <button
                type="button"
                role="menuitem"
                className="context-menu-item"
                onClick={() => {
                  onReconnectTab(tabMenu.tabId);
                  setTabMenu(null);
                }}
              >
                <RotateCw size={13} />
                重新连接
              </button>
            )}
            {isMenuSSH && onProbeTab && (
              <button
                type="button"
                role="menuitem"
                className="context-menu-item"
                disabled={!isMenuSSHConnected}
                onClick={() => {
                  onProbeTab(tabMenu.tabId);
                  setTabMenu(null);
                }}
              >
                <Activity size={13} />
                探测连接
              </button>
            )}
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                onSplit('horizontal', tabMenu.tabId);
                setTabMenu(null);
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
                onSplit('vertical', tabMenu.tabId);
                setTabMenu(null);
              }}
            >
              <SplitSquareVertical size={13} />
              向下分屏
            </button>
            {menuLeaves.length > 1 && (
              <>
                <div className="context-menu-sep" />
                {menuLeaves.map((leaf) => {
                  const leafSess = sessions[leaf.sessionId];
                  const name =
                    leafSess?.kind === 'local'
                      ? leafSess.localShell?.name || leafSess.profile.name || '本地终端'
                      : profileDisplayName(sessionProfile(leaf.sessionId), hideHostIp) || '终端';
                  return (
                    <button
                      key={leaf.paneId}
                      type="button"
                      role="menuitem"
                      className="context-menu-item"
                      onClick={() => {
                        onDetachPane(tabMenu.tabId, leaf.paneId);
                        setTabMenu(null);
                      }}
                    >
                      <ArrowUpRight size={13} />
                      <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                        移出 {name}
                      </span>
                    </button>
                  );
                })}
              </>
            )}
            <div className="context-menu-sep" />
            <button
              type="button"
              role="menuitem"
              className="context-menu-item"
              onClick={() => {
                onCloseTab(tabMenu.tabId);
                setTabMenu(null);
              }}
            >
              <X size={13} />
              关闭此标签
            </button>
            {tabs.length > 1 && (
              <>
                <button
                  type="button"
                  role="menuitem"
                  className="context-menu-item"
                  onClick={() => {
                    onCloseOtherTabs(tabMenu.tabId);
                    setTabMenu(null);
                  }}
                >
                  <X size={13} />
                  关闭其他标签
                </button>
                <button
                  type="button"
                  role="menuitem"
                  className="context-menu-item danger"
                  onClick={() => {
                    onCloseAllTabs();
                    setTabMenu(null);
                  }}
                >
                  <X size={13} />
                  关闭所有标签
                </button>
              </>
            )}
          </div>
        </>
        );
      })()}
    </header>
  );
};
