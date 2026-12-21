import React from 'react';
import { createPortal } from 'react-dom';
import { Copy, Loader2, X } from 'lucide-react';
import type { RemoteEntry, RemoteEntryDetail } from '../../types/shell';
import { copyToClipboard } from '../../lib/bridge';
import { formatBytes } from '../../lib/utils';
import {
  CHMOD_PRESETS,
  classifyFileKind,
  formatFullTimestamp,
  getFileKindLabel,
  modeToBits,
  modeToOctal,
  modeToSymbolic,
  octalToMode,
  resolveDestinationPath,
  type ChmodBits,
} from '../../lib/sftpUtils';
import { Checkbox } from '../ui/Checkbox';
import { EntryKindIcon } from '../SftpEntryList';

export type ActionModalState =
  | null
  | { kind: 'mkdir'; value: string }
  | { kind: 'newfile'; value: string; openAfterCreate: boolean }
  | { kind: 'rename'; entry: RemoteEntry; value: string }
  | { kind: 'copy'; entry: RemoteEntry; value: string }
  | { kind: 'chmod'; entries: RemoteEntry[]; octal: string; mode: number; recursive: boolean }
  | { kind: 'delete'; entries: RemoteEntry[] }
  | {
      kind: 'properties';
      entry: RemoteEntry;
      loading: boolean;
      detail: RemoteEntryDetail | null;
      error: string;
    };

const CHMOD_WHO: readonly { key: keyof ChmodBits; label: string }[] = [
  { key: 'owner', label: '所有者 (Owner)' },
  { key: 'group', label: '用户组 (Group)' },
  { key: 'other', label: '其他用户 (Other)' },
];

function selectFilenameStem(input: HTMLInputElement, isDir: boolean): void {
  const val = input.value;
  if (!isDir && !val.includes('/')) {
    const dot = val.lastIndexOf('.');
    if (dot > 0) {
      input.setSelectionRange(0, dot);
      return;
    }
  }
  input.select();
}

interface SftpActionModalProps {
  modal: ActionModalState;
  busy: boolean;
  error: string;
  onClearError: () => void;
  onChange: (next: ActionModalState) => void;
  onToggleChmodBit: (who: keyof ChmodBits, bit: 'r' | 'w' | 'x') => void;
  onOpenChmod: (targets: RemoteEntry[]) => void;
  onRetryProperties: (entry: RemoteEntry) => void;
  onClose: () => void;
  onSubmit: (e: React.FormEvent) => void;
  onToast: (msg: string) => void;
}

export const SftpActionModal: React.FC<SftpActionModalProps> = ({
  modal,
  busy,
  error,
  onClearError,
  onChange,
  onToggleChmodBit,
  onOpenChmod,
  onRetryProperties,
  onClose,
  onSubmit,
  onToast,
}) => {
  if (!modal) return null;

  return createPortal(
    <div
      className="modal-backdrop"
      onClick={() => {
        if (!busy) onClose();
      }}
    >
      {modal.kind === 'properties' ? (
        <div
          className="modal-sheet sftp-modal-sheet"
          onClick={(e) => e.stopPropagation()}
          role="dialog"
          aria-modal="true"
          aria-label="属性详情"
        >
          <div className="modal-header">
            <h2>属性详情</h2>
            <button type="button" className="icon-btn" aria-label="关闭" onClick={onClose}>
              <X size={15} />
            </button>
          </div>
          <div className="modal-body">
            {modal.loading ? (
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, padding: '18px 4px', color: 'var(--ink-secondary)' }}>
                <Loader2 size={15} className="spin" />
                <span>正在读取远端文件属性…</span>
              </div>
            ) : modal.error ? (
              <div className="sftp-err-banner">
                <span>{modal.error}</span>
              </div>
            ) : (
              (() => {
                const detail = modal.detail;
                const item = detail ?? modal.entry;
                const kind = classifyFileKind(item.name, item.isDir, item.isSymlink);
                const octalStr = detail?.octal || modeToOctal(item.mode);
                const symStr = item.perm || modeToSymbolic(item.mode);
                const typeText = item.isSymlink
                  ? `符号链接 (${item.isDir ? '目录' : getFileKindLabel(kind)})`
                  : item.isDir
                    ? '目录'
                    : `${getFileKindLabel(kind)}文件`;

                return (
                  <>
                    <div className="sftp-prop-hero">
                      <EntryKindIcon
                        name={item.name}
                        isDir={item.isDir}
                        isSymlink={item.isSymlink}
                        size={22}
                      />
                      <div style={{ minWidth: 0, flex: 1 }}>
                        <div className="sftp-prop-name">{item.name}</div>
                        <div className="sftp-prop-type">{typeText}</div>
                      </div>
                    </div>

                    <div className="sftp-prop-grid">
                      <span className="sftp-prop-label">完整路径</span>
                      <div className="sftp-prop-val mono">
                        <span style={{ flex: 1, minWidth: 0 }}>{item.path}</span>
                        <button
                          type="button"
                          className="sftp-row-btn"
                          title="复制路径"
                          aria-label="复制路径"
                          onClick={() => {
                            void copyToClipboard(item.path);
                            onToast('已复制远端路径');
                          }}
                        >
                          <Copy size={12.5} />
                        </button>
                      </div>

                      {detail?.linkTarget && (
                        <>
                          <span className="sftp-prop-label">链接目标</span>
                          <div className="sftp-prop-val mono">{detail.linkTarget}</div>
                        </>
                      )}

                      <span className="sftp-prop-label">大小</span>
                      <div className="sftp-prop-val mono">
                        {formatBytes(item.size)} ({item.size.toLocaleString()} 字节)
                      </div>

                      {detail && detail.isDir && !detail.isSymlink && (
                        <>
                          <span className="sftp-prop-label">直接子项</span>
                          <div className="sftp-prop-val tabular">{detail.itemCount ?? 0} 项</div>
                        </>
                      )}

                      <span className="sftp-prop-label">权限</span>
                      <div className="sftp-prop-val mono">
                        {octalStr} · {symStr}
                      </div>

                      {detail && (
                        <>
                          <span className="sftp-prop-label">UID / GID</span>
                          <div className="sftp-prop-val mono">
                            {detail.uid} / {detail.gid}
                          </div>
                        </>
                      )}

                      <span className="sftp-prop-label">修改时间</span>
                      <div className="sftp-prop-val mono">{formatFullTimestamp(item.modTime)}</div>

                      {detail?.accessTime ? (
                        <>
                          <span className="sftp-prop-label">访问时间</span>
                          <div className="sftp-prop-val mono">
                            {formatFullTimestamp(detail.accessTime)}
                          </div>
                        </>
                      ) : null}
                    </div>
                  </>
                );
              })()
            )}
          </div>
          <div className="modal-footer">
            {!modal.loading && !modal.error && (
              <button type="button" className="btn" onClick={() => onOpenChmod([modal.entry])}>
                修改权限
              </button>
            )}
            {modal.error && (
              <button type="button" className="btn" onClick={() => onRetryProperties(modal.entry)}>
                重试
              </button>
            )}
            <button type="button" className="btn btn-primary" onClick={onClose}>
              关闭
            </button>
          </div>
        </div>
      ) : (
        <form
          className="modal-sheet sftp-modal-sheet"
          role="dialog"
          aria-modal="true"
          onClick={(e) => e.stopPropagation()}
          onSubmit={onSubmit}
        >
          <div className="modal-header">
            <h2>
              {modal.kind === 'mkdir'
                ? '新建文件夹'
                : modal.kind === 'newfile'
                  ? '新建文件'
                  : modal.kind === 'rename'
                    ? '移动 / 重命名'
                    : modal.kind === 'copy'
                      ? '创建副本'
                      : modal.kind === 'chmod'
                        ? modal.entries.length > 1
                          ? `批量修改权限 (${modal.entries.length} 项)`
                          : '修改文件权限'
                        : modal.entries.length > 1
                          ? `确认批量删除 (${modal.entries.length} 项)`
                          : '确认删除'}
            </h2>
            <button
              type="button"
              className="icon-btn"
              aria-label="关闭"
              disabled={busy}
              onClick={onClose}
            >
              <X size={15} />
            </button>
          </div>

          <div className="modal-body">
            {error && (
              <div className="sftp-err-banner" role="alert">
                <span>{error}</span>
                <button
                  type="button"
                  className="sftp-err-close"
                  aria-label="关闭错误提示"
                  onClick={onClearError}
                >
                  <X size={12} />
                </button>
              </div>
            )}

            {modal.kind === 'delete' && (
              <>
                {modal.entries.length === 1 ? (
                  <p style={{ margin: 0, lineHeight: 1.5 }}>
                    确定要永久删除远端
                    {modal.entries[0].isDir ? '目录（含内部所有文件）' : '文件'}「
                    <span className="mono">{modal.entries[0].name}</span>」？此操作不可撤销。
                  </p>
                ) : (
                  <>
                    <p style={{ margin: 0, lineHeight: 1.5 }}>
                      确定永久删除所选 <strong>{modal.entries.length}</strong> 项？此操作不可撤销。
                    </p>
                    <div className="sftp-delete-list">
                      {modal.entries.slice(0, 4).map((item) => (
                        <div key={item.path} className="sftp-delete-item">
                          <EntryKindIcon
                            name={item.name}
                            isDir={item.isDir}
                            isSymlink={item.isSymlink}
                            size={13.5}
                          />
                          <span className="mono">{item.name}</span>
                        </div>
                      ))}
                      {modal.entries.length > 4 && (
                        <div className="sftp-delete-more">
                          等共 {modal.entries.length} 项
                        </div>
                      )}
                    </div>
                  </>
                )}
              </>
            )}

            {modal.kind === 'mkdir' && (
              <div className="field-group">
                <label className="field-label">文件夹名称</label>
                <input
                  className="input mono"
                  autoFocus
                  value={modal.value}
                  onChange={(e) => onChange({ ...modal, value: e.target.value })}
                  placeholder="例如 logs 或 deploy/releases"
                />
              </div>
            )}

            {modal.kind === 'newfile' && (
              <div className="field-group">
                <label className="field-label">文件名称</label>
                <input
                  className="input mono"
                  autoFocus
                  value={modal.value}
                  onChange={(e) => onChange({ ...modal, value: e.target.value })}
                  placeholder="例如 docker-compose.yml"
                />
                <label className="sftp-checkbox-row">
                  <Checkbox
                    checked={modal.openAfterCreate}
                    onChange={(e) => onChange({ ...modal, openAfterCreate: e.target.checked })}
                  />
                  <span>创建后立即打开编辑</span>
                </label>
              </div>
            )}

            {modal.kind === 'rename' && (
              <div className="field-group">
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 4 }}>
                  <label className="field-label" style={{ margin: 0 }}>
                    新名称或完整目标路径
                  </label>
                  {!modal.value.startsWith('/') && (
                    <button
                      type="button"
                      className="sftp-transfer-clear"
                      onClick={() => onChange({ ...modal, value: modal.entry.path })}
                    >
                      编辑完整路径
                    </button>
                  )}
                </div>
                <input
                  className="input mono"
                  autoFocus
                  onFocus={(e) => selectFilenameStem(e.currentTarget, modal.entry.isDir)}
                  value={modal.value}
                  onChange={(e) => onChange({ ...modal, value: e.target.value })}
                />
                <p className="sftp-modal-hint">
                  直接输入名称原地重命名，或输入以 <span className="mono">/</span> 开头的完整路径移动位置。
                </p>
                {modal.value.trim() && (
                  <div className="sftp-modal-preview mono">
                    目标：{resolveDestinationPath(modal.entry.path, modal.value)}
                  </div>
                )}
              </div>
            )}

            {modal.kind === 'copy' && (
              <div className="field-group">
                <label className="field-label">副本名称或目标路径</label>
                <input
                  className="input mono"
                  autoFocus
                  onFocus={(e) => selectFilenameStem(e.currentTarget, modal.entry.isDir)}
                  value={modal.value}
                  onChange={(e) => onChange({ ...modal, value: e.target.value })}
                />
                {modal.value.trim() && (
                  <div className="sftp-modal-preview mono">
                    目标：{resolveDestinationPath(modal.entry.path, modal.value)}
                  </div>
                )}
              </div>
            )}

            {modal.kind === 'chmod' && (() => {
              const bits = modeToBits(modal.mode);
              const validOctal = octalToMode(modal.octal) !== null;
              const hasDir = modal.entries.some((item) => item.isDir);

              return (
                <div>
                  <p className="sftp-chmod-target mono" title={modal.entries.map((e) => e.path).join('\n')}>
                    {modal.entries.length === 1
                      ? modal.entries[0].path
                      : `已选 ${modal.entries.length} 项（${modal.entries
                          .slice(0, 2)
                          .map((e) => e.name)
                          .join('、')}${modal.entries.length > 2 ? ' 等' : ''}）`}
                  </p>

                  <div className="sftp-chmod-matrix" role="group" aria-label="权限矩阵">
                    <span />
                    <span className="sftp-chmod-colhead">读取 (4)</span>
                    <span className="sftp-chmod-colhead">写入 (2)</span>
                    <span className="sftp-chmod-colhead">执行 (1)</span>

                    {CHMOD_WHO.map(({ key, label }) => (
                      <React.Fragment key={key}>
                        <span className="sftp-chmod-rowlabel">{label}</span>
                        <label className="sftp-chmod-cell">
                          <Checkbox
                            checked={bits[key].r}
                            aria-label={`${label} 读取`}
                            onChange={() => onToggleChmodBit(key, 'r')}
                          />
                        </label>
                        <label className="sftp-chmod-cell">
                          <Checkbox
                            checked={bits[key].w}
                            aria-label={`${label} 写入`}
                            onChange={() => onToggleChmodBit(key, 'w')}
                          />
                        </label>
                        <label className="sftp-chmod-cell">
                          <Checkbox
                            checked={bits[key].x}
                            aria-label={`${label} 执行`}
                            onChange={() => onToggleChmodBit(key, 'x')}
                          />
                        </label>
                      </React.Fragment>
                    ))}
                  </div>

                  <div className="sftp-chmod-controls">
                    <input
                      className="input mono sftp-chmod-octal"
                      value={modal.octal}
                      aria-label="八进制权限"
                      placeholder="755"
                      onChange={(e) => {
                        const raw = e.target.value;
                        const parsed = octalToMode(raw);
                        onChange({
                          ...modal,
                          octal: raw,
                          mode: parsed !== null ? parsed : modal.mode,
                        });
                      }}
                    />
                    <div className="sftp-chmod-symbolic mono" aria-label="符号权限">
                      {modeToSymbolic(modal.mode)}
                    </div>
                  </div>

                  {!validOctal && (
                    <p className="error-text" style={{ margin: '0 0 8px' }}>
                      请输入 3~4 位八进制权限（0–7），例如 644、755、0600
                    </p>
                  )}

                  <div className="sftp-chmod-presets">
                    {CHMOD_PRESETS.map((preset) => (
                      <button
                        key={preset.octal}
                        type="button"
                        className={`sftp-preset-pill ${modeToOctal(modal.mode) === preset.octal ? 'active' : ''}`}
                        onClick={() =>
                          onChange({
                            ...modal,
                            octal: preset.octal,
                            mode: parseInt(preset.octal, 8),
                          })
                        }
                      >
                        <span className="mono">{preset.octal}</span>
                        <span>{preset.label}</span>
                      </button>
                    ))}
                  </div>

                  {hasDir && (
                    <label className="sftp-checkbox-row">
                      <Checkbox
                        checked={modal.recursive}
                        onChange={(e) => onChange({ ...modal, recursive: e.target.checked })}
                      />
                      <span>递归应用到子目录和文件</span>
                    </label>
                  )}
                </div>
              );
            })()}
          </div>

          <div className="modal-footer">
            <button type="button" className="btn" disabled={busy} onClick={onClose}>
              取消
            </button>
            <button
              type="submit"
              className={`btn ${modal.kind === 'delete' ? 'btn-danger-solid' : 'btn-primary'}`}
              disabled={
                busy ||
                (modal.kind === 'chmod' && octalToMode(modal.octal) === null) ||
                ((modal.kind === 'mkdir' ||
                  modal.kind === 'newfile' ||
                  modal.kind === 'rename' ||
                  modal.kind === 'copy') &&
                  !modal.value.trim())
              }
            >
              {busy
                ? '处理中…'
                : modal.kind === 'delete'
                  ? '永久删除'
                  : modal.kind === 'copy'
                    ? '创建副本'
                    : '确定'}
            </button>
          </div>
        </form>
      )}
    </div>,
    document.body,
  );
};
