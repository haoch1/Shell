import React, { useCallback, useEffect, useRef, useState } from 'react';
import { ArrowLeftRight, Copy, ExternalLink, Pencil, Plus, Trash2, X } from 'lucide-react';
import type { Profile, SessionRecord, TunnelMode, TunnelRule, TunnelStatus } from '../types/shell';
import { copyToClipboard, errorMessage, getApi, openExternalURL } from '../lib/bridge';
import { formatBytes, randomId } from '../lib/utils';
import { Checkbox } from './ui/Checkbox';

interface TunnelsDrawerProps {
  session: SessionRecord;
  profile?: Profile;
  onClose: () => void;
  onSaveProfileTunnels: (profile: Profile, tunnels: TunnelRule[]) => Promise<void>;
  onTunnelsChanged: (count: number) => void;
  onToast: (msg: string) => void;
}

const DEFAULT_FORM = {
  name: '',
  mode: 'local' as TunnelMode,
  bindHost: '127.0.0.1',
  bindPort: '8080',
  targetHost: '127.0.0.1',
  targetPort: '3000',
  autoStart: false,
};

function tunnelListEqual(a: TunnelStatus[], b: TunnelStatus[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i];
    const y = b[i];
    if (
      x.id !== y.id ||
      x.name !== y.name ||
      x.mode !== y.mode ||
      x.bindHost !== y.bindHost ||
      x.bindPort !== y.bindPort ||
      x.targetHost !== y.targetHost ||
      x.targetPort !== y.targetPort ||
      x.active !== y.active ||
      x.connections !== y.connections ||
      x.bytesIn !== y.bytesIn ||
      x.bytesOut !== y.bytesOut ||
      x.error !== y.error
    ) {
      return false;
    }
  }
  return true;
}

export const TunnelsDrawer: React.FC<TunnelsDrawerProps> = ({
  session,
  profile,
  onClose,
  onSaveProfileTunnels,
  onTunnelsChanged,
  onToast,
}) => {
  const [live, setLive] = useState<TunnelStatus[]>([]);
  const [adding, setAdding] = useState(false);
  const [editingRuleId, setEditingRuleId] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [togglingId, setTogglingId] = useState<string | null>(null);
  const [err, setErr] = useState('');
  const [form, setForm] = useState<{
    name: string;
    mode: TunnelMode;
    bindHost: string;
    bindPort: string;
    targetHost: string;
    targetPort: string;
    autoStart: boolean;
  }>(DEFAULT_FORM);

  const onTunnelsChangedRef = useRef(onTunnelsChanged);
  onTunnelsChangedRef.current = onTunnelsChanged;
  const lastActiveCountRef = useRef<number>(-1);

  const refresh = useCallback(async (isCanceled?: () => boolean) => {
    try {
      const list = (await getApi().ListTunnels(session.id)) || [];
      if (isCanceled?.()) return;
      setLive((prev) => (tunnelListEqual(prev, list) ? prev : list));
      const activeCount = list.filter((t) => t.active).length;
      if (activeCount !== lastActiveCountRef.current) {
        lastActiveCountRef.current = activeCount;
        onTunnelsChangedRef.current(activeCount);
      }
    } catch {
      if (!isCanceled?.()) {
        setLive((prev) => (prev.length === 0 ? prev : []));
      }
    }
  }, [session.id]);

  useEffect(() => {
    let canceled = false;
    const isCanceled = () => canceled;
    void refresh(isCanceled);
    const id = window.setInterval(() => {
      if (!document.hidden) {
        void refresh(isCanceled);
      }
    }, 2500);
    const onVisibilityChange = () => {
      if (!document.hidden) {
        void refresh(isCanceled);
      }
    };
    document.addEventListener('visibilitychange', onVisibilityChange);
    return () => {
      canceled = true;
      window.clearInterval(id);
      document.removeEventListener('visibilitychange', onVisibilityChange);
    };
  }, [refresh]);

  const savedRules = profile?.tunnels ?? [];
  const mergedIds = new Set<string>([...savedRules.map((r) => r.id), ...live.map((l) => l.id)]);
  const items = [...mergedIds].map((id) => {
    const saved = savedRules.find((r) => r.id === id);
    const active = live.find((l) => l.id === id);
    return {
      rule: saved ?? active!,
      status: active,
      isSaved: Boolean(saved),
    };
  });

  const closeForm = () => {
    setAdding(false);
    setEditingRuleId(null);
    setErr('');
  };

  const openCreateForm = () => {
    if (adding && !editingRuleId) {
      closeForm();
      return;
    }
    setEditingRuleId(null);
    setForm(DEFAULT_FORM);
    setErr('');
    setAdding(true);
  };

  const startEditRule = (rule: TunnelRule) => {
    setEditingRuleId(rule.id);
    setForm({
      name: rule.name,
      mode: rule.mode,
      bindHost: rule.bindHost || '127.0.0.1',
      bindPort: String(rule.bindPort),
      targetHost: rule.targetHost || '127.0.0.1',
      targetPort: String(rule.targetPort || 3000),
      autoStart: Boolean(rule.autoStart),
    });
    setErr('');
    setAdding(true);
  };

  const toggleRule = async (rule: TunnelRule, currentlyActive: boolean) => {
    if (togglingId) return;
    setTogglingId(rule.id);
    setErr('');
    try {
      if (currentlyActive) {
        await getApi().StopTunnel(session.id, rule.id);
        onToast(`已停止转发「${rule.name}」`);
      } else {
        await getApi().StartTunnel(session.id, rule);
        onToast(`已启动转发「${rule.name}」`);
      }
      await refresh();
    } catch (e) {
      setErr(errorMessage(e));
    } finally {
      setTogglingId(null);
    }
  };

  const createRule = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setErr('');
    const bp = Number(form.bindPort);
    const tp = form.mode === 'dynamic' ? 0 : Number(form.targetPort);
    if (!Number.isInteger(bp) || bp < 1 || bp > 65535) {
      setErr('请输入有效的监听端口 (1-65535)');
      return;
    }
    if (form.mode !== 'dynamic' && (!Number.isInteger(tp) || tp < 1 || tp > 65535)) {
      setErr('请输入有效的目标端口 (1-65535)');
      return;
    }
    const targetHost = form.mode === 'dynamic' ? '' : form.targetHost.trim() || '127.0.0.1';
    const rule: TunnelRule = {
      id: editingRuleId ?? randomId(),
      name:
        form.name.trim() ||
        (form.mode === 'dynamic'
          ? `SOCKS5 :${bp}`
          : `${form.mode === 'local' ? 'L' : 'R'} :${bp} -> ${targetHost}:${tp}`),
      mode: form.mode,
      bindHost: form.bindHost.trim() || '127.0.0.1',
      bindPort: bp,
      targetHost,
      targetPort: tp,
      autoStart: form.autoStart,
    };
    setBusy(true);
    try {
      if (editingRuleId) {
        const wasActive = live.some((l) => l.id === editingRuleId && l.active);
        if (wasActive) {
          await getApi().StopTunnel(session.id, editingRuleId).catch(() => {});
          await getApi().StartTunnel(session.id, rule);
        }
        if (profile?.id) {
          const exists = savedRules.some((r) => r.id === editingRuleId);
          const nextSaved = exists
            ? savedRules.map((r) => (r.id === editingRuleId ? rule : r))
            : [...savedRules, rule];
          await onSaveProfileTunnels(profile, nextSaved);
        }
        setAdding(false);
        setEditingRuleId(null);
        setForm(DEFAULT_FORM);
        onToast(`已更新转发「${rule.name}」`);
        await refresh();
      } else {
        await getApi().StartTunnel(session.id, rule);
        if (profile?.id) {
          await onSaveProfileTunnels(profile, [...savedRules, rule]);
        }
        setAdding(false);
        setForm({ ...form, name: '' });
        onToast(`已启动转发「${rule.name}」`);
        await refresh();
      }
    } catch (ex) {
      setErr(errorMessage(ex));
    } finally {
      setBusy(false);
    }
  };

  const removeRule = async (rule: TunnelRule) => {
    if (togglingId) return;
    setTogglingId(rule.id);
    try {
      await getApi().StopTunnel(session.id, rule.id).catch(() => {});
      if (profile?.id) {
        await onSaveProfileTunnels(
          profile,
          savedRules.filter((r) => r.id !== rule.id),
        );
      }
      if (editingRuleId === rule.id) {
        closeForm();
      }
      onToast(`已删除转发「${rule.name}」`);
      await refresh();
    } catch (e) {
      setErr(errorMessage(e));
    } finally {
      setTogglingId(null);
    }
  };

  return (
    <section className="right-drawer" aria-label="端口转发管理">
      <div className="drawer-header">
        <div className="drawer-title">
          <ArrowLeftRight size={15} strokeWidth={1.8} />
          <span>端口转发隧道</span>
        </div>
        <div style={{ display: 'flex', gap: 2 }}>
          <button
            type="button"
            className={`icon-btn ${adding && !editingRuleId ? 'active' : ''}`}
            title="新建转发规则"
            aria-label="新建转发规则"
            aria-expanded={adding && !editingRuleId}
            onClick={openCreateForm}
          >
            <Plus size={15} />
          </button>
          <button type="button" className="icon-btn" title="关闭" aria-label="关闭" onClick={onClose}>
            <X size={14} />
          </button>
        </div>
      </div>

      <div className="drawer-body">
        <div className="card-list">
          {err && <p className="error-text">{err}</p>}

          {adding && (
            <form
              className="soft-card"
              onSubmit={createRule}
              onKeyDown={(e) => {
                if (e.key === 'Escape' && !busy) {
                  e.preventDefault();
                  e.stopPropagation();
                  closeForm();
                }
              }}
            >
              {editingRuleId && (
                <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--ink-primary)' }}>
                  编辑转发规则
                </div>
              )}
              <div className="segmented">
                {(['local', 'remote', 'dynamic'] as TunnelMode[]).map((m) => (
                  <button
                    key={m}
                    type="button"
                    className={form.mode === m ? 'active' : ''}
                    onClick={() => setForm({ ...form, mode: m })}
                  >
                    {m === 'local' ? '本地 -L' : m === 'remote' ? '远端 -R' : 'SOCKS5 -D'}
                  </button>
                ))}
              </div>

              <div className="field-group">
                <label className="field-label">名称</label>
                <input
                  className="input input-sm"
                  placeholder="MySQL / 内网代理"
                  value={form.name}
                  onChange={(e) => setForm({ ...form, name: e.target.value })}
                />
              </div>

              <div className="field-row">
                <div className="field-group grow">
                  <label className="field-label">监听地址</label>
                  <input
                    className="input input-sm mono"
                    value={form.bindHost}
                    onChange={(e) => setForm({ ...form, bindHost: e.target.value })}
                  />
                </div>
                <div className="field-group" style={{ width: 92 }}>
                  <label className="field-label">监听端口</label>
                  <input
                    className="input input-sm mono"
                    value={form.bindPort}
                    onChange={(e) => setForm({ ...form, bindPort: e.target.value })}
                  />
                </div>
              </div>

              {form.mode !== 'dynamic' && (
                <div className="field-row">
                  <div className="field-group grow">
                    <label className="field-label">目标主机</label>
                    <input
                      className="input input-sm mono"
                      value={form.targetHost}
                      onChange={(e) => setForm({ ...form, targetHost: e.target.value })}
                    />
                  </div>
                  <div className="field-group" style={{ width: 92 }}>
                    <label className="field-label">目标端口</label>
                    <input
                      className="input input-sm mono"
                      value={form.targetPort}
                      onChange={(e) => setForm({ ...form, targetPort: e.target.value })}
                    />
                  </div>
                </div>
              )}

              {profile?.id && (
                <label style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 12.5, cursor: 'pointer' }}>
                  <Checkbox
                    checked={form.autoStart}
                    onChange={(e) => setForm({ ...form, autoStart: e.target.checked })}
                  />
                  <span>连接此主机时自动开启</span>
                </label>
              )}

              <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 6 }}>
                <button type="button" className="btn btn-sm" disabled={busy} onClick={closeForm}>
                  取消
                </button>
                <button type="submit" className="btn btn-primary btn-sm" disabled={busy}>
                  {busy ? '处理中…' : editingRuleId ? '保存更改' : '保存并启动'}
                </button>
              </div>
            </form>
          )}

          {items.length === 0 && !adding && (
            <div className="drawer-empty">
              <span className="drawer-empty-icon" aria-hidden="true">
                <ArrowLeftRight size={17} strokeWidth={1.6} />
              </span>
              <span className="drawer-empty-title">暂无端口转发规则</span>
              <span className="drawer-empty-sub">支持本地 -L、远端 -R 与 SOCKS5 -D 动态代理</span>
              <button type="button" className="btn btn-sm" onClick={openCreateForm} style={{ marginTop: 4 }}>
                <Plus size={13} />
                新建转发规则
              </button>
            </div>
          )}

          {items.map(({ rule, status, isSaved }) => {
            const active = Boolean(status?.active);
            const endpoint = `${rule.bindHost}:${rule.bindPort}`;
            const listenHostForBrowser =
              !rule.bindHost || rule.bindHost === '0.0.0.0' || rule.bindHost === '::'
                ? '127.0.0.1'
                : rule.bindHost.includes(':') && !rule.bindHost.startsWith('[')
                  ? `[${rule.bindHost}]`
                  : rule.bindHost;
            const browserListenAddr = `${listenHostForBrowser}:${rule.bindPort}`;
            const isRowBusy = togglingId === rule.id;
            return (
              <div key={rule.id} className="soft-card">
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 7, minWidth: 0 }}>
                    <span className={`tab-dot ${active ? 'connected' : 'closed'}`} />
                    <span style={{ fontWeight: 600, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {rule.name}
                    </span>
                    <span className="pill-badge neutral">
                      {rule.mode === 'local' ? '-L' : rule.mode === 'remote' ? '-R' : '-D'}
                    </span>
                  </div>
                  <button
                    type="button"
                    role="switch"
                    aria-checked={active}
                    disabled={isRowBusy || busy}
                    className="apple-switch"
                    onClick={() => void toggleRule(rule, active)}
                  />
                </div>

                <div className="mono" style={{ fontSize: 11.5, color: 'var(--ink-secondary)' }}>
                  {rule.mode === 'dynamic'
                    ? `SOCKS5 ${endpoint}`
                    : rule.mode === 'remote'
                      ? `远端 ${endpoint} → 本地 ${rule.targetHost}:${rule.targetPort}`
                      : `本地 ${endpoint} → 远端 ${rule.targetHost}:${rule.targetPort}`}
                </div>

                {status?.error && (
                  <div className="tunnel-error-text" role="alert">
                    {status.error}
                  </div>
                )}

                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 8,
                    fontSize: 11,
                    color: 'var(--ink-tertiary)',
                  }}
                >
                  {status ? (
                    <span className="mono">
                      连接 {status.connections} · ↑{formatBytes(status.bytesOut)} ↓{formatBytes(status.bytesIn)}
                    </span>
                  ) : (
                    <span>{rule.autoStart ? '连接时自动开启' : '未启动'}</span>
                  )}
                  <div style={{ display: 'flex', gap: 2 }}>
                    {active && rule.mode === 'local' && (
                      <button
                        type="button"
                        className="host-action-btn"
                        title="在浏览器打开"
                        aria-label="在浏览器打开"
                        onClick={() => openExternalURL(`http://${browserListenAddr}`)}
                      >
                        <ExternalLink size={12} />
                      </button>
                    )}
                    <button
                      type="button"
                      className="host-action-btn"
                      title="复制监听地址"
                      aria-label="复制监听地址"
                      onClick={() => {
                        void copyToClipboard(endpoint);
                        onToast(`已复制 ${endpoint}`);
                      }}
                    >
                      <Copy size={12} />
                    </button>
                    {isSaved && (
                      <button
                        type="button"
                        className="host-action-btn"
                        title="编辑规则"
                        aria-label="编辑规则"
                        disabled={busy || isRowBusy}
                        onClick={() => startEditRule(rule)}
                      >
                        <Pencil size={12} />
                      </button>
                    )}
                    <button
                      type="button"
                      className="host-action-btn danger"
                      title="删除规则"
                      aria-label="删除规则"
                      disabled={isRowBusy || busy}
                      onClick={() => void removeRule(rule)}
                    >
                      <Trash2 size={12} />
                    </button>
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </section>
  );
};
