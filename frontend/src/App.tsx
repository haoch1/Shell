import React, { Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Radio } from 'lucide-react';
import type {
  AgentApprovalRequest,
  AgentStatusView,
  ChallengeRequest,
  DrawerMode,
  HostVerifyRequest,
  LocalShellProfile,
  Profile,
  SessionRecord,
  Snippet,
  TunnelRule,
} from './types/shell';
import { errorMessage, getApi, hasDesktopBridge } from './lib/bridge';
import { sameSessionTarget } from './lib/sessionAttempt';
import { toastStore } from './lib/runtimeStores';
import { extractSnippetVarSpecs, shellQuoteArg } from './lib/utils';
import { Titlebar } from './components/Titlebar';
import { Sidebar } from './components/Sidebar';
import { WelcomeView } from './components/WelcomeView';
import { usePaneDrag } from './lib/usePaneDrag';
import { StatusBar } from './components/StatusBar';
import { ToastHost } from './components/ToastHost';
import { ConfirmDialog } from './components/ui/ConfirmDialog';
import { TooltipProvider } from './components/ui/Tooltip';
import type { SettingsTab } from './components/SettingsModal';
import { useLatestRef } from './hooks/useLatestRef';
import { useSettingsAndTheme } from './hooks/useSettingsAndTheme';
import { useAppUpdater } from './hooks/useAppUpdater';
import { useDrawerTransition } from './hooks/useDrawerTransition';
import { useSessionManager, type SplitPickerState, type SplitTarget } from './hooks/useSessionManager';
import { useDesktopEvents } from './hooks/useDesktopEvents';
import { useGlobalShortcuts } from './hooks/useGlobalShortcuts';

const loadSplitWorkspace = () => import('./components/SplitWorkspace');
const SplitWorkspace = React.lazy(() => loadSplitWorkspace().then((m) => ({ default: m.SplitWorkspace })));
const SftpDrawer = React.lazy(() => import('./components/SftpDrawer').then((m) => ({ default: m.SftpDrawer })));
const TunnelsDrawer = React.lazy(() => import('./components/TunnelsDrawer').then((m) => ({ default: m.TunnelsDrawer })));
const SnippetsDrawer = React.lazy(() => import('./components/SnippetsDrawer').then((m) => ({ default: m.SnippetsDrawer })));
const HostModal = React.lazy(() => import('./components/HostModal').then((m) => ({ default: m.HostModal })));
const CommandPalette = React.lazy(() => import('./components/CommandPalette').then((m) => ({ default: m.CommandPalette })));
const SSHConfigImportModal = React.lazy(() =>
  import('./components/SSHConfigImportModal').then((m) => ({ default: m.SSHConfigImportModal })),
);
const HostExportModal = React.lazy(() =>
  import('./components/HostExportModal').then((m) => ({ default: m.HostExportModal })),
);
const SettingsModal = React.lazy(() => import('./components/SettingsModal').then((m) => ({ default: m.SettingsModal })));
const RemoteEditorModal = React.lazy(() =>
  import('./components/RemoteEditorModal').then((m) => ({ default: m.RemoteEditorModal })),
);
const TerminalSearchBar = React.lazy(() =>
  import('./components/TerminalSearchBar').then((m) => ({ default: m.TerminalSearchBar })),
);
const VerifyHostDialog = React.lazy(() =>
  import('./components/SecurityDialogs').then((m) => ({ default: m.VerifyHostDialog })),
);
const ChallengeDialog = React.lazy(() =>
  import('./components/SecurityDialogs').then((m) => ({ default: m.ChallengeDialog })),
);
const AgentApprovalDialog = React.lazy(() =>
  import('./components/AgentApprovalDialog').then((m) => ({ default: m.AgentApprovalDialog })),
);
const SnippetVarModal = React.lazy(() =>
  import('./components/SnippetVarModal').then((m) => ({ default: m.SnippetVarModal })),
);

const EMPTY_GROUP_ORDER: string[] = [];

const DEFAULT_PREVIEW_LOCAL_SHELLS: LocalShellProfile[] = [
  { id: 'pwsh', name: 'PowerShell 7', command: 'pwsh.exe', args: ['-NoLogo'], icon: 'powershell', category: 'shell', isDefault: true },
  { id: 'powershell', name: 'Windows PowerShell', command: 'powershell.exe', args: ['-NoLogo'], icon: 'powershell', category: 'shell' },
  { id: 'cmd', name: '命令提示符', command: 'cmd.exe', icon: 'cmd', category: 'shell' },
  { id: 'git-bash', name: 'Git Bash', command: 'bash.exe', args: ['--login', '-i'], icon: 'git', category: 'shell' },
  { id: 'wsl:Ubuntu', name: 'WSL · Ubuntu', command: 'wsl.exe', args: ['-d', 'Ubuntu', '--cd', '~'], icon: 'ubuntu', category: 'wsl' },
];

export const App: React.FC = () => {
  const [profiles, setProfiles] = useState<Profile[]>([]);
  const [snippets, setSnippets] = useState<Snippet[]>([]);
  const [localShells, setLocalShells] = useState<LocalShellProfile[]>(() =>
    hasDesktopBridge() ? [] : DEFAULT_PREVIEW_LOCAL_SHELLS,
  );
  const [agentStatus, setAgentStatus] = useState<AgentStatusView | null>(null);
  const [searchOpen, setSearchOpen] = useState(false);
  const [searchFocusNonce, setSearchFocusNonce] = useState(0);

  // Modals
  const [hostModal, updateHostModal] = useState<{ open: boolean; profile: Profile | null; split?: SplitTarget }>({
    open: false,
    profile: null,
  });
  const promptForVisibleConnect = useRef('');
  const hostModalGeneration = useRef(0);
  const setHostModal = useCallback((next: typeof hostModal, requestedProfile = '') => {
    hostModalGeneration.current++;
    const previous = promptForVisibleConnect.current;
    promptForVisibleConnect.current = requestedProfile;
    if (previous && previous !== requestedProfile) {
      void getApi().CancelVisibleConnect(previous).catch(() => {});
    }
    updateHostModal(next);
  }, []);

  const [paletteOpen, setPaletteOpen] = useState(false);
  const [splitPicker, setSplitPicker] = useState<SplitPickerState | null>(null);
  const [importOpen, setImportOpen] = useState(false);
  const [exportIds, setExportIds] = useState<string[] | null>(null);
  const [settingsModal, setSettingsModal] = useState<{ open: boolean; tab: SettingsTab }>({
    open: false,
    tab: 'appearance',
  });
  const [editorTarget, setEditorTarget] = useState<{ sessionId: string; remotePath: string } | null>(null);
  const [confirmDelete, setConfirmDelete] = useState<Profile | null>(null);
  const [sftpRefreshToken, setSftpRefreshToken] = useState(0);
  const [sftpNavNonce, setSftpNavNonce] = useState(0);
  const [snippetVarPrompt, setSnippetVarPrompt] = useState<{
    snippet: Snippet;
    mode: 'insert' | 'run';
  } | null>(null);

  // Security & Agent Approval dialogs
  const [verifyQueue, setVerifyQueue] = useState<HostVerifyRequest[]>([]);
  const [challengeQueue, setChallengeQueue] = useState<ChallengeRequest[]>([]);
  const [approvalQueue, setApprovalQueue] = useState<AgentApprovalRequest[]>([]);

  const profilesRef = useLatestRef(profiles);
  const localShellsRef = useLatestRef(localShells);
  const clearSshDrawersRef = useRef<() => void>(() => {});
  const onClearSshDrawers = useCallback(() => clearSshDrawersRef.current(), []);

  const toast = useCallback((text: string) => {
    toastStore.push(text);
  }, []);

  // Warm the SplitWorkspace + xterm bundle during idle time after first paint so the first connect feels instant.
  useEffect(() => {
    const w = window as Window & {
      requestIdleCallback?: (cb: () => void, opts?: { timeout?: number }) => number;
      cancelIdleCallback?: (id: number) => void;
    };
    if (typeof w.requestIdleCallback === 'function') {
      const id = w.requestIdleCallback(
        () => {
          void loadSplitWorkspace();
        },
        { timeout: 1500 },
      );
      return () => w.cancelIdleCallback?.(id);
    }
    const timer = window.setTimeout(() => {
      void loadSplitWorkspace();
    }, 350);
    return () => window.clearTimeout(timer);
  }, []);

  const {
    settings,
    settingsRef,
    settingsLoaded,
    settingsRevisionRef,
    effectiveDark,
    workspaceSettings,
    applyLoadedSettings,
    applyExternalSettings,
    updateSettings,
    handleReorderGroups,
    handleToggleHideIp,
    handleToggleTheme,
    handleFontZoom,
  } = useSettingsAndTheme(toast);

  const reloadData = useCallback(async () => {
    if (!hasDesktopBridge()) {
      setLocalShells((cur) => (cur.length > 0 ? cur : DEFAULT_PREVIEW_LOCAL_SHELLS));
      return;
    }
    const revBefore = settingsRevisionRef.current;
    const api = getApi();
    const [profs, snips, cfg, agSt, shells] = await Promise.all([
      api.Profiles().catch(() => []),
      api.Snippets().catch(() => []),
      api.GetSettings().catch(() => null),
      api.GetAgentStatus().catch(() => null),
      typeof api.LocalShells === 'function' ? api.LocalShells().catch(() => null) : Promise.resolve(null),
    ]);
    setProfiles(profs || []);
    setSnippets(snips || []);
    if (Array.isArray(shells) && shells.length > 0) {
      setLocalShells(shells);
    } else if (typeof api.LocalShells !== 'function') {
      setLocalShells((cur) => (cur.length > 0 ? cur : DEFAULT_PREVIEW_LOCAL_SHELLS));
    }
    applyLoadedSettings(cfg, revBefore);
    if (agSt) setAgentStatus(agSt);
  }, [applyLoadedSettings, settingsRevisionRef]);

  useEffect(() => {
    void reloadData();
  }, [reloadData]);

  const {
    updateInfo,
    updateProgress,
    checkingUpdate,
    updatingApp,
    updateError,
    handleCheckUpdate,
    handleApplyUpdate,
  } = useAppUpdater({
    settingsLoaded,
    autoCheckUpdate: settings.autoCheckUpdate,
    toast,
  });

  const sessionMgr = useSessionManager({
    profiles,
    profilesRef,
    setProfiles,
    localShellsRef,
    settings,
    settingsRef,
    setHostModal,
    setPaletteOpen,
    splitPicker,
    setSplitPicker,
    setSearchOpen,
    setVerifyQueue,
    setChallengeQueue,
    onClearSshDrawers,
    toast,
  });

  const {
    sidebarOpen,
    toggleSidebar,
    finishSidebarTransition,
    drawer,
    setDrawer,
    renderedDrawer,
    renderedDrawerRef,
    drawerPhase,
    settleOpenDrawer,
    finishCloseDrawer,
    handleCloseDrawer,
    handleOpenSftpDrawer,
  } = useDrawerTransition(sessionMgr.activeSession);

  clearSshDrawersRef.current = () => {
    setDrawer((cur) => (cur === 'sftp' || cur === 'tunnels' ? 'none' : cur));
  };

  useDesktopEvents({
    sessionsRef: sessionMgr.sessionsRef,
    setSessions: sessionMgr.setSessions,
    tabsRef: sessionMgr.tabsRef,
    setTabs: sessionMgr.setTabs,
    setActiveTabId: sessionMgr.setActiveTabId,
    profilesRef,
    setProfiles,
    settingsRef,
    wsMapRef: sessionMgr.wsMapRef,
    activeSession: sessionMgr.activeSession,
    showTelemetry: settings.showTelemetry,
    setVerifyQueue,
    setChallengeQueue,
    setApprovalQueue,
    setAgentStatus,
    setSearchOpen,
    setHostModal,
    setSettingsModal,
    applyExternalSettings,
    connectOrPromptProfile: sessionMgr.connectOrPromptProfile,
    scheduleAutoReconnect: sessionMgr.scheduleAutoReconnect,
    toast,
  });

  const openTerminalSearch = useCallback(() => {
    setSearchOpen(true);
    setSearchFocusNonce((n) => n + 1);
  }, []);

  useGlobalShortcuts({
    tabsRef: sessionMgr.tabsRef,
    activeTabIdRef: sessionMgr.activeTabIdRef,
    activeLeafRef: sessionMgr.activeLeafRef,
    sessionsRef: sessionMgr.sessionsRef,
    setTabs: sessionMgr.setTabs,
    setPaletteOpen,
    setHostModal,
    setSettingsModal,
    activateTab: sessionMgr.activateTab,
    toggleSidebar,
    openLocalTerminal: sessionMgr.openLocalTerminal,
    openTerminalSearch,
    handleSplitPane: sessionMgr.handleSplitPane,
    handleClosePane: sessionMgr.handleClosePane,
    handleToggleZoomPane: sessionMgr.handleToggleZoomPane,
  });

  const paneDrag = usePaneDrag(sessionMgr.tabs, sessionMgr.handleMovePane);

  const openSftpAtDir = useCallback(
    (dir: string) => {
      const leaf = sessionMgr.activeLeafRef.current;
      const targetSession = leaf ? sessionMgr.sessionsRef.current[leaf.sessionId] : undefined;
      if (!targetSession || targetSession.kind === 'local' || targetSession.state !== 'connected') {
        return;
      }
      const cleanDir = dir.trim();
      if (cleanDir) {
        sessionMgr.setSessions((prev) => {
          const cur = prev[targetSession.id];
          if (!cur || cur.sftpDir === cleanDir) return prev;
          return { ...prev, [targetSession.id]: { ...cur, sftpDir: cleanDir } };
        });
      }
      if (renderedDrawerRef.current === 'sftp') {
        setSftpNavNonce((n) => n + 1);
      }
      setDrawer('sftp');
    },
    [renderedDrawerRef, sessionMgr.activeLeafRef, sessionMgr.sessionsRef, sessionMgr.setSessions, setDrawer],
  );

  const toggleDrawer = useCallback(
    (mode: DrawerMode) => {
      const leaf = sessionMgr.activeLeafRef.current;
      const sess = leaf ? sessionMgr.sessionsRef.current[leaf.sessionId] : undefined;
      if (sess?.kind === 'local' && (mode === 'sftp' || mode === 'tunnels')) {
        return;
      }
      setDrawer((prev) => (prev === mode ? 'none' : mode));
    },
    [sessionMgr.activeLeafRef, sessionMgr.sessionsRef, setDrawer],
  );

  const existingGroups = useMemo(
    () => [...new Set(profiles.map((p) => p.group?.trim()).filter((g): g is string => Boolean(g)))],
    [profiles],
  );

  const handleQuickConnect = useCallback(
    (target: { user: string; host: string; port: number }, split?: SplitTarget) => {
      setHostModal({
        open: true,
        split,
        profile: {
          id: '',
          name: target.host,
          host: target.host,
          port: target.port,
          user: target.user,
          auth: 'password',
        },
      });
    },
    [setHostModal],
  );

  const handleSaveHost = async (
    p: Profile,
    secret: string,
    remember: boolean,
    keepExisting: boolean,
    andConnect: boolean,
  ) => {
    const generation = hostModalGeneration.current;
    const api = getApi();
    const stored =
      typeof api.SaveProfileWithSecret === 'function'
        ? await api.SaveProfileWithSecret(p, secret, remember, keepExisting)
        : await api.SaveProfile(p);
    if (hostModalGeneration.current !== generation) {
      await reloadData();
      return;
    }
    let requestedProfile = '';
    if (
      andConnect &&
      promptForVisibleConnect.current === stored.id &&
      hostModal.profile &&
      sameSessionTarget(stored, hostModal.profile)
    ) {
      requestedProfile = stored.id;
      promptForVisibleConnect.current = '';
    }
    setHostModal({ open: false, profile: null });
    if (andConnect) {
      sessionMgr.openSession(stored, secret, remember, requestedProfile, hostModal.split);
    } else {
      toast(`已保存主机「${stored.name}」`);
    }
    await reloadData();
  };

  const handleDeleteHost = async (p: Profile) => {
    await getApi().DeleteProfile(p.id);
    setConfirmDelete(null);
    setHostModal({ open: false, profile: null });
    await reloadData();
    toast(`已删除主机「${p.name}」`);
  };

  const handleBatchDeleteHosts = useCallback(
    async (ids: string[]) => {
      if (!ids.length) return;
      await getApi().DeleteProfiles(ids);
      await reloadData();
      toast(`已批量删除 ${ids.length} 台主机`);
    },
    [reloadData, toast],
  );

  const handleBatchGroupHosts = useCallback(
    async (ids: string[], group: string) => {
      if (!ids.length) return;
      const clean = group.trim();
      const api = getApi();
      if (typeof api.SetProfilesGroup === 'function') {
        await api.SetProfilesGroup(ids, clean);
      } else {
        const idSet = new Set(ids);
        for (const p of profilesRef.current) {
          if (idSet.has(p.id)) {
            await api.SaveProfile({ ...p, group: clean });
          }
        }
      }
      await reloadData();
      toast(clean ? `已将 ${ids.length} 台主机移至分组「${clean}」` : `已将 ${ids.length} 台主机移出分组`);
    },
    [profilesRef, reloadData, toast],
  );

  const handleSaveProfileTunnels = useCallback(
    async (p: Profile, tunnels: TunnelRule[]) => {
      await getApi().SaveProfile({ ...p, tunnels });
      await reloadData();
    },
    [reloadData],
  );

  const handleRunPaletteSnippet = useCallback(
    (snippet: Snippet, execute = false) => {
      if (extractSnippetVarSpecs(snippet.command).length > 0) {
        setSnippetVarPrompt({ snippet, mode: execute ? 'run' : 'insert' });
        return;
      }
      sessionMgr.sendCommandToActive(snippet.command, Boolean(execute));
    },
    [sessionMgr.sendCommandToActive],
  );

  const handleOpenPalette = useCallback(() => setPaletteOpen(true), []);
  const handleCloseSearch = useCallback(() => setSearchOpen(false), []);
  const handleOpenTunnels = useCallback(() => toggleDrawer('tunnels'), [toggleDrawer]);
  const handleToggleSftp = useCallback(() => toggleDrawer('sftp'), [toggleDrawer]);
  const handleOpenAgentSettings = useCallback(() => setSettingsModal({ open: true, tab: 'agent' }), []);
  const handleOpenImportSSH = useCallback(() => setImportOpen(true), []);
  const handleAddHost = useCallback(() => setHostModal({ open: true, profile: null }), [setHostModal]);
  const handleEditHost = useCallback((p: Profile) => setHostModal({ open: true, profile: p }), [setHostModal]);
  const handleRequestDeleteHost = useCallback((p: Profile) => setConfirmDelete(p), []);
  const dismissConfirmDelete = useCallback(() => setConfirmDelete(null), []);
  const handleOpenSettings = useCallback((tab: SettingsTab = 'appearance') => setSettingsModal({ open: true, tab }), []);
  const handleConnectHost = useCallback(
    (p: Profile) => sessionMgr.connectOrPromptProfile(p, false),
    [sessionMgr.connectOrPromptProfile],
  );
  const handleConnectNewSession = useCallback(
    (p: Profile) => sessionMgr.connectOrPromptProfile(p, true),
    [sessionMgr.connectOrPromptProfile],
  );
  const handleDuplicateHost = useCallback(
    async (p: Profile) => {
      await getApi().DuplicateProfile(p.id);
      await reloadData();
      toast(`已复制「${p.name}」`);
    },
    [reloadData, toast],
  );
  const handleTogglePin = useCallback(
    async (p: Profile) => {
      await getApi().SaveProfile({ ...p, pinned: !p.pinned });
      await reloadData();
    },
    [reloadData],
  );
  const handleEditLatestProfile = useCallback(
    (profile: Profile) => {
      const latest = profilesRef.current.find((p) => p.id === profile.id) ?? profile;
      setHostModal({ open: true, profile: latest });
    },
    [profilesRef, setHostModal],
  );
  const handleExportLog = useCallback(
    async (sess: SessionRecord, content: string) => {
      try {
        const dest = await getApi().SaveTranscript(`${sess.profile.name}.log`, content);
        if (dest) toast('终端日志已导出');
      } catch (ex) {
        toast(errorMessage(ex));
      }
    },
    [toast],
  );

  const activeSession = sessionMgr.activeSession;
  const activeSessionId = activeSession?.id;
  const handleActiveSftpDirChange = useCallback(
    (dir: string) => {
      if (activeSessionId) sessionMgr.handleSftpDirChange(activeSessionId, dir);
    },
    [activeSessionId, sessionMgr.handleSftpDirChange],
  );
  const handleCdInTerminal = useCallback(
    (dir: string) => {
      sessionMgr.sendCommandToActive(`cd ${shellQuoteArg(dir)}`, true);
    },
    [sessionMgr.sendCommandToActive],
  );
  const handleInsertPathToTerminal = useCallback(
    (quoted: string) => {
      sessionMgr.sendCommandToActive(quoted, false);
    },
    [sessionMgr.sendCommandToActive],
  );
  const handleEditRemoteFile = useCallback(
    (remotePath: string) => {
      if (activeSessionId) setEditorTarget({ sessionId: activeSessionId, remotePath });
    },
    [activeSessionId],
  );
  const handleActiveTunnelsChanged = useCallback(
    (count: number) => {
      if (activeSessionId) sessionMgr.updateTunnelsCount(activeSessionId, count);
    },
    [activeSessionId, sessionMgr.updateTunnelsCount],
  );
  const handleSaveSnippet = useCallback(
    async (s: Snippet) => {
      await getApi().SaveSnippet(s);
      setSnippets(await getApi().Snippets());
      toast('命令片段已保存');
    },
    [toast],
  );
  const handleDeleteSnippet = useCallback(
    async (id: string) => {
      await getApi().DeleteSnippet(id);
      setSnippets(await getApi().Snippets());
      toast('已删除命令片段');
    },
    [toast],
  );

  const activeVerify = verifyQueue[0] ?? null;
  const activeChallenge = !activeVerify ? challengeQueue[0] ?? null : null;
  const activeApproval = !activeVerify && !activeChallenge ? approvalQueue[0] ?? null : null;

  return (
    <TooltipProvider>
      <div className="app-frame">
        <Titlebar
          paneDrag={paneDrag}
          sidebarOpen={sidebarOpen}
          onToggleSidebar={toggleSidebar}
          profiles={profiles}
          tabs={sessionMgr.tabs}
          activeTabId={sessionMgr.activeTabId}
          sessions={sessionMgr.sessions}
          drawer={drawer}
          hideHostIp={Boolean(settings.hideHostIp)}
          onSelectTab={sessionMgr.handleSelectTab}
          onCloseTab={sessionMgr.handleCloseTab}
          onCloseOtherTabs={sessionMgr.handleCloseOtherTabs}
          onCloseAllTabs={sessionMgr.handleCloseAllTabs}
          onCloneTab={sessionMgr.handleCloneTab}
          onReconnectTab={sessionMgr.handleReconnectTab}
          onProbeTab={sessionMgr.handleProbeTab}
          tabMetaById={sessionMgr.tabMetaById}
          onDetachPane={sessionMgr.handleDetachPane}
          onSplit={sessionMgr.handleSplitFromToolbar}
          onToggleBroadcast={sessionMgr.handleToggleBroadcast}
          onOpenSearch={openTerminalSearch}
          onToggleDrawer={toggleDrawer}
          onOpenPalette={handleOpenPalette}
        />

        <div className="app-body">
          <Sidebar
            open={sidebarOpen}
            onWidthTransitionEnd={finishSidebarTransition}
            livePanesByProfile={sessionMgr.livePanesByProfile}
            onDragPane={paneDrag.start}
            profiles={profiles}
            groupOrder={settings.groupOrder ?? EMPTY_GROUP_ORDER}
            onReorderGroups={handleReorderGroups}
            activeProfileId={activeSession?.profile.id}
            hasUpdate={Boolean(updateInfo?.hasUpdate)}
            onConnect={handleConnectHost}
            onConnectNewSession={handleConnectNewSession}
            onQuickConnect={handleQuickConnect}
            onAddHost={handleAddHost}
            onEditHost={handleEditHost}
            onDuplicateHost={handleDuplicateHost}
            onDeleteHost={handleRequestDeleteHost}
            onBatchDeleteHosts={handleBatchDeleteHosts}
            onBatchGroupHosts={handleBatchGroupHosts}
            onTogglePin={handleTogglePin}
            onOpenImportSSH={handleOpenImportSSH}
            onOpenExportHosts={setExportIds}
            onOpenSettings={handleOpenSettings}
            isDark={effectiveDark}
            hideHostIp={Boolean(settings.hideHostIp)}
            onToggleHideIp={handleToggleHideIp}
            onToggleTheme={handleToggleTheme}
            onToast={toast}
          />

          <main className="workspace-col">
            {sessionMgr.activeTab?.broadcast && (
              <div className="broadcast-banner">
                <Radio size={13} />
                <span>广播输入已开启：您的按键将同步发送到当前标签的 {sessionMgr.activeLeaves.length} 个分屏</span>
                <button
                  type="button"
                  className="btn btn-sm"
                  style={{ height: 20, padding: '0 8px', fontSize: 11 }}
                  onClick={() => {
                    const curId = sessionMgr.activeTab?.id;
                    if (!curId) return;
                    sessionMgr.setTabs((prev) => prev.map((t) => (t.id === curId ? { ...t, broadcast: false } : t)));
                  }}
                >
                  关闭广播
                </button>
              </div>
            )}

            <div
              className={`stage-wrap drawer-phase-${drawerPhase} ${drawerPhase === 'opening' || drawerPhase === 'open' ? 'has-drawer-open' : ''} ${drawerPhase === 'opening' || drawerPhase === 'closing' ? 'is-drawer-transitioning' : ''}`.trim()}
            >
              <div className="terminal-stage">
                {sessionMgr.tabs.length === 0 ? (
                  <WelcomeView
                    hasProfiles={profiles.length > 0}
                    onQuickConnect={handleQuickConnect}
                    onNewConnection={handleAddHost}
                    onImportSSH={handleOpenImportSSH}
                  />
                ) : (
                  <Suspense fallback={null}>
                    <SplitWorkspace
                      tabs={sessionMgr.tabs}
                      activeTabId={sessionMgr.activeTabId}
                      paneDrag={paneDrag}
                      profiles={profiles}
                      sessions={sessionMgr.sessions}
                      settings={workspaceSettings}
                      zoomedPaneId={sessionMgr.activeTab?.zoomedPaneId ?? null}
                      onFocusPane={sessionMgr.handleFocusPane}
                      onRatioChange={sessionMgr.handleRatioChange}
                      onEqualizeSplit={sessionMgr.handleEqualizeSplit}
                      onToggleZoomPane={sessionMgr.handleToggleZoomPane}
                      onPaneInput={sessionMgr.handlePaneInput}
                      onPaneResize={sessionMgr.handlePaneResize}
                      onPaneCwdChange={sessionMgr.handlePaneCwdChange}
                      onSyncSftpCwd={openSftpAtDir}
                      onProbeSession={sessionMgr.handleProbeSessionVoid}
                      onTerminalProgress={sessionMgr.handleTerminalProgress}
                      onTerminalBell={sessionMgr.handleTerminalBell}
                      onTerminalTitle={sessionMgr.handleTerminalTitle}
                      onReconnectPane={sessionMgr.handleReconnectPane}
                      onCancelAutoReconnect={sessionMgr.cancelAutoReconnect}
                      onEditProfile={handleEditLatestProfile}
                      onClosePane={sessionMgr.handleClosePane}
                      onDetachPane={sessionMgr.handleDetachPane}
                      onSplitPane={sessionMgr.handleSplitPane}
                      onOpenSearch={openTerminalSearch}
                      onOpenSFTP={handleOpenSftpDrawer}
                      onExportLog={handleExportLog}
                      onFontZoom={handleFontZoom}
                    />
                  </Suspense>
                )}
              </div>

              {searchOpen && activeSession && (
                <Suspense fallback={null}>
                  <TerminalSearchBar
                    sessionId={activeSession.id}
                    focusNonce={searchFocusNonce}
                    themeIsDark={effectiveDark}
                    onClose={handleCloseSearch}
                  />
                </Suspense>
              )}

              <aside
                className={`right-drawer-shell phase-${drawerPhase} ${drawerPhase === 'opening' || drawerPhase === 'open' ? 'is-open' : ''}`.trim()}
                aria-hidden={drawerPhase === 'closed' || drawerPhase === 'closing' || undefined}
                onAnimationEnd={(e) => {
                  if (e.target !== e.currentTarget) return;
                  if (e.animationName === 'rightDrawerSlideIn') settleOpenDrawer();
                  else if (e.animationName === 'rightDrawerSlideOut') finishCloseDrawer();
                }}
              >
                {renderedDrawer !== 'none' && (
                  <div key={renderedDrawer} className="right-drawer-inner">
                    <Suspense fallback={null}>
                      {renderedDrawer === 'sftp' && activeSession && activeSession.kind !== 'local' && (
                        <SftpDrawer
                          key={`${activeSession.id}:${sftpNavNonce}`}
                          session={activeSession}
                          termCwd={activeSession.termCwd}
                          refreshToken={sftpRefreshToken}
                          onClose={handleCloseDrawer}
                          onUpdateDir={handleActiveSftpDirChange}
                          onCdInTerminal={handleCdInTerminal}
                          onInsertPathToTerminal={handleInsertPathToTerminal}
                          onEditFile={handleEditRemoteFile}
                          onToast={toast}
                        />
                      )}

                      {renderedDrawer === 'tunnels' && activeSession && activeSession.kind !== 'local' && (
                        <TunnelsDrawer
                          key={activeSession.id}
                          session={activeSession}
                          profile={sessionMgr.activeProfile}
                          onClose={handleCloseDrawer}
                          onSaveProfileTunnels={handleSaveProfileTunnels}
                          onTunnelsChanged={handleActiveTunnelsChanged}
                          onToast={toast}
                        />
                      )}

                      {renderedDrawer === 'snippets' && (
                        <SnippetsDrawer
                          snippets={snippets}
                          hasActiveSession={activeSession?.state === 'connected'}
                          onClose={handleCloseDrawer}
                          onInsertCommand={sessionMgr.sendCommandToActive}
                          onSaveSnippet={handleSaveSnippet}
                          onDeleteSnippet={handleDeleteSnippet}
                          onToast={toast}
                        />
                      )}
                    </Suspense>
                  </div>
                )}
              </aside>
            </div>

            <StatusBar
              session={activeSession}
              jumpHostName={sessionMgr.jumpHostName}
              showTelemetry={settings.showTelemetry}
              hideHostIp={Boolean(settings.hideHostIp)}
              activeTunnelsCount={activeSession ? sessionMgr.tunnelsCountBySession[activeSession.id] ?? 0 : 0}
              agentStatus={agentStatus}
              onOpenTunnels={handleOpenTunnels}
              onOpenAgentSettings={handleOpenAgentSettings}
              onOpenSftpAtDir={openSftpAtDir}
              onProbeSession={sessionMgr.handleProbeSessionVoid}
            />
          </main>
        </div>

        {hostModal.open && (
          <Suspense fallback={null}>
            <HostModal
              key={hostModal.profile?.id || 'new-host'}
              profile={hostModal.profile}
              allProfiles={profiles}
              existingGroups={existingGroups}
              defaultKeepAlive={settings.defaultKeepAlive}
              onClose={() => setHostModal({ open: false, profile: null })}
              onSave={handleSaveHost}
              onDelete={handleRequestDeleteHost}
            />
          </Suspense>
        )}

        {(paletteOpen || splitPicker) && (
          <Suspense fallback={null}>
            <CommandPalette
              key={splitPicker ? `split-${splitPicker.target.paneId}` : 'commands'}
              splitSource={splitPicker?.source}
              splitSourceLocalShell={splitPicker?.sourceLocalShell}
              tabs={sessionMgr.tabs}
              activeTabId={sessionMgr.activeTabId}
              onSelectTab={sessionMgr.handleSelectTab}
              closedTabs={sessionMgr.closedTabs}
              onReopenClosedTab={sessionMgr.handleReopenClosedTab}
              profiles={profiles}
              localShells={localShells}
              defaultLocalShellId={settings.defaultLocalShell}
              snippets={snippets}
              hasActiveSession={activeSession?.state === 'connected'}
              isActiveLocalSession={activeSession?.kind === 'local'}
              isDark={effectiveDark}
              hideHostIp={Boolean(settings.hideHostIp)}
              onClose={() => {
                setPaletteOpen(false);
                setSplitPicker(null);
              }}
              onCloseRestoreFocus={sessionMgr.restoreActiveTerminalFocus}
              onConnectProfile={splitPicker ? sessionMgr.chooseSplitProfile : sessionMgr.connectOrPromptProfile}
              onQuickConnect={(target) => handleQuickConnect(target, splitPicker?.target)}
              onOpenLocalTerminal={(shellId) => sessionMgr.openLocalTerminal(shellId, splitPicker?.target)}
              onRunSnippet={handleRunPaletteSnippet}
              onNewHost={() => setHostModal({ open: true, profile: null, split: splitPicker?.target })}
              onImportSSH={handleOpenImportSSH}
              onSplit={(dir) =>
                sessionMgr.activeTab &&
                sessionMgr.activeLeaf &&
                sessionMgr.handleSplitPane(sessionMgr.activeTab.id, sessionMgr.activeLeaf.paneId, dir)
              }
              onToggleSFTP={handleToggleSftp}
              onToggleTunnels={handleOpenTunnels}
              onToggleTheme={handleToggleTheme}
              onOpenSettings={handleOpenSettings}
            />
          </Suspense>
        )}

        {importOpen && (
          <Suspense fallback={null}>
            <SSHConfigImportModal
              onClose={() => setImportOpen(false)}
              onImported={(count) => {
                void reloadData();
                toast(`成功导入 ${count} 台主机`);
              }}
            />
          </Suspense>
        )}

        {exportIds !== null && (
          <Suspense fallback={null}>
            <HostExportModal
              profiles={profiles}
              initialIds={exportIds}
              hideHostIp={Boolean(settings.hideHostIp)}
              onClose={() => setExportIds(null)}
            />
          </Suspense>
        )}

        {settingsModal.open && (
          <Suspense fallback={null}>
            <SettingsModal
              initialTab={settingsModal.tab}
              settings={settings}
              localShells={localShells}
              activeSessionId={
                activeSession?.state === 'connected' && activeSession.kind !== 'local' ? activeSession.id : undefined
              }
              updateInfo={updateInfo}
              updateProgress={updateProgress}
              checkingUpdate={checkingUpdate}
              updatingApp={updatingApp}
              updateError={updateError}
              onCheckUpdate={() => handleCheckUpdate(false)}
              onApplyUpdate={handleApplyUpdate}
              onUpdateSettings={updateSettings}
              onAgentStatusChanged={setAgentStatus}
              onOpenImportSSH={handleOpenImportSSH}
              onClose={() => setSettingsModal({ open: false, tab: 'appearance' })}
              onProfilesImported={reloadData}
              onToast={toast}
            />
          </Suspense>
        )}

        {editorTarget && (
          <Suspense fallback={null}>
            <RemoteEditorModal
              key={JSON.stringify([editorTarget.sessionId, editorTarget.remotePath])}
              sessionId={editorTarget.sessionId}
              remotePath={editorTarget.remotePath}
              isDark={effectiveDark}
              onClose={() => setEditorTarget(null)}
              onSaved={() => setSftpRefreshToken((n) => n + 1)}
              onToast={toast}
            />
          </Suspense>
        )}

        {snippetVarPrompt && (
          <Suspense fallback={null}>
            <SnippetVarModal
              snippet={snippetVarPrompt.snippet}
              mode={snippetVarPrompt.mode}
              onClose={() => {
                setSnippetVarPrompt(null);
                sessionMgr.restoreActiveTerminalFocus();
              }}
              onConfirm={(resolved, mode) => {
                setSnippetVarPrompt(null);
                sessionMgr.sendCommandToActive(resolved, mode === 'run');
              }}
            />
          </Suspense>
        )}

        {confirmDelete && (
          <div id="confirmDeleteDialog" style={{ display: 'contents' }}>
            <ConfirmDialog
              open
              title="删除主机"
              description={
                <p style={{ margin: 0 }}>
                  确定删除主机「<b>{confirmDelete.name}</b>」及其保存的加密凭据？
                </p>
              }
              confirmLabel="确认删除"
              cancelLabel="取消"
              danger
              closeAriaLabel="关闭"
              onConfirm={() => {
                void handleDeleteHost(confirmDelete);
              }}
              onCancel={dismissConfirmDelete}
            />
          </div>
        )}

        {activeVerify && (
          <Suspense fallback={null}>
            <VerifyHostDialog
              request={activeVerify}
              onDecision={(accept) => {
                const cur = activeVerify;
                setVerifyQueue((q) => q.slice(1));
                void getApi().ConfirmHost(cur.id, accept).catch(() => {});
              }}
            />
          </Suspense>
        )}

        {activeChallenge && (
          <Suspense fallback={null}>
            <ChallengeDialog
              request={activeChallenge}
              onSubmit={(answers, accept) => {
                const cur = activeChallenge;
                setChallengeQueue((q) => q.slice(1));
                void getApi().AnswerChallenge(cur.id, answers, accept).catch(() => {});
              }}
            />
          </Suspense>
        )}

        {activeApproval && (
          <Suspense fallback={null}>
            <AgentApprovalDialog
              request={activeApproval}
              onResolve={(decision) => {
                const cur = activeApproval;
                setApprovalQueue((q) => q.slice(1));
                void getApi().ResolveAgentApproval(cur.id, decision).catch(() => {});
              }}
            />
          </Suspense>
        )}

        <ToastHost />
      </div>
    </TooltipProvider>
  );
};
