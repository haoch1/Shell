import React, { useState } from 'react';
import type { Profile } from '../types/shell';
import { parseQuickConnect } from '../lib/utils';

interface WelcomeViewProps {
  profiles: Profile[];
  onQuickConnect: (target: { user: string; host: string; port: number }) => void;
  onNewConnection: () => void;
  onImportSSH: () => void;
}

export const WelcomeView: React.FC<WelcomeViewProps> = ({
  profiles,
  onQuickConnect,
  onNewConnection,
  onImportSSH,
}) => {
  const [quickInput, setQuickInput] = useState('');
  const [quickErr, setQuickErr] = useState('');

  const submitQuick = (e: React.FormEvent) => {
    e.preventDefault();
    const parsed = parseQuickConnect(quickInput);
    if (!parsed) {
      setQuickErr('请输入有效地址，如 root@10.0.0.8 或 deploy@host:2222');
      return;
    }
    setQuickErr('');
    onQuickConnect(parsed);
    setQuickInput('');
  };

  return (
    <div className="welcome-canvas">
      <div className="welcome-inner">
        <div className="welcome-hero">
          <div className="welcome-app-icon">
            &gt;<span>_</span>
          </div>
          <h1>Shell</h1>
        </div>

        <form className="quick-connect-form" onSubmit={submitQuick}>
          <input
            id="quickConnectInput"
            placeholder="ssh user@host -p 22"
            value={quickInput}
            onChange={(e) => {
              setQuickInput(e.target.value);
              if (quickErr) setQuickErr('');
            }}
            spellCheck={false}
          />
          <button type="submit" className="btn btn-primary btn-sm">
            连接
          </button>
        </form>
        {quickErr && <p className="error-text" style={{ marginTop: -14 }}>{quickErr}</p>}

        {profiles.length === 0 && (
          <div className="quick-actions-row">
            <button id="firstConnect" type="button" className="btn btn-primary btn-sm" onClick={onNewConnection}>
              新建主机
            </button>
            <button type="button" className="btn btn-sm" onClick={onImportSSH}>
              导入配置
            </button>
          </div>
        )}
      </div>
    </div>
  );
};
