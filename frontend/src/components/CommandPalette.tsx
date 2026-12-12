import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowLeftRight,
  Code2,
  Columns2,
  Download,
  FolderOpen,
  KeyRound,
  Moon,
  Plus,
  RotateCcw,
  Search,
  Settings,
  Shield,
  SplitSquareHorizontal,
  SplitSquareVertical,
  Sun,
  Terminal,
  X,
} from 'lucide-react';
import type { ClosedTabSnapshot, LocalShellProfile, Profile, Snippet, WorkspaceTab } from '../types/shell';
import { collectLeaves, formatHostDisplay, formatRelativeTime, parseQuickConnect, profileSearchText, resolveHostDisplayName } from '../lib/utils';
import { sameSessionTarget } from '../lib/sessionAttempt';
import { HostIcon } from './HostIcon';
import '../styles/modals.css';

const ZH_COLLATOR = new Intl.Collator('zh-CN');

interface PaletteAction {
  id: string;
  label: string;
  subtitle?: string;
  tag?: string;
  shortcut?: string;
  title?: string;
  category: string;
  icon: React.ReactNode;
  opensModal?: boolean;
  run: (execute?: boolean) => void;
}

interface CommandPaletteProps {
  profiles: Profile[];
  localShells?: LocalShellProfile[];
  defaultLocalShellId?: string;
  splitSource?: Profile;
  splitSourceLocalShell?: LocalShellProfile;
  tabs?: WorkspaceTab[];
  activeTabId?: string | null;
  onSelectTab?: (tabId: string) => void;
  closedTabs?: ClosedTabSnapshot[];
  onReopenClosedTab?: (snap: ClosedTabSnapshot) => void;
  snippets: Snippet[];
  hasActiveSession: boolean;
  isActiveLocalSession?: boolean;
  isDark: boolean;
  hideHostIp?: boolean;
  onClose: () => void;
  onCloseRestoreFocus?: () => void;
  onConnectProfile: (p: Profile) => void;
  onQuickConnect: (target: { user: string; host: string; port: number }) => void;
  onOpenLocalTerminal?: (shellId?: string) => void;
  onRunSnippet?: (s: Snippet, execute?: boolean) => void;
  onNewHost: () => void;
  onImportSSH: () => void;
  onSplit: (dir: 'horizontal' | 'vertical') => void;
  onToggleSFTP: () => void;
  onToggleTunnels: () => void;
  onToggleTheme: () => void;
  onOpenSettings: (tab?: 'appearance' | 'ssh' | 'keys' | 'agent' | 'backup' | 'about') => void;
}

const DEFAULT_VISIBLE_SERVERS = 12;
const MAX_PALETTE_ITEMS = 40;

export const CommandPalette: React.FC<CommandPaletteProps> = ({
  profiles,
  localShells = [],
  defaultLocalShellId,
  splitSource,
  splitSourceLocalShell,
  tabs = [],
  activeTabId = null,
  onSelectTab,
  closedTabs = [],
  onReopenClosedTab,
  snippets,
  hasActiveSession,
  isActiveLocalSession = false,
  isDark,
  hideHostIp = false,
  onClose,
  onCloseRestoreFocus,
  onConnectProfile,
  onQuickConnect,
  onOpenLocalTerminal,
  onRunSnippet,
  onNewHost,
  onImportSSH,
  onSplit,
  onToggleSFTP,
  onToggleTunnels,
  onToggleTheme,
  onOpenSettings,
}) => {
  const [query, setQuery] = useState('');
  const [selectedIdx, setSelectedIdx] = useState(0);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const resultsRef = useRef<HTMLDivElement | null>(null);
  const pointerMovedRef = useRef(false);

  const dismissWithFocusRestore = useCallback(() => {
    onClose();
    onCloseRestoreFocus?.();
  }, [onClose, onCloseRestoreFocus]);

  useEffect(() => {
    inputRef.current?.focus();
    const onKeyDown = (e: KeyboardEvent) => {
      if (!e.isComposing && e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        dismissWithFocusRestore();
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [dismissWithFocusRestore]);

  const sortedProfiles = useMemo(() => {
    return [...profiles].sort((a, b) => {
      const pinDiff = Number(Boolean(b.pinned)) - Number(Boolean(a.pinned));
      if (pinDiff !== 0) return pinDiff;
      const recentDiff = (b.lastUsedAt ?? 0) - (a.lastUsedAt ?? 0);
      if (recentDiff !== 0) return recentDiff;
      return ZH_COLLATOR.compare(a.name, b.name);
    });
  }, [profiles]);

  const items = useMemo<PaletteAction[]>(() => {
    const q = query.trim().toLowerCase();
    const out: PaletteAction[] = [];
    const limit = splitSource ? 28 : MAX_PALETTE_ITEMS;

    const parsedQuick = query.trim() ? parseQuickConnect(query) : null;
    if (parsedQuick && (query.includes('@') || query.includes('.') || query.includes(':'))) {
      out.push({
        id: 'quick-connect',
        label: `快速连接 ${parsedQuick.user}@${parsedQuick.host}:${parsedQuick.port}`,
        category: '快速连接',
        icon: <Terminal size={14} />,
        opensModal: true,
        run: () => onQuickConnect(parsedQuick),
      });
    }

    if (!splitSource && tabs.length > 0 && onSelectTab) {
      for (const tab of tabs) {
        if (out.length >= limit) return out;
        if (!q || `${tab.title} 已打开标签 标签 会话 tab`.toLowerCase().includes(q)) {
          const leaves = collectLeaves(tab.root);
          const isSplit = leaves.length > 1;
          const isActive = tab.id === activeTabId;
          out.push({
            id: `tab-${tab.id}`,
            label: tab.title,
            subtitle: isSplit ? `${leaves.length} 个分屏` : undefined,
            tag: isActive ? '当前' : isSplit ? `${leaves.length} 分屏` : undefined,
            category: '已打开标签',
            icon: isSplit ? <Columns2 size={14} /> : <Terminal size={14} />,
            run: () => onSelectTab(tab.id),
          });
        }
      }
    }

    if (splitSource) {
      if (splitSourceLocalShell && onOpenLocalTerminal) {
        const currentLabel = '当前终端';
        if (!q || `${currentLabel} ${splitSourceLocalShell.name} 本地 local`.toLowerCase().includes(q)) {
          out.push({
            id: 'split-current',
            label: currentLabel,
            subtitle: splitSourceLocalShell.name,
            tag: splitSourceLocalShell.category === 'wsl' ? 'WSL' : '本地',
            category: '分屏',
            icon: <HostIcon iconOverride={splitSourceLocalShell.icon} size="sm" />,
            run: () => onOpenLocalTerminal(splitSourceLocalShell.id),
          });
        }
      } else {
        const currentLabel = '当前主机';
        if (!q || `${currentLabel} ${splitSource.name} ${splitSource.host}`.toLowerCase().includes(q)) {
          out.push({
            id: 'split-current',
            label: currentLabel,
            subtitle: hideHostIp
              ? splitSource.user || undefined
              : `${splitSource.user}@${formatHostDisplay(splitSource.host, splitSource.port)}`,
            tag: splitSource.group || undefined,
            category: '分屏',
            icon: <HostIcon profile={splitSource} size="sm" />,
            opensModal: true,
            run: () => onConnectProfile(splitSource),
          });
        }
      }
      if (!q || '新建 SSH 主机'.toLowerCase().includes(q)) {
        out.push({
          id: 'split-new',
          label: '新建 SSH 主机',
          category: '分屏',
          icon: <Plus size={14} />,
          opensModal: true,
          run: onNewHost,
        });
      }
    }

    let serverCount = 0;
    for (const p of sortedProfiles) {
      if (out.length >= limit) return out;
      if (splitSource && !splitSourceLocalShell && sameSessionTarget(splitSource, p)) continue;
      if (!q || profileSearchText(p).includes(q)) {
        if (!splitSource && !q && serverCount >= DEFAULT_VISIBLE_SERVERS) break;
        const displayName = resolveHostDisplayName(p, hideHostIp);
        out.push({
          id: `host-${p.id}`,
          label: displayName,
          subtitle: hideHostIp
            ? p.user && p.user !== displayName
              ? p.user
              : undefined
            : `${p.user}@${formatHostDisplay(p.host, p.port)}`,
          tag: p.group || undefined,
          category: '服务器',
          icon: <HostIcon profile={p} size="sm" />,
          opensModal: true,
          run: () => onConnectProfile(p),
        });
        serverCount += 1;
      }
    }

    if (onOpenLocalTerminal && localShells.length > 0) {
      const effectiveDefaultId =
        (defaultLocalShellId && localShells.some((s) => s.id === defaultLocalShellId)
          ? defaultLocalShellId
          : localShells.find((s) => s.isDefault)?.id) ?? localShells[0]?.id;
      for (const sh of localShells) {
        if (out.length >= limit) return out;
        if (splitSourceLocalShell && sh.id === splitSourceLocalShell.id) continue;
        const extraKeywords = [
          sh.id === 'cmd' ? 'cmd 命令提示符' : '',
          sh.id === 'pwsh' || sh.id === 'powershell' ? 'pwsh powershell' : '',
          sh.category === 'wsl' ? 'wsl linux' : '',
          sh.id === 'git-bash' ? 'git bash' : '',
        ]
          .filter(Boolean)
          .join(' ');
        const hay = `${sh.name} ${sh.id} ${sh.command} ${sh.category ?? ''} ${extraKeywords} 本地终端 local shell terminal`.toLowerCase();
        if (!q || hay.includes(q)) {
          const isDef = sh.id === effectiveDefaultId;
          out.push({
            id: `local-${sh.id}`,
            label: sh.name,
            subtitle: sh.category === 'wsl' ? 'WSL 本地终端' : '本地终端',
            tag: sh.category === 'wsl' ? 'WSL' : isDef ? '默认' : undefined,
            shortcut: !splitSource && isDef ? 'Ctrl+Shift+T' : undefined,
            category: '本地终端',
            icon: <HostIcon iconOverride={sh.icon} size="sm" />,
            run: () => onOpenLocalTerminal(sh.id),
          });
        }
      }
    }

    if (splitSource) return out;

    if (closedTabs.length > 0 && onReopenClosedTab) {
      for (const snap of closedTabs) {
        const hay = `${snap.title} ${snap.kind === 'local' ? '本地终端 local' : 'ssh'} 最近关闭 恢复 重新打开 reopen`.toLowerCase();
        if (!q || hay.includes(q)) {
          const closedSec = snap.closedAt > 1e12 ? Math.floor(snap.closedAt / 1000) : snap.closedAt;
          const relTime = formatRelativeTime(closedSec);
          const kindText = snap.kind === 'local' ? '本地终端' : 'SSH 会话';
          out.push({
            id: `reopen-${snap.id}`,
            label: snap.title,
            subtitle: relTime ? `${kindText} · ${relTime}` : kindText,
            tag: '重新打开',
            category: '最近关闭',
            icon: <RotateCcw size={14} />,
            opensModal: snap.kind === 'ssh',
            run: () => onReopenClosedTab(snap),
          });
        }
      }
    }

    const actions: PaletteAction[] = [
      { id: 'act-new', label: '新建 SSH 主机', shortcut: 'Ctrl+N', category: '操作', icon: <Plus size={14} />, opensModal: true, run: onNewHost },
      { id: 'act-import', label: '导入 SSH 配置', category: '操作', icon: <Download size={14} />, opensModal: true, run: onImportSSH },
      { id: 'act-settings', label: '偏好设置', shortcut: 'Ctrl+,', category: '操作', icon: <Settings size={14} />, opensModal: true, run: () => onOpenSettings('appearance') },
      {
        id: 'act-theme',
        label: isDark ? '切换浅色外观' : '切换深色外观',
        category: '操作',
        icon: isDark ? <Sun size={14} /> : <Moon size={14} />,
        run: onToggleTheme,
      },
      { id: 'act-keys', label: 'SSH 密钥管理', category: '操作', icon: <KeyRound size={14} />, opensModal: true, run: () => onOpenSettings('keys') },
      { id: 'act-agent', label: 'MCP 接入与安全', category: '操作', icon: <Shield size={14} />, opensModal: true, run: () => onOpenSettings('agent') },
    ];

    for (const c of actions) {
      if (!q || `${c.label} ${c.subtitle ?? ''} ${c.shortcut ?? ''} ${c.category}`.toLowerCase().includes(q)) {
        out.push(c);
      }
    }

    if (hasActiveSession) {
      const sessionActions: PaletteAction[] = [
        ...(!isActiveLocalSession
          ? [
              { id: 'act-sftp', label: '打开 / 关闭 SFTP 文件管理', category: '当前会话', icon: <FolderOpen size={14} />, run: onToggleSFTP },
              { id: 'act-tunnels', label: '管理端口转发隧道 (-L / -R / -D)', category: '当前会话', icon: <ArrowLeftRight size={14} />, run: onToggleTunnels },
            ]
          : []),
        { id: 'act-split-h', label: '向右分屏', category: '当前会话', icon: <SplitSquareHorizontal size={14} />, opensModal: true, run: () => onSplit('horizontal') },
        { id: 'act-split-v', label: '向下分屏', category: '当前会话', icon: <SplitSquareVertical size={14} />, opensModal: true, run: () => onSplit('vertical') },
      ];

      for (const c of sessionActions) {
        if (!q || `${c.label} ${c.subtitle ?? ''} ${c.shortcut ?? ''} ${c.category}`.toLowerCase().includes(q)) {
          out.push(c);
        }
      }

      if (onRunSnippet) {
        for (const s of snippets) {
          if (out.length >= limit) break;
          if (!q || `${s.name} ${s.command} ${s.category}`.toLowerCase().includes(q)) {
            out.push({
              id: `snip-${s.id}`,
              label: s.name,
              subtitle: s.command,
              tag: s.category || undefined,
              shortcut: 'Ctrl+↵ 执行',
              title: 'Enter 插入到终端 · Ctrl+Enter 立即执行',
              category: '命令片段',
              icon: <Code2 size={14} />,
              run: (executeNow) => onRunSnippet(s, Boolean(executeNow)),
            });
          }
        }
      }
    }

    return out.slice(0, MAX_PALETTE_ITEMS);
  }, [
    query,
    sortedProfiles,
    localShells,
    defaultLocalShellId,
    tabs,
    activeTabId,
    onSelectTab,
    closedTabs,
    onReopenClosedTab,
    snippets,
    splitSource,
    splitSourceLocalShell,
    hasActiveSession,
    isActiveLocalSession,
    isDark,
    hideHostIp,
    onConnectProfile,
    onQuickConnect,
    onOpenLocalTerminal,
    onNewHost,
    onImportSSH,
    onOpenSettings,
    onToggleTheme,
    onToggleSFTP,
    onToggleTunnels,
    onSplit,
    onRunSnippet,
  ]);

  useEffect(() => {
    setSelectedIdx(0);
  }, [query]);

  useEffect(() => {
    if (items.length > 0 && selectedIdx >= items.length) {
      setSelectedIdx(items.length - 1);
    }
  }, [items.length, selectedIdx]);

  useEffect(() => {
    const container = resultsRef.current;
    if (!container) return;
    if (selectedIdx === 0) {
      container.scrollTop = 0;
      return;
    }
    const el = container.querySelector<HTMLElement>(`[data-palette-idx="${selectedIdx}"]`);
    el?.scrollIntoView({ block: 'nearest' });
  }, [selectedIdx]);

  const execute = (item?: PaletteAction, executeFlag = false) => {
    if (!item) return;
    onClose();
    item.run(executeFlag);
    if (!item.opensModal) {
      onCloseRestoreFocus?.();
    }
  };

  return (
    <div id="commandPalette" className="spotlight-backdrop" onClick={dismissWithFocusRestore}>
      <div
        className="spotlight-box"
        role="dialog"
        aria-modal="true"
        aria-label={splitSource ? '选择分屏主机' : '命令面板'}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="spotlight-input-row">
          <Search size={16} style={{ color: 'var(--ink-tertiary)', flexShrink: 0 }} />
          <input
            ref={inputRef}
            aria-label={splitSource ? '选择分屏终端' : '搜索命令'}
            placeholder={splitSource ? '选择分屏主机或本地终端，或输入 user@host…' : '搜索服务器、本地终端、命令片段、操作，或输入 user@host 快速连接…'}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing) return;
              if (e.key === 'Escape') {
                e.preventDefault();
                e.stopPropagation();
                dismissWithFocusRestore();
              }
              if (e.key === 'ArrowDown') {
                e.preventDefault();
                pointerMovedRef.current = false;
                setSelectedIdx((i) => (items.length === 0 ? 0 : Math.min(items.length - 1, i + 1)));
              }
              if (e.key === 'ArrowUp') {
                e.preventDefault();
                pointerMovedRef.current = false;
                setSelectedIdx((i) => Math.max(0, i - 1));
              }
              if (e.key === 'Enter') {
                e.preventDefault();
                execute(items[selectedIdx], e.ctrlKey || e.metaKey);
              }
            }}
          />
          {query && (
            <button
              type="button"
              className="spotlight-clear-btn"
              title="清空搜索"
              aria-label="清空搜索"
              onClick={() => {
                setQuery('');
                inputRef.current?.focus();
              }}
            >
              <X size={13} />
            </button>
          )}
          <kbd className="spotlight-kbd mono">Esc</kbd>
        </div>

        <div
          ref={resultsRef}
          className="spotlight-results"
          onMouseMove={() => {
            pointerMovedRef.current = true;
          }}
        >
          {items.length === 0 ? (
            <div style={{ padding: 24, textAlign: 'center', color: 'var(--ink-tertiary)', fontSize: 12.5 }}>
              无匹配项
            </div>
          ) : (
            items.map((item, idx) => {
              const showGroup = idx === 0 || items[idx - 1].category !== item.category;
              return (
                <React.Fragment key={item.id}>
                  {showGroup && <div className="spotlight-group-title">{item.category}</div>}
                  <div
                    data-action-id={item.id}
                    data-palette-idx={idx}
                    title={item.title}
                    className={`spotlight-item ${idx === selectedIdx ? 'selected' : ''}`}
                    onMouseEnter={() => {
                      if (pointerMovedRef.current) setSelectedIdx(idx);
                    }}
                    onClick={(e) => execute(item, e.ctrlKey || e.metaKey)}
                  >
                    <span style={{ display: 'inline-flex', width: 24, justifyContent: 'center', flexShrink: 0 }}>
                      {item.icon}
                    </span>
                    <div style={{ flex: 1, minWidth: 0 }}>
                      <div style={{ fontSize: 13, fontWeight: 500, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                        {item.label}
                      </div>
                      {item.subtitle && (
                        <div
                          className="mono"
                          style={{
                            fontSize: 11,
                            color: 'var(--ink-tertiary)',
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                          }}
                        >
                          {item.subtitle}
                        </div>
                      )}
                    </div>
                    {item.tag && <span className="spotlight-tag">{item.tag}</span>}
                    {item.shortcut && <span className="spotlight-kbd mono">{item.shortcut}</span>}
                  </div>
                </React.Fragment>
              );
            })
          )}
        </div>

        <div className="spotlight-footer" aria-hidden="true">
          <span className="spotlight-footer-item">
            <kbd className="spotlight-kbd">↑↓</kbd>
            <span>选择</span>
          </span>
          <span className="spotlight-footer-item">
            <kbd className="spotlight-kbd">↵</kbd>
            <span>{splitSource ? '分屏打开' : '执行'}</span>
          </span>
          <span className="spotlight-footer-item">
            <kbd className="spotlight-kbd">Esc</kbd>
            <span>关闭</span>
          </span>
        </div>
      </div>
    </div>
  );
};
