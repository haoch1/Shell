import React, { useMemo, useState } from 'react';
import { ArrowDown, ArrowUp, ChevronDown, ChevronUp, FolderSearch, X } from 'lucide-react';
import { getApi } from '../../lib/bridge';
import { transferStore, useTransfers } from '../../lib/runtimeStores';
import { formatBytes } from '../../lib/utils';

interface SftpTransferDockProps {
  sessionId: string;
  onRevealLocalPath: (localPath: string) => void;
}

export const SftpTransferDock = React.memo(function SftpTransferDock({
  sessionId,
  onRevealLocalPath,
}: SftpTransferDockProps) {
  const transfers = useTransfers();
  const [transferCollapsed, setTransferCollapsed] = useState(false);

  const visibleTransfers = useMemo(
    () => transfers.filter((t) => t.sessionId === sessionId),
    [transfers, sessionId],
  );
  const runningTransferCount = useMemo(
    () => visibleTransfers.filter((t) => t.status === 'running').length,
    [visibleTransfers],
  );
  const finishedTransferCount = visibleTransfers.length - runningTransferCount;

  if (visibleTransfers.length === 0) return null;

  const clearFinishedTransfers = () => {
    for (const tr of visibleTransfers) {
      if (tr.status !== 'running') {
        transferStore.remove(tr.transferId);
      }
    }
  };

  return (
    <div className={`sftp-transfer-dock ${transferCollapsed ? '' : 'is-expanded'}`}>
      <div className="sftp-transfer-header">
        <button
          type="button"
          className="sftp-transfer-toggle"
          aria-expanded={!transferCollapsed}
          onClick={() => setTransferCollapsed((c) => !c)}
        >
          {transferCollapsed ? <ChevronUp size={13} /> : <ChevronDown size={13} />}
          <span className="tabular">
            传输队列 (进行中 {runningTransferCount} / 共 {visibleTransfers.length})
          </span>
        </button>
        <button
          type="button"
          className="sftp-transfer-clear"
          disabled={finishedTransferCount === 0}
          onClick={clearFinishedTransfers}
        >
          清空已完成
        </button>
      </div>

      {!transferCollapsed && (
        <div className="sftp-transfer-list">
          {[...visibleTransfers].reverse().map((tr) => {
            const isIndeterminate = tr.status === 'running' && tr.total === 0;
            const pct =
              tr.total > 0
                ? Math.min(100, Math.round((tr.transferred / tr.total) * 100))
                : tr.status === 'done'
                  ? 100
                  : 0;
            const statusLabel =
              tr.status === 'done'
                ? '完成'
                : tr.status === 'error'
                  ? '失败'
                  : tr.status === 'canceled'
                    ? '已取消'
                    : tr.total === 0 && tr.transferred === 0
                      ? '准备中…'
                      : tr.total === 0
                        ? formatBytes(tr.transferred)
                        : `${pct}%`;

            return (
              <div key={tr.transferId} className="sftp-transfer-card">
                <div className="sftp-transfer-top">
                  <div className="sftp-transfer-name" title={tr.remotePath || tr.name}>
                    {tr.direction === 'upload' ? (
                      <ArrowUp size={12.5} className="sftp-transfer-dir-up" />
                    ) : (
                      <ArrowDown size={12.5} className="sftp-transfer-dir-down" />
                    )}
                    <span className="sftp-transfer-name-text">{tr.name}</span>
                  </div>

                  <div className="sftp-transfer-actions">
                    <span className={`mono sftp-transfer-status ${tr.status}`}>{statusLabel}</span>
                    {tr.status === 'running' && (
                      <button
                        type="button"
                        className="sftp-row-btn"
                        style={{ width: 20, height: 20 }}
                        title="取消传输"
                        aria-label="取消传输"
                        onClick={() => void getApi().CancelTransfer(tr.transferId).catch(() => {})}
                      >
                        <X size={11.5} />
                      </button>
                    )}
                    {tr.status === 'done' && tr.direction === 'download' && tr.localPath && (
                      <button
                        type="button"
                        className="sftp-row-btn"
                        style={{ width: 20, height: 20 }}
                        title="在文件夹中显示"
                        aria-label="在文件夹中显示"
                        onClick={() => onRevealLocalPath(tr.localPath!)}
                      >
                        <FolderSearch size={12} />
                      </button>
                    )}
                    {tr.status !== 'running' && (
                      <button
                        type="button"
                        className="sftp-row-btn"
                        style={{ width: 20, height: 20 }}
                        title="移除此记录"
                        aria-label="移除传输记录"
                        onClick={() => transferStore.remove(tr.transferId)}
                      >
                        <X size={11.5} />
                      </button>
                    )}
                  </div>
                </div>

                <div className="sftp-transfer-sub">
                  <span className="sftp-transfer-current mono" title={tr.currentItem || ''}>
                    {tr.currentItem || ''}
                  </span>
                  <span className="sftp-transfer-stats mono">
                    <span>
                      {formatBytes(tr.transferred)} / {tr.total > 0 ? formatBytes(tr.total) : '—'}
                    </span>
                    {tr.status === 'running' && tr.speedBps && tr.speedBps > 0 ? (
                      <span>· {formatBytes(tr.speedBps)}/s</span>
                    ) : null}
                  </span>
                </div>

                <div className="metric-bar-track">
                  <div
                    className={`sftp-transfer-bar-fill ${tr.status}${isIndeterminate ? ' is-indeterminate' : ''}`}
                    style={isIndeterminate ? undefined : { transform: `scaleX(${pct / 100})` }}
                  />
                </div>

                {tr.status === 'error' && tr.error && (
                  <div className="sftp-transfer-error">{tr.error}</div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
});
