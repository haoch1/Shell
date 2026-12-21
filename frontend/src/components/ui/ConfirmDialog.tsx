import React, { useEffect, useId } from 'react';
import { X } from 'lucide-react';

export interface ConfirmDialogProps {
  open: boolean;
  id?: string;
  title: string;
  description: React.ReactNode;
  confirmLabel: string;
  cancelLabel?: string;
  danger?: boolean;
  busy?: boolean;
  confirmDisabled?: boolean;
  confirmId?: string;
  cancelId?: string;
  closeAriaLabel?: string;
  children?: React.ReactNode;
  onConfirm: () => void;
  onCancel: () => void;
}

export const ConfirmDialog: React.FC<ConfirmDialogProps> = ({
  open,
  id,
  title,
  description,
  confirmLabel,
  cancelLabel = '取消',
  danger = false,
  busy = false,
  confirmDisabled = false,
  confirmId,
  cancelId,
  closeAriaLabel = '关闭',
  children,
  onConfirm,
  onCancel,
}) => {
  const titleId = useId();

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (!e.isComposing && e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        if (!busy) onCancel();
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [open, busy, onCancel]);

  if (!open) return null;

  return (
    <div
      className="modal-backdrop"
      onClick={() => {
        if (!busy) onCancel();
      }}
    >
      <div
        id={id}
        className="modal-sheet"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        onClick={(e) => e.stopPropagation()}
      >
        <div className="modal-header">
          <h2 id={titleId}>{title}</h2>
          <button
            type="button"
            className="icon-btn"
            aria-label={closeAriaLabel}
            disabled={busy}
            onClick={() => {
              if (!busy) onCancel();
            }}
          >
            <X size={15} />
          </button>
        </div>

        <div className="modal-body">
          {typeof description === 'string' ? (
            <p style={{ margin: 0, fontSize: 13, lineHeight: 1.55, color: 'var(--ink-secondary)' }}>
              {description}
            </p>
          ) : (
            description
          )}
          {children}
        </div>

        <div className="modal-footer">
          <button
            type="button"
            id={cancelId}
            className="btn btn-ghost"
            disabled={busy}
            onClick={() => {
              if (!busy) onCancel();
            }}
          >
            {cancelLabel}
          </button>
          <button
            type="button"
            id={confirmId}
            className={`btn ${danger ? 'btn-danger-solid' : 'btn-primary'}`}
            disabled={busy || confirmDisabled}
            onClick={onConfirm}
          >
            {confirmLabel}
          </button>
        </div>
      </div>
    </div>
  );
};
