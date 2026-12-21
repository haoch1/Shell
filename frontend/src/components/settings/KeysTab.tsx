import React, { useState } from 'react';
import type { LocalKeyInfo } from '../../types/shell';
import { copyToClipboard, errorMessage, getApi } from '../../lib/bridge';
import { Select } from '../ui/Select';

interface KeysTabProps {
  keys: LocalKeyInfo[];
  activeSessionId?: string;
  onKeysChange: (next: LocalKeyInfo[]) => void;
  onToast: (msg: string) => void;
}

export const KeysTab: React.FC<KeysTabProps> = ({
  keys,
  activeSessionId,
  onKeysChange,
  onToast,
}) => {
  const [genOpen, setGenOpen] = useState(false);
  const [keyName, setKeyName] = useState('id_ed25519_shell');
  const [keyAlgo, setKeyAlgo] = useState<'ed25519' | 'rsa-4096'>('ed25519');
  const [keyPass, setKeyPass] = useState('');
  const [keyComment, setKeyComment] = useState('shell@windows');
  const [keyErr, setKeyErr] = useState('');
  const [generating, setGenerating] = useState(false);

  const handleGenerateKey = async (e: React.FormEvent) => {
    e.preventDefault();
    setGenerating(true);
    setKeyErr('');
    try {
      await getApi().GenerateSSHKey(keyName, keyAlgo, keyPass, keyComment);
      onKeysChange(await getApi().LocalKeys());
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

  return (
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
  );
};
