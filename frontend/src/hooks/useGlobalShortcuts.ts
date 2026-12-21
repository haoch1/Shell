import { useEffect, type Dispatch, type MutableRefObject, type SetStateAction } from 'react';
import type { Profile, SessionRecord, WorkspaceTab } from '../types/shell';
import { collectLeaves } from '../lib/utils';
import { findAdjacentPane, type FocusDirection } from '../lib/paneLayout';
import { terminalBus } from '../lib/terminalBus';
import { getShortcutDigit, isAppShortcutEvent } from '../lib/shortcuts';
import type { SettingsTab } from '../components/SettingsModal';

interface ActiveLeafLike {
  paneId: string;
  sessionId: string;
}

interface UseGlobalShortcutsOptions {
  tabsRef: MutableRefObject<WorkspaceTab[]>;
  activeTabIdRef: MutableRefObject<string | null>;
  activeLeafRef: MutableRefObject<ActiveLeafLike | null>;
  sessionsRef: MutableRefObject<Record<string, SessionRecord>>;
  setTabs: Dispatch<SetStateAction<WorkspaceTab[]>>;
  setPaletteOpen: Dispatch<SetStateAction<boolean>>;
  setHostModal: (next: { open: boolean; profile: Profile | null }) => void;
  setSettingsModal: Dispatch<SetStateAction<{ open: boolean; tab: SettingsTab }>>;
  activateTab: (tab: WorkspaceTab) => void;
  toggleSidebar: () => void;
  openLocalTerminal: () => void;
  openTerminalSearch: () => void;
  handleSplitPane: (tabId: string, paneId: string, direction: 'horizontal' | 'vertical') => void;
  handleClosePane: (tabId: string, paneId: string) => void;
  handleToggleZoomPane: (paneId: string) => void;
}

const DIR_MAP: Record<string, FocusDirection> = {
  ArrowLeft: 'left',
  ArrowRight: 'right',
  ArrowUp: 'up',
  ArrowDown: 'down',
};

export function useGlobalShortcuts({
  tabsRef,
  activeTabIdRef,
  activeLeafRef,
  sessionsRef,
  setTabs,
  setPaletteOpen,
  setHostModal,
  setSettingsModal,
  activateTab,
  toggleSidebar,
  openLocalTerminal,
  openTerminalSearch,
  handleSplitPane,
  handleClosePane,
  handleToggleZoomPane,
}: UseGlobalShortcutsOptions) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing || !isAppShortcutEvent(e)) return;
      if (document.querySelector('.modal-backdrop, dialog[open]')) return;

      const mod = e.ctrlKey || e.metaKey;
      const key = e.key.toLowerCase();

      if (e.altKey && !mod && !e.shiftKey) {
        if (document.querySelector('.spotlight-backdrop')) return;
        const digit = getShortcutDigit(e);
        if (digit !== null) {
          const idx = digit - 1;
          if (tabsRef.current[idx]) {
            e.preventDefault();
            activateTab(tabsRef.current[idx]);
          }
          return;
        }
        const dir = DIR_MAP[e.key];
        if (dir) {
          const tab = tabsRef.current.find((t) => t.id === activeTabIdRef.current);
          if (tab && tab.root.type === 'split' && !tab.zoomedPaneId) {
            const nextPaneId = findAdjacentPane(tab.root, tab.activePaneId, dir);
            if (nextPaneId) {
              e.preventDefault();
              setTabs((prev) => prev.map((t) => (t.id === tab.id ? { ...t, activePaneId: nextPaneId } : t)));
              const targetLeaf = collectLeaves(tab.root).find((l) => l.paneId === nextPaneId);
              if (targetLeaf) {
                requestAnimationFrame(() => terminalBus.get(targetLeaf.sessionId)?.focus());
              }
            }
          }
        }
        return;
      }

      if (!mod || e.altKey) return;
      if (!e.shiftKey && (key === 'k' || e.code === 'KeyK')) {
        e.preventDefault();
        setPaletteOpen((v) => !v);
        return;
      }
      if (document.querySelector('.spotlight-backdrop')) return;
      if (!e.shiftKey && (key === 'n' || e.code === 'KeyN')) {
        e.preventDefault();
        setHostModal({ open: true, profile: null });
      } else if (!e.shiftKey && (key === 'b' || e.code === 'KeyB')) {
        e.preventDefault();
        toggleSidebar();
      } else if (!e.shiftKey && (e.key === ',' || e.code === 'Comma')) {
        e.preventDefault();
        setSettingsModal({ open: true, tab: 'appearance' });
      } else if (e.shiftKey && (key === 't' || e.code === 'KeyT')) {
        e.preventDefault();
        openLocalTerminal();
      } else if (e.shiftKey && (key === 'f' || e.code === 'KeyF')) {
        const curLeaf = activeLeafRef.current;
        if (curLeaf && sessionsRef.current[curLeaf.sessionId]) {
          e.preventDefault();
          openTerminalSearch();
        }
      } else if (e.shiftKey && (key === 'd' || e.code === 'KeyD')) {
        const tab = tabsRef.current.find((t) => t.id === activeTabIdRef.current);
        if (tab) {
          e.preventDefault();
          handleSplitPane(tab.id, tab.activePaneId, 'horizontal');
        }
      } else if (e.shiftKey && (key === 'e' || e.code === 'KeyE')) {
        const tab = tabsRef.current.find((t) => t.id === activeTabIdRef.current);
        if (tab) {
          e.preventDefault();
          handleSplitPane(tab.id, tab.activePaneId, 'vertical');
        }
      } else if (e.shiftKey && (key === 'w' || e.code === 'KeyW')) {
        const tab = tabsRef.current.find((t) => t.id === activeTabIdRef.current);
        if (tab) {
          e.preventDefault();
          handleClosePane(tab.id, tab.activePaneId);
        }
      } else if (e.shiftKey && (e.key === 'Enter' || e.code === 'Enter')) {
        const tab = tabsRef.current.find((t) => t.id === activeTabIdRef.current);
        if (tab && tab.root.type === 'split') {
          e.preventDefault();
          handleToggleZoomPane(tab.zoomedPaneId ?? tab.activePaneId);
        }
      } else if (!e.shiftKey) {
        const digit = getShortcutDigit(e);
        if (digit !== null && tabsRef.current[digit - 1]) {
          e.preventDefault();
          activateTab(tabsRef.current[digit - 1]);
          return;
        }
      }
      if (e.key === 'Tab' && tabsRef.current.length > 1) {
        e.preventDefault();
        const list = tabsRef.current;
        const curIdx = list.findIndex((t) => t.id === activeTabIdRef.current);
        const nextIdx = (curIdx + (e.shiftKey ? -1 : 1) + list.length) % list.length;
        activateTab(list[nextIdx]);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [
    activateTab,
    activeLeafRef,
    activeTabIdRef,
    handleClosePane,
    handleSplitPane,
    handleToggleZoomPane,
    openLocalTerminal,
    openTerminalSearch,
    sessionsRef,
    setHostModal,
    setPaletteOpen,
    setSettingsModal,
    setTabs,
    tabsRef,
    toggleSidebar,
  ]);
}
