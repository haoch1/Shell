import React, { useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { Copy, ExternalLink, Loader2, RefreshCw } from 'lucide-react';
import type { AppInfoView, AppSettings, UpdateInfo, UpdateProgress } from '../../types/shell';
import { copyToClipboard, errorMessage, getApi, openExternalURL } from '../../lib/bridge';
import { Checkbox } from '../ui/Checkbox';
import { ConfirmDialog } from '../ui/ConfirmDialog';
import { PrefSwitchRow } from './PrefControls';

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

interface AboutTabProps {
  settings: AppSettings;
  appInfo: AppInfoView | null;
  updateInfo?: UpdateInfo | null;
  updateProgress?: UpdateProgress | null;
  checkingUpdate: boolean;
  updatingApp: boolean;
  updateError: string;
  onCheckUpdate?: () => Promise<void>;
  onApplyUpdate?: () => Promise<void>;
  onPatch: (partial: Partial<AppSettings>) => void;
  onToast: (msg: string) => void;
}

export const AboutTab: React.FC<AboutTabProps> = ({
  settings,
  appInfo,
  updateInfo,
  updateProgress,
  checkingUpdate,
  updatingApp,
  updateError,
  onCheckUpdate,
  onApplyUpdate,
  onPatch,
  onToast,
}) => {
  const [lastUpdateProgress, setLastUpdateProgress] = useState<UpdateProgress | null>(null);
  const [uninstallOpen, setUninstallOpen] = useState(false);
  const [uninstallRemoveData, setUninstallRemoveData] = useState(true);
  const [uninstalling, setUninstalling] = useState(false);

  useEffect(() => {
    if (updateProgress && updateProgress.phase !== 'error') {
      setLastUpdateProgress(updateProgress);
    }
  }, [updateProgress]);

  const showUpdateProgress = Boolean(updateProgress && updateProgress.phase !== 'error');
  const displayUpdateProgress = showUpdateProgress ? updateProgress : lastUpdateProgress;

  const handleConfirmUninstall = async () => {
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
  };

  return (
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

          <PrefSwitchRow
            label="启动时自动检查更新"
            checked={settings.autoCheckUpdate !== false}
            onToggle={() => onPatch({ autoCheckUpdate: settings.autoCheckUpdate === false })}
          />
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

      {uninstallOpen &&
        createPortal(
          <div id="uninstallConfirmDialog" style={{ display: 'contents' }}>
            <ConfirmDialog
              open
              title="清理本机残留并退出"
              description={null}
              confirmLabel={uninstalling ? '正在清理…' : '确认清理并退出'}
              cancelLabel="取消"
              danger
              busy={uninstalling}
              closeAriaLabel="关闭确认窗口"
              onConfirm={() => void handleConfirmUninstall()}
              onCancel={() => setUninstallOpen(false)}
            >
              <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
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
            </ConfirmDialog>
          </div>,
          document.body,
        )}
    </>
  );
};
