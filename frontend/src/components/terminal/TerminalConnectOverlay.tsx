import React, { useEffect, useRef, useState } from 'react';
import { ArrowRight, Check, Copy, Loader2, Pencil, RotateCw, X } from 'lucide-react';
import type { ConnectStage, Profile, SessionRecord } from '../../types/shell';
import { formatConnectError } from '../../lib/connectError';
import { copyToClipboard } from '../../lib/bridge';
import { formatHostDisplay } from '../../lib/utils';
import { HostIcon } from '../HostIcon';

type MilestoneStage = Exclude<ConnectStage, 'error'>;
type MilestoneState = 'pending' | 'active' | 'done' | 'error';

const MILESTONE_META: Record<
  MilestoneStage,
  { label: string; activeText: string; doneText: string; errorText: string }
> = {
  jump: { label: '跳板机隧道', activeText: '连接中', doneText: '已连通', errorText: '失败' },
  dial: { label: '建立网络连接', activeText: '连接中', doneText: '已连通', errorText: '失败' },
  auth: { label: '指纹校验与认证', activeText: '认证中', doneText: '已通过', errorText: '失败' },
  shell: { label: '启动交互终端', activeText: '启动中', doneText: '已就绪', errorText: '失败' },
};

function buildConnectMilestones(
  session: SessionRecord,
  hasJump: boolean,
): { stage: MilestoneStage; label: string; status: MilestoneState; badge: string }[] {
  const order: MilestoneStage[] = hasJump ? ['jump', 'dial', 'auth', 'shell'] : ['dial', 'auth', 'shell'];
  const recorded = session.connectSteps ?? [];
  const byStage = new Map<MilestoneStage, 'active' | 'done' | 'error'>();
  let lastStageIdx = 0;

  for (const step of recorded) {
    if (step.stage === 'error') continue;
    byStage.set(step.stage, step.status);
    const idx = order.indexOf(step.stage);
    if (idx >= lastStageIdx) lastStageIdx = idx;
  }

  const isFailed = session.state === 'closed';
  let errorIdx = -1;
  if (isFailed) {
    const explicitErrIdx = order.findIndex((st) => byStage.get(st) === 'error');
    errorIdx = explicitErrIdx >= 0 ? explicitErrIdx : lastStageIdx;
  }

  const items = order.map((stage, idx) => {
    const meta = MILESTONE_META[stage];
    let status: MilestoneState;
    if (isFailed) {
      if (idx < errorIdx) status = 'done';
      else if (idx === errorIdx) status = 'error';
      else status = 'pending';
    } else {
      const rec = byStage.get(stage);
      if (rec === 'done' || idx < lastStageIdx) status = 'done';
      else if (idx === lastStageIdx) status = 'active';
      else status = 'pending';
    }
    const badge =
      status === 'done'
        ? meta.doneText
        : status === 'active'
          ? meta.activeText
          : status === 'error'
            ? meta.errorText
            : '等待';
    return { stage, label: meta.label, status, badge };
  });

  return isFailed ? items.slice(0, Math.max(1, errorIdx + 1)) : items;
}

const ConnectElapsedTimer: React.FC<{ startedAt: number }> = React.memo(({ startedAt }) => {
  const [elapsedMs, setElapsedMs] = useState(() => Math.max(0, Date.now() - startedAt));
  useEffect(() => {
    const update = () => setElapsedMs(Math.max(0, Date.now() - startedAt));
    update();
    const id = window.setInterval(update, 100);
    return () => window.clearInterval(id);
  }, [startedAt]);
  return <span className="pane-connect-elapsed mono tabular">{(elapsedMs / 1000).toFixed(1)}s</span>;
});

interface TerminalConnectOverlayProps {
  session: SessionRecord;
  paneDisplayName: string;
  jumpHostName?: string;
  hideHostIp: boolean;
  reconnectLeftSec: number;
  onCancelAutoReconnect?: (sessionId: string) => void;
  onEditProfile?: (profile: Profile) => void;
  onReconnect: () => void;
}

export const TerminalConnectOverlay: React.FC<TerminalConnectOverlayProps> = ({
  session,
  paneDisplayName,
  jumpHostName,
  hideHostIp,
  reconnectLeftSec,
  onCancelAutoReconnect,
  onEditProfile,
  onReconnect,
}) => {
  const fallbackStartRef = useRef(Date.now());
  const [copiedErr, setCopiedErr] = useState(false);

  useEffect(() => {
    if (!copiedErr) return;
    const id = window.setTimeout(() => setCopiedErr(false), 1500);
    return () => window.clearTimeout(id);
  }, [copiedErr]);

  const hasJump = Boolean(
    session.profile.jumpHostId ||
      jumpHostName ||
      session.connectSteps?.some((s) => s.stage === 'jump'),
  );
  const milestones = buildConnectMilestones(session, hasJump);
  const isFailed = session.state === 'closed';
  const errInfo = isFailed ? formatConnectError(session.endMessage || '连接失败') : null;

  return (
    <div className="pane-connect-trace" role="status" aria-live="polite">
      <div className={`pane-connect-card ${isFailed ? 'is-error' : ''}`}>
        <div className="pane-connect-head">
          <HostIcon profile={session.profile} size="md" />
          <div className="pane-connect-ident">
            <div className="pane-connect-title">{paneDisplayName}</div>
            <div className="pane-connect-sub">
              {jumpHostName && (
                <span className="pane-connect-hop">
                  <span>{jumpHostName}</span>
                  <ArrowRight size={10.5} strokeWidth={2} />
                </span>
              )}
              {!hideHostIp ? (
                <span className="pane-connect-target mono">
                  {session.profile.user}@{formatHostDisplay(session.profile.host, session.profile.port)}
                </span>
              ) : (
                <span className="pane-connect-target">
                  {jumpHostName ? '跳板安全会话' : 'SSH 安全会话'}
                </span>
              )}
            </div>
          </div>
          {isFailed ? (
            <span className="pane-connect-pill error">连接失败</span>
          ) : (
            <ConnectElapsedTimer startedAt={session.startedAt || fallbackStartRef.current} />
          )}
        </div>

        <div className="pane-connect-divider" />

        <div className="pane-connect-steps">
          {milestones.map((step, idx) => (
            <div
              key={step.stage}
              className={`pane-connect-step is-${step.status} ${idx === milestones.length - 1 ? 'is-last' : ''}`}
            >
              <span className={`pane-connect-node is-${step.status}`} aria-hidden="true">
                {step.status === 'done' && <Check size={10.5} strokeWidth={2.6} className="pane-step-icon done" />}
                {step.status === 'active' && <Loader2 size={11.5} strokeWidth={2.2} className="pane-step-icon active" />}
                {step.status === 'error' && <X size={10.5} strokeWidth={2.6} className="pane-step-icon error" />}
                {step.status === 'pending' && <span className="pane-step-dot" />}
              </span>
              <span className="pane-connect-step-label">{step.label}</span>
              <span className={`pane-connect-step-badge is-${step.status}`}>{step.badge}</span>
            </div>
          ))}
        </div>

        {errInfo && (
          <>
            <div className="pane-connect-error">
              <div className="pane-connect-error-row">
                <div className="pane-connect-error-title">{errInfo.title}</div>
                {errInfo.detail && (
                  <button
                    type="button"
                    className="pane-connect-copy"
                    title={copiedErr ? '已复制错误详情' : '复制错误详情'}
                    aria-label="复制错误详情"
                    onClick={() => {
                      void copyToClipboard(errInfo.detail || errInfo.title);
                      setCopiedErr(true);
                    }}
                  >
                    {copiedErr ? <Check size={12} /> : <Copy size={12} />}
                  </button>
                )}
              </div>
              {errInfo.detail && <div className="pane-connect-raw mono">{errInfo.detail}</div>}
            </div>
            <div className="pane-connect-actions">
              {session.reconnectAt && reconnectLeftSec > 0 && onCancelAutoReconnect && (
                <button
                  type="button"
                  className="btn btn-sm tabular"
                  onClick={() => onCancelAutoReconnect(session.id)}
                >
                  取消自动重连 ({reconnectLeftSec}s)
                </button>
              )}
              {errInfo.canEditProfile && onEditProfile && session.profile.id && (
                <button type="button" className="btn btn-sm" onClick={() => onEditProfile(session.profile)}>
                  <Pencil size={12.5} />
                  编辑配置
                </button>
              )}
              <button
                type="button"
                className="btn btn-primary btn-sm"
                onClick={onReconnect}
              >
                <RotateCw size={12.5} />
                {session.reconnectAt ? '立即重连' : '重新连接'}
              </button>
            </div>
          </>
        )}
      </div>
    </div>
  );
};
