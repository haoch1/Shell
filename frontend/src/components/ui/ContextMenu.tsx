import React, { useMemo, useRef } from 'react';
import { createPortal } from 'react-dom';
import { useDismissibleLayer } from '../../hooks/useDismissibleLayer';
import { useClampedMenuPos } from '../../lib/menuPosition';

export type ContextMenuItem =
  | {
      kind: 'item';
      id?: string;
      label: string;
      icon?: React.ReactNode;
      shortcut?: string;
      danger?: boolean;
      disabled?: boolean;
      onSelect: () => void;
    }
  | { kind: 'sep'; id?: string };

export interface ContextMenuProps {
  open: boolean;
  x: number;
  y: number;
  items: ContextMenuItem[];
  onClose: () => void;
  minWidth?: number;
  className?: string;
  ariaLabel?: string;
}

export const ContextMenu: React.FC<ContextMenuProps> = ({
  open,
  x,
  y,
  items,
  onClose,
  minWidth,
  className = '',
  ariaLabel,
}) => {
  const menuRef = useRef<HTMLDivElement | null>(null);
  const anchor = useMemo(() => (open ? { x, y } : null), [open, x, y]);
  const pos = useClampedMenuPos(anchor, menuRef);

  useDismissibleLayer(open, onClose, {
    containerRef: menuRef,
    closeOnScroll: true,
    closeOnResize: true,
    closeOnEscape: true,
    closeOnOutsideClick: true,
    closeOnWindowBlur: true,
  });

  if (!open) return null;

  return createPortal(
    <>
      <div
        aria-hidden="true"
        style={{ position: 'fixed', inset: 0, zIndex: 139 }}
        onClick={(e) => {
          e.stopPropagation();
          onClose();
        }}
        onContextMenu={(e) => {
          e.preventDefault();
          e.stopPropagation();
          onClose();
        }}
      />
      <div
        ref={menuRef}
        role="menu"
        aria-label={ariaLabel}
        className={`context-menu ${className}`.trim()}
        style={{
          left: pos?.left ?? x,
          top: pos?.top ?? y,
          minWidth,
          visibility: pos ? 'visible' : 'hidden',
        }}
        onClick={(e) => e.stopPropagation()}
        onContextMenu={(e) => {
          e.preventDefault();
          e.stopPropagation();
        }}
      >
        {items.map((item, idx) => {
          if (item.kind === 'sep') {
            return <div key={item.id ?? `sep-${idx}`} role="separator" className="context-menu-sep" />;
          }
          return (
            <button
              key={item.id ?? `item-${idx}`}
              type="button"
              role="menuitem"
              disabled={item.disabled}
              className={`context-menu-item${item.danger ? ' danger' : ''}`}
              onClick={(e) => {
                e.stopPropagation();
                if (item.disabled) return;
                onClose();
                item.onSelect();
              }}
            >
              {item.icon}
              <span className="context-menu-label">{item.label}</span>
              {item.shortcut && <span className="context-menu-shortcut">{item.shortcut}</span>}
            </button>
          );
        })}
      </div>
    </>,
    document.body,
  );
};
