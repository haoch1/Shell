import { useEffect, useRef, type RefObject } from 'react';
import { subscribeWindowDismiss } from '../lib/windowFocusGuard';

export interface DismissibleLayerOptions {
  containerRef?: RefObject<HTMLElement | null>;
  closeOnScroll?: boolean;
  closeOnResize?: boolean;
  closeOnEscape?: boolean;
  closeOnOutsideClick?: boolean;
  closeOnWindowBlur?: boolean;
  capture?: boolean;
}

export function useDismissibleLayer(
  open: boolean,
  onDismiss: () => void,
  opts?: DismissibleLayerOptions,
): void {
  const dismissRef = useRef(onDismiss);
  dismissRef.current = onDismiss;

  const containerRef = opts?.containerRef;
  const closeOnScroll = opts?.closeOnScroll ?? false;
  const closeOnResize = opts?.closeOnResize ?? true;
  const closeOnEscape = opts?.closeOnEscape ?? true;
  const closeOnOutsideClick = opts?.closeOnOutsideClick ?? Boolean(containerRef);
  const closeOnWindowBlur = opts?.closeOnWindowBlur ?? true;
  const capture = opts?.capture ?? true;

  useEffect(() => {
    if (!open) return;

    const dismiss = () => dismissRef.current();

    const offWindowDismiss = closeOnWindowBlur ? subscribeWindowDismiss(dismiss) : undefined;

    const onKeyDown = (e: KeyboardEvent) => {
      if (!e.isComposing && e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        dismiss();
      }
    };

    const onPointerDown = (e: PointerEvent) => {
      const container = containerRef?.current;
      if (container && container.contains(e.target as Node)) return;
      dismiss();
    };

    const onScroll = (e: Event) => {
      const container = containerRef?.current;
      if (container && e.target instanceof Node && container.contains(e.target)) return;
      dismiss();
    };

    if (closeOnEscape) {
      window.addEventListener('keydown', onKeyDown, capture);
    }
    if (closeOnResize) {
      window.addEventListener('resize', dismiss);
    }
    if (closeOnOutsideClick) {
      window.addEventListener('pointerdown', onPointerDown, true);
    }
    if (closeOnScroll) {
      window.addEventListener('scroll', onScroll, true);
    }

    return () => {
      offWindowDismiss?.();
      if (closeOnEscape) {
        window.removeEventListener('keydown', onKeyDown, capture);
      }
      if (closeOnResize) {
        window.removeEventListener('resize', dismiss);
      }
      if (closeOnOutsideClick) {
        window.removeEventListener('pointerdown', onPointerDown, true);
      }
      if (closeOnScroll) {
        window.removeEventListener('scroll', onScroll, true);
      }
    };
  }, [
    open,
    containerRef,
    closeOnScroll,
    closeOnResize,
    closeOnEscape,
    closeOnOutsideClick,
    closeOnWindowBlur,
    capture,
  ]);
}
