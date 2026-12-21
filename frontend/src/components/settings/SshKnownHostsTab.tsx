import React, { useMemo, useState } from 'react';
import { createPortal } from 'react-dom';
import { Copy, Search } from 'lucide-react';
import type { AppSettings, KnownHostEntry, SystemProxyInfo } from '../../types/shell';
import { copyToClipboard, errorMessage, getApi } from '../../lib/bridge';
import { Checkbox } from '../ui/Checkbox';
import { ConfirmDialog } from '../ui/ConfirmDialog';
import { CommitInput, PrefSwitchRow } from './PrefControls';

interface SshKnownHostsTabProps {
  settings: AppSettings;
  sysProxy: SystemProxyInfo | null;
  knownHosts: KnownHostEntry[];
  onKnownHostsChange: (next: KnownHostEntry[]) => void;
  onPatch: (partial: Partial<AppSettings>) => void;
  onToast: (msg: string) => void;
}

export const SshKnownHostsTab: React.FC<SshKnownHostsTabProps> = ({
  settings,
  sysProxy,
  knownHosts,
  onKnownHostsChange,
  onPatch,
  onToast,
}) => {
  const [khQuery, setKhQuery] = useState('');
  const [selectedLines, setSelectedLines] = useState<Record<number, boolean>>({});
  const [clearKnownOpen, setClearKnownOpen] = useState(false);
  const [clearingKnown, setClearingKnown] = useState(false);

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
    try {
      await getApi().RemoveKnownHosts(lines);
      setSelectedLines({});
      onKnownHostsChange(await getApi().KnownHosts());
      onToast(lines.length === 1 ? '已移除主机指纹' : `已批量移除 ${lines.length} 条指纹`);
    } catch (ex) {
      onToast(errorMessage(ex));
    }
  };

  const clearAllKnown = async () => {
    if (!knownHosts.length || clearingKnown) return;
    setClearingKnown(true);
    try {
      await getApi().ClearKnownHosts();
      setSelectedLines({});
      onKnownHostsChange([]);
      setClearKnownOpen(false);
      onToast('已清空所有主机指纹');
    } catch (ex) {
      onToast(errorMessage(ex));
    } finally {
      setClearingKnown(false);
    }
  };

  return (
    <>
      <div className="pref-section">
        <div className="pref-section-title">会话参数</div>
        <div className="pref-group">
          <div className="pref-row">
            <span className="pref-row-label">默认心跳间隔</span>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
              <CommitInput
                className="input input-sm mono"
                style={{ width: 96, textAlign: 'right' }}
                type="number"
                min={0}
                max={3600}
                value={String(settings.defaultKeepAlive)}
                onCommit={(raw) => {
                  const trimmed = raw.trim();
                  const parsed = trimmed === '' ? settings.defaultKeepAlive : Number(trimmed);
                  const clamped = Number.isFinite(parsed)
                    ? Math.max(0, Math.min(3600, Math.round(parsed)))
                    : settings.defaultKeepAlive;
                  if (clamped !== settings.defaultKeepAlive) {
                    onPatch({ defaultKeepAlive: clamped });
                  }
                  return String(clamped);
                }}
              />
              <span style={{ fontSize: 12, color: 'var(--ink-tertiary)', width: 16 }}>秒</span>
            </div>
          </div>
          <div className="pref-row">
            <span className="pref-row-label">终端历史行数</span>
            <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
              <CommitInput
                className="input input-sm mono"
                style={{ width: 96, textAlign: 'right' }}
                type="number"
                min={500}
                max={100000}
                step={1000}
                value={String(settings.scrollback)}
                onCommit={(raw) => {
                  const trimmed = raw.trim();
                  const parsed = trimmed === '' ? settings.scrollback : Number(trimmed);
                  const clamped = Number.isFinite(parsed)
                    ? Math.max(500, Math.min(100000, Math.round(parsed)))
                    : settings.scrollback;
                  if (clamped !== settings.scrollback) {
                    onPatch({ scrollback: clamped });
                  }
                  return String(clamped);
                }}
              />
              <span style={{ fontSize: 12, color: 'var(--ink-tertiary)', width: 16 }}>行</span>
            </div>
          </div>
          <PrefSwitchRow
            label="网络波动断线后自动重连"
            checked={settings.autoReconnect !== false}
            onToggle={() => onPatch({ autoReconnect: settings.autoReconnect === false })}
          />
          <PrefSwitchRow
            label="终端多行粘贴确认"
            checked={settings.confirmMultilinePaste !== false}
            onToggle={() => onPatch({ confirmMultilinePaste: settings.confirmMultilinePaste === false })}
          />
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
                    onPatch({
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
              <CommitInput
                className="input input-sm mono"
                style={{ flex: 1 }}
                placeholder="代理地址，如 127.0.0.1"
                value={settings.proxyHost || ''}
                onCommit={(raw) => {
                  const next = raw.trim();
                  if (next !== (settings.proxyHost || '')) {
                    onPatch({ proxyHost: next });
                  }
                  return next;
                }}
              />
              <CommitInput
                className="input input-sm mono"
                style={{ width: 84 }}
                type="number"
                min={1}
                max={65535}
                placeholder="端口"
                value={settings.proxyPort ? String(settings.proxyPort) : ''}
                onCommit={(raw) => {
                  const trimmed = raw.trim();
                  if (!trimmed) {
                    if ((settings.proxyPort || 0) !== 0) {
                      onPatch({ proxyPort: 0 });
                    }
                    return '';
                  }
                  const parsed = Number(trimmed);
                  const clamped = Number.isFinite(parsed)
                    ? Math.max(1, Math.min(65535, Math.round(parsed)))
                    : (settings.proxyPort || 0);
                  if (clamped !== (settings.proxyPort || 0)) {
                    onPatch({ proxyPort: clamped });
                  }
                  return clamped ? String(clamped) : '';
                }}
              />
              <CommitInput
                className="input input-sm mono"
                style={{ width: 100 }}
                placeholder="用户名（可选）"
                value={settings.proxyUser || ''}
                onCommit={(raw) => {
                  const next = raw.trim();
                  if (next !== (settings.proxyUser || '')) {
                    onPatch({ proxyUser: next });
                  }
                  return next;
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

      {clearKnownOpen &&
        createPortal(
          <div id="clearKnownHostsDialog" style={{ display: 'contents' }}>
            <ConfirmDialog
              open
              title="清空所有主机指纹"
              description={
                <p style={{ margin: 0, lineHeight: 1.5, fontSize: 13 }}>
                  确定要清空全部 <strong>{knownHosts.length}</strong> 条已信任主机指纹（<span className="mono">known_hosts</span>）？清空后再次连接各主机时需要重新核对并信任指纹。
                </p>
              }
              confirmLabel={clearingKnown ? '清空中…' : '确认清空'}
              cancelLabel="取消"
              danger
              busy={clearingKnown}
              closeAriaLabel="关闭确认窗口"
              onConfirm={() => void clearAllKnown()}
              onCancel={() => setClearKnownOpen(false)}
            />
          </div>,
          document.body,
        )}
    </>
  );
};
