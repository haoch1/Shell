import React, {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import { createPortal } from 'react-dom';
import {
  ensureWindowFocusGuardInstalled,
  isWindowInactive,
  isWindowRestoringFocus,
  shouldOpenTooltipOnFocus,
  subscribeWindowDismiss,
} from '../../lib/windowFocusGuard';

export type TooltipSide = 'top' | 'right' | 'bottom' | 'left';
export type TooltipAlign = 'start' | 'center' | 'end';

export const TOOLTIP_OPEN_DELAY_MS = 300;
export const TOOLTIP_SKIP_DELAY_MS = 120;
export const TOOLTIP_COLLISION_PADDING = 8;

export interface TooltipRect {
  left: number;
  top: number;
  width: number;
  height: number;
  right?: number;
  bottom?: number;
}

export interface TooltipPositionOptions {
  side?: TooltipSide;
  align?: TooltipAlign;
  sideOffset?: number;
  collisionPadding?: number;
}

export interface TooltipPositionResult {
  left: number;
  top: number;
  side: TooltipSide;
}

export function computeTooltipPosition(
  trigger: TooltipRect,
  tooltip: { width: number; height: number },
  viewport: { width: number; height: number },
  opts: TooltipPositionOptions = {},
): TooltipPositionResult {
  const requestedSide = opts.side ?? 'top';
  const align = opts.align ?? 'center';
  const sideOffset = opts.sideOffset ?? 6;
  const pad = Math.max(0, opts.collisionPadding ?? TOOLTIP_COLLISION_PADDING);

  const right = trigger.right ?? trigger.left + trigger.width;
  const bottom = trigger.bottom ?? trigger.top + trigger.height;

  const spaceTop = trigger.top - sideOffset - pad;
  const spaceBottom = viewport.height - bottom - sideOffset - pad;
  const spaceLeft = trigger.left - sideOffset - pad;
  const spaceRight = viewport.width - right - sideOffset - pad;

  let side: TooltipSide = requestedSide;
  if (requestedSide === 'top' && spaceTop < tooltip.height && spaceBottom > spaceTop) {
    side = 'bottom';
  } else if (requestedSide === 'bottom' && spaceBottom < tooltip.height && spaceTop > spaceBottom) {
    side = 'top';
  } else if (requestedSide === 'left' && spaceLeft < tooltip.width && spaceRight > spaceLeft) {
    side = 'right';
  } else if (requestedSide === 'right' && spaceRight < tooltip.width && spaceLeft > spaceRight) {
    side = 'left';
  }

  let left = 0;
  let top = 0;

  if (side === 'top' || side === 'bottom') {
    top = side === 'top' ? trigger.top - sideOffset - tooltip.height : bottom + sideOffset;
    if (align === 'start') {
      left = trigger.left;
    } else if (align === 'end') {
      left = right - tooltip.width;
    } else {
      left = trigger.left + (trigger.width - tooltip.width) / 2;
    }
  } else {
    left = side === 'left' ? trigger.left - sideOffset - tooltip.width : right + sideOffset;
    if (align === 'start') {
      top = trigger.top;
    } else if (align === 'end') {
      top = bottom - tooltip.height;
    } else {
      top = trigger.top + (trigger.height - tooltip.height) / 2;
    }
  }

  const maxLeft = Math.max(pad, viewport.width - tooltip.width - pad);
  const maxTop = Math.max(pad, viewport.height - tooltip.height - pad);

  return {
    left: Math.round(Math.max(pad, Math.min(left, maxLeft))),
    top: Math.round(Math.max(pad, Math.min(top, maxTop))),
    side,
  };
}

export interface TooltipDelayController {
  shouldSkipDelay(): boolean;
  noteOpen(): void;
  noteClose(): void;
  reset(): void;
}

export function createTooltipDelayController(
  skipDelayMs = TOOLTIP_SKIP_DELAY_MS,
  now: () => number = () => Date.now(),
): TooltipDelayController {
  let openCount = 0;
  let lastClosedAt = -Infinity;

  return {
    shouldSkipDelay(): boolean {
      if (openCount > 0) return true;
      return now() - lastClosedAt <= skipDelayMs;
    },
    noteOpen() {
      openCount += 1;
    },
    noteClose() {
      openCount = Math.max(0, openCount - 1);
      lastClosedAt = now();
    },
    reset() {
      openCount = 0;
      lastClosedAt = -Infinity;
    },
  };
}

interface TooltipContextValue {
  delay: TooltipDelayController;
  activate: (id: string, close: () => void) => void;
  deactivate: (id: string) => void;
}

function createTooltipCoordinator(): TooltipContextValue {
  const delay = createTooltipDelayController();
  let activeId: string | null = null;
  let activeClose: (() => void) | null = null;

  return {
    delay,
    activate(id, close) {
      if (activeId && activeId !== id) {
        activeClose?.();
      }
      activeId = id;
      activeClose = close;
      delay.noteOpen();
    },
    deactivate(id) {
      if (activeId === id) {
        activeId = null;
        activeClose = null;
      }
      delay.noteClose();
    },
  };
}

const fallbackCoordinator = createTooltipCoordinator();
const TooltipContext = createContext<TooltipContextValue>(fallbackCoordinator);

export const TooltipProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const coordinator = useMemo(() => createTooltipCoordinator(), []);

  useEffect(() => {
    ensureWindowFocusGuardInstalled();
  }, []);

  return <TooltipContext.Provider value={coordinator}>{children}</TooltipContext.Provider>;
};

function isOccludedByModal(el: HTMLElement | null): boolean {
  const backdrops = document.querySelectorAll('.modal-backdrop');
  if (backdrops.length === 0) return false;
  const topBackdrop = backdrops[backdrops.length - 1];
  return !(el && topBackdrop.contains(el));
}

function matchesFocusVisible(el: HTMLElement | null): boolean {
  if (!el) return false;
  try {
    return el.matches(':focus-visible');
  } catch {
    return false;
  }
}

function assignRef<T>(ref: React.Ref<T> | undefined, value: T | null) {
  if (typeof ref === 'function') {
    ref(value);
  } else if (ref && typeof ref === 'object') {
    (ref as React.MutableRefObject<T | null>).current = value;
  }
}

export interface TooltipProps {
  label: React.ReactNode;
  shortcut?: string;
  side?: TooltipSide;
  align?: TooltipAlign;
  sideOffset?: number;
  disabled?: boolean;
  children: React.ReactElement;
}

export const Tooltip: React.FC<TooltipProps> = ({
  label,
  shortcut,
  side = 'top',
  align = 'center',
  sideOffset = 6,
  disabled = false,
  children,
}) => {
  const ctx = useContext(TooltipContext);
  const tooltipId = useId();
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<TooltipPositionResult | null>(null);
  const triggerRef = useRef<HTMLElement | null>(null);
  const contentRef = useRef<HTMLDivElement | null>(null);
  const timerRef = useRef<number | null>(null);
  const wasOpenRef = useRef(false);

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  const closeTooltip = useCallback(() => {
    clearTimer();
    setOpen(false);
  }, [clearTimer]);

  const canOpenNow = useCallback((): boolean => {
    return (
      !disabled &&
      Boolean(label) &&
      !document.hidden &&
      !isWindowInactive() &&
      !isOccludedByModal(triggerRef.current)
    );
  }, [disabled, label]);

  const openNow = useCallback(() => {
    clearTimer();
    if (!canOpenNow()) {
      setOpen(false);
      return;
    }
    ctx.activate(tooltipId, () => setOpen(false));
    setOpen(true);
  }, [canOpenNow, clearTimer, ctx, tooltipId]);

  const scheduleOpen = useCallback(() => {
    clearTimer();
    if (!canOpenNow()) return;
    if (ctx.delay.shouldSkipDelay()) {
      openNow();
      return;
    }
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null;
      openNow();
    }, TOOLTIP_OPEN_DELAY_MS);
  }, [canOpenNow, clearTimer, ctx.delay, openNow]);

  useEffect(() => {
    if (open) {
      wasOpenRef.current = true;
    } else if (wasOpenRef.current) {
      wasOpenRef.current = false;
      ctx.deactivate(tooltipId);
      setPos(null);
    }
  }, [open, ctx, tooltipId]);

  useEffect(() => {
    return () => {
      clearTimer();
      if (wasOpenRef.current) {
        wasOpenRef.current = false;
        ctx.deactivate(tooltipId);
      }
    };
  }, [clearTimer, ctx, tooltipId]);

  useEffect(() => {
    if (!open) return;
    if (!canOpenNow()) {
      setOpen(false);
      return;
    }
    const dismiss = () => setOpen(false);
    const offWindowDismiss = subscribeWindowDismiss(dismiss);
    window.addEventListener('pointerdown', dismiss, true);
    window.addEventListener('keydown', dismiss, true);
    window.addEventListener('resize', dismiss);
    window.addEventListener('scroll', dismiss, true);
    return () => {
      offWindowDismiss();
      window.removeEventListener('pointerdown', dismiss, true);
      window.removeEventListener('keydown', dismiss, true);
      window.removeEventListener('resize', dismiss);
      window.removeEventListener('scroll', dismiss, true);
    };
  }, [open, canOpenNow]);

  useLayoutEffect(() => {
    if (!open) return;
    const triggerEl = triggerRef.current;
    const contentEl = contentRef.current;
    if (!triggerEl || !contentEl) return;

    const triggerRect = triggerEl.getBoundingClientRect();
    const contentRect = contentEl.getBoundingClientRect();
    setPos(
      computeTooltipPosition(
        triggerRect,
        { width: contentRect.width, height: contentRect.height },
        { width: window.innerWidth, height: window.innerHeight },
        { side, align, sideOffset },
      ),
    );
  }, [open, side, align, sideOffset, label, shortcut]);

  if (disabled || !label) return children;

  const childProps = children.props as Record<string, unknown>;
  const existingRef = (childProps.ref ?? (children as unknown as { ref?: React.Ref<HTMLElement> }).ref) as
    | React.Ref<HTMLElement>
    | undefined;

  const mergedRef = (node: HTMLElement | null) => {
    triggerRef.current = node;
    assignRef(existingRef, node);
  };

  const trigger = React.cloneElement(children as React.ReactElement<Record<string, unknown>>, {
    ref: mergedRef,
    'data-tooltip-trigger': '',
    'aria-describedby': open ? tooltipId : childProps['aria-describedby'],
    onPointerEnter: (e: React.PointerEvent<HTMLElement>) => {
      (childProps.onPointerEnter as ((ev: React.PointerEvent<HTMLElement>) => void) | undefined)?.(e);
      if (e.pointerType !== 'touch') scheduleOpen();
    },
    onPointerLeave: (e: React.PointerEvent<HTMLElement>) => {
      (childProps.onPointerLeave as ((ev: React.PointerEvent<HTMLElement>) => void) | undefined)?.(e);
      closeTooltip();
    },
    onPointerDown: (e: React.PointerEvent<HTMLElement>) => {
      (childProps.onPointerDown as ((ev: React.PointerEvent<HTMLElement>) => void) | undefined)?.(e);
      closeTooltip();
    },
    onClick: (e: React.MouseEvent<HTMLElement>) => {
      (childProps.onClick as ((ev: React.MouseEvent<HTMLElement>) => void) | undefined)?.(e);
      closeTooltip();
    },
    onFocus: (e: React.FocusEvent<HTMLElement>) => {
      (childProps.onFocus as ((ev: React.FocusEvent<HTMLElement>) => void) | undefined)?.(e);
      const el = e.currentTarget as HTMLElement | null;
      if (!shouldOpenTooltipOnFocus(matchesFocusVisible(el))) {
        closeTooltip();
        if (isWindowRestoringFocus() && el) {
          el.blur();
        }
        return;
      }
      openNow();
    },
    onBlur: (e: React.FocusEvent<HTMLElement>) => {
      (childProps.onBlur as ((ev: React.FocusEvent<HTMLElement>) => void) | undefined)?.(e);
      closeTooltip();
    },
  });

  return (
    <>
      {trigger}
      {open &&
        createPortal(
          <div
            ref={contentRef}
            id={tooltipId}
            role="tooltip"
            data-state="delayed-open"
            data-side={pos?.side ?? side}
            className="ui-tooltip-content"
            style={{
              position: 'fixed',
              zIndex: 9999,
              left: pos ? pos.left : -9999,
              top: pos ? pos.top : -9999,
              visibility: pos ? 'visible' : 'hidden',
            }}
          >
            <span>{label}</span>
            {shortcut && <kbd className="ui-tooltip-kbd">{shortcut}</kbd>}
          </div>,
          document.body,
        )}
    </>
  );
};
