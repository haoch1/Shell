import React, { useMemo, useState } from 'react';
import { createPortal } from 'react-dom';
import { X } from 'lucide-react';
import type { Snippet } from '../types/shell';
import { applySnippetVars, extractSnippetVarSpecs } from '../lib/utils';
import { useDismissibleLayer } from '../hooks/useDismissibleLayer';

export interface SnippetVarModalProps {
  snippet: Snippet | null;
  mode: 'insert' | 'run';
  onClose: () => void;
  onConfirm: (resolvedCommand: string, mode: 'insert' | 'run') => void;
  id?: string;
}

const SnippetVarModalInner: React.FC<{
  snippet: Snippet;
  mode: 'insert' | 'run';
  onClose: () => void;
  onConfirm: (resolvedCommand: string, mode: 'insert' | 'run') => void;
  id: string;
}> = ({ snippet, mode, onClose, onConfirm, id }) => {
  const vars = useMemo(() => extractSnippetVarSpecs(snippet.command), [snippet.command]);
  const [values, setValues] = useState<Record<string, string>>(() => {
    const initial: Record<string, string> = {};
    for (const spec of vars) {
      initial[spec.name] = spec.defaultValue;
    }
    return initial;
  });

  useDismissibleLayer(true, onClose, {
    closeOnEscape: true,
    closeOnResize: false,
    closeOnOutsideClick: false,
    closeOnWindowBlur: false,
    capture: true,
  });

  const preview = applySnippetVars(snippet.command, values);

  return createPortal(
    <div id={id} className="modal-backdrop" onClick={onClose}>
      <form
        className="modal-sheet"
        role="dialog"
        aria-modal="true"
        style={{ maxWidth: 440 }}
        onClick={(e) => e.stopPropagation()}
        onSubmit={(e) => {
          e.preventDefault();
          onConfirm(preview, mode);
        }}
      >
        <div className="modal-header">
          <h2>填写变量 · {snippet.name}</h2>
          <button
            type="button"
            className="icon-btn"
            aria-label="关闭"
            onClick={onClose}
          >
            <X size={15} />
          </button>
        </div>
        <div className="modal-body">
          {vars.map((spec, idx) => (
            <div key={spec.name} className="field-group">
              <label className="field-label mono">
                {`{{${spec.name}}}`}
                {spec.defaultValue ? (
                  <span style={{ fontWeight: 400, color: 'var(--ink-tertiary)', marginLeft: 6 }}>
                    默认：{spec.defaultValue}
                  </span>
                ) : null}
              </label>
              <input
                className="input mono"
                autoFocus={idx === 0}
                required={!spec.defaultValue}
                placeholder={spec.defaultValue || undefined}
                value={values[spec.name] ?? ''}
                onChange={(e) =>
                  setValues((prev) => ({ ...prev, [spec.name]: e.target.value }))
                }
              />
            </div>
          ))}
          <div className="code-block">{preview}</div>
        </div>
        <div className="modal-footer">
          <button type="button" className="btn" onClick={onClose}>
            取消
          </button>
          <button type="submit" className="btn btn-primary">
            {mode === 'run' ? '执行命令' : '插入终端'}
          </button>
        </div>
      </form>
    </div>,
    document.body,
  );
};

export const SnippetVarModal: React.FC<SnippetVarModalProps> = ({
  snippet,
  mode,
  onClose,
  onConfirm,
  id = 'paletteSnippetVarDialog',
}) => {
  if (!snippet) return null;
  return (
    <SnippetVarModalInner
      key={`${snippet.id}:${snippet.command}:${mode}`}
      snippet={snippet}
      mode={mode}
      onClose={onClose}
      onConfirm={onConfirm}
      id={id}
    />
  );
};
