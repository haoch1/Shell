import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  Archive,
  Bot,
  Copy,
  ExternalLink,
  Eye,
  EyeOff,
  Info,
  KeyRound,
  Loader2,
  Palette,
  RefreshCw,
  Search,
  Shield,
  X,
} from 'lucide-react';
import type {
  AgentStatusView,
  AppInfoView,
  AppSettings,
  KnownHostEntry,
  LocalKeyInfo,
  LocalShellProfile,
  SystemProxyInfo,
  UpdateInfo,
  UpdateProgress,
} from '../types/shell';
import { resolveTerminalTheme, syncTerminalThemeForAppearance, TERMINAL_THEMES } from '../lib/themes';
import { matchFontOptionValue, TERMINAL_FONT_OPTIONS } from '../lib/terminalFont';
import { copyToClipboard, errorMessage, getApi, openExternalURL } from '../lib/bridge';
import { AgentSecurityTab } from './AgentSecurityTab';
import { Checkbox } from './ui/Checkbox';
import { Select } from './ui/Select';
import '../styles/settings.css';

export type SettingsTab = 'appearance' | 'ssh' | 'keys' | 'agent' | 'backup' | 'about';

interface SettingsModalProps {
  initialTab: SettingsTab;
  settings: AppSettings;
  localShells?: LocalShellProfile[];
  activeSessionId?: string;
  updateInfo?: UpdateInfo | null;
  updateProgress?: UpdateProgress | null;
  checkingUpdate?: boolean;
  updatingApp?: boolean;
  updateError?: string;
  onCheckUpdate?: () => Promise<void>;
  onApplyUpdate?: () => Promise<void>;
  onUpdateSettings: (changes: Partial<AppSettings>) => Promise<void>;
  onAgentStatusChanged: (st: AgentStatusView) => void;
  onOpenImportSSH: () => void;
  onClose: () => void;
  onProfilesImported: () => Promise<void>;
  onToast: (msg: string) => void;
}

const SHORTCUTS: { label: string; keys: string[] }[] = [
  { label: '全局命令面板', keys: ['Ctrl', 'K'] },
  { label: '新建 SSH 主机', keys: ['Ctrl', 'N'] },
  { label: '新建本地终端', keys: ['Ctrl', 'Shift', 'T'] },
  { label: '切换侧栏', keys: ['Ctrl', 'B'] },
  { label: '偏好设置', keys: ['Ctrl', ','] },
  { label: '终端内搜索', keys: ['Ctrl', 'Shift', 'F'] },
  { label: '终端复制 / 粘贴', keys: ['Ctrl', 'Shift', 'C / V'] },
  { label: '切换标签页', keys: ['Ctrl', '1..9'] },
  { label: '调整字号', keys: ['Ctrl', '+ / - / 0'] },
  { label: '切换相邻标签', keys: ['Ctrl', 'Tab'] },
];

export const SettingsModal: React.FC<SettingsModalProps> = ({
  initialTab,
  settings,
  localShells = [],
  activeSessionId,
  updateInfo,
  updateProgress,
  checkingUpdate = false,
  updatingApp = false,
  updateError = '',
  onCheckUpdate,
  onApplyUpdate,
  onUpdateSettings,
  onAgentStatusChanged,
  onOpenImportSSH,
  onClose,
  onProfilesImported,
  onToast,
}) => {
  const [tab, setTab] = useState<SettingsTab>(initialTab);
  const [knownHosts, setKnownHosts] = useState<KnownHostEntry[]>([]);
  const [khQuery, setKhQuery] = useState('');
  const [selectedLines, setSelectedLines] = useState<Record<number, boolean>>({});
  const [keys, setKeys] = useState<LocalKeyInfo[]>([]);
  const [appInfo, setAppInfo] = useState<AppInfoView | null>(null);
  const [sysProxy, setSysProxy] = useState<SystemProxyInfo | null>(null);
  const [lastUpdateProgress, setLastUpdateProgress] = useState<UpdateProgress | null>(null);

  useEffect(() => {
    if (updateProgress && updateProgress.phase !== 'error') {
      setLastUpdateProgress(updateProgress);
    }
  }, [updateProgress]);

  const showUpdateProgress = Boolean(updateProgress && updateProgress.phase !== 'error');
  const displayUpdateProgress = showUpdateProgress ? updateProgress : lastUpdateProgress;

  // Key generation state
  const [genOpen, setGenOpen] = useState(false);
  const [keyName, setKeyName] = useState('id_ed25519_shell');
  const [keyAlgo, setKeyAlgo] = useState<'ed25519' | 'rsa-4096'>('ed25519');
  const [keyPass, setKeyPass] = useState('');
  const [keyComment, setKeyComment] = useState('shell@windows');
  const [keyErr, setKeyErr] = useState('');
  const [generating, setGenerating] = useState(false);

  // Backup state
  const [vaultPass, setVaultPass] = useState('');
  const [showVaultPass, setShowVaultPass] = useState(false);
  const [includeSecrets, setIncludeSecrets] = useState(false);
  const [backupErr, setBackupErr] = useState('');

  // Auto-start & portable clean uninstall state
  const [autoStart, setAutoStart] = useState(false);
  const [autoStartBusy, setAutoStartBusy] = useState(false);
  const [uninstallOpen, setUninstallOpen] = useState(false);
  const [uninstallRemoveData, setUninstallRemoveData] = useState(true);
  const [uninstalling, setUninstalling] = useState(false);

  // Known hosts clear-all confirmation state
  const [clearKnownOpen, setClearKnownOpen] = useState(false);
  const [clearingKnown, setClearingKnown] = useState(false);

  // Draft states for numeric & proxy text inputs (commit clamped values on blur/Enter)
  const [keepAliveDraft, setKeepAliveDraft] = useState(String(settings.defaultKeepAlive));
  const [scrollbackDraft, setScrollbackDraft] = useState(String(settings.scrollback));
  const [proxyHostDraft, setProxyHostDraft] = useState(settings.proxyHost || '');
  const [proxyPortDraft, setProxyPortDraft] = useState(settings.proxyPort ? String(settings.proxyPort) : '');
  const [proxyUserDraft, setProxyUserDraft] = useState(settings.proxyUser || '');

  useEffect(() => {
    setKeepAliveDraft(String(settings.defaultKeepAlive));
  }, [settings.defaultKeepAlive]);

  useEffect(() => {
    setScrollbackDraft(String(settings.scrollback));
  }, [settings.scrollback]);

  useEffect(() => {
    setProxyHostDraft(settings.proxyHost || '');
  }, [settings.proxyHost]);

  useEffect(() => {
    setProxyPortDraft(settings.proxyPort ? String(settings.proxyPort) : '');
  }, [settings.proxyPort]);

  useEffect(() => {
    setProxyUserDraft(settings.proxyUser || '');
  }, [settings.proxyUser]);

  useEffect(() => {
    if (
      document.activeElement instanceof HTMLElement &&
      !document.activeElement.closest('#settingsDialog')
    ) {
      document.activeElement.blur();
    }
  }, []);

  const loadedTabsRef = useRef({ appearance: false, ssh: false, keys: false, about: false });

  useEffect(() => {
    const api = getApi();
    if (tab === 'appearance' && !loadedTabsRef.current.appearance) {
      loadedTabsRef.current.appearance = true;
      void api.GetAutoStart?.().then((v) => setAutoStart(Boolean(v))).catch(() => {});
    } else if (tab === 'ssh' && !loadedTabsRef.current.ssh) {
      loadedTabsRef.current.ssh = true;
      void api.DetectSystemProxy?.().then(setSysProxy).catch(() => {});
      void api.KnownHosts().then(setKnownHosts).catch(() => {});
    } else if (tab === 'keys' && !loadedTabsRef.current.keys) {
      loadedTabsRef.current.keys = true;
      void api.LocalKeys().then(setKeys).catch(() => {});
    } else if (tab === 'about' && !loadedTabsRef.current.about) {
      loadedTabsRef.current.about = true;
      void api.AppInfo().then(setAppInfo).catch(() => {});
    }
  }, [tab]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (e.defaultPrevented || document.querySelector('[data-radix-select-viewport]')) {
          return;
        }
        if (clearKnownOpen) {
          if (!clearingKnown) {
            e.stopPropagation();
            setClearKnownOpen(false);
          }
          return;
        }
        if (uninstallOpen) {
          if (!uninstalling) {
            e.stopPropagation();
            setUninstallOpen(false);
          }
          return;
        }
        onClose();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose, uninstallOpen, uninstalling, clearKnownOpen, clearingKnown]);

  const patch = (partial: Partial<AppSettings>) => {
    void onUpdateSettings(partial);
  };

  const commitKeepAlive = () => {
    const trimmed = keepAliveDraft.trim();
    const parsed = trimmed === '' ? settings.defaultKeepAlive : Number(trimmed);
    const clamped = Number.isFinite(parsed)
      ? Math.max(0, Math.min(3600, Math.round(parsed)))
      : settings.defaultKeepAlive;
    setKeepAliveDraft(String(clamped));
    if (clamped !== settings.defaultKeepAlive) {
      patch({ defaultKeepAlive: clamped });
    }
  };

  const commitScrollback = () => {
    const trimmed = scrollbackDraft.trim();
    const parsed = trimmed === '' ? settings.scrollback : Number(trimmed);
    const clamped = Number.isFinite(parsed)
      ? Math.max(500, Math.min(100000, Math.round(parsed)))
      : settings.scrollback;
    setScrollbackDraft(String(clamped));
    if (clamped !== settings.scrollback) {
      patch({ scrollback: clamped });
    }
  };

  const commitProxyHost = () => {
    const next = proxyHostDraft.trim();
    setProxyHostDraft(next);
    if (next !== (settings.proxyHost || '')) {
      patch({ proxyHost: next });
    }
  };

  const commitProxyPort = () => {
    const trimmed = proxyPortDraft.trim();
    if (!trimmed) {
      setProxyPortDraft('');
      if ((settings.proxyPort || 0) !== 0) {
        patch({ proxyPort: 0 });
      }
      return;
    }
    const parsed = Number(trimmed);
    const clamped = Number.isFinite(parsed)
      ? Math.max(1, Math.min(65535, Math.round(parsed)))
      : (settings.proxyPort || 0);
    setProxyPortDraft(clamped ? String(clamped) : '');
    if (clamped !== (settings.proxyPort || 0)) {
      patch({ proxyPort: clamped });
    }
  };

  const commitProxyUser = () => {
    const next = proxyUserDraft.trim();
    setProxyUserDraft(next);
    if (next !== (settings.proxyUser || '')) {
      patch({ proxyUser: next });
    }
  };

  const filteredKnownHosts = useMemo(() => {
    const q = khQuery.trim().toLowerCase();
    if (!q) return knownHosts;
    return knownHosts.filter(
      (k) =>
        k.hosts.join(' ').toLowerCase().includes(q) ||
        k.fingerprint.toLowerCase().includes(q) ||
        k.keyType.toLowerCase().includes(q),
    );
  }, [knownHosts, khQuery]);

  const chosenKnownLines = useMemo(
    () => filteredKnownHosts.filter((k) => selectedLines[k.line]).map((k) => k.line),
    [filteredKnownHosts, selectedLines],
  );
  const allKnownChecked =
    filteredKnownHosts.length > 0 && chosenKnownLines.length === filteredKnownHosts.length;
  const someKnownChecked =
    chosenKnownLines.length > 0 && chosenKnownLines.length < filteredKnownHosts.length;

  const toggleAllKnown = () => {
    if (chosenKnownLines.length === filteredKnownHosts.length && filteredKnownHosts.length > 0) {
      setSelectedLines({});
    } else {
      const next: Record<number, boolean> = {};
      for (const k of filteredKnownHosts) next[k.line] = true;
      setSelectedLines(next);
    }
  };

  const removeKnownLines = async (lines: number[]) => {
    if (!lines.length) return;
    await getApi().RemoveKnownHosts(lines);
    setSelectedLines({});
    setKnownHosts(await getApi().KnownHosts());
    onToast(lines.length === 1 ? '已移除主机指纹' : `已批量移除 ${lines.length} 条指纹`);
  };

  const clearAllKnown = async () => {
    if (!knownHosts.length || clearingKnown) return;
    setClearingKnown(true);
    try {
      await getApi().ClearKnownHosts();
      setSelectedLines({});
      setKnownHosts([]);
      setClearKnownOpen(false);
      onToast('已清空所有主机指纹');
    } catch (ex) {
      onToast(errorMessage(ex));
    } finally {
      setClearingKnown(false);
    }
  };

  const handleGenerateKey = async (e: React.FormEvent) => {
    e.preventDefault();
    setGenerating(true);
    setKeyErr('');
    try {
      await getApi().GenerateSSHKey(keyName, keyAlgo, keyPass, keyComment);
      setKeys(await getApi().LocalKeys());
      setGenOpen(false);
      setKeyPass('');
      onToast(`已生成密钥：${keyName}`);
    } catch (ex) {
      setKeyErr(errorMessage(ex));
    } finally {
      setGenerating(false);
    }
  };

  const deployPublicKey = async (pubKey: string) => {
    if (!activeSessionId || !pubKey) return;
    try {
      await getApi().InstallPublicKey(activeSessionId, pubKey);
      onToast('公钥已部署至当前主机');
    } catch (ex) {
      onToast(errorMessage(ex));
    }
  };

  const doExport = async () => {
    setBackupErr('');
    try {
      const file = await getApi().ExportBackup(includeSecrets, vaultPass);
      if (file) onToast('备份已导出');
    } catch (ex) {
      setBackupErr(errorMessage(ex));
    }
  };

  const doImport = async () => {
    setBackupErr('');
    try {
      const sum = await getApi().ImportBackup(vaultPass);
      if (sum.profiles || sum.snippets) {
        await onProfilesImported();
        onToast(`已恢复 ${sum.profiles} 台主机、${sum.snippets} 个片段`);
      }
    } catch (ex) {
      setBackupErr(errorMessage(ex));
    }
  };

  const navItems: { id: SettingsTab; label: string; icon: React.ReactNode }[] = [
    { id: 'appearance', label: '外观与终端', icon: <Palette size={15} /> },
    { id: 'ssh', label: '连接与指纹', icon: <Shield size={15} /> },
    { id: 'keys', label: 'SSH 密钥', icon: <KeyRound size={15} /> },
    { id: 'agent', label: 'Agent 与安全', icon: <Bot size={15} /> },
    { id: 'backup', label: '备份与迁移', icon: <Archive size={15} /> },
    { id: 'about', label: '关于 Shell', icon: <Info size={15} /> },
  ];

  const matchedFont = matchFontOptionValue(settings.fontFamily);
  const fontSelectOptions = useMemo(
    () =>
      matchedFont === '__custom__'
        ? [...TERMINAL_FONT_OPTIONS, { label: '自定义字体', value: '__custom__' }]
        : TERMINAL_FONT_OPTIONS,
    [matchedFont],
  );
  const autoLocalShell = useMemo(
    () => localShells.find((s) => s.isDefault) ?? localShells[0],
    [localShells],
  );
  const localShellSelectOptions = useMemo(
    () => [
      {
        value: '__auto__',
        label: autoLocalShell ? `自动（${autoLocalShell.name}）` : '自动推荐',
      },
      ...localShells.map((s) => ({ value: s.id, label: s.name })),
    ],
    [autoLocalShell, localShells],
  );
  const selectedLocalShellValue =
    settings.defaultLocalShell && localShells.some((s) => s.id === settings.defaultLocalShell)
      ? settings.defaultLocalShell
      : '__auto__';

  return (
    <>
    <div id="settingsDialog" className="modal-backdrop" onClick={onClose}>
      <div
        className="modal-sheet wide"
        role="dialog"
        aria-modal="true"
        aria-label="偏好设置"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="modal-header">
          <h2>偏好设置</h2>
          <button type="button" className="icon-btn" aria-label="关闭设置" onClick={onClose}>
            <X size={15} />
          </button>
        </div>

        <div className="settings-layout">
          <nav className="settings-nav" aria-label="设置分类">
            {navItems.map((n) => (
              <button
                key={n.id}
                type="button"
                className={`settings-nav-btn ${tab === n.id ? 'active' : ''}`}
                onClick={() => setTab(n.id)}
              >
                {n.icon}
                <span>{n.label}</span>
              </button>
            ))}
          </nav>

          <div className="settings-content">
            {tab === 'appearance' && (
              <>
                <div className="pref-section">
                  <div className="pref-section-title">通用</div>
                  <div className="pref-group">
                    <div className="pref-row">
                      <span className="pref-row-label">界面外观</span>
                      <div className="segmented">
                        {(['light', 'dark', 'system'] as const).map((t) => (
                          <button
                            key={t}
                            type="button"
                            className={settings.theme === t ? 'active' : ''}
                            onClick={() => {
                              if (t === 'system') {
                                patch({ theme: 'system', terminalTheme: 'auto' });
                                return;
                              }
                              const nextIsDark = t === 'dark';
                              const syncedTerm = syncTerminalThemeForAppearance(settings.terminalTheme, nextIsDark);
                              patch({ theme: t, terminalTheme: syncedTerm });
                            }}
                          >
                            {t === 'light' ? '浅色' : t === 'dark' ? '深色' : '自动'}
                          </button>
                        ))}
                      </div>
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">开机自动启动</span>
                      <button
                        id="autoStartSwitch"
                        type="button"
                        role="switch"
                        aria-checked={autoStart}
                        disabled={autoStartBusy}
                        className="apple-switch accent"
                        onClick={async () => {
                          const setFn = getApi().SetAutoStart;
                          if (!setFn) return;
                          const next = !autoStart;
                          setAutoStartBusy(true);
                          try {
                            const actual = await setFn(next);
                            setAutoStart(Boolean(actual));
                            onToast(actual ? '已开启开机自动启动' : '已关闭开机自动启动并清理注册表项');
                          } catch (ex) {
                            onToast(errorMessage(ex));
                          } finally {
                            setAutoStartBusy(false);
                          }
                        }}
                      />
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">关闭窗口时最小化到托盘</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={settings.closeToTray}
                        className="apple-switch accent"
                        onClick={() => patch({ closeToTray: !settings.closeToTray })}
                      />
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">隐藏主机 IP</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={Boolean(settings.hideHostIp)}
                        className="apple-switch accent"
                        onClick={() => patch({ hideHostIp: !settings.hideHostIp })}
                      />
                    </div>
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-section-title">全局配色</div>
                  <div className="pref-group-pad">
                    {(() => {
                      const activePaletteId =
                        !settings.terminalTheme || settings.terminalTheme === 'auto'
                          ? 'auto'
                          : resolveTerminalTheme(settings.terminalTheme, false).id;
                      return (
                        <div className="theme-grid">
                          <button
                            type="button"
                            className={`theme-tile ${activePaletteId === 'auto' ? 'active' : ''}`}
                            onClick={() => patch({ terminalTheme: 'auto' })}
                          >
                            <div className="theme-swatch-box theme-swatch-auto">
                              <span className="theme-swatch-half light">
                                <span style={{ color: '#2B60B4' }}>&gt;_</span>
                                <span style={{ fontSize: 9, opacity: 0.72 }}>浅色</span>
                              </span>
                              <span className="theme-swatch-half dark">
                                <span style={{ color: '#56D364' }}>&gt;_</span>
                                <span style={{ fontSize: 9, opacity: 0.78 }}>深色</span>
                              </span>
                            </div>
                            <span className="theme-tile-name">跟随界面外观</span>
                          </button>
                          {TERMINAL_THEMES.map((preset) => (
                            <button
                              key={preset.id}
                              type="button"
                              className={`theme-tile ${activePaletteId === preset.id ? 'active' : ''}`}
                              onClick={() =>
                                patch({
                                  terminalTheme: preset.id,
                                  theme: preset.isDark ? 'dark' : 'light',
                                })
                              }
                            >
                              <div
                                className="theme-swatch-box"
                                style={{ background: preset.preview[0], color: preset.preview[1] }}
                              >
                                <span>
                                  <b style={{ color: preset.preview[3] }}>user@host</b>:~$
                                </span>
                                <span style={{ color: preset.preview[2] }}>ls -la</span>
                              </div>
                              <span className="theme-tile-name">{preset.name}</span>
                            </button>
                          ))}
                        </div>
                      );
                    })()}
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-section-title">排版与光标</div>
                  <div className="pref-group">
                    <div className="pref-row">
                      <span className="pref-row-label">默认本地终端</span>
                      <Select
                        id="defaultLocalShellSelect"
                        ariaLabel="默认本地终端"
                        size="sm"
                        style={{ width: 220 }}
                        value={selectedLocalShellValue}
                        options={localShellSelectOptions}
                        onValueChange={(val) => {
                          patch({ defaultLocalShell: val === '__auto__' ? '' : val });
                        }}
                      />
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">终端字体</span>
                      <Select
                        id="terminalFontSelect"
                        ariaLabel="终端字体"
                        size="sm"
                        style={{ width: 220 }}
                        value={matchedFont}
                        options={fontSelectOptions}
                        onValueChange={(val) => {
                          if (val !== '__custom__') patch({ fontFamily: val });
                        }}
                      />
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">字号</span>
                      <div className="stepper">
                        <button
                          type="button"
                          aria-label="减小字号"
                          disabled={settings.fontSize <= 10}
                          onClick={() => patch({ fontSize: Math.max(10, settings.fontSize - 1) })}
                        >
                          −
                        </button>
                        <span>{settings.fontSize} px</span>
                        <button
                          type="button"
                          aria-label="增大字号"
                          disabled={settings.fontSize >= 28}
                          onClick={() => patch({ fontSize: Math.min(28, settings.fontSize + 1) })}
                        >
                          +
                        </button>
                      </div>
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">行高</span>
                      <div className="stepper">
                        <button
                          type="button"
                          aria-label="减小行高"
                          disabled={settings.lineHeight <= 1.0}
                          onClick={() => patch({ lineHeight: Math.max(1.0, Number((settings.lineHeight - 0.05).toFixed(2))) })}
                        >
                          −
                        </button>
                        <span>{settings.lineHeight.toFixed(2)}</span>
                        <button
                          type="button"
                          aria-label="增大行高"
                          disabled={settings.lineHeight >= 2.0}
                          onClick={() => patch({ lineHeight: Math.min(2.0, Number((settings.lineHeight + 0.05).toFixed(2))) })}
                        >
                          +
                        </button>
                      </div>
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">光标样式</span>
                      <div className="segmented">
                        {(['bar', 'block', 'underline'] as const).map((cs) => (
                          <button
                            key={cs}
                            type="button"
                            className={settings.cursorStyle === cs ? 'active' : ''}
                            onClick={() => patch({ cursorStyle: cs })}
                          >
                            {cs === 'bar' ? '竖线' : cs === 'block' ? '方块' : '下划线'}
                          </button>
                        ))}
                      </div>
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">光标闪烁</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={settings.cursorBlink}
                        className="apple-switch accent"
                        onClick={() => patch({ cursorBlink: !settings.cursorBlink })}
                      />
                    </div>
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-section-title">交互与渲染</div>
                  <div className="pref-group">
                    <div className="pref-row">
                      <span className="pref-row-label">选中即复制</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={settings.copyOnSelect}
                        className="apple-switch accent"
                        onClick={() => patch({ copyOnSelect: !settings.copyOnSelect })}
                      />
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">有选区时 Ctrl+C 复制</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={Boolean(settings.ctrlCCopyOnSelection)}
                        className="apple-switch accent"
                        onClick={() => patch({ ctrlCCopyOnSelection: !settings.ctrlCCopyOnSelection })}
                      />
                    </div>
                    {[
                      { key: 'rightClickPaste' as const, title: '右键快捷复制 / 粘贴' },
                      { key: 'showTelemetry' as const, title: '状态栏性能监控' },
                    ].map((opt) => (
                      <div key={opt.key} className="pref-row">
                        <span className="pref-row-label">{opt.title}</span>
                        <button
                          type="button"
                          role="switch"
                          aria-checked={settings[opt.key]}
                          className="apple-switch accent"
                          onClick={() => patch({ [opt.key]: !settings[opt.key] })}
                        />
                      </div>
                    ))}
                    <div className="pref-row">
                      <span className="pref-row-label">终端语法高亮</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={settings.syntaxHighlight !== false}
                        className="apple-switch accent"
                        onClick={() => patch({ syntaxHighlight: settings.syntaxHighlight === false })}
                      />
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">WebGL 渲染（实验性）</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={settings.webglEnabled}
                        className="apple-switch accent"
                        onClick={() => patch({ webglEnabled: !settings.webglEnabled })}
                      />
                    </div>
                  </div>
                </div>
              </>
            )}

            {tab === 'ssh' && (
              <>
                <div className="pref-section">
                  <div className="pref-section-title">会话参数</div>
                  <div className="pref-group">
                    <div className="pref-row">
                      <span className="pref-row-label">默认心跳间隔</span>
                      <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                        <input
                          className="input input-sm mono"
                          style={{ width: 96, textAlign: 'right' }}
                          type="number"
                          min={0}
                          max={3600}
                          value={keepAliveDraft}
                          onChange={(e) => setKeepAliveDraft(e.target.value)}
                          onBlur={commitKeepAlive}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter') {
                              e.preventDefault();
                              commitKeepAlive();
                              e.currentTarget.blur();
                            } else if (e.key === 'Escape') {
                              e.preventDefault();
                              e.stopPropagation();
                              setKeepAliveDraft(String(settings.defaultKeepAlive));
                              e.currentTarget.blur();
                            }
                          }}
                        />
                        <span style={{ fontSize: 12, color: 'var(--ink-tertiary)', width: 16 }}>秒</span>
                      </div>
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">终端历史行数</span>
                      <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                        <input
                          className="input input-sm mono"
                          style={{ width: 96, textAlign: 'right' }}
                          type="number"
                          min={500}
                          max={100000}
                          step={1000}
                          value={scrollbackDraft}
                          onChange={(e) => setScrollbackDraft(e.target.value)}
                          onBlur={commitScrollback}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter') {
                              e.preventDefault();
                              commitScrollback();
                              e.currentTarget.blur();
                            } else if (e.key === 'Escape') {
                              e.preventDefault();
                              e.stopPropagation();
                              setScrollbackDraft(String(settings.scrollback));
                              e.currentTarget.blur();
                            }
                          }}
                        />
                        <span style={{ fontSize: 12, color: 'var(--ink-tertiary)', width: 16 }}>行</span>
                      </div>
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">网络波动断线后自动重连</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={settings.autoReconnect !== false}
                        className="apple-switch accent"
                        onClick={() => patch({ autoReconnect: settings.autoReconnect === false })}
                      />
                    </div>
                    <div className="pref-row">
                      <span className="pref-row-label">终端多行粘贴确认</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={settings.confirmMultilinePaste !== false}
                        className="apple-switch accent"
                        onClick={() => patch({ confirmMultilinePaste: settings.confirmMultilinePaste === false })}
                      />
                    </div>
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-section-title">默认出站网络</div>
                  <div className="pref-group">
                    <div className="pref-row">
                      <span className="pref-row-label">全局连接方式</span>
                      <div className="segmented">
                        {(
                          [
                            { id: 'direct', label: '直连' },
                            { id: 'system', label: '系统代理' },
                            { id: 'socks5', label: 'SOCKS5' },
                            { id: 'http', label: 'HTTP' },
                          ] as const
                        ).map((pm) => (
                          <button
                            key={pm.id}
                            type="button"
                            className={(settings.proxyMode || 'direct') === pm.id ? 'active' : ''}
                            onClick={() =>
                              patch({
                                proxyMode: pm.id,
                                proxyHost: settings.proxyHost || (pm.id === 'socks5' || pm.id === 'http' ? '127.0.0.1' : ''),
                                proxyPort: settings.proxyPort || (pm.id === 'socks5' ? 10808 : pm.id === 'http' ? 7890 : 0),
                              })
                            }
                          >
                            {pm.label}
                          </button>
                        ))}
                      </div>
                    </div>
                    {(settings.proxyMode || 'direct') === 'system' && (
                      <div className="pref-row" style={{ minHeight: 38 }}>
                        <span className="pref-row-sub">
                          {sysProxy?.enabled
                            ? `已检测到系统代理：${sysProxy.summary}（自动遵守局域网绕过规则）`
                            : '当前未检测到系统代理，连接时将自动直连'}
                        </span>
                        <span className={`pill-badge ${sysProxy?.enabled ? 'safe' : 'neutral'}`}>
                          {sysProxy?.enabled ? '已就绪' : '直连'}
                        </span>
                      </div>
                    )}
                    {(settings.proxyMode === 'socks5' || settings.proxyMode === 'http') && (
                      <div className="pref-row" style={{ gap: 8 }}>
                        <input
                          className="input input-sm mono"
                          style={{ flex: 1 }}
                          placeholder="代理地址，如 127.0.0.1"
                          value={proxyHostDraft}
                          onChange={(e) => setProxyHostDraft(e.target.value)}
                          onBlur={commitProxyHost}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter') {
                              e.preventDefault();
                              commitProxyHost();
                              e.currentTarget.blur();
                            } else if (e.key === 'Escape') {
                              e.preventDefault();
                              e.stopPropagation();
                              setProxyHostDraft(settings.proxyHost || '');
                              e.currentTarget.blur();
                            }
                          }}
                        />
                        <input
                          className="input input-sm mono"
                          style={{ width: 84 }}
                          type="number"
                          min={1}
                          max={65535}
                          placeholder="端口"
                          value={proxyPortDraft}
                          onChange={(e) => setProxyPortDraft(e.target.value)}
                          onBlur={commitProxyPort}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter') {
                              e.preventDefault();
                              commitProxyPort();
                              e.currentTarget.blur();
                            } else if (e.key === 'Escape') {
                              e.preventDefault();
                              e.stopPropagation();
                              setProxyPortDraft(settings.proxyPort ? String(settings.proxyPort) : '');
                              e.currentTarget.blur();
                            }
                          }}
                        />
                        <input
                          className="input input-sm mono"
                          style={{ width: 100 }}
                          placeholder="用户名（可选）"
                          value={proxyUserDraft}
                          onChange={(e) => setProxyUserDraft(e.target.value)}
                          onBlur={commitProxyUser}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter') {
                              e.preventDefault();
                              commitProxyUser();
                              e.currentTarget.blur();
                            } else if (e.key === 'Escape') {
                              e.preventDefault();
                              e.stopPropagation();
                              setProxyUserDraft(settings.proxyUser || '');
                              e.currentTarget.blur();
                            }
                          }}
                        />
                      </div>
                    )}
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-section-head">
                    <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                      <span className="pref-section-title">已信任主机指纹 (known_hosts)</span>
                      {knownHosts.length > 0 && <span className="pill-badge neutral mono">{knownHosts.length}</span>}
                    </div>
                  </div>

                  {knownHosts.length > 3 && (
                    <div className="search-box search-box-sm">
                      <Search size={12} />
                      <input
                        className="input input-sm"
                        placeholder="筛选主机或指纹…"
                        value={khQuery}
                        onChange={(e) => setKhQuery(e.target.value)}
                      />
                    </div>
                  )}

                  {filteredKnownHosts.length === 0 ? (
                    <div className="pref-group">
                      <div style={{ color: 'var(--ink-tertiary)', textAlign: 'center', padding: 24, fontSize: 12.5 }}>
                        {knownHosts.length === 0 ? '暂无已信任的主机指纹' : '无匹配记录'}
                      </div>
                    </div>
                  ) : (
                    <div className="pref-group">
                      <div className="pref-select-header">
                        <label className="pref-select-toggle">
                          <Checkbox
                            checked={allKnownChecked}
                            indeterminate={someKnownChecked}
                            onChange={toggleAllKnown}
                            aria-label="全选主机指纹"
                          />
                          <span>
                            {chosenKnownLines.length > 0
                              ? `已选 ${chosenKnownLines.length} / ${filteredKnownHosts.length}`
                              : '全选'}
                          </span>
                        </label>
                        <div className="pref-row-actions">
                          {chosenKnownLines.length > 0 && (
                            <button
                              type="button"
                              className="btn btn-sm btn-danger"
                              onClick={() => void removeKnownLines(chosenKnownLines)}
                            >
                              移除所选 ({chosenKnownLines.length})
                            </button>
                          )}
                          <button type="button" className="btn btn-sm btn-key-action" onClick={() => setClearKnownOpen(true)}>
                            清空全部
                          </button>
                        </div>
                      </div>
                      {filteredKnownHosts.map((kh) => (
                        <div key={kh.line} className="pref-row" style={{ gap: 10 }}>
                          <Checkbox
                            checked={Boolean(selectedLines[kh.line])}
                            onChange={(e) => setSelectedLines((prev) => ({ ...prev, [kh.line]: e.target.checked }))}
                            aria-label={`选择 ${kh.hosts.join(', ')}`}
                          />
                          <div style={{ flex: 1, minWidth: 0 }}>
                            <div className="mono" style={{ fontWeight: 600, fontSize: 12.5, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                              {kh.hosts.join(', ')}
                            </div>
                            <div
                              className="mono"
                              style={{ fontSize: 11, color: 'var(--ink-tertiary)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}
                              title={`${kh.keyType} · ${kh.fingerprint}`}
                            >
                              {kh.keyType} · {kh.fingerprint}
                            </div>
                          </div>
                          <div className="pref-row-actions">
                            <button
                              type="button"
                              className="btn btn-sm btn-ghost btn-icon-sm"
                              title="复制指纹"
                              aria-label="复制指纹"
                              onClick={() => {
                                void copyToClipboard(kh.fingerprint);
                                onToast('已复制指纹');
                              }}
                            >
                              <Copy size={12.5} />
                            </button>
                            <button
                              type="button"
                              className="btn btn-sm btn-danger btn-key-action"
                              onClick={() => void removeKnownLines([kh.line])}
                            >
                              移除
                            </button>
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </>
            )}

            {tab === 'keys' && (
              <>
                <div className="pref-section">
                  <div className="pref-section-head">
                    <span className="pref-section-title">本地 SSH 密钥 (~/.ssh)</span>
                    <button type="button" className="btn btn-primary btn-sm btn-key-action" onClick={() => setGenOpen((v) => !v)}>
                      生成密钥
                    </button>
                  </div>

                  {genOpen && (
                    <form className="pref-group-pad" onSubmit={handleGenerateKey}>
                      <div className="field-row">
                        <div className="field-group grow">
                          <label className="field-label">密钥文件名</label>
                          <input
                            className="input input-sm mono"
                            required
                            value={keyName}
                            onChange={(e) => setKeyName(e.target.value)}
                          />
                        </div>
                        <div className="field-group" style={{ width: 150 }}>
                          <label className="field-label">算法</label>
                          <Select
                            id="keyAlgoSelect"
                            ariaLabel="密钥算法"
                            size="sm"
                            value={keyAlgo}
                            options={[
                              { value: 'ed25519', label: 'Ed25519' },
                              { value: 'rsa-4096', label: 'RSA 4096' },
                            ]}
                            onValueChange={(val) => setKeyAlgo(val as 'ed25519' | 'rsa-4096')}
                          />
                        </div>
                      </div>
                      <div className="field-row">
                        <div className="field-group grow">
                          <label className="field-label">保护口令</label>
                          <input
                            type="password"
                            className="input input-sm"
                            placeholder="留空则不加密"
                            value={keyPass}
                            onChange={(e) => setKeyPass(e.target.value)}
                          />
                        </div>
                        <div className="field-group grow">
                          <label className="field-label">备注</label>
                          <input
                            className="input input-sm mono"
                            value={keyComment}
                            onChange={(e) => setKeyComment(e.target.value)}
                          />
                        </div>
                      </div>
                      {keyErr && <p className="error-text">{keyErr}</p>}
                      <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 6 }}>
                        <button type="button" className="btn btn-sm btn-key-action" onClick={() => setGenOpen(false)}>
                          取消
                        </button>
                        <button type="submit" className="btn btn-primary btn-sm btn-key-action" disabled={generating}>
                          {generating ? '生成中…' : '创建密钥'}
                        </button>
                      </div>
                    </form>
                  )}

                  {keys.length === 0 ? (
                    <div className="pref-group">
                      <div style={{ textAlign: 'center', padding: 24, color: 'var(--ink-tertiary)', fontSize: 12.5 }}>
                        未在 ~/.ssh 中发现本地密钥
                      </div>
                    </div>
                  ) : (
                    <div className="pref-group">
                      {keys.map((k) => (
                        <div key={k.path} className="pref-row">
                          <div style={{ flex: 1, minWidth: 0 }}>
                            <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                              <span style={{ fontWeight: 600, fontSize: 13 }} className="mono">{k.name}</span>
                              {k.keyType && <span className="pill-badge neutral">{k.keyType}</span>}
                              {k.encrypted && <span className="pill-badge caution">已加密</span>}
                            </div>
                            <div className="pref-row-sub mono" title={k.fingerprint || k.path}>
                              {k.fingerprint || k.path}
                            </div>
                          </div>
                          {k.publicKey && (
                            <div className="pref-row-actions">
                              <button
                                type="button"
                                className="btn btn-sm btn-key-action"
                                onClick={() => {
                                  void copyToClipboard(k.publicKey);
                                  onToast('已复制公钥');
                                }}
                              >
                                复制公钥
                              </button>
                              {activeSessionId && (
                                <button
                                  type="button"
                                  className="btn btn-primary btn-sm btn-key-action"
                                  onClick={() => void deployPublicKey(k.publicKey)}
                                >
                                  部署公钥
                                </button>
                              )}
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </>
            )}

            {tab === 'agent' && (
              <AgentSecurityTab onStatusChanged={onAgentStatusChanged} onToast={onToast} />
            )}

            {tab === 'backup' && (
              <>
                <div className="pref-section">
                  <div className="pref-section-title">外部工具迁移</div>
                  <div className="pref-group">
                    <div className="pref-row">
                      <span className="pref-row-label">导入其他 SSH 客户端配置</span>
                      <button
                        type="button"
                        className="btn btn-sm btn-pref-action"
                        onClick={() => {
                          onClose();
                          onOpenImportSSH();
                        }}
                      >
                        打开导入向导
                      </button>
                    </div>
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-section-title">加密保险库备份与恢复</div>
                  <div className="pref-group-pad">
                    <div className="field-group">
                      <label className="field-label" htmlFor="vaultPass">备份加密口令</label>
                      <div className="input-with-action">
                        <input
                          id="vaultPass"
                          type={showVaultPass && vaultPass ? 'text' : 'password'}
                          className="input"
                          autoComplete="off"
                          style={{ paddingRight: vaultPass ? 30 : 10 }}
                          placeholder="留空导出不含凭据的明文 JSON"
                          value={vaultPass}
                          onChange={(e) => {
                            const v = e.target.value;
                            setVaultPass(v);
                            if (!v) setShowVaultPass(false);
                          }}
                        />
                        {vaultPass && (
                          <button
                            type="button"
                            className="input-eye-btn"
                            aria-label={showVaultPass ? '隐藏口令' : '显示口令'}
                            onClick={() => setShowVaultPass((v) => !v)}
                          >
                            {showVaultPass ? <EyeOff size={14} /> : <Eye size={14} />}
                          </button>
                        )}
                      </div>
                    </div>
                    <div className="pref-row" style={{ padding: '4px 0', minHeight: 34, borderBottom: 'none' }}>
                      <span className="pref-row-label" style={{ fontSize: 12.5 }}>包含已保存凭据</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={includeSecrets && Boolean(vaultPass)}
                        disabled={!vaultPass}
                        className="apple-switch accent"
                        onClick={() => setIncludeSecrets((v) => !v)}
                      />
                    </div>
                    {backupErr && <p className="error-text">{backupErr}</p>}
                    <div className="pref-row-actions" style={{ gap: 8 }}>
                      <button type="button" className="btn btn-primary btn-sm btn-pref-action" onClick={() => void doExport()}>
                        导出备份
                      </button>
                      <button type="button" className="btn btn-sm btn-pref-action" onClick={() => void doImport()}>
                        从备份恢复
                      </button>
                    </div>
                  </div>
                </div>
              </>
            )}

            {tab === 'about' && (
              <>
                <div className="about-hero">
                  <div className="welcome-app-icon" style={{ width: 52, height: 52, fontSize: 20 }}>
                    &gt;<span>_</span>
                  </div>
                  <div style={{ fontSize: 18, fontWeight: 700, letterSpacing: '-0.03em' }}>Shell</div>
                  <div className="about-badges">
                    {appInfo?.version && <span className="pill-badge accent mono">v{appInfo.version}</span>}
                    <span className="pill-badge neutral">Windows x64</span>
                    <span className="pill-badge neutral">MIT License</span>
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-section-title">软件更新</div>
                  <div className="pref-group">
                    <div className="pref-row pref-row-stack">
                      <div className="pref-row-main">
                        <div style={{ flex: 1, minWidth: 0 }}>
                          <div className="pref-row-label" style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                            <span>版本更新</span>
                            {checkingUpdate ? (
                              <span key="checking" className="pill-badge neutral update-badge-in">正在检查…</span>
                            ) : updateInfo?.hasUpdate ? (
                              <span key="available" className="pill-badge accent mono update-badge-in">发现新版本 v{updateInfo.latestVersion}</span>
                            ) : updateInfo ? (
                              <span key="latest" className="pill-badge safe update-badge-in">已是最新</span>
                            ) : null}
                          </div>
                        </div>
                        <div className="pref-row-actions">
                          {updateInfo?.hasUpdate && onApplyUpdate && (
                            <button
                              id="applyUpdateBtn"
                              type="button"
                              className="btn btn-primary btn-sm btn-pref-action update-badge-in"
                              disabled={updatingApp}
                              onClick={() => void onApplyUpdate()}
                            >
                              {updatingApp && <Loader2 size={12} className="spin" />}
                              {updatingApp ? '更新中…' : '立即更新'}
                            </button>
                          )}
                          <button
                            id="checkUpdateBtn"
                            type="button"
                            className={`btn btn-sm btn-pref-action btn-check-update ${checkingUpdate ? 'is-checking' : ''}`}
                            disabled={checkingUpdate || updatingApp}
                            aria-busy={checkingUpdate}
                            onClick={() => void onCheckUpdate?.()}
                          >
                            <RefreshCw size={12.5} className={`update-check-icon ${checkingUpdate ? 'is-spinning' : ''}`} />
                            <span>{checkingUpdate ? '检查中…' : '检查更新'}</span>
                          </button>
                        </div>
                      </div>

                      <div className={`update-reveal ${showUpdateProgress ? 'is-open' : ''}`} aria-hidden={!showUpdateProgress}>
                        <div className="update-reveal-inner">
                          <div className="update-progress-panel">
                            <div className="update-progress-track">
                              <div
                                className="update-progress-fill"
                                style={{
                                  transform: `scaleX(${Math.max(4, Math.min(100, displayUpdateProgress?.percent || 8)) / 100})`,
                                }}
                              />
                            </div>
                            <div className="update-progress-meta mono">
                              <span>{displayUpdateProgress?.message || ''}</span>
                              <span>
                                {displayUpdateProgress && displayUpdateProgress.total > 0
                                  ? `${(displayUpdateProgress.downloaded / 1048576).toFixed(1)} / ${(displayUpdateProgress.total / 1048576).toFixed(1)} MB (${displayUpdateProgress.percent}%)`
                                  : `${displayUpdateProgress?.percent ?? 0}%`}
                              </span>
                            </div>
                          </div>
                        </div>
                      </div>

                      <div className={`update-reveal ${updateError ? 'is-open' : ''}`} aria-hidden={!updateError}>
                        <div className="update-reveal-inner">
                          <p className="error-text" style={{ margin: '8px 0 0' }}>{updateError}</p>
                        </div>
                      </div>
                    </div>

                    <div className="pref-row">
                      <span className="pref-row-label">启动时自动检查更新</span>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={settings.autoCheckUpdate !== false}
                        className="apple-switch accent"
                        onClick={() => patch({ autoCheckUpdate: settings.autoCheckUpdate === false })}
                      />
                    </div>
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-group">
                    <div className="pref-row">
                      <div style={{ flex: 1, minWidth: 0 }}>
                        <div className="pref-row-label">本地数据目录</div>
                        <div className="pref-row-sub mono" title={appInfo?.dataDir || '%LOCALAPPDATA%\\Shell'}>
                          {appInfo?.dataDir || '%LOCALAPPDATA%\\Shell'}
                        </div>
                      </div>
                      <div className="pref-row-actions">
                        <button
                          type="button"
                          className="btn btn-sm btn-ghost btn-icon-sm"
                          title="复制目录路径"
                          aria-label="复制目录路径"
                          onClick={() => {
                            void copyToClipboard(appInfo?.dataDir || '');
                            onToast('已复制目录路径');
                          }}
                        >
                          <Copy size={12.5} />
                        </button>
                        <button
                          type="button"
                          className="btn btn-sm btn-pref-action"
                          onClick={() => void getApi().OpenDataDir().catch(() => {})}
                        >
                          打开目录
                        </button>
                      </div>
                    </div>

                    <div className="pref-row">
                      <span className="pref-row-label">运行框架与仓库</span>
                      <div className="pref-row-actions" style={{ gap: 8 }}>
                        <span className="mono" style={{ fontSize: 11.5, color: 'var(--ink-secondary)' }}>
                          Go 1.26 · Wails v2 · xterm.js v6
                        </span>
                        <button
                          type="button"
                          className="btn btn-sm btn-pref-action"
                          onClick={() => openExternalURL('https://github.com/haoch1/Shell')}
                        >
                          GitHub
                          <ExternalLink size={11} />
                        </button>
                      </div>
                    </div>

                    <div className="pref-row">
                      <div style={{ flex: 1, minWidth: 0 }}>
                        <div className="pref-row-label">清理本机残留</div>
                        <div className="pref-row-sub">移除开机自启、停止后台服务，并可选清空本地数据</div>
                      </div>
                      <div className="pref-row-actions">
                        <button
                          id="openUninstallBtn"
                          type="button"
                          className="btn btn-sm btn-danger btn-pref-action"
                          onClick={() => {
                            setUninstallRemoveData(true);
                            setUninstallOpen(true);
                          }}
                        >
                          清理并退出
                        </button>
                      </div>
                    </div>
                  </div>
                </div>

                <div className="pref-section">
                  <div className="pref-section-title">键盘快捷键</div>
                  <div className="pref-group">
                    <div className="shortcut-grid">
                      {SHORTCUTS.map((sc) => (
                        <div key={sc.label} className="shortcut-cell">
                          <span>{sc.label}</span>
                          <span className="kbd-combo">
                            {sc.keys.map((k) => (
                              <kbd key={k} className="kbd-cap">{k}</kbd>
                            ))}
                          </span>
                        </div>
                      ))}
                    </div>
                  </div>
                </div>
              </>
            )}
          </div>
        </div>
      </div>
    </div>

    {clearKnownOpen && (
      <div
        id="clearKnownHostsDialog"
        className="modal-backdrop"
        style={{ zIndex: 140 }}
        onClick={() => {
          if (!clearingKnown) setClearKnownOpen(false);
        }}
      >
        <div
          className="modal-sheet"
          role="dialog"
          aria-modal="true"
          style={{ maxWidth: 420 }}
          onClick={(e) => e.stopPropagation()}
        >
          <div className="modal-header">
            <h2>清空所有主机指纹</h2>
            <button
              type="button"
              className="icon-btn"
              aria-label="关闭确认窗口"
              disabled={clearingKnown}
              onClick={() => setClearKnownOpen(false)}
            >
              <X size={15} />
            </button>
          </div>
          <div className="modal-body">
            <p style={{ margin: 0, lineHeight: 1.5, fontSize: 13 }}>
              确定要清空全部 <strong>{knownHosts.length}</strong> 条已信任主机指纹（<span className="mono">known_hosts</span>）？清空后再次连接各主机时需要重新核对并信任指纹。
            </p>
          </div>
          <div className="modal-footer">
            <button
              type="button"
              className="btn"
              disabled={clearingKnown}
              onClick={() => setClearKnownOpen(false)}
            >
              取消
            </button>
            <button
              type="button"
              className="btn btn-danger-solid"
              disabled={clearingKnown}
              onClick={() => void clearAllKnown()}
            >
              {clearingKnown ? '清空中…' : '确认清空'}
            </button>
          </div>
        </div>
      </div>
    )}

    {uninstallOpen && (
      <div
        id="uninstallConfirmDialog"
        className="modal-backdrop"
        style={{ zIndex: 140 }}
        onClick={() => {
          if (!uninstalling) setUninstallOpen(false);
        }}
      >
        <div className="modal-sheet" role="dialog" aria-modal="true" style={{ maxWidth: 468 }} onClick={(e) => e.stopPropagation()}>
          <div className="modal-header">
            <h2>清理本机残留并退出</h2>
            <button
              type="button"
              className="icon-btn"
              aria-label="关闭确认窗口"
              disabled={uninstalling}
              onClick={() => setUninstallOpen(false)}
            >
              <X size={15} />
            </button>
          </div>
          <div className="modal-body" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
            <ul className="cleanup-checklist">
              <li>
                <span className="cleanup-checklist-dot" aria-hidden="true" />
                <span>关闭全部活跃终端 / SSH 会话、端口转发、MCP 桥接与系统托盘</span>
              </li>
              <li>
                <span className="cleanup-checklist-dot" aria-hidden="true" />
                <span>移除 Windows 开机自启注册表项（含 StartupApproved 残留）</span>
              </li>
            </ul>
            <label
              className="cleanup-checkbox-row"
              style={{ cursor: uninstalling ? 'default' : 'pointer' }}
            >
              <Checkbox
                checked={uninstallRemoveData}
                disabled={uninstalling}
                onChange={(e) => setUninstallRemoveData(e.target.checked)}
              />
              <span>同时清空本地数据目录（配置、加密凭据、日志与缓存）</span>
            </label>
          </div>
          <div className="modal-footer">
            <button
              type="button"
              className="btn"
              disabled={uninstalling}
              onClick={() => setUninstallOpen(false)}
            >
              取消
            </button>
            <button
              type="button"
              className="btn btn-danger-solid"
              disabled={uninstalling}
              onClick={async () => {
                const fn = getApi().UninstallAndQuit;
                if (!fn) {
                  onToast('当前版本暂不支持自动清理');
                  return;
                }
                setUninstalling(true);
                try {
                  await fn(uninstallRemoveData);
                } catch (ex) {
                  setUninstalling(false);
                  onToast(errorMessage(ex));
                }
              }}
            >
              {uninstalling && <Loader2 size={12.5} className="spin" />}
              {uninstalling ? '正在清理…' : '确认清理并退出'}
            </button>
          </div>
        </div>
      </div>
    )}
    </>
  );
};
