import React, { useEffect, useRef, useState } from 'react';
import { Archive, Bot, Info, KeyRound, Palette, Shield, X } from 'lucide-react';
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
import { errorMessage, getApi } from '../lib/bridge';
import { AgentSecurityTab } from './AgentSecurityTab';
import { AppearanceTab } from './settings/AppearanceTab';
import { SshKnownHostsTab } from './settings/SshKnownHostsTab';
import { KeysTab } from './settings/KeysTab';
import { BackupTab } from './settings/BackupTab';
import { AboutTab } from './settings/AboutTab';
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

const NAV_ITEMS: { id: SettingsTab; label: string; icon: React.ReactNode }[] = [
  { id: 'appearance', label: '外观与终端', icon: <Palette size={15} /> },
  { id: 'ssh', label: '连接与指纹', icon: <Shield size={15} /> },
  { id: 'keys', label: 'SSH 密钥', icon: <KeyRound size={15} /> },
  { id: 'agent', label: 'Agent 与安全', icon: <Bot size={15} /> },
  { id: 'backup', label: '备份与迁移', icon: <Archive size={15} /> },
  { id: 'about', label: '关于 Shell', icon: <Info size={15} /> },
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
  const [keys, setKeys] = useState<LocalKeyInfo[]>([]);
  const [appInfo, setAppInfo] = useState<AppInfoView | null>(null);
  const [sysProxy, setSysProxy] = useState<SystemProxyInfo | null>(null);
  const [autoStart, setAutoStart] = useState(false);
  const [autoStartBusy, setAutoStartBusy] = useState(false);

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
        onClose();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose]);

  const patch = (partial: Partial<AppSettings>) => {
    void onUpdateSettings(partial);
  };

  const handleToggleAutoStart = async () => {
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
  };

  return (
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
            {NAV_ITEMS.map((n) => (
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
              <AppearanceTab
                settings={settings}
                localShells={localShells}
                autoStart={autoStart}
                autoStartBusy={autoStartBusy}
                onToggleAutoStart={() => void handleToggleAutoStart()}
                onPatch={patch}
              />
            )}

            {tab === 'ssh' && (
              <SshKnownHostsTab
                settings={settings}
                sysProxy={sysProxy}
                knownHosts={knownHosts}
                onKnownHostsChange={setKnownHosts}
                onPatch={patch}
                onToast={onToast}
              />
            )}

            {tab === 'keys' && (
              <KeysTab
                keys={keys}
                activeSessionId={activeSessionId}
                onKeysChange={setKeys}
                onToast={onToast}
              />
            )}

            {tab === 'agent' && (
              <AgentSecurityTab onStatusChanged={onAgentStatusChanged} onToast={onToast} />
            )}

            {tab === 'backup' && (
              <BackupTab
                onClose={onClose}
                onOpenImportSSH={onOpenImportSSH}
                onProfilesImported={onProfilesImported}
                onToast={onToast}
              />
            )}

            {tab === 'about' && (
              <AboutTab
                settings={settings}
                appInfo={appInfo}
                updateInfo={updateInfo}
                updateProgress={updateProgress}
                checkingUpdate={checkingUpdate}
                updatingApp={updatingApp}
                updateError={updateError}
                onCheckUpdate={onCheckUpdate}
                onApplyUpdate={onApplyUpdate}
                onPatch={patch}
                onToast={onToast}
              />
            )}
          </div>
        </div>
      </div>
    </div>
  );
};
