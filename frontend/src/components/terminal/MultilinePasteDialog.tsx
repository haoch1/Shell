import React from 'react';
import { createPortal } from 'react-dom';
import { X } from 'lucide-react';
import { useDismissibleLayer } from '../../hooks/useDismissibleLayer';

export interface PendingPasteState {
  sessionId: string;
  text: string;
  bracketed: boolean;
}

interface MultilinePasteDialogProps {
  pendingPaste: PendingPasteState | null;
  onDismiss: () => void;
  onConfirm: (textToPaste: string) => void;
}

export const MultilinePasteDialog: React.FC<MultilinePasteDialogProps> = ({
  pendingPaste,
  onDismiss,
  onConfirm,
}) => {
  useDismissibleLayer(pendingPaste !== null, onDismiss, {
    closeOnOutsideClick: false,
    closeOnResize: false,
    closeOnWindowBlur: false,
    closeOnEscape: true,
  });

  if (pendingPaste === null) return null;

  const strippedTrailing = pendingPaste.text.replace(/[\r\n]+$/, '');
  const hasTrailingNewline = strippedTrailing !== pendingPaste.text;
  const lineCount = strippedTrailing ? strippedTrailing.split(/\r\n|\r|\n/).length : 1;
  const isSingleLineTrailing = lineCount === 1 && hasTrailingNewline;

  return createPortal(
    <div className="modal-backdrop" onClick={onDismiss}>
      <form
        id="multilinePasteDialog"
        className="modal-sheet"
        role="dialog"
        aria-modal="true"
        aria-label={isSingleLineTrailing ? '确认粘贴含末尾换行的命令' : '确认粘贴多行文本'}
        style={{ maxWidth: 480 }}
        onClick={(e) => e.stopPropagation()}
        onSubmit={(e) => {
          e.preventDefault();
          onConfirm(pendingPaste.text);
        }}
      >
        <div className="modal-header">
          <h2>
            {isSingleLineTrailing
              ? '确认粘贴含末尾换行的命令'
              : `确认粘贴多行文本 · 共 ${lineCount} 行`}
          </h2>
          <button type="button" className="icon-btn" aria-label="关闭" onClick={onDismiss}>
            <X size={15} />
          </button>
        </div>
        <div className="modal-body">
          <div
            style={{
              fontSize: 12,
              color: 'var(--ink-secondary)',
              marginBottom: 8,
              lineHeight: 1.5,
            }}
          >
            {pendingPaste.bracketed
              ? '终端已启用括号粘贴模式（Bracketed Paste），粘贴内容通常不会自动执行。'
              : '当前终端未启用括号粘贴模式，包含的换行符可能会立即执行命令。'}
          </div>
          <div className="code-block paste-preview-box">{pendingPaste.text}</div>
        </div>
        <div className="modal-footer">
          <button type="button" className="btn" onClick={onDismiss}>
            取消
          </button>
          {hasTrailingNewline && strippedTrailing.length > 0 && (
            <button
              type="button"
              className="btn"
              onClick={() => onConfirm(strippedTrailing)}
            >
              去除末尾换行粘贴
            </button>
          )}
          <button type="submit" className="btn btn-primary" autoFocus>
            直接粘贴
          </button>
        </div>
      </form>
    </div>,
    document.body,
  );
};
