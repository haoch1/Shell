import React, { useCallback, useEffect, useState } from 'react';
import { Activity, Bot, Cpu, HardDrive, MemoryStick, Network } from 'lucide-react';
import type { AgentStatusView, SessionRecord } from '../types/shell';
import { formatBytes, formatDuration, formatHostDisplay, resolveHostDisplayName } from '../lib/utils';
import { useDismissibleLayer } from '../hooks/useDismissibleLayer';
import { useSessionTelemetry } from '../lib/runtimeStores';

interface StatusBarProps {
  session?: SessionRecord;
  jumpHostName?: string;
  showTelemetry: boolean;
  hideHostIp?: boolean;
  activeTunnelsCount: number;
  agentStatus?: AgentStatusView | null;
  onOpenTunnels: () => void;
  onOpenAgentSettings: () => void;
  onOpenSftpAtDir?: (dir: string) => void;
  onProbeSession?: (sessionId: string) => void;
}

export const StatusBar: React.FC<StatusBarProps> = React.memo(({
  session,
  jumpHostName,
  showTelemetry,
  hideHostIp = false,
  activeTunnelsCount,
  agentStatus,
  onOpenTunnels,
  onOpenAgentSettings,
  onOpenSftpAtDir,
  onProbeSession,
}) => {
  const [showPopover, setShowPopover] = useState(false);
  const { stats, netRate, latencyMs: storeLatencyMs } = useSessionTelemetry(session?.id);

  useEffect(() => {
    if (!session || session.state !== 'connected' || !showTelemetry) {
      setShowPopover(false);
    }
  }, [session?.id, session?.state, showTelemetry]);

  const dismissPopover = useCallback(() => setShowPopover(false), []);
  useDismissibleLayer(showPopover, dismissPopover, {
    closeOnResize: false,
    closeOnOutsideClick: false,
    capture: false,
  });

  if (!session) {
    return null;
  }

  const isLocal = session.kind === 'local';
  if (isLocal) {
    const shellName = session.localShell?.name || session.profile.name || '本地终端';
    const cwd = session.dir && session.dir !== '.' ? session.dir : '';
    const isWSL = session.localShell?.category === 'wsl';
    return (
      <footer className="statusbar">
        <div className="statusbar-left">
          <span className="status-chip" title={shellName}>
            <span className={`tab-dot ${session.state}`} />
            <span className="status-host-text">{shellName}</span>
          </span>
          {cwd && (
            <>
              <span className="status-sep" aria-hidden="true" />
              <span className="status-chip status-cwd mono" title={cwd}>
                {cwd}
              </span>
            </>
          )}
          {agentStatus?.running && (
            <>
              <span className="status-sep" aria-hidden="true" />
              <button
                type="button"
                className="telemetry-trigger"
                style={{ color: 'var(--accent-text)', gap: 4 }}
                onClick={onOpenAgentSettings}
                title="本地 MCP Agent 服务运行中，点击管理权限与执行方式"
              >
                <Bot size={12} />
                <span>MCP :{agentStatus.port}</span>
              </button>
            </>
          )}
        </div>

        <div className="statusbar-right">
          <span className="pill-badge neutral status-local-badge">
            {isWSL ? 'WSL' : '本机终端'}
          </span>
          <span className="status-sep" aria-hidden="true" />
          <span className="status-chip mono tabular status-dims">
            {session.cols} × {session.rows}
          </span>
        </div>
      </footer>
    );
  }

  const memPct = stats && stats.memTotalMB > 0 ? Math.round((stats.memUsedMB / stats.memTotalMB) * 100) : 0;
  const swapTotalMB = stats?.swapTotalMB ?? 0;
  const swapUsedMB = stats?.swapUsedMB ?? 0;
  const swapPct = swapTotalMB > 0 ? Math.min(100, Math.max(0, Math.round((swapUsedMB / swapTotalMB) * 100))) : 0;
  const latency = storeLatencyMs ?? session.latencyMs ?? stats?.latencyMs;
  const clampPct = (pct: number) => Math.min(100, Math.max(0, pct));

  const barTone = (pct: number) => (pct >= 85 ? 'high' : pct >= 65 ? 'warn' : '');
  const metricColor = (pct: number): string | undefined =>
    pct >= 85 ? 'var(--red)' : pct >= 70 ? 'var(--orange)' : undefined;
  const latencyColor = (ms: number): string | undefined =>
    ms >= 600 ? 'var(--red)' : ms >= 250 ? 'var(--orange)' : undefined;
  const latencyTone = (ms: number): string =>
    ms >= 600 ? 'is-bad' : ms >= 250 ? 'is-warn' : 'is-good';
  const displayName = resolveHostDisplayName(session.profile, hideHostIp);

  const rawHostname = (stats?.hostname ?? '').trim();
  const hasRealHostname = Boolean(rawHostname) && !/^localhost(\.localdomain)?$/i.test(rawHostname);
  const popoverTitle = displayName;
  const popoverTitleTooltip =
    !hideHostIp && hasRealHostname && rawHostname !== displayName
      ? `${displayName} (${rawHostname})`
      : displayName;

  const osLabel = (stats?.os || 'Linux').trim();
  const rawKernel = (stats?.kernel || '').trim();
  const cleanKernel = /linux/i.test(osLabel) ? rawKernel.replace(/^linux\s+/i, '') : rawKernel;
  const osSubtitle = cleanKernel ? `${osLabel} · ${cleanKernel}` : osLabel;
  const effectiveLatency = latency ?? stats?.latencyMs ?? 0;
  const sshCwd = (session.termCwd || session.dir || '').trim();
  const showSshCwd = Boolean(sshCwd && sshCwd !== '.');

  return (
    <footer className="statusbar">
      <div className="statusbar-left">
        <span
          className="status-chip"
          title={
            hideHostIp
              ? displayName
              : `${session.profile.user}@${session.profile.host}:${session.profile.port}`
          }
        >
          <span className={`tab-dot ${session.state}`} />
          <span
            className={`status-host-text ${hideHostIp ? '' : 'mono'}`}
            data-ip-hidden={hideHostIp ? 'true' : undefined}
          >
            {hideHostIp
              ? displayName
              : `${session.profile.user}@${formatHostDisplay(session.profile.host, session.profile.port)}`}
          </span>
        </span>
        {jumpHostName && (
          <span className="pill-badge neutral" style={{ fontSize: 11, height: 18, lineHeight: 1 }}>
            via {jumpHostName}
          </span>
        )}
        {showSshCwd && (
          <>
            <span className="status-sep" aria-hidden="true" />
            {onOpenSftpAtDir && session.state === 'connected' ? (
              <button
                type="button"
                className="telemetry-trigger status-cwd-btn mono"
                onClick={() => onOpenSftpAtDir(sshCwd)}
                title={`${sshCwd} · 点击在 SFTP 中打开此目录`}
                aria-label={`在 SFTP 中打开目录 ${sshCwd}`}
              >
                <span>{sshCwd}</span>
              </button>
            ) : (
              <span className="status-chip status-cwd mono" title={sshCwd}>
                {sshCwd}
              </span>
            )}
          </>
        )}
        {latency !== undefined && session.state === 'connected' && (
          <>
            <span className="status-sep" aria-hidden="true" />
            <button
              type="button"
              className="telemetry-trigger status-latency-btn mono tabular"
              style={{ color: latencyColor(latency) }}
              onClick={() => onProbeSession?.(session.id)}
              title="点击立即探测连接延迟"
              aria-label={`当前延迟 ${latency} 毫秒，点击立即探测连接延迟`}
            >
              <span className={`status-latency-dot ${latencyTone(latency)}`} aria-hidden="true" />
              <span>{latency} ms</span>
            </button>
          </>
        )}
        {activeTunnelsCount > 0 && (
          <>
            <span className="status-sep" aria-hidden="true" />
            <button
              type="button"
              className="telemetry-trigger"
              style={{ color: 'var(--green)' }}
              onClick={onOpenTunnels}
            >
              {activeTunnelsCount} 转发
            </button>
          </>
        )}
        {agentStatus?.running && (
          <>
            <span className="status-sep" aria-hidden="true" />
            <button
              type="button"
              className="telemetry-trigger"
              style={{ color: 'var(--accent-text)', gap: 4 }}
              onClick={onOpenAgentSettings}
              title="本地 MCP Agent 服务运行中，点击管理权限与执行方式"
            >
              <Bot size={12} />
              <span>MCP :{agentStatus.port}</span>
            </button>
          </>
        )}
      </div>

      <div className="statusbar-right">
        {showTelemetry && session.state === 'connected' && stats && (
          <button
            type="button"
            className={`telemetry-trigger${showPopover ? ' active' : ''}`}
            onClick={() => setShowPopover((v) => !v)}
            aria-expanded={showPopover}
            title="查看实时服务器监控详情"
          >
            <span className="telemetry-stat">
              <span className="telemetry-k">CPU</span>
              <span className="telemetry-v" style={{ color: metricColor(stats.cpuPercent) }}>
                {stats.cpuPercent.toFixed(0)}%
              </span>
            </span>
            <span className="telemetry-stat">
              <span className="telemetry-k">MEM</span>
              <span className="telemetry-v" style={{ color: metricColor(memPct) }}>
                {memPct}%
              </span>
            </span>
            <span className="telemetry-stat">
              <span className="telemetry-k">DISK</span>
              <span className="telemetry-v" style={{ color: metricColor(stats.diskPercent) }}>
                {stats.diskPercent}%
              </span>
            </span>
            {netRate && (
              <>
                <span className="telemetry-sep" aria-hidden="true" />
                <span className="telemetry-net">
                  ↓{formatBytes(netRate.rxPerSec)}/s ↑{formatBytes(netRate.txPerSec)}/s
                </span>
              </>
            )}
          </button>
        )}
        {session.cols > 0 && session.rows > 0 && (
          <>
            {showTelemetry && session.state === 'connected' && stats && (
              <span className="status-sep" aria-hidden="true" />
            )}
            <span className="status-chip mono tabular status-dims">
              {session.cols} × {session.rows}
            </span>
          </>
        )}
      </div>

      {showTelemetry && showPopover && stats && (
        <>
          <div style={{ position: 'fixed', inset: 0, zIndex: 29 }} onClick={() => setShowPopover(false)} />
          <div className="telemetry-popover">
            <div className="telemetry-head">
              <div className="telemetry-head-top">
                <div className="telemetry-title" title={popoverTitleTooltip}>
                  {popoverTitle}
                </div>
                <span className="pill-badge safe">在线</span>
              </div>
              <div className="telemetry-os" title={osSubtitle}>
                {osSubtitle}
              </div>
            </div>

            <div className="telemetry-kpi-grid">
              <div className="telemetry-kpi-cell">
                <span className="telemetry-kpi-label">运行时间</span>
                <span className="telemetry-kpi-val">{formatDuration(stats.uptimeSec)}</span>
              </div>
              <div className="telemetry-kpi-cell">
                <span className="telemetry-kpi-label">进程数</span>
                <span className="telemetry-kpi-val">
                  {(stats.processes ?? 0) > 0 ? String(stats.processes) : '—'}
                </span>
              </div>
              <div className="telemetry-kpi-cell">
                <span className="telemetry-kpi-label">往返延迟</span>
                <span className="telemetry-kpi-val" style={{ color: latencyColor(effectiveLatency) }}>
                  {effectiveLatency} ms
                </span>
              </div>
            </div>

            <div className="telemetry-gauges">
              <div className="telemetry-gauge">
                <div className="telemetry-gauge-head">
                  <span className="telemetry-gauge-label">
                    <Cpu size={12} />
                    <span>CPU ({stats.cpuCores} 核)</span>
                  </span>
                  <span className="telemetry-gauge-val">{stats.cpuPercent.toFixed(1)}%</span>
                </div>
                <div className="metric-bar-track">
                  <div
                    className={`metric-bar-fill ${barTone(stats.cpuPercent)}`}
                    style={{ transform: `scaleX(${clampPct(stats.cpuPercent) / 100})` }}
                  />
                </div>
              </div>

              <div className="telemetry-gauge">
                <div className="telemetry-gauge-head">
                  <span className="telemetry-gauge-label">
                    <MemoryStick size={12} />
                    <span>内存</span>
                  </span>
                  <span className="telemetry-gauge-val">
                    {(stats.memUsedMB / 1024).toFixed(1)} / {(stats.memTotalMB / 1024).toFixed(1)} GB ({memPct}%)
                  </span>
                </div>
                <div className="metric-bar-track">
                  <div
                    className={`metric-bar-fill ${barTone(memPct)}`}
                    style={{ transform: `scaleX(${clampPct(memPct) / 100})` }}
                  />
                </div>
              </div>

              {swapTotalMB > 0 && (
                <div className="telemetry-gauge">
                  <div className="telemetry-gauge-head">
                    <span className="telemetry-gauge-label">
                      <MemoryStick size={12} />
                      <span>Swap</span>
                    </span>
                    <span className="telemetry-gauge-val">
                      {(swapUsedMB / 1024).toFixed(1)} / {(swapTotalMB / 1024).toFixed(1)} GB ({swapPct}%)
                    </span>
                  </div>
                  <div className="metric-bar-track">
                    <div
                      className={`metric-bar-fill ${barTone(swapPct)}`}
                      style={{ transform: `scaleX(${clampPct(swapPct) / 100})` }}
                    />
                  </div>
                </div>
              )}

              <div className="telemetry-gauge">
                <div className="telemetry-gauge-head">
                  <span className="telemetry-gauge-label">
                    <HardDrive size={12} />
                    <span>根分区 /</span>
                  </span>
                  <span className="telemetry-gauge-val">
                    {stats.diskUsedGB.toFixed(1)} / {stats.diskTotalGB.toFixed(1)} GB ({stats.diskPercent}%)
                  </span>
                </div>
                <div className="metric-bar-track">
                  <div
                    className={`metric-bar-fill ${barTone(stats.diskPercent)}`}
                    style={{ transform: `scaleX(${clampPct(stats.diskPercent) / 100})` }}
                  />
                </div>
              </div>
            </div>

            <div className="telemetry-foot">
              <div className="telemetry-foot-row">
                <span className="telemetry-foot-label">
                  <Activity size={12} />
                  <span>系统负载 (1/5/15m)</span>
                </span>
                <span className="telemetry-foot-val">
                  {stats.load1 || '-'} / {stats.load5 || '-'} / {stats.load15 || '-'}
                </span>
              </div>
              <div className="telemetry-foot-row">
                <span className="telemetry-foot-label">
                  <Network size={12} />
                  <span>累计流量</span>
                </span>
                <span className="telemetry-foot-val">
                  ↓ {formatBytes(stats.netRxBytes)} · ↑ {formatBytes(stats.netTxBytes)}
                </span>
              </div>
            </div>
          </div>
        </>
      )}
    </footer>
  );
});
