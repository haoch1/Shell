import React, { useCallback, useEffect, useRef, useState } from 'react';
import type { AppSettings, Profile, SessionRecord, TabProgressState, WorkspaceTab } from '../types/shell';
import { paneGeometry } from '../lib/paneLayout';
import { terminalBus } from '../lib/terminalBus';
import type { usePaneDrag } from '../lib/usePaneDrag';
import { TerminalPane } from './TerminalPane';

interface SplitWorkspaceProps {
  tabs: WorkspaceTab[];
  activeTabId: string | null;
  paneDrag: ReturnType<typeof usePaneDrag>;
  profiles?: Profile[];
  sessions: Record<string, SessionRecord>;
  settings: AppSettings;
  zoomedPaneId?: string | null;
  onFocusPane: (tabId: string, paneId: string) => void;
  onRatioChange: (tabId: string, splitId: string, ratio: number) => void;
  onEqualizeSplit?: (splitId: string) => void;
  onToggleZoomPane?: (paneId: string) => void;
  onPaneInput: (tabId: string, paneId: string, sessionId: string, data: string | Uint8Array) => void;
  onPaneResize: (sessionId: string, cols: number, rows: number) => void;
  onPaneCwdChange: (sessionId: string, dir: string) => void;
  onSyncSftpCwd?: (dir: string) => void;
  onProbeSession?: (sessionId: string) => void;
  onTerminalProgress?: (sessionId: string, progress: TabProgressState | null) => void;
  onTerminalBell?: (sessionId: string) => void;
  onTerminalTitle?: (sessionId: string, title: string) => void;
  onReconnectPane: (tabId: string, paneId: string, sessionId: string) => void;
  onCancelAutoReconnect?: (sessionId: string) => void;
  onEditProfile?: (profile: Profile) => void;
  onClosePane: (tabId: string, paneId: string) => void;
  onDetachPane: (tabId: string, paneId: string) => void;
  onSplitPane: (tabId: string, paneId: string, dir: 'horizontal' | 'vertical') => void;
  onOpenSearch: () => void;
  onOpenSFTP: () => void;
  onExportLog: (session: SessionRecord, content: string) => void;
  onFontZoom: (delta: number) => void;
  onToast: (msg: string) => void;
}

const FULL_BOUNDS = { x: 0, y: 0, width: 1, height: 1 } as const;
const percent = (value: number) => `${value * 100}%`;

export const SplitWorkspace: React.FC<SplitWorkspaceProps> = (props) => {
  const board = useRef<HTMLDivElement>(null);
  const activeDragKeyRef = useRef<string | null>(null);
  const [draggingSplitId, setDraggingSplitId] = useState<string | null>(null);
  const { paneDrag } = props;

  const finishDividerDrag = useCallback(() => {
    const key = activeDragKeyRef.current;
    if (key) {
      activeDragKeyRef.current = null;
      terminalBus.endLayoutTransition(key);
    }
    setDraggingSplitId(null);
  }, []);

  useEffect(() => {
    return () => {
      finishDividerDrag();
    };
  }, [finishDividerDrag]);

  const activeId = paneDrag.hoverTab ?? props.activeTabId;
  const layouts = props.tabs.map((tab) => {
    const geo = paneGeometry(tab.root);
    const candidateZoomId =
      tab.id === activeId && props.zoomedPaneId !== undefined
        ? props.zoomedPaneId
        : props.zoomedPaneId && geo.panes.some((p) => p.leaf.paneId === props.zoomedPaneId)
          ? props.zoomedPaneId
          : (tab.zoomedPaneId ?? null);
    const hasZoom = Boolean(
      tab.root.type === 'split' &&
        candidateZoomId &&
        geo.panes.some((p) => p.leaf.paneId === candidateZoomId),
    );
    return {
      tab,
      ...geo,
      effectiveZoomId: hasZoom ? candidateZoomId : null,
      hasZoom,
    };
  });

  const active = layouts.find((l) => l.tab.id === activeId);
  const activeHasZoom = Boolean(active?.hasZoom);

  useEffect(() => {
    if (activeHasZoom && activeDragKeyRef.current) {
      finishDividerDrag();
    }
  }, [activeHasZoom, finishDividerDrag]);

  const profileNameById = new Map((props.profiles ?? []).map((p) => [p.id, p.name || p.host]));

  // Keep every pane in deterministic order keyed by paneId so reconnects, splits, and drags never remount or move xterm DOM nodes.
  const orderedSlots = layouts
    .flatMap(({ tab, panes, hasZoom, effectiveZoomId }) =>
      panes
        .map((p) => {
          const session = props.sessions[p.leaf.sessionId];
          if (!session) return null;
          return { tab, session, leaf: p.leaf, bounds: p.bounds, hasZoom, effectiveZoomId };
        })
        .filter((item): item is NonNullable<typeof item> => item !== null),
    )
    .sort((a, b) => a.leaf.paneId.localeCompare(b.leaf.paneId));

  return (
    <div className="workspace-layout" ref={board}>
      {orderedSlots.map(({ tab, session, leaf, bounds, hasZoom, effectiveZoomId }) => {
        const target = { tabId: tab.id, paneId: leaf.paneId };
        const tabVisible = tab.id === activeId;
        const isZoomed = Boolean(hasZoom && effectiveZoomId === leaf.paneId);
        const slotVisible = tabVisible && (!hasZoom || isZoomed);
        const effectiveBounds = isZoomed ? FULL_BOUNDS : bounds;
        const edge =
          slotVisible && paneDrag.preview?.paneId === leaf.paneId ? paneDrag.preview.edge : undefined;
        const jumpHostName = session.profile.jumpHostId
          ? profileNameById.get(session.profile.jumpHostId)
          : undefined;

        return (
          <div
            key={leaf.paneId}
            className="terminal-slot"
            data-drop-edge={edge}
            style={{
              display: slotVisible ? 'flex' : 'none',
              left: percent(effectiveBounds.x),
              top: percent(effectiveBounds.y),
              width: percent(effectiveBounds.width),
              height: percent(effectiveBounds.height),
            }}
            onDragOver={(e) => paneDrag.over(e, target)}
            onDragLeave={paneDrag.leave}
            onDrop={(e) => paneDrag.drop(e, target)}
          >
            <TerminalPane
              paneId={leaf.paneId}
              onDragPane={(e) => paneDrag.start(e, target)}
              session={session}
              jumpHostName={jumpHostName}
              settings={props.settings}
              visible={slotVisible}
              focused={slotVisible && tab.activePaneId === leaf.paneId}
              multiPane={tab.root.type === 'split'}
              isZoomed={isZoomed}
              onToggleZoomPane={props.onToggleZoomPane}
              onFocus={() => props.onFocusPane(tab.id, leaf.paneId)}
              onInput={(d) => props.onPaneInput(tab.id, leaf.paneId, session.id, d)}
              onResize={(c, r) => props.onPaneResize(session.id, c, r)}
              onCwdChange={(dir) => props.onPaneCwdChange(session.id, dir)}
              onSyncSftpCwd={props.onSyncSftpCwd}
              onProbeSession={props.onProbeSession}
              onTerminalProgress={props.onTerminalProgress}
              onTerminalBell={props.onTerminalBell}
              onTerminalTitle={props.onTerminalTitle}
              onReconnect={() => props.onReconnectPane(tab.id, leaf.paneId, session.id)}
              onCancelAutoReconnect={
                props.onCancelAutoReconnect
                  ? () => props.onCancelAutoReconnect?.(session.id)
                  : undefined
              }
              onEditProfile={
                props.onEditProfile ? () => props.onEditProfile?.(session.profile) : undefined
              }
              onClosePane={() => props.onClosePane(tab.id, leaf.paneId)}
              onDetachPane={() => props.onDetachPane(tab.id, leaf.paneId)}
              onSplit={(dir) => props.onSplitPane(tab.id, leaf.paneId, dir)}
              onOpenSearch={props.onOpenSearch}
              onOpenSFTP={props.onOpenSFTP}
              onExportLog={(content) => props.onExportLog(session, content)}
              onFontZoom={props.onFontZoom}
              onToast={props.onToast}
            />
          </div>
        );
      })}
      {!activeHasZoom &&
        active?.dividers.map(({ node, bounds }) => {
          const horizontal = node.direction === 'horizontal';
          const style: React.CSSProperties = horizontal
            ? {
                left: percent(bounds.x + bounds.width * node.ratio),
                top: percent(bounds.y),
                height: percent(bounds.height),
              }
            : {
                left: percent(bounds.x),
                top: percent(bounds.y + bounds.height * node.ratio),
                width: percent(bounds.width),
              };
          return (
            <div
              key={node.id}
              className={`split-handle ${node.direction} ${draggingSplitId === node.id ? 'dragging' : ''}`.trim()}
              style={style}
              role="separator"
              aria-orientation={horizontal ? 'vertical' : 'horizontal'}
              title="拖动调整分屏比例，双击均分"
              onPointerDown={(e) => {
                if (e.button !== 0) return;
                e.preventDefault();
                e.currentTarget.setPointerCapture(e.pointerId);
                const dragKey = `split-drag:${node.id}`;
                if (activeDragKeyRef.current && activeDragKeyRef.current !== dragKey) {
                  terminalBus.endLayoutTransition(activeDragKeyRef.current);
                  activeDragKeyRef.current = null;
                }
                if (!activeDragKeyRef.current) {
                  activeDragKeyRef.current = dragKey;
                  terminalBus.beginLayoutTransition(dragKey);
                }
                setDraggingSplitId(node.id);
              }}
              onPointerMove={(e) => {
                if (!board.current || !e.currentTarget.hasPointerCapture(e.pointerId)) return;
                const rect = board.current.getBoundingClientRect();
                const ratio = horizontal
                  ? ((e.clientX - rect.left) / Math.max(1, rect.width) - bounds.x) / bounds.width
                  : ((e.clientY - rect.top) / Math.max(1, rect.height) - bounds.y) / bounds.height;
                props.onRatioChange(active.tab.id, node.id, ratio);
              }}
              onPointerUp={(e) => {
                if (e.currentTarget.hasPointerCapture(e.pointerId)) {
                  e.currentTarget.releasePointerCapture(e.pointerId);
                }
                finishDividerDrag();
              }}
              onPointerCancel={finishDividerDrag}
              onLostPointerCapture={finishDividerDrag}
              onDoubleClick={(e) => {
                e.preventDefault();
                finishDividerDrag();
                if (props.onEqualizeSplit) {
                  props.onEqualizeSplit(node.id);
                } else {
                  props.onRatioChange(active.tab.id, node.id, 0.5);
                }
              }}
            />
          );
        })}
    </div>
  );
};
