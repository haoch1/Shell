import React, { useEffect, useMemo, useState } from 'react';
import { AlertTriangle, Bot, Check, Copy, ShieldAlert, ShieldCheck, X } from 'lucide-react';
import type { AgentApprovalRequest, CommandSegment } from '../types/shell';
import { copyToClipboard } from '../lib/bridge';
import '../styles/modals.css';

interface AgentApprovalDialogProps {
  request: AgentApprovalRequest;
  onResolve: (decision: 'allow_once' | 'allow_session' | 'deny') => void;
}

interface GroupedSegment {
  key: string;
  label: string;
  risk: CommandSegment['risk'];
  tooltip: string;
  count: number;
}

const MAX_COLLAPSED_BADGES = 24;

function groupSegments(segments?: CommandSegment[]): GroupedSegment[] {
  if (!segments || segments.length === 0) return [];
  const map = new Map<string, GroupedSegment>();
  for (const seg of segments) {
    const base = `${seg.wrapped ? 'sudo ' : ''}${seg.program || seg.raw}${seg.hasRedir ? ' >file' : ''}`.trim();
    const label = base.length > 48 ? `${base.slice(0, 47)}…` : base;
    const key = `${seg.risk}|${label}`;
    const existing = map.get(key);
    if (existing) {
      existing.count += 1;
    } else {
      map.set(key, {
        key,
        label,
        risk: seg.risk,
        tooltip: seg.reason ? `${seg.reason}\n${seg.raw}` : seg.raw,
        count: 1,
      });
    }
  }
  const rank: Record<CommandSegment['risk'], number> = { danger: 0, caution: 1, safe: 2 };
  return [...map.values()].sort((a, b) => rank[a.risk] - rank[b.risk]);
}

export const AgentApprovalDialog: React.FC<AgentApprovalDialogProps> = ({ request, onResolve }) => {
  const [copied, setCopied] = useState(false);
  const [showAllSegments, setShowAllSegments] = useState(false);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        onResolve('deny');
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [onResolve]);

  const isDanger = request.risk === 'danger';
  const sourceLabel =
    request.source === 'mcp'
      ? `外部 MCP Agent · ${request.clientName}`
      : request.source === 'http'
        ? `外部 HTTP Agent · ${request.clientName}`
        : 'MCP Agent';

  const summaryLines = useMemo(() => {
    const normalized = (request.summary || '').replace(/\r\n/g, '\n');
    if (!normalized) return 0;
    return normalized.split('\n').length;
  }, [request.summary]);

  const groupedSegments = useMemo(() => groupSegments(request.segments), [request.segments]);
  const visibleSegments = showAllSegments
    ? groupedSegments
    : groupedSegments.slice(0, MAX_COLLAPSED_BADGES);
  const hiddenCount = Math.max(0, groupedSegments.length - visibleSegments.length);

  const handleCopy = () => {
    void copyToClipboard(request.summary || '').then((ok) => {
      if (!ok) return;
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    });
  };

  return (
    <div id="agentApprovalDialog" className="modal-backdrop">
      <div className="modal-sheet approval-modal-sheet" role="dialog" aria-modal="true" style={{ maxWidth: 580 }}>
        <div className="modal-header">
          <div style={{ display: 'flex', alignItems: 'center', gap: 9 }}>
            {isDanger ? (
              <ShieldAlert size={18} style={{ color: 'var(--red)' }} />
            ) : (
              <AlertTriangle size={18} style={{ color: 'var(--orange)' }} />
            )}
            <h2>{isDanger ? '高危操作审批' : 'Agent 操作确认'}</h2>
          </div>
          <span className={`pill-badge ${isDanger ? 'danger' : 'caution'}`}>
            {isDanger ? '高危' : '需确认'}
          </span>
        </div>

        <div className="modal-body approval-modal-body">
          <div className="approval-meta-row">
            <span className="approval-source">
              <Bot size={13} style={{ flexShrink: 0 }} />
              <span>{sourceLabel}</span>
            </span>
            <span className="mono approval-target">
              {request.host || '未指定主机'} · {request.tool}
            </span>
          </div>

          <div className="approval-cmd-section">
            <div className="approval-cmd-head">
              <span className="approval-cmd-title">
                待执行内容{summaryLines > 1 ? `（${summaryLines} 行）` : ''}
              </span>
              <button
                type="button"
                className="btn-ghost approval-copy-btn"
                onClick={handleCopy}
                title="复制完整命令"
              >
                {copied ? <Check size={12} /> : <Copy size={12} />}
                <span>{copied ? '已复制' : '复制'}</span>
              </button>
            </div>
            <pre id="agentApprovalCommand" className="code-block approval-cmd-block">
              {request.summary}
            </pre>
          </div>

          <div className="approval-reason">
            <b>拦截原因：</b>
            {request.reason}
          </div>

          {groupedSegments.length > 0 && (
            <div className="soft-card approval-audit-card">
              <div className="approval-audit-head">
                <span>
                  命令语法拆分审计 ({request.segments?.length ?? groupedSegments.length} 个子命令)
                </span>
                {groupedSegments.length > MAX_COLLAPSED_BADGES && (
                  <button
                    type="button"
                    className="btn-ghost approval-toggle-btn"
                    onClick={() => setShowAllSegments((v) => !v)}
                  >
                    {showAllSegments ? '收起' : `展开其余 ${hiddenCount} 项`}
                  </button>
                )}
              </div>
              <div className="approval-seg-list">
                {visibleSegments.map((seg) => (
                  <span
                    key={seg.key}
                    className={`pill-badge ${seg.risk === 'danger' ? 'danger' : seg.risk === 'caution' ? 'caution' : 'safe'} mono approval-seg-pill`}
                    title={seg.tooltip}
                  >
                    <span className="approval-seg-text">{seg.label}</span>
                    {seg.count > 1 && <span className="approval-seg-count">×{seg.count}</span>}
                  </span>
                ))}
              </div>
            </div>
          )}
        </div>

        <div className="modal-footer">
          <button type="button" className="btn" onClick={() => onResolve('deny')}>
            <X size={13} />
            拒绝
          </button>
          {request.canRememberSession && !isDanger && (
            <button type="button" className="btn" onClick={() => onResolve('allow_session')}>
              <ShieldCheck size={13} />
              本次会话信任此类操作
            </button>
          )}
          <button
            type="button"
            className={`btn ${isDanger ? 'btn-danger-solid' : 'btn-primary'}`}
            onClick={() => onResolve('allow_once')}
          >
            <Check size={13} />
            允许一次
          </button>
        </div>
      </div>
    </div>
  );
};
