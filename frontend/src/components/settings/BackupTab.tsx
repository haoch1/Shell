import React, { useState } from 'react';
import { Eye, EyeOff } from 'lucide-react';
import { errorMessage, getApi } from '../../lib/bridge';
import { PrefSwitchRow } from './PrefControls';

interface BackupTabProps {
  onClose: () => void;
  onOpenImportSSH: () => void;
  onProfilesImported: () => Promise<void>;
  onToast: (msg: string) => void;
}

export const BackupTab: React.FC<BackupTabProps> = ({
  onClose,
  onOpenImportSSH,
  onProfilesImported,
  onToast,
}) => {
  const [vaultPass, setVaultPass] = useState('');
  const [showVaultPass, setShowVaultPass] = useState(false);
  const [includeSecrets, setIncludeSecrets] = useState(false);
  const [backupErr, setBackupErr] = useState('');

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

  return (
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
          <PrefSwitchRow
            label="包含已保存凭据"
            checked={includeSecrets && Boolean(vaultPass)}
            disabled={!vaultPass}
            rowStyle={{ padding: '4px 0', minHeight: 34, borderBottom: 'none' }}
            labelStyle={{ fontSize: 12.5 }}
            onToggle={() => setIncludeSecrets((v) => !v)}
          />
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
  );
};
