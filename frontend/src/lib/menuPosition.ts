import { useLayoutEffect, useState, type RefObject } from 'react';

export interface MenuAnchor {
  x: number;
  y: number;
}

export interface MenuSize {
  width: number;
  height: number;
}

export interface MenuViewport {
  width: number;
  height: number;
}

export interface ClampedMenuCoords {
  left: number;
  top: number;
}

export function clampMenuPosition(
  anchor: MenuAnchor,
  size: MenuSize,
  viewport: MenuViewport,
  pad = 8,
): ClampedMenuCoords {
  const safePad = Math.max(0, pad);
  const maxLeft = Math.max(safePad, viewport.width - size.width - safePad);
  const maxTop = Math.max(safePad, viewport.height - size.height - safePad);
  return {
    left: Math.max(safePad, Math.min(anchor.x, maxLeft)),
    top: Math.max(safePad, Math.min(anchor.y, maxTop)),
  };
}

export function useClampedMenuPos(
  anchor: MenuAnchor | null,
  menuRef: RefObject<HTMLElement | null>,
  pad = 8,
): ClampedMenuCoords | null {
  const [pos, setPos] = useState<ClampedMenuCoords | null>(null);

  useLayoutEffect(() => {
    if (!anchor) {
      setPos(null);
      return;
    }
    const el = menuRef.current;
    if (!el) {
      setPos({ left: anchor.x, top: anchor.y });
      return;
    }
    const rect = el.getBoundingClientRect();
    setPos(
      clampMenuPosition(
        anchor,
        { width: rect.width, height: rect.height },
        { width: window.innerWidth, height: window.innerHeight },
        pad,
      ),
    );
  }, [anchor, anchor?.x, anchor?.y, menuRef, pad]);

  return pos;
}
