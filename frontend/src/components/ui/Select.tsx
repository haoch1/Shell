import React, { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Check, ChevronDown } from 'lucide-react';
import { subscribeWindowDismiss } from '../../lib/windowFocusGuard';

export interface SelectOption {
  value: string;
  label: string;
  disabled?: boolean;
}

export interface SelectProps {
  value: string;
  onValueChange: (value: string) => void;
  options: SelectOption[];
  placeholder?: string;
  id?: string;
  size?: 'sm' | 'md';
  className?: string;
  style?: React.CSSProperties;
  disabled?: boolean;
  ariaLabel?: string;
  title?: string;
  side?: 'top' | 'bottom';
  onOpenChange?: (open: boolean) => void;
}

interface MenuLayout {
  left: number;
  top: number;
  minWidth: number;
  maxHeight: number;
  side: 'top' | 'bottom';
  ready: boolean;
}

const SIDE_OFFSET = 5;
const COLLISION_PAD = 8;
const MAX_HEIGHT = 260;

function findNextEnabled(options: SelectOption[], start: number, step: 1 | -1): number {
  const len = options.length;
  if (len === 0) return -1;
  let idx = start;
  for (let i = 0; i < len; i++) {
    idx += step;
    if (idx < 0 || idx >= len) return -1;
    if (!options[idx].disabled) return idx;
  }
  return -1;
}

function findFirstEnabled(options: SelectOption[]): number {
  return options.findIndex((o) => !o.disabled);
}

function findLastEnabled(options: SelectOption[]): number {
  for (let i = options.length - 1; i >= 0; i--) {
    if (!options[i].disabled) return i;
  }
  return -1;
}

export const Select: React.FC<SelectProps> = ({
  value,
  onValueChange,
  options,
  placeholder,
  id,
  size = 'md',
  className = '',
  style,
  disabled = false,
  ariaLabel,
  title,
  side = 'bottom',
  onOpenChange,
}) => {
  const listboxId = useId();
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const contentRef = useRef<HTMLDivElement | null>(null);
  const optionRefs = useRef<(HTMLDivElement | null)[]>([]);
  const typeaheadRef = useRef<{ buffer: string; timer: number | null }>({ buffer: '', timer: null });

  const [open, setOpenState] = useState(false);
  const [highlightedIdx, setHighlightedIdx] = useState(-1);
  const [layout, setLayout] = useState<MenuLayout | null>(null);

  const selectedIdx = useMemo(() => options.findIndex((o) => o.value === value), [options, value]);
  const selectedOption = selectedIdx >= 0 ? options[selectedIdx] : undefined;

  const setOpen = useCallback(
    (next: boolean) => {
      setOpenState((prev) => {
        if (prev !== next) onOpenChange?.(next);
        return next;
      });
    },
    [onOpenChange],
  );

  const closeAndFocus = useCallback(() => {
    setOpen(false);
    triggerRef.current?.focus();
  }, [setOpen]);

  const openMenu = useCallback(
    (initialIdx?: number) => {
      if (disabled) return;
      const target =
        initialIdx !== undefined && initialIdx >= 0 && !options[initialIdx]?.disabled
          ? initialIdx
          : selectedIdx >= 0 && !options[selectedIdx]?.disabled
            ? selectedIdx
            : findFirstEnabled(options);
      setHighlightedIdx(target);
      setOpen(true);
    },
    [disabled, options, selectedIdx, setOpen],
  );

  const selectIndex = useCallback(
    (idx: number) => {
      const opt = options[idx];
      if (!opt || opt.disabled) return;
      if (opt.value !== value) onValueChange(opt.value);
      closeAndFocus();
    },
    [options, value, onValueChange, closeAndFocus],
  );

  useLayoutEffect(() => {
    if (!open) {
      setLayout(null);
      return;
    }
    const triggerEl = triggerRef.current;
    const contentEl = contentRef.current;
    if (!triggerEl || !contentEl) return;

    const triggerRect = triggerEl.getBoundingClientRect();
    const contentRect = contentEl.getBoundingClientRect();
    const minWidth = Math.round(triggerRect.width);
    const menuWidth = Math.max(minWidth, Math.ceil(contentRect.width));
    const naturalHeight = Math.min(MAX_HEIGHT, Math.max(36, contentEl.scrollHeight + 2));

    const spaceBelow = window.innerHeight - triggerRect.bottom - SIDE_OFFSET - COLLISION_PAD;
    const spaceAbove = triggerRect.top - SIDE_OFFSET - COLLISION_PAD;

    let resolvedSide: 'top' | 'bottom' = side;
    if (side === 'bottom' && spaceBelow < naturalHeight && spaceAbove > spaceBelow) {
      resolvedSide = 'top';
    } else if (side === 'top' && spaceAbove < naturalHeight && spaceBelow > spaceAbove) {
      resolvedSide = 'bottom';
    }

    const availableHeight = Math.max(
      80,
      Math.min(MAX_HEIGHT, Math.floor(resolvedSide === 'bottom' ? spaceBelow : spaceAbove)),
    );
    const renderedHeight = Math.min(naturalHeight, availableHeight);

    const rawTop =
      resolvedSide === 'bottom'
        ? triggerRect.bottom + SIDE_OFFSET
        : triggerRect.top - SIDE_OFFSET - renderedHeight;
    const maxTop = Math.max(COLLISION_PAD, window.innerHeight - renderedHeight - COLLISION_PAD);
    const maxLeft = Math.max(COLLISION_PAD, window.innerWidth - menuWidth - COLLISION_PAD);

    setLayout({
      left: Math.round(Math.max(COLLISION_PAD, Math.min(triggerRect.left, maxLeft))),
      top: Math.round(Math.max(COLLISION_PAD, Math.min(rawTop, maxTop))),
      minWidth,
      maxHeight: availableHeight,
      side: resolvedSide,
      ready: true,
    });
  }, [open, options.length, side]);

  useEffect(() => {
    if (!open || highlightedIdx < 0) return;
    optionRefs.current[highlightedIdx]?.scrollIntoView({ block: 'nearest' });
  }, [open, highlightedIdx]);

  useEffect(() => {
    if (!open) return;

    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (triggerRef.current?.contains(target) || contentRef.current?.contains(target)) return;
      setOpen(false);
    };

    const onScroll = (e: Event) => {
      if (contentRef.current && e.target instanceof Node && contentRef.current.contains(e.target)) return;
      setOpen(false);
    };

    const onResize = () => setOpen(false);
    const offWindowDismiss = subscribeWindowDismiss(() => setOpen(false));

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.isComposing) return;
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        closeAndFocus();
        return;
      }
      if (e.key === 'Tab') {
        setOpen(false);
        return;
      }
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        e.stopPropagation();
        setHighlightedIdx((cur) => {
          const next = cur < 0 ? findFirstEnabled(options) : findNextEnabled(options, cur, 1);
          return next >= 0 ? next : cur;
        });
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        e.stopPropagation();
        setHighlightedIdx((cur) => {
          const prev = cur < 0 ? findLastEnabled(options) : findNextEnabled(options, cur, -1);
          return prev >= 0 ? prev : cur;
        });
        return;
      }
      if (e.key === 'Home') {
        e.preventDefault();
        e.stopPropagation();
        const first = findFirstEnabled(options);
        if (first >= 0) setHighlightedIdx(first);
        return;
      }
      if (e.key === 'End') {
        e.preventDefault();
        e.stopPropagation();
        const last = findLastEnabled(options);
        if (last >= 0) setHighlightedIdx(last);
        return;
      }
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        e.stopPropagation();
        if (highlightedIdx >= 0) selectIndex(highlightedIdx);
        return;
      }
      if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
        const ta = typeaheadRef.current;
        if (ta.timer !== null) window.clearTimeout(ta.timer);
        ta.buffer = (ta.buffer + e.key).toLowerCase();
        ta.timer = window.setTimeout(() => {
          ta.buffer = '';
          ta.timer = null;
        }, 600);
        const start = highlightedIdx >= 0 ? highlightedIdx : -1;
        for (let offset = 1; offset <= options.length; offset++) {
          const i = (start + offset) % options.length;
          if (!options[i].disabled && options[i].label.toLowerCase().startsWith(ta.buffer)) {
            setHighlightedIdx(i);
            break;
          }
        }
      }
    };

    document.addEventListener('pointerdown', onPointerDown, true);
    window.addEventListener('keydown', onKeyDown, true);
    window.addEventListener('resize', onResize);
    window.addEventListener('scroll', onScroll, true);

    return () => {
      offWindowDismiss();
      document.removeEventListener('pointerdown', onPointerDown, true);
      window.removeEventListener('keydown', onKeyDown, true);
      window.removeEventListener('resize', onResize);
      window.removeEventListener('scroll', onScroll, true);
      if (typeaheadRef.current.timer !== null) {
        window.clearTimeout(typeaheadRef.current.timer);
        typeaheadRef.current.timer = null;
        typeaheadRef.current.buffer = '';
      }
    };
  }, [open, options, highlightedIdx, closeAndFocus, selectIndex, setOpen]);

  const handleTriggerKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (disabled || open) return;
    if (e.key === 'ArrowDown' || e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      openMenu();
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      openMenu(selectedIdx >= 0 ? selectedIdx : findLastEnabled(options));
    }
  };

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        id={id}
        disabled={disabled}
        role="combobox"
        aria-expanded={open}
        aria-haspopup="listbox"
        aria-controls={open ? listboxId : undefined}
        aria-label={ariaLabel}
        title={title}
        data-state={open ? 'open' : 'closed'}
        data-placeholder={selectedOption ? undefined : ''}
        className={`ui-select-trigger ${size === 'sm' ? 'ui-select-sm' : ''} ${className}`.trim()}
        style={style}
        onClick={() => (open ? setOpen(false) : openMenu())}
        onKeyDown={handleTriggerKeyDown}
      >
        <span className="ui-select-value">{selectedOption ? selectedOption.label : placeholder ?? ''}</span>
        <span className="ui-select-icon" aria-hidden="true">
          <ChevronDown size={13.5} strokeWidth={2} />
        </span>
      </button>

      {open &&
        createPortal(
          <div
            ref={contentRef}
            className="ui-select-content"
            data-state="open"
            data-side={layout?.side ?? side}
            style={{
              position: 'fixed',
              zIndex: 200,
              left: layout ? layout.left : -9999,
              top: layout ? layout.top : -9999,
              minWidth: layout ? layout.minWidth : undefined,
              maxHeight: layout ? layout.maxHeight : MAX_HEIGHT,
              visibility: layout?.ready ? 'visible' : 'hidden',
            }}
            onClick={(e) => e.stopPropagation()}
          >
            <div
              id={listboxId}
              role="listbox"
              className="ui-select-viewport"
              data-radix-select-viewport=""
            >
              {options.map((opt, idx) => {
                const isSelected = opt.value === value;
                const isHighlighted = idx === highlightedIdx && !opt.disabled;
                return (
                  <div
                    key={opt.value}
                    ref={(el) => {
                      optionRefs.current[idx] = el;
                    }}
                    role="option"
                    aria-selected={isSelected}
                    aria-disabled={opt.disabled || undefined}
                    data-state={isSelected ? 'checked' : 'unchecked'}
                    data-highlighted={isHighlighted ? '' : undefined}
                    data-disabled={opt.disabled ? '' : undefined}
                    className="ui-select-item"
                    onMouseEnter={() => {
                      if (!opt.disabled) setHighlightedIdx(idx);
                    }}
                    onMouseDown={(e) => e.preventDefault()}
                    onClick={() => selectIndex(idx)}
                  >
                    <span>{opt.label}</span>
                    {isSelected && (
                      <span className="ui-select-check" aria-hidden="true">
                        <Check size={13} strokeWidth={2.2} />
                      </span>
                    )}
                  </div>
                );
              })}
            </div>
          </div>,
          document.body,
        )}
    </>
  );
};
