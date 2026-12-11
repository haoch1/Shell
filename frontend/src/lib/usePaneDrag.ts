import { useEffect, useMemo, useRef, useState, type DragEvent } from 'react';
import type { WorkspaceTab } from '../types/shell';
import { canMovePane, nearestEdge, type Edge, type PaneSource } from './paneLayout';
import { randomId } from './utils';

const paneFormat = 'application/x-shell-terminal-pane';

export function usePaneDrag(tabs: WorkspaceTab[], onMove: (from: PaneSource, to: PaneSource, edge: Edge) => void) {
  const source = useRef<{ pane: PaneSource; nonce: string } | null>(null);
  const hover = useRef<{ id: string; timer: number } | null>(null);
  const tabsRef = useRef(tabs);
  tabsRef.current = tabs;
  const onMoveRef = useRef(onMove);
  onMoveRef.current = onMove;

  const [hoverTab, setHoverTab] = useState<string | null>(null);
  const [preview, setPreview] = useState<{ paneId: string; edge: Edge } | null>(null);

  const handlers = useMemo(() => {
    const stopHover = () => {
      if (hover.current) window.clearTimeout(hover.current.timer);
      hover.current = null;
    };
    const end = () => {
      if (!source.current) return;
      stopHover();
      source.current = null;
      setPreview(null);
      setHoverTab(null);
    };
    const internal = (e: DragEvent) =>
      Boolean(source.current) &&
      e.dataTransfer.types.includes(paneFormat) &&
      !e.dataTransfer.types.includes('Files');
    const start = (e: DragEvent, pane: PaneSource) => {
      if ((e.target as HTMLElement).closest('button')) {
        e.preventDefault();
        return;
      }
      const nonce = randomId();
      source.current = { pane, nonce };
      e.dataTransfer.clearData();
      e.dataTransfer.effectAllowed = 'move';
      e.dataTransfer.setData(paneFormat, nonce);
    };
    const overTab = (e: DragEvent, tabId: string) => {
      if (!internal(e)) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = 'none';
      setPreview(null);
      if (hover.current?.id === tabId) return;
      stopHover();
      hover.current = { id: tabId, timer: window.setTimeout(() => setHoverTab(tabId), 400) };
    };
    const edgeAt = (e: DragEvent) => {
      const r = e.currentTarget.getBoundingClientRect();
      return nearestEdge((e.clientX - r.left) / Math.max(1, r.width), (e.clientY - r.top) / Math.max(1, r.height));
    };
    const over = (e: DragEvent, target: PaneSource) => {
      if (!internal(e)) return;
      stopHover();
      e.preventDefault();
      if (!canMovePane(tabsRef.current, source.current!.pane, target)) {
        e.dataTransfer.dropEffect = 'none';
        setPreview(null);
        return;
      }
      e.dataTransfer.dropEffect = 'move';
      const edge = edgeAt(e);
      setPreview((p) => (p?.paneId === target.paneId && p.edge === edge ? p : { paneId: target.paneId, edge }));
    };
    const drop = (e: DragEvent, target: PaneSource) => {
      if (!internal(e)) return;
      e.preventDefault();
      e.stopPropagation();
      const drag = source.current!;
      if (e.dataTransfer.getData(paneFormat) === drag.nonce && canMovePane(tabsRef.current, drag.pane, target)) {
        onMoveRef.current(drag.pane, target, edgeAt(e));
      }
      end();
    };
    const leave = (e: DragEvent) => {
      if (internal(e) && !e.currentTarget.contains(e.relatedTarget as Node | null)) setPreview(null);
    };
    const leaveTab = (e: DragEvent, tabId: string) => {
      if (hover.current?.id === tabId && !e.currentTarget.contains(e.relatedTarget as Node | null)) stopHover();
    };
    return { stopHover, start, end, overTab, leaveTab, over, leave, drop };
  }, []);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') handlers.end();
    };
    window.addEventListener('dragend', handlers.end, true);
    window.addEventListener('drop', handlers.end);
    window.addEventListener('keydown', onKey, true);
    window.addEventListener('blur', handlers.end);
    return () => {
      handlers.stopHover();
      window.removeEventListener('dragend', handlers.end, true);
      window.removeEventListener('drop', handlers.end);
      window.removeEventListener('keydown', onKey, true);
      window.removeEventListener('blur', handlers.end);
    };
  }, [handlers]);

  return useMemo(
    () => ({
      start: handlers.start,
      end: handlers.end,
      overTab: handlers.overTab,
      leaveTab: handlers.leaveTab,
      over: handlers.over,
      leave: handlers.leave,
      drop: handlers.drop,
      hoverTab,
      preview,
    }),
    [handlers, hoverTab, preview],
  );
}
