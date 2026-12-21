import React, { useEffect, useState } from 'react';

export interface PrefSwitchRowProps {
  label: React.ReactNode;
  checked: boolean;
  onToggle: () => void;
  disabled?: boolean;
  switchId?: string;
  rowStyle?: React.CSSProperties;
  labelStyle?: React.CSSProperties;
}

export const PrefSwitchRow: React.FC<PrefSwitchRowProps> = ({
  label,
  checked,
  onToggle,
  disabled = false,
  switchId,
  rowStyle,
  labelStyle,
}) => (
  <div className="pref-row" style={rowStyle}>
    <span className="pref-row-label" style={labelStyle}>
      {label}
    </span>
    <button
      id={switchId}
      type="button"
      role="switch"
      aria-checked={checked}
      disabled={disabled}
      className="apple-switch accent"
      onClick={onToggle}
    />
  </div>
);

export function useDraftInput(value: string, onCommit: (raw: string) => string | void) {
  const [draft, setDraft] = useState(value);

  useEffect(() => {
    setDraft(value);
  }, [value]);

  const commit = () => {
    const normalized = onCommit(draft);
    if (typeof normalized === 'string') {
      setDraft(normalized);
    }
  };

  const reset = () => {
    setDraft(value);
  };

  return { draft, setDraft, commit, reset };
}

export interface CommitInputProps
  extends Omit<React.InputHTMLAttributes<HTMLInputElement>, 'value' | 'onChange' | 'onBlur' | 'onKeyDown'> {
  value: string;
  onCommit: (raw: string) => string | void;
}

export const CommitInput: React.FC<CommitInputProps> = ({ value, onCommit, ...rest }) => {
  const { draft, setDraft, commit, reset } = useDraftInput(value, onCommit);

  return (
    <input
      {...rest}
      value={draft}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={commit}
      onKeyDown={(e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          commit();
          e.currentTarget.blur();
        } else if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          reset();
          e.currentTarget.blur();
        }
      }}
    />
  );
};
