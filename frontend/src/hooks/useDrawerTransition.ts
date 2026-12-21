import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { DrawerMode, SessionRecord } from '../types/shell';
import { terminalBus } from '../lib/terminalBus';
import { useLatestRef } from './useLatestRef';

export type DrawerPhase = 'closed' | 'opening' | 'open' | 'closing';

export function useDrawerTransition(activeSession: SessionRecord | undefined) {
  const [sidebarOpen, setSidebarOpen] = useState(true);
  const [drawer, setDrawer] = useState<DrawerMode>('none');
  const [renderedDrawer, setRenderedDrawer] = useState<DrawerMode>('none');
  const [drawerPhase, setDrawerPhase] = useState<DrawerPhase>('closed');

  const drawerRef = useLatestRef(drawer);
  const renderedDrawerRef = useLatestRef(renderedDrawer);
  const drawerPhaseRef = useLatestRef(drawerPhase);
  const drawerTimerRef = useRef<number | null>(null);
  const sidebarTimerRef = useRef<number | null>(null);
  const hasMountedDrawerRef = useRef(false);

  // Automatically reset SSH-only drawers when switching to a local terminal or disconnected session.
  useEffect(() => {
    if (
      (drawer === 'sftp' || drawer === 'tunnels') &&
      (!activeSession || activeSession.kind === 'local' || activeSession.state !== 'connected')
    ) {
      setDrawer('none');
    }
  }, [activeSession?.id, activeSession?.kind, activeSession?.state, drawer]);

  const visibleDrawer: DrawerMode =
    drawer === 'sftp'
      ? activeSession?.state === 'connected' && activeSession.kind !== 'local'
        ? 'sftp'
        : 'none'
      : drawer === 'tunnels'
        ? activeSession?.state === 'connected' && activeSession.kind !== 'local'
          ? 'tunnels'
          : 'none'
        : drawer === 'snippets'
          ? 'snippets'
          : 'none';

  const clearDrawerTimer = useCallback(() => {
    if (drawerTimerRef.current !== null) {
      window.clearTimeout(drawerTimerRef.current);
      drawerTimerRef.current = null;
    }
  }, []);

  const settleOpenDrawer = useCallback(() => {
    clearDrawerTimer();
    if (drawerPhaseRef.current === 'opening') {
      setDrawerPhase('open');
    }
  }, [clearDrawerTimer, drawerPhaseRef]);

  const finishCloseDrawer = useCallback(() => {
    clearDrawerTimer();
    if (drawerPhaseRef.current === 'closing') {
      setDrawerPhase('closed');
      setRenderedDrawer('none');
    }
  }, [clearDrawerTimer, drawerPhaseRef]);

  useEffect(() => {
    if (visibleDrawer !== 'none') {
      clearDrawerTimer();
      setRenderedDrawer(visibleDrawer);
      const cur = drawerPhaseRef.current;
      if (cur === 'closed' || cur === 'closing') {
        terminalBus.beginLayoutTransition('drawer');
        const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false;
        if (reduced) {
          setDrawerPhase('open');
        } else {
          setDrawerPhase('opening');
          drawerTimerRef.current = window.setTimeout(settleOpenDrawer, 240);
        }
      }
    } else {
      clearDrawerTimer();
      const cur = drawerPhaseRef.current;
      if (cur === 'opening' || cur === 'open') {
        terminalBus.beginLayoutTransition('drawer');
        const reduced = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ?? false;
        if (reduced) {
          setDrawerPhase('closed');
          setRenderedDrawer('none');
        } else {
          setDrawerPhase('closing');
          drawerTimerRef.current = window.setTimeout(finishCloseDrawer, 230);
        }
      } else if (cur === 'closed') {
        setRenderedDrawer('none');
      }
    }
    return clearDrawerTimer;
  }, [visibleDrawer, clearDrawerTimer, drawerPhaseRef, settleOpenDrawer, finishCloseDrawer]);

  useLayoutEffect(() => {
    if (!hasMountedDrawerRef.current) {
      hasMountedDrawerRef.current = true;
      if (drawerPhase === 'closed') return;
    }
    if (drawerPhase === 'open' || drawerPhase === 'closing' || drawerPhase === 'closed') {
      terminalBus.endLayoutTransition('drawer', { animateSettle: true });
    }
  }, [drawerPhase]);

  useEffect(() => {
    return () => {
      if (sidebarTimerRef.current !== null) {
        window.clearTimeout(sidebarTimerRef.current);
      }
      terminalBus.endLayoutTransition('drawer');
      terminalBus.endLayoutTransition('sidebar');
    };
  }, []);

  const finishSidebarTransition = useCallback(() => {
    if (sidebarTimerRef.current !== null) {
      window.clearTimeout(sidebarTimerRef.current);
      sidebarTimerRef.current = null;
    }
    terminalBus.endLayoutTransition('sidebar', { animateSettle: true });
  }, []);

  const toggleSidebar = useCallback(() => {
    terminalBus.beginLayoutTransition('sidebar');
    if (sidebarTimerRef.current !== null) {
      window.clearTimeout(sidebarTimerRef.current);
    }
    sidebarTimerRef.current = window.setTimeout(finishSidebarTransition, 220);
    setSidebarOpen((v) => !v);
  }, [finishSidebarTransition]);

  const handleCloseDrawer = useCallback(() => setDrawer('none'), []);
  const handleOpenSftpDrawer = useCallback(() => setDrawer('sftp'), []);

  return {
    sidebarOpen,
    toggleSidebar,
    finishSidebarTransition,
    drawer,
    setDrawer,
    drawerRef,
    renderedDrawer,
    renderedDrawerRef,
    drawerPhase,
    settleOpenDrawer,
    finishCloseDrawer,
    handleCloseDrawer,
    handleOpenSftpDrawer,
  };
}
