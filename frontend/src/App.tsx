import React, { Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { Radio, X } from 'lucide-react';
import type {
  AgentApprovalRequest,
  AgentStatusView,
  AppSettings,
  ChallengeRequest,
  ClosedTabSnapshot,
  ConnectStage,
  ConnectStep,
  DrawerMode,
  HostVerifyRequest,
  LocalShellProfile,
  Profile,
  SessionRecord,
  Snippet,
  TabProgressState,
  TransferProgress,
  TunnelRule,
  UpdateInfo,
  UpdateProgress,
  WorkspaceTab,
} from './types/shell';
import { errorMessage, getApi, hasDesktopBridge, onDesktopEvent } from './lib/bridge';
import { resolveTerminalTheme, syncTerminalThemeForAppearance } from './lib/themes';
import { decodeBase64, encodeBase64, terminalBus, UTF8_ENCODER } from './lib/terminalBus';
import { connectIfOpen, reconnectSecret, sameSessionTarget } from './lib/sessionAttempt';
import { telemetryStore, toastStore, transferStore } from './lib/runtimeStores';
import {
  collectLeaves,
  extractSnippetVarSpecs,
  randomId,
  removePaneNode,
  replacePaneSession,
  shellQuoteArg,
  splitPaneNode,
  updateSplitRatio,
} from './lib/utils';
import { Titlebar, type TabVisualMeta } from './components/Titlebar';
import { Sidebar } from './components/Sidebar';
import { WelcomeView } from './components/WelcomeView';
import {
  connectedProfilePanes,
  detachPaneToTab,
  equalizeSplitAt,
  findAdjacentPane,
  movePane,
  type Edge,
  type FocusDirection,
  type PaneSource,
} from './lib/paneLayout';
import { usePaneDrag } from './lib/usePaneDrag';
import { StatusBar } from './components/StatusBar';
import { ToastHost } from './components/ToastHost';
import type { SettingsTab } from './components/SettingsModal';
import { DEFAULT_TERMINAL_FONT } from './lib/terminalFont';
import { TooltipProvider } from './components/ui/Tooltip';
import { detectOSIconFromText } from './components/HostIcon';
import { useDismissibleLayer } from './hooks/useDismissibleLayer';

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

type DrawerPhase = 'closed' | 'opening' | 'open' | 'closing';

interface SplitTarget {
  tabId: string;
  paneId: string;
  direction: 'horizontal' | 'vertical';
}

const APPEARANCE_STORAGE_KEY = 'shell:appearance:v2';

const DEFAULT_PREVIEW_LOCAL_SHELLS: LocalShellProfile[] = [
  { id: 'pwsh', name: 'PowerShell 7', command: 'pwsh.exe', args: ['-NoLogo'], icon: 'powershell', category: 'shell', isDefault: true },
  { id: 'powershell', name: 'Windows PowerShell', command: 'powershell.exe', args: ['-NoLogo'], icon: 'powershell', category: 'shell' },
  { id: 'cmd', name: '命令提示符', command: 'cmd.exe', icon: 'cmd', category: 'shell' },
  { id: 'git-bash', name: 'Git Bash', command: 'bash.exe', args: ['--login', '-i'], icon: 'git', category: 'shell' },
  { id: 'wsl:Ubuntu', name: 'WSL · Ubuntu', command: 'wsl.exe', args: ['-d', 'Ubuntu', '--cd', '~'], icon: 'ubuntu', category: 'wsl' },
];

const DEFAULT_SETTINGS: AppSettings = {
  theme: 'light',
  terminalTheme: 'auto',
  fontFamily: DEFAULT_TERMINAL_FONT,
  fontSize: 13,
  lineHeight: 1.28,
  cursorStyle: 'bar',
  cursorBlink: true,
  scrollback: 10000,
  copyOnSelect: false,
  ctrlCCopyOnSelection: false,
  rightClickPaste: false,
  showTelemetry: true,
  hideHostIp: false,
  syntaxHighlight: true,
  autoReconnect: true,
  confirmMultilinePaste: true,
  defaultLocalShell: '',
  groupOrder: [],
  webglEnabled: false,
  defaultKeepAlive: 30,
  confirmOnClose: true,
  closeToTray: true,
  autoCheckUpdate: true,
};

function readCachedAppearance(): Pick<AppSettings, 'theme' | 'terminalTheme'> | null {
  try {
    const raw = window.localStorage?.getItem(APPEARANCE_STORAGE_KEY);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as Partial<Pick<AppSettings, 'theme' | 'terminalTheme'>> | null;
    if (!parsed || typeof parsed !== 'object') return null;
    const theme: AppSettings['theme'] =
      parsed.theme === 'dark' || parsed.theme === 'light' || parsed.theme === 'system'
        ? parsed.theme
        : DEFAULT_SETTINGS.theme;
    const terminalTheme =
      typeof parsed.terminalTheme === 'string' && parsed.terminalTheme.trim()
        ? parsed.terminalTheme.trim()
        : DEFAULT_SETTINGS.terminalTheme;
    return { theme, terminalTheme };
  } catch {
    return null;
  }
}

function writeCachedAppearance(theme: AppSettings['theme'], terminalTheme: string): void {
  try {
    const sysDark = window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false;
    const baseDark = theme === 'dark' || (theme === 'system' && sysDark);
    const normalizedTerm =
      !terminalTheme || terminalTheme === 'auto'
        ? 'auto'
        : resolveTerminalTheme(terminalTheme, baseDark).id;
    window.localStorage?.setItem(
      APPEARANCE_STORAGE_KEY,
      JSON.stringify({ theme, terminalTheme: normalizedTerm }),
    );
  } catch {
    // ignore storage restrictions
  }
}

function getInitialSettings(): AppSettings {
  const cached = readCachedAppearance();
  return cached ? { ...DEFAULT_SETTINGS, ...cached } : DEFAULT_SETTINGS;
}

function isNonRetryableReconnectError(msg: string): boolean {
  return /认证|密码|私钥|指纹|口令|主机密钥|用户取消|已取消|拒绝信任|permission denied|unable to authenticate|host key|user cancel/i.test(
    msg,
  );
}

function normalizeZoomedTabs(list: WorkspaceTab[], forceClearTabIds?: Set<string>): WorkspaceTab[] {
  return list.map((t) => {
    if (!t.zoomedPaneId) return t;
    if (forceClearTabIds?.has(t.id) || t.root.type !== 'split') {
      return { ...t, zoomedPaneId: null };
    }
    const stillExists = collectLeaves(t.root).some((l) => l.paneId === t.zoomedPaneId);
    return stillExists ? t : { ...t, zoomedPaneId: null };
  });
}

export const App: React.FC = () => {
  const [profiles, setProfiles] = useState<Profile[]>([]);
  const [snippets, setSnippets] = useState<Snippet[]>([]);
  const [localShells, setLocalShells] = useState<LocalShellProfile[]>(() =>
    hasDesktopBridge() ? [] : DEFAULT_PREVIEW_LOCAL_SHELLS,
  );
  const [settings, setSettings] = useState<AppSettings>(getInitialSettings);
  const [settingsLoaded, setSettingsLoaded] = useState(false);
  const [agentStatus, setAgentStatus] = useState<AgentStatusView | null>(null);
  const [sidebarOpen, setSidebarOpen] = useState(true);
  const [tabs, setTabs] = useState<WorkspaceTab[]>([]);
  const [activeTabId, setActiveTabId] = useState<string | null>(null);
  const [sessions, setSessions] = useState<Record<string, SessionRecord>>({});
  const [drawer, setDrawer] = useState<DrawerMode>('none');
  const [renderedDrawer, setRenderedDrawer] = useState<DrawerMode>('none');
  const [drawerPhase, setDrawerPhase] = useState<DrawerPhase>('closed');
  const drawerPhaseRef = useRef<DrawerPhase>('closed');
  drawerPhaseRef.current = drawerPhase;
  const drawerTimerRef = useRef<number | null>(null);
  const sidebarTimerRef = useRef<number | null>(null);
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
  const [splitPicker, setSplitPicker] = useState<{
    target: SplitTarget;
    source: Profile;
    sourceLocalShell?: LocalShellProfile;
  } | null>(null);
  const [importOpen, setImportOpen] = useState(false);
  const [exportIds, setExportIds] = useState<string[] | null>(null);
  const [settingsModal, setSettingsModal] = useState<{ open: boolean; tab: SettingsTab }>({
    open: false,
    tab: 'appearance',
  });
  const [editorTarget, setEditorTarget] = useState<{ sessionId: string; remotePath: string } | null>(null);
  const [confirmDelete, setConfirmDelete] = useState<Profile | null>(null);
  const [closedTabs, setClosedTabs] = useState<ClosedTabSnapshot[]>([]);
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

  // Telemetry & update state (transfers, stats, latency, and toasts live in runtimeStores.ts)
  const [tunnelsCountBySession, setTunnelsCountBySession] = useState<Record<string, number>>({});
  const [updateInfo, setUpdateInfo] = useState<UpdateInfo | null>(null);
  const [updateProgress, setUpdateProgress] = useState<UpdateProgress | null>(null);
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const [updatingApp, setUpdatingApp] = useState(false);
  const [updateError, setUpdateError] = useState('');

  const writeChainsRef = useRef<Map<string, Promise<void>>>(new Map());
  const settingsWrite = useRef(Promise.resolve());
  const settingsRevisionRef = useRef(0);
  const wsMapRef = useRef<Map<string, WebSocket>>(new Map());
  const connectingRef = useRef(new Map<string, { controller: AbortController; requestedProfile: string }>());
  const reconnectTimersRef = useRef<Map<string, number>>(new Map());
  const reconnectPaneRef = useRef<(tabId: string, paneId: string, oldSessionId: string, attempt?: number) => void>(() => {});
  const lastSizeRef = useRef<Map<string, string>>(new Map());
  const lastConnectAtRef = useRef<Map<string, number>>(new Map());
  const autoCheckedRef = useRef(false);
  const checkingUpdateRef = useRef(false);
  const sessionsRef = useRef(sessions);
  sessionsRef.current = sessions;
  const tabsRef = useRef(tabs);
  tabsRef.current = tabs;
  const activeTabIdRef = useRef(activeTabId);
  activeTabIdRef.current = activeTabId;
  const drawerRef = useRef(drawer);
  drawerRef.current = drawer;
  const renderedDrawerRef = useRef(renderedDrawer);
  renderedDrawerRef.current = renderedDrawer;
  const profilesRef = useRef(profiles);
  profilesRef.current = profiles;
  const localShellsRef = useRef(localShells);
  localShellsRef.current = localShells;
  const settingsRef = useRef(settings);
  settingsRef.current = settings;

  const toast = useCallback((text: string) => {
    toastStore.push(text);
  }, []);

  const updateTunnelsCount = useCallback((sessionId: string, count: number) => {
    setTunnelsCountBySession((prev) => (prev[sessionId] === count ? prev : { ...prev, [sessionId]: count }));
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

  // Resolve effective light/dark appearance
  const [sysDark, setSysDark] = useState(() => window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false);
  useEffect(() => {
    const mq = window.matchMedia?.('(prefers-color-scheme: dark)');
    if (!mq) return;
    const handler = (e: MediaQueryListEvent) => setSysDark(e.matches);
    mq.addEventListener('change', handler);
    return () => mq.removeEventListener('change', handler);
  }, []);

  const baseDark = settings.theme === 'dark' || (settings.theme === 'system' && sysDark);
  const activePalette = useMemo(
    () => resolveTerminalTheme(settings.terminalTheme, baseDark),
    [settings.terminalTheme, baseDark],
  );
  const effectiveDark = activePalette.isDark;
  const effectiveDarkRef = useRef(effectiveDark);
  effectiveDarkRef.current = effectiveDark;
  const workspaceSettings = useMemo(
    () => (settings.theme === 'system' ? { ...settings } : settings),
    [settings, effectiveDark],
  );
  useLayoutEffect(() => {
    const root = document.documentElement;
    const nextTheme = effectiveDark ? 'dark' : 'light';
    const changed = root.dataset.theme !== nextTheme || root.dataset.palette !== activePalette.id;
    if (changed) {
      root.classList.add('theme-switching');
    }
    root.dataset.theme = nextTheme;
    root.dataset.palette = activePalette.id;
    if (changed) {
      void root.offsetWidth;
      root.classList.remove('theme-switching');
    }
  }, [effectiveDark, activePalette.id]);

  // Initial load from Go backend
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
    if (cfg) {
      if (settingsRevisionRef.current === revBefore) {
        const merged = { ...DEFAULT_SETTINGS, ...cfg };
        setSettings(merged);
        writeCachedAppearance(merged.theme, merged.terminalTheme);
      }
      setSettingsLoaded(true);
    }
    if (agSt) setAgentStatus(agSt);
  }, []);

  useEffect(() => {
    void reloadData();
  }, [reloadData]);

  // Attach a low-latency binary WebSocket stream for a session (falls back cleanly to Wails IPC in mock mode).
  const attachSessionWS = useCallback(async (sessionId: string, signal: AbortSignal) => {
    try {
      const api = getApi();
      if (typeof api.TermWSURL !== 'function') return;
      const url = await api.TermWSURL(sessionId);
      if (!url || signal.aborted) return;
      const existing = wsMapRef.current.get(sessionId);
      if (existing) {
        existing.close();
        wsMapRef.current.delete(sessionId);
      }
      await new Promise<void>((resolve) => {
        const ws = new WebSocket(url);
        wsMapRef.current.set(sessionId, ws);
        ws.binaryType = 'arraybuffer';
        let settled = false;
        const done = () => {
          if (!settled) {
            settled = true;
            resolve();
          }
        };
        const timer = window.setTimeout(() => {
          if (ws.readyState === WebSocket.CONNECTING) {
            if (wsMapRef.current.get(sessionId) === ws) wsMapRef.current.delete(sessionId);
            ws.close();
          }
          done();
        }, 120);
        ws.onopen = () => {
          window.clearTimeout(timer);
          done();
        };
        ws.onmessage = (ev) => {
          if (!signal.aborted && wsMapRef.current.get(sessionId) === ws && ev.data instanceof ArrayBuffer) {
            terminalBus.writeBytes(sessionId, new Uint8Array(ev.data));
          }
        };
        ws.onerror = () => {
          window.clearTimeout(timer);
          done();
        };
        ws.onclose = () => {
          window.clearTimeout(timer);
          done();
          if (wsMapRef.current.get(sessionId) === ws) {
            wsMapRef.current.delete(sessionId);
          }
        };
      });
    } catch {
      // Fall back to Wails EventsEmit/Input seamlessly
    }
  }, []);

  const cancelAutoReconnect = useCallback((sessionId: string) => {
    const timer = reconnectTimersRef.current.get(sessionId);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      reconnectTimersRef.current.delete(sessionId);
    }
    const curSnap = sessionsRef.current[sessionId];
    const inFlightRetry = Boolean(
      curSnap && curSnap.state === 'connecting' && (curSnap.reconnectAttempt ?? 0) > 0,
    );
    if (inFlightRetry) {
      const attempt = connectingRef.current.get(sessionId);
      attempt?.controller.abort();
      connectingRef.current.delete(sessionId);
      const ws = wsMapRef.current.get(sessionId);
      if (ws) {
        ws.close();
        wsMapRef.current.delete(sessionId);
      }
      if (hasDesktopBridge()) {
        void getApi().Disconnect(sessionId).catch(() => {});
      }
    }
    setSessions((prev) => {
      const cur = prev[sessionId];
      if (!cur) return prev;
      if (!cur.reconnectAt && !cur.reconnectAttempt && !inFlightRetry) return prev;
      return {
        ...prev,
        [sessionId]: {
          ...cur,
          ...(inFlightRetry ? { state: 'closed' as const, endMessage: '已取消自动重连' } : {}),
          reconnectAt: undefined,
          reconnectAttempt: 0,
        },
      };
    });
  }, []);

  useEffect(() => {
    if (settings.autoReconnect !== false) return;
    for (const sessionId of reconnectTimersRef.current.keys()) {
      cancelAutoReconnect(sessionId);
    }
  }, [settings.autoReconnect, cancelAutoReconnect]);

  const scheduleAutoReconnect = useCallback(
    (sessionId: string, cleanMsg: string, nextAttempt: number, failedSteps?: ConnectStep[]): boolean => {
      if (nextAttempt < 1 || nextAttempt > 3) return false;
      const curSnap = sessionsRef.current[sessionId];
      if (
        !curSnap ||
        curSnap.kind === 'local' ||
        settingsRef.current.autoReconnect === false ||
        isNonRetryableReconnectError(cleanMsg)
      ) {
        return false;
      }
      const delayMs = nextAttempt === 1 ? 2000 : nextAttempt === 2 ? 4000 : 8000;
      const reconnectAt = Date.now() + delayMs;
      setSessions((prev) => {
        const cur = prev[sessionId];
        if (!cur) return prev;
        return {
          ...prev,
          [sessionId]: {
            ...cur,
            state: 'closed',
            endMessage: cleanMsg,
            reconnectAt,
            reconnectAttempt: nextAttempt,
            ...(failedSteps ? { connectSteps: failedSteps } : {}),
          },
        };
      });
      const existing = reconnectTimersRef.current.get(sessionId);
      if (existing !== undefined) window.clearTimeout(existing);
      const timer = window.setTimeout(() => {
        if (settingsRef.current.autoReconnect === false || reconnectTimersRef.current.get(sessionId) !== timer) {
          return;
        }
        reconnectTimersRef.current.delete(sessionId);
        const liveCur = sessionsRef.current[sessionId];
        if (!liveCur || liveCur.state !== 'closed' || !liveCur.reconnectAt) return;
        for (const tab of tabsRef.current) {
          const leaf = collectLeaves(tab.root).find((l) => l.sessionId === sessionId);
          if (leaf) {
            reconnectPaneRef.current(tab.id, leaf.paneId, sessionId, nextAttempt);
            return;
          }
        }
      }, delayMs);
      reconnectTimersRef.current.set(sessionId, timer);
      return true;
    },
    [],
  );

  const scheduleAfterPaint = useCallback((fn: () => void) => {
    let ran = false;
    const run = () => {
      if (ran) return;
      ran = true;
      window.clearTimeout(timer);
      window.cancelAnimationFrame(frame);
      fn();
    };
    const frame = window.requestAnimationFrame(run);
    const timer = window.setTimeout(run, 48);
  }, []);

  const validateSplitTarget = useCallback(
    (split: SplitTarget): boolean => {
      const tab = tabsRef.current.find((t) => t.id === split.tabId);
      const leaves = tab ? collectLeaves(tab.root) : [];
      if (!leaves.some((l) => l.paneId === split.paneId)) {
        toast('原窗格已关闭');
        return false;
      }
      if (leaves.length >= 6) {
        toast('单个标签最多支持 6 个分屏');
        return false;
      }
      return true;
    },
    [toast],
  );

  const fitAndSyncSessionSize = useCallback(
    (sessionId: string, initialCols: number, initialRows: number, focus = false) => {
      const latestCtrl = terminalBus.get(sessionId);
      if (!latestCtrl) return;
      latestCtrl.fit();
      const nextSizeKey = `${latestCtrl.term.cols}x${latestCtrl.term.rows}`;
      lastSizeRef.current.set(sessionId, nextSizeKey);
      if (latestCtrl.term.cols !== initialCols || latestCtrl.term.rows !== initialRows) {
        void getApi().Resize(sessionId, latestCtrl.term.cols, latestCtrl.term.rows).catch(() => {});
      }
      if (focus) {
        latestCtrl.focus();
      }
    },
    [],
  );

  // Start an SSH connection for a newly allocated session ID
  const startSSHConnection = useCallback(
    (sessionId: string, profile: Profile, secret: string, remember: boolean, requestedProfile = '') => {
      const attempt = new AbortController();
      connectingRef.current.set(sessionId, { controller: attempt, requestedProfile });
      scheduleAfterPaint(async () => {
        const api = getApi();
        const ctrl = terminalBus.get(sessionId);
        ctrl?.fit();
        const cols = ctrl?.term.cols || 100;
        const rows = ctrl?.term.rows || 32;

        try {
          const opened = await connectIfOpen(
            attempt.signal,
            () => attachSessionWS(sessionId, attempt.signal),
            () => api.Connect(sessionId, profile, secret, remember, cols, rows),
            () => api.Disconnect(sessionId),
          );
          if (!opened) return;
          setSessions((prev) => {
            const cur = prev[sessionId];
            if (!cur || cur.state !== 'connecting') return prev;
            const doneSteps = cur.connectSteps?.map((step) =>
              step.status === 'active' ? { ...step, status: 'done' as const } : step,
            );
            return {
              ...prev,
              [sessionId]: {
                ...cur,
                state: 'connected',
                hasConnected: true,
                reconnectAt: undefined,
                reconnectAttempt: 0,
                connectSteps: doneSteps,
                startedAt: Date.now(),
              },
            };
          });
          fitAndSyncSessionSize(sessionId, cols, rows);
          void api
            .ListTunnels(sessionId)
            .then((ts) => updateTunnelsCount(sessionId, (ts || []).filter((t) => t.active).length))
            .catch(() => {});
          void api.Profiles().then(setProfiles).catch(() => {});
        } catch (err) {
          if (attempt.signal.aborted) return;
          setVerifyQueue((q) => q.filter((r) => r.id !== sessionId));
          setChallengeQueue((q) => q.filter((r) => r.id !== sessionId));
          const msg = errorMessage(err);
          const ws = wsMapRef.current.get(sessionId);
          if (ws) {
            ws.close();
            wsMapRef.current.delete(sessionId);
          }
          const curSnap = sessionsRef.current[sessionId];
          const prevSteps = curSnap?.connectSteps ?? [];
          let marked = false;
          const failedSteps: ConnectStep[] = prevSteps.map((step) => {
            if (step.status === 'active') {
              marked = true;
              return { ...step, status: 'error' as const };
            }
            return step;
          });
          if (!marked) {
            if (failedSteps.length > 0) {
              const lastIdx = failedSteps.length - 1;
              failedSteps[lastIdx] = { ...failedSteps[lastIdx], status: 'error' };
            } else {
              failedSteps.push({ stage: 'error', text: '建立连接失败', status: 'error' });
            }
          }
          const attemptNum = curSnap?.reconnectAttempt ?? 0;
          const scheduledRetry = Boolean(
            curSnap &&
              !curSnap.reconnectAt &&
              attemptNum > 0 &&
              attemptNum < 3 &&
              scheduleAutoReconnect(sessionId, msg, attemptNum + 1, failedSteps),
          );
          if (!scheduledRetry) {
            setSessions((prev) => {
              const cur = prev[sessionId];
              if (!cur) return prev;
              return {
                ...prev,
                [sessionId]: {
                  ...cur,
                  state: 'closed',
                  endMessage: msg,
                  reconnectAt: undefined,
                  reconnectAttempt: 0,
                  connectSteps: failedSteps,
                },
              };
            });
          }
          if (curSnap?.hasConnected) {
            terminalBus.writeln(sessionId, `\r\n\x1b[31m连接失败：${msg}\x1b[0m`);
          }
        } finally {
          connectingRef.current.delete(sessionId);
        }
      });
    },
    [attachSessionWS, fitAndSyncSessionSize, scheduleAfterPaint, scheduleAutoReconnect, updateTunnelsCount],
  );

  const openSession = useCallback(
    (profile: Profile, secret = '', remember = Boolean(profile.remembered), requestedProfile = '', split?: SplitTarget) => {
      if (split && !validateSplitTarget(split)) return;
      const sessionId = randomId();
      const paneId = randomId();
      const tabId = split?.tabId ?? randomId();
      const rec: SessionRecord = {
        id: sessionId,
        kind: 'ssh',
        profile,
        state: 'connecting',
        startedAt: Date.now(),
        dir: '.',
        cols: 100,
        rows: 32,
        hasConnected: false,
        connectSteps: [{ stage: 'dial', text: '正在初始化连接...', status: 'active' }],
        secret,
        remember,
      };
      setSessions((prev) => ({ ...prev, [sessionId]: rec }));
      if (split) {
        setTabs(prev => prev.map(t => t.id === tabId ? {
          ...t,
          root: splitPaneNode(t.root, split.paneId, split.direction, paneId, sessionId),
          activePaneId: paneId,
          zoomedPaneId: null,
        } : t));
      } else {
        setTabs(prev => [...prev, {
          id: tabId,
          title: profile.name || profile.host,
          color: profile.color,
          root: { type: 'leaf', paneId, sessionId },
          activePaneId: paneId,
          broadcast: false,
        }]);
      }
      setActiveTabId(tabId);
      startSSHConnection(sessionId, profile, secret, remember, requestedProfile);
    },
    [startSSHConnection, validateSplitTarget],
  );

  const resolveTargetLocalShell = useCallback((shellId?: string): LocalShellProfile => {
    const shells = localShellsRef.current;
    if (shellId) {
      const explicit = shells.find((s) => s.id === shellId);
      if (explicit) return explicit;
    }
    const pref = settingsRef.current.defaultLocalShell;
    if (pref) {
      const preferred = shells.find((s) => s.id === pref);
      if (preferred) return preferred;
    }
    return (
      shells.find((s) => s.isDefault) ??
      shells[0] ?? {
        id: shellId || 'powershell',
        name: 'PowerShell',
        command: 'powershell.exe',
        args: ['-NoLogo'],
        icon: 'powershell',
        category: 'shell',
        isDefault: true,
      }
    );
  }, []);

  const startLocalConnection = useCallback(
    (sessionId: string, shell: LocalShellProfile, cwd = '') => {
      const attempt = new AbortController();
      connectingRef.current.set(sessionId, { controller: attempt, requestedProfile: '' });
      scheduleAfterPaint(async () => {
        const ctrl = terminalBus.get(sessionId);
        ctrl?.fit();
        const cols = ctrl?.term.cols || 100;
        const rows = ctrl?.term.rows || 32;

        const writePreviewBanner = (sh: LocalShellProfile) => {
          const banner =
            sh.category === 'wsl'
              ? `\x1b[32muser@wsl\x1b[0m:\x1b[34m~\x1b[0m$ `
              : sh.id === 'cmd'
                ? `Microsoft Windows [Version 10.0]\r\n(c) Microsoft Corporation.\r\n\r\nC:\\Users\\user> `
                : sh.id === 'git-bash'
                  ? `\x1b[32muser@desktop\x1b[0m \x1b[35mMINGW64\x1b[0m \x1b[33m~\x1b[0m\r\n$ `
                  : `${sh.name}\r\n\x1b[36mPS C:\\Users\\user>\x1b[0m `;
          terminalBus.writeBytes(sessionId, UTF8_ENCODER.encode(banner));
        };

        if (!hasDesktopBridge()) {
          connectingRef.current.delete(sessionId);
          if (!attempt.signal.aborted) {
            writePreviewBanner(shell);
            ctrl?.focus();
          }
          return;
        }

        const api = getApi();
        if (typeof api.StartLocalTerminal !== 'function') {
          connectingRef.current.delete(sessionId);
          if (!attempt.signal.aborted) {
            writePreviewBanner(shell);
            ctrl?.focus();
          }
          return;
        }

        try {
          let actualShell: LocalShellProfile | null = null;
          const opened = await connectIfOpen(
            attempt.signal,
            () => attachSessionWS(sessionId, attempt.signal),
            async () => {
              actualShell = await api.StartLocalTerminal!(sessionId, shell.id, cwd, cols, rows);
            },
            () => api.Disconnect(sessionId),
          );
          if (!opened) return;
          if (actualShell) {
            const resolvedShell = actualShell as LocalShellProfile;
            setSessions((prev) => {
              const cur = prev[sessionId];
              if (!cur) return prev;
              return {
                ...prev,
                [sessionId]: {
                  ...cur,
                  localShell: resolvedShell,
                  profile: {
                    ...cur.profile,
                    name: resolvedShell.name,
                    icon: resolvedShell.icon || cur.profile.icon,
                  },
                },
              };
            });
            setTabs((prev) =>
              prev.map((t) =>
                t.root.type === 'leaf' && t.root.sessionId === sessionId
                  ? { ...t, title: resolvedShell.name }
                  : t,
              ),
            );
          }
          fitAndSyncSessionSize(sessionId, cols, rows, true);
        } catch (err) {
          if (attempt.signal.aborted) return;
          const msg = errorMessage(err);
          const ws = wsMapRef.current.get(sessionId);
          if (ws) {
            ws.close();
            wsMapRef.current.delete(sessionId);
          }
          setSessions((prev) => {
            const cur = prev[sessionId];
            if (!cur) return prev;
            return {
              ...prev,
              [sessionId]: {
                ...cur,
                state: 'closed',
                endMessage: msg,
              },
            };
          });
          terminalBus.writeln(sessionId, `\r\n\x1b[31m本地终端启动失败：${msg}\x1b[0m`);
          toast(msg);
        } finally {
          connectingRef.current.delete(sessionId);
        }
      });
    },
    [attachSessionWS, fitAndSyncSessionSize, scheduleAfterPaint, toast],
  );

  const openLocalTerminal = useCallback(
    (shellId?: string, split?: SplitTarget, cwd = '') => {
      if (split && !validateSplitTarget(split)) return;
      const shell = resolveTargetLocalShell(shellId);
      const sessionId = randomId();
      const paneId = randomId();
      const tabId = split?.tabId ?? randomId();
      const placeholderProfile: Profile = {
        id: '',
        name: shell.name,
        host: 'local',
        port: 0,
        user: '',
        auth: 'agent',
        icon: shell.icon || 'terminal',
      };
      const rec: SessionRecord = {
        id: sessionId,
        kind: 'local',
        localShell: shell,
        profile: placeholderProfile,
        state: 'connected',
        startedAt: Date.now(),
        dir: cwd || '',
        cols: 100,
        rows: 32,
        hasConnected: true,
      };
      setSessions((prev) => ({ ...prev, [sessionId]: rec }));
      if (split) {
        setTabs((prev) =>
          prev.map((t) =>
            t.id === tabId
              ? {
                  ...t,
                  root: splitPaneNode(t.root, split.paneId, split.direction, paneId, sessionId),
                  activePaneId: paneId,
                  zoomedPaneId: null,
                }
              : t,
          ),
        );
      } else {
        setTabs((prev) => [
          ...prev,
          {
            id: tabId,
            title: shell.name,
            root: { type: 'leaf', paneId, sessionId },
            activePaneId: paneId,
            broadcast: false,
          },
        ]);
      }
      setActiveTabId(tabId);
      startLocalConnection(sessionId, shell, cwd);
    },
    [resolveTargetLocalShell, startLocalConnection, validateSplitTarget],
  );

  const connectOrPromptProfile = useCallback(
    (profile: Profile, forceNew = false, requestedProfile = '') => {
      if (!forceNew && profile.id) {
        // Focus existing live or connecting tab for this host instead of spawning duplicates on double-click.
        for (const tab of tabsRef.current) {
          const leaves = collectLeaves(tab.root);
          const match = leaves.find((l) => {
            const s = sessionsRef.current[l.sessionId];
            if (!s || !sameSessionTarget(s.profile, profile)) return false;
            return s.state === 'connecting' || (!requestedProfile && s.state === 'connected');
          });
          if (match) {
            const attempt = connectingRef.current.get(match.sessionId);
            if (attempt && requestedProfile) attempt.requestedProfile = requestedProfile;
            setActiveTabId(tab.id);
            setTabs((prev) =>
              prev.map((t) => (t.id === tab.id ? { ...t, activePaneId: match.paneId } : t)),
            );
            setSearchOpen(false);
            return;
          }
        }
        // Anti-double-click guard before React commits the new tab state.
        const now = Date.now();
        const prev = lastConnectAtRef.current.get(profile.id) ?? 0;
        if (!requestedProfile && now - prev < 750 && (profile.auth === 'agent' || profile.remembered)) {
          return;
        }
        lastConnectAtRef.current.set(profile.id, now);
      }

      if (profile.auth === 'agent' || profile.remembered) {
        openSession(profile, '', Boolean(profile.remembered), requestedProfile);
      } else {
        setHostModal({ open: true, profile }, requestedProfile);
      }
    },
    [openSession, setHostModal],
  );

  const handleCheckUpdate = useCallback(
    async (silent = false) => {
      if (!hasDesktopBridge()) return;
      const api = getApi();
      if (typeof api.CheckForUpdate !== 'function') return;

      if (silent) {
        if (checkingUpdateRef.current) return;
        try {
          const info = await api.CheckForUpdate();
          setUpdateInfo(info);
          if (info.hasUpdate) {
            toast(`发现新版本 v${info.latestVersion}，可在「关于 Shell」中一键更新`);
          }
        } catch {
          // Silent background check failures should not surface errors or flash UI.
        }
        return;
      }

      if (checkingUpdateRef.current) return;
      checkingUpdateRef.current = true;
      setCheckingUpdate(true);
      setUpdateError('');
      const startedAt = Date.now();
      let failed = false;
      let nextInfo: UpdateInfo | null = null;
      let nextError = '';
      try {
        nextInfo = await api.CheckForUpdate();
      } catch (ex) {
        failed = true;
        nextError = errorMessage(ex);
      }

      const minMs = failed ? 480 : 720;
      const waitMs = Math.max(0, minMs - (Date.now() - startedAt));
      if (waitMs > 0) {
        await new Promise<void>((resolve) => window.setTimeout(resolve, waitMs));
      }

      try {
        if (failed) {
          setUpdateError(nextError);
        } else if (nextInfo) {
          setUpdateInfo(nextInfo);
          toast(
            nextInfo.hasUpdate
              ? `发现新版本 v${nextInfo.latestVersion}`
              : `已是最新版本 v${nextInfo.currentVersion}`,
          );
        }
      } finally {
        checkingUpdateRef.current = false;
        setCheckingUpdate(false);
      }
    },
    [toast],
  );

  const handleApplyUpdate = useCallback(async () => {
    if (!hasDesktopBridge()) return;
    const api = getApi();
    if (typeof api.DownloadAndApplyUpdate !== 'function') return;
    setUpdatingApp(true);
    setUpdateError('');
    setUpdateProgress({ phase: 'checking', downloaded: 0, total: 0, percent: 0, message: '准备下载更新…' });
    try {
      await api.DownloadAndApplyUpdate();
    } catch (ex) {
      const msg = errorMessage(ex);
      setUpdateError(msg);
      setUpdateProgress(null);
      setUpdatingApp(false);
      toast(msg);
    }
  }, [toast]);

  // Automatic background update check once after startup when enabled.
  useEffect(() => {
    if (!settingsLoaded || autoCheckedRef.current || settings.autoCheckUpdate === false || !hasDesktopBridge()) return;
    const timer = window.setTimeout(() => {
      autoCheckedRef.current = true;
      void handleCheckUpdate(true);
    }, 3200);
    return () => window.clearTimeout(timer);
  }, [settingsLoaded, settings.autoCheckUpdate, handleCheckUpdate]);

  // Subscribe to in-app update download/verify progress.
  useEffect(() => {
    if (!hasDesktopBridge()) return;
    return onDesktopEvent<[UpdateProgress]>('update:progress', (prog) => {
      if (!prog) return;
      setUpdateProgress(prog);
      if (prog.phase === 'error') {
        setUpdateError(prog.message || '更新失败');
        setUpdatingApp(false);
      }
    });
  }, []);

  // Desktop event subscriptions
  useEffect(() => {
    if (!hasDesktopBridge()) return;
    const offs = [
      onDesktopEvent<[string, string]>('ssh:data', (id, b64) => {
        terminalBus.writeBytes(id, decodeBase64(b64));
      }),
      onDesktopEvent<[string, string]>('ssh:end', (id, message) => {
        setVerifyQueue((q) => q.filter((r) => r.id !== id));
        setChallengeQueue((q) => q.filter((r) => r.id !== id));
        const curSnap = sessionsRef.current[id];
        const cleanMsg = String(message || '连接已关闭').replace(/[\x00-\x1f\x7f-\x9f]/g, ' ');
        const isCleanExit = !message || cleanMsg === '连接已关闭' || cleanMsg.includes('exit status 0');
        const nextAttempt = (curSnap?.reconnectAttempt ?? 0) + 1;
        const canAutoReconnect = Boolean(
          curSnap &&
            curSnap.kind !== 'local' &&
            curSnap.state !== 'closed' &&
            curSnap.hasConnected &&
            !isCleanExit &&
            nextAttempt <= 3,
        );
        const scheduled = canAutoReconnect && scheduleAutoReconnect(id, cleanMsg, nextAttempt);

        if (!scheduled) {
          setSessions((prev) => {
            const cur = prev[id];
            if (!cur || cur.state === 'closed') return prev;
            return {
              ...prev,
              [id]: {
                ...cur,
                state: 'closed',
                endMessage: cleanMsg,
                reconnectAt: undefined,
                reconnectAttempt: 0,
              },
            };
          });
        }
        const writeEnd = () => terminalBus.writeln(id, `\r\n\x1b[90m[${cleanMsg}]\x1b[0m`);
        const ws = wsMapRef.current.get(id);
        if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CLOSING)) {
          ws.addEventListener('close', writeEnd, { once: true });
        } else {
          writeEnd();
        }
      }),
      onDesktopEvent<[string, string, string]>('ssh:status', (id, stage, message) => {
        const validStages: ConnectStage[] = ['jump', 'dial', 'auth', 'shell', 'error'];
        const normStage: ConnectStage = (validStages as string[]).includes(stage)
          ? (stage as ConnectStage)
          : 'dial';
        const rawText = String(message || '').trim();
        const text =
          settingsRef.current.hideHostIp && normStage === 'dial' && rawText !== '正在经跳板机连接目标主机...'
            ? '正在建立网络连接...'
            : rawText || '正在建立连接...';
        setSessions((prev) => {
          const cur = prev[id];
          if (!cur || cur.state !== 'connecting') return prev;
          const prevSteps = cur.connectSteps ?? [];
          const isInitialPlaceholder =
            prevSteps.length === 1 &&
            prevSteps[0].stage === 'dial' &&
            prevSteps[0].status === 'active' &&
            (prevSteps[0].text === '正在初始化连接...' || prevSteps[0].text === '正在重新连接...');
          let nextSteps: ConnectStep[];
          if (isInitialPlaceholder) {
            nextSteps = [{ stage: normStage, text, status: 'active' }];
          } else if (prevSteps.length > 0 && prevSteps[prevSteps.length - 1].stage === normStage) {
            nextSteps = prevSteps.map((step, idx) =>
              idx === prevSteps.length - 1
                ? { ...step, text, status: 'active' as const }
                : step.status === 'active'
                  ? { ...step, status: 'done' as const }
                  : step,
            );
          } else {
            nextSteps = [
              ...prevSteps.map((step) => (step.status === 'active' ? { ...step, status: 'done' as const } : step)),
              { stage: normStage, text, status: 'active' as const },
            ];
          }
          return { ...prev, [id]: { ...cur, connectSteps: nextSteps } };
        });
      }),
      onDesktopEvent<[string, number]>('ssh:latency', (id, ms) => {
        telemetryStore.setLatency(id, ms);
      }),
      onDesktopEvent<[HostVerifyRequest]>('ssh:verify', (req) => {
        setVerifyQueue((q) => [...q, req]);
      }),
      onDesktopEvent<[ChallengeRequest]>('ssh:challenge', (req) => {
        setChallengeQueue((q) => [...q, req]);
      }),
      onDesktopEvent<[AgentApprovalRequest]>('agent:approval', (req) => {
        setApprovalQueue((q) => [...q, req]);
      }),
      onDesktopEvent<[string, boolean?]>('agent:connect_profile', async (profileId, fromMcp) => {
        let target = profilesRef.current.find((p) => p.id === profileId);
        if (!target) {
          const saved = await getApi().Profiles().catch(() => []);
          target = saved?.find((p) => p.id === profileId);
        }
        if (target) {
          connectOrPromptProfile(target, false, fromMcp ? profileId : '');
        } else if (fromMcp) {
          void getApi().CancelVisibleConnect(profileId).catch(() => {});
        }
      }),
      onDesktopEvent<[string]>('agent:focus_session', (sessionId) => {
        for (const tab of tabsRef.current) {
          const leaf = collectLeaves(tab.root).find((l) => l.sessionId === sessionId);
          if (leaf) {
            setActiveTabId(tab.id);
            setTabs((prev) =>
              prev.map((t) => (t.id === tab.id ? { ...t, activePaneId: leaf.paneId } : t)),
            );
            setSearchOpen(false);
            break;
          }
        }
      }),
      onDesktopEvent<[TransferProgress]>('sftp:progress', (prog) => {
        transferStore.upsert(prog);
      }),
      onDesktopEvent<[string]>('shell:notice', (msg) => {
        if (msg) toast(msg);
      }),
      onDesktopEvent<[AppSettings]>('shell:settings_updated', (next) => {
        if (next) {
          const merged = { ...DEFAULT_SETTINGS, ...next };
          setSettings(merged);
          writeCachedAppearance(merged.theme, merged.terminalTheme);
        }
      }),
      onDesktopEvent<[AgentStatusView]>('agent:status', (st) => {
        if (st) setAgentStatus(st);
      }),
      onDesktopEvent<[string]>('shell:tray_action', (action) => {
        if (action === 'new_host') {
          setHostModal({ open: true, profile: null });
        } else if (action === 'open_settings') {
          setSettingsModal({ open: true, tab: 'appearance' });
        } else if (action === 'open_agent_settings') {
          setSettingsModal({ open: true, tab: 'agent' });
        }
      }),
    ];
    return () => offs.forEach((off) => off());
  }, [connectOrPromptProfile, scheduleAutoReconnect, toast]);

  // Immediately probe live SSH sessions when OS regains network connectivity (e.g. wake from sleep / Wi-Fi switch).
  useEffect(() => {
    if (!hasDesktopBridge()) return;
    const onOnline = () => {
      const api = getApi();
      if (typeof api.ProbeSession !== 'function') return;
      for (const sess of Object.values(sessionsRef.current)) {
        if (sess.state === 'connected' && sess.kind !== 'local') {
          void api.ProbeSession(sess.id).catch(() => {});
        }
      }
    };
    window.addEventListener('online', onOnline);
    return () => window.removeEventListener('online', onOnline);
  }, []);

  // Active tab & session derivation
  const activeTab = useMemo(() => tabs.find((t) => t.id === activeTabId) ?? null, [tabs, activeTabId]);
  const activeLeaves = useMemo(() => (activeTab ? collectLeaves(activeTab.root) : []), [activeTab]);
  const activeLeaf = useMemo(
    () => activeLeaves.find((l) => l.paneId === activeTab?.activePaneId) ?? activeLeaves[0] ?? null,
    [activeLeaves, activeTab?.activePaneId],
  );
  const activeLeafRef = useRef(activeLeaf);
  activeLeafRef.current = activeLeaf;
  const activeSession = activeLeaf ? sessions[activeLeaf.sessionId] : undefined;
  const activeProfile = useMemo(
    () => profiles.find((p) => p.id === activeSession?.profile.id),
    [profiles, activeSession?.profile.id],
  );
  const jumpHostName = useMemo(() => {
    const jid = activeSession?.profile.jumpHostId;
    if (!jid) return undefined;
    return profiles.find((p) => p.id === jid)?.name;
  }, [profiles, activeSession?.profile.jumpHostId]);

  // Clear unfocused bell markers whenever a tab becomes active.
  useEffect(() => {
    if (!activeTabId) return;
    const tab = tabsRef.current.find((t) => t.id === activeTabId);
    if (!tab) return;
    const sids = collectLeaves(tab.root).map((l) => l.sessionId);
    if (!sids.some((sid) => sessionsRef.current[sid]?.hasBell)) return;
    setSessions((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const sid of sids) {
        const cur = next[sid];
        if (cur?.hasBell) {
          next[sid] = { ...cur, hasBell: false };
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [activeTabId]);

  const prevLivePanesRef = useRef<ReturnType<typeof connectedProfilePanes>>(new Map());
  const livePanesByProfile = useMemo(() => {
    const next = connectedProfilePanes(profiles, tabs, sessions, activeTabId);
    const prev = prevLivePanesRef.current;
    if (prev.size === next.size) {
      let same = true;
      for (const [key, val] of next) {
        const old = prev.get(key);
        if (
          !old ||
          old.source.tabId !== val.source.tabId ||
          old.source.paneId !== val.source.paneId ||
          old.priority !== val.priority ||
          old.startedAt !== val.startedAt
        ) {
          same = false;
          break;
        }
      }
      if (same) return prev;
    }
    prevLivePanesRef.current = next;
    return next;
  }, [profiles, tabs, sessions, activeTabId]);

  const tabMetaById = useMemo<Record<string, TabVisualMeta>>(() => {
    const meta: Record<string, TabVisualMeta> = {};
    for (const tab of tabs) {
      const leaves = collectLeaves(tab.root);
      const focusedLeaf = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
      const focusedSess = focusedLeaf ? sessions[focusedLeaf.sessionId] : undefined;
      let progress: TabProgressState | null = null;
      let hasBell = false;
      let connectedCount = 0;
      let closedCount = 0;
      for (const leaf of leaves) {
        const s = sessions[leaf.sessionId];
        if (!s) {
          closedCount++;
          continue;
        }
        if (s.state === 'connected') connectedCount++;
        else if (s.state === 'closed') closedCount++;
        if (s.hasBell) hasBell = true;
        if (!progress && s.tabProgress && s.tabProgress.state !== 0) {
          progress = s.tabProgress;
        }
      }
      meta[tab.id] = {
        progress,
        hasBell: tab.id !== activeTabId && hasBell,
        hasPartialClosed: leaves.length > 1 && connectedCount >= 1 && closedCount >= 1,
        dynamicTitle: focusedSess?.dynamicTitle,
      };
    }
    return meta;
  }, [tabs, sessions, activeTabId]);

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
  }, [clearDrawerTimer]);

  const finishCloseDrawer = useCallback(() => {
    clearDrawerTimer();
    if (drawerPhaseRef.current === 'closing') {
      setDrawerPhase('closed');
      setRenderedDrawer('none');
    }
  }, [clearDrawerTimer]);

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
  }, [visibleDrawer, clearDrawerTimer, settleOpenDrawer, finishCloseDrawer]);

  useLayoutEffect(() => {
    if (drawerPhase === 'open') {
      terminalBus.endLayoutTransition('drawer', { animateSettle: true });
    } else if (drawerPhase === 'closing') {
      terminalBus.endLayoutTransition('drawer', { animateSettle: true });
    } else if (drawerPhase === 'closed') {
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

  // Non-overlapping, zero-sleep live server telemetry polling + automatic OS distro icon detection
  useEffect(() => {
    if (
      !hasDesktopBridge() ||
      !settings.showTelemetry ||
      !activeSession ||
      activeSession.kind === 'local' ||
      activeSession.state !== 'connected'
    ) {
      return;
    }
    const sid = activeSession.id;
    const profId = activeSession.profile.id;
    let canceled = false;
    let timerId: number | null = null;
    let prevNet: { rx: number; tx: number; ts: number } | null = null;
    let osSynced = false;

    const scheduleNext = (delayMs: number) => {
      if (canceled) return;
      timerId = window.setTimeout(() => void poll(), delayMs);
    };

    const poll = async () => {
      if (canceled) return;
      if (document.hidden) {
        scheduleNext(6000);
        return;
      }
      try {
        const st = await getApi().FetchStats(sid);
        if (canceled) return;
        const now = Date.now();
        let nextNetRate: { rxPerSec: number; txPerSec: number } | undefined;
        if (prevNet && st.netRxBytes >= prevNet.rx && st.netTxBytes >= prevNet.tx) {
          const dt = Math.max(0.5, (now - prevNet.ts) / 1000);
          nextNetRate = {
            rxPerSec: Math.round((st.netRxBytes - prevNet.rx) / dt),
            txPerSec: Math.round((st.netTxBytes - prevNet.tx) / dt),
          };
        }
        prevNet = { rx: st.netRxBytes, tx: st.netTxBytes, ts: now };
        telemetryStore.setStats(sid, st, nextNetRate);

        // Auto-detect authentic OS icon (Ubuntu/Debian/CentOS/Rocky/Alpine/Arch/Fedora...) when profile icon is Auto
        if (!osSynced && st.os && profId) {
          osSynced = true;
          const detected = detectOSIconFromText(st.os);
          const curProf = profilesRef.current.find((p) => p.id === profId);
          if (detected && curProf && !curProf.icon) {
            const updated = { ...curProf, icon: detected };
            setProfiles((prev) => prev.map((p) => (p.id === profId ? updated : p)));
            void getApi().SaveProfile(updated).catch(() => {});
          }
        }
      } catch {
        // Ignore if host doesn't support /proc or busy
      }
      scheduleNext(6000);
    };

    scheduleNext(2200);
    return () => {
      canceled = true;
      if (timerId !== null) window.clearTimeout(timerId);
    };
  }, [activeSession?.id, activeSession?.kind, activeSession?.state, settings.showTelemetry]);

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

  const openTerminalSearch = useCallback(() => {
    setSearchOpen(true);
    setSearchFocusNonce((n) => n + 1);
  }, []);

  const activateTab = useCallback((tab: WorkspaceTab) => {
    setActiveTabId(tab.id);
    setSearchOpen(false);
    requestAnimationFrame(() => {
      const leaves = collectLeaves(tab.root);
      const leaf = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
      if (leaf) terminalBus.get(leaf.sessionId)?.focus();
    });
  }, []);

  const handleQuickConnect = useCallback((target: { user: string; host: string; port: number }, split?: SplitTarget) => {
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
  }, [setHostModal]);

  const writeSessionInput = useCallback((sessionId: string, data: string | Uint8Array) => {
    const s = sessionsRef.current[sessionId];
    if (!s || s.state === 'closed') return;
    const bytes = typeof data === 'string' ? UTF8_ENCODER.encode(data) : data;
    // Fast path: send raw binary frame directly over loopback WebSocket (<0.1ms, zero Base64, zero Promise queue!).
    const ws = wsMapRef.current.get(sessionId);
    if (ws && ws.readyState === WebSocket.OPEN) {
      for (let start = 0; start < bytes.length; start += 32768) {
        ws.send(bytes.subarray(start, start + 32768));
      }
      return;
    }
    if (s.state !== 'connected' || !hasDesktopBridge()) return;
    // Fallback path (mock / non-WS environments)
    let chain = writeChainsRef.current.get(sessionId) ?? Promise.resolve();
    for (let start = 0; start < bytes.length; start += 32768) {
      const b64 = encodeBase64(bytes.subarray(start, start + 32768));
      chain = chain.then(async () => {
        if (sessionsRef.current[sessionId]?.state === 'connected') {
          await getApi().Input(sessionId, b64).catch(() => {});
        }
      });
    }
    writeChainsRef.current.set(sessionId, chain);
  }, []);

  const handlePaneInput = useCallback(
    (tabId: string, _paneId: string, sessionId: string, data: string | Uint8Array) => {
      const tab = tabsRef.current.find((t) => t.id === tabId);
      if (tab?.broadcast) {
        for (const leaf of collectLeaves(tab.root)) {
          writeSessionInput(leaf.sessionId, data);
        }
      } else {
        writeSessionInput(sessionId, data);
      }
    },
    [writeSessionInput],
  );

  const handlePaneResize = useCallback((sessionId: string, cols: number, rows: number) => {
    const sizeKey = `${cols}x${rows}`;
    setSessions((prev) => {
      const cur = prev[sessionId];
      if (!cur || (cur.cols === cols && cur.rows === rows)) return prev;
      return { ...prev, [sessionId]: { ...cur, cols, rows } };
    });
    if (hasDesktopBridge() && sessionsRef.current[sessionId]?.state === 'connected' && lastSizeRef.current.get(sessionId) !== sizeKey) {
      lastSizeRef.current.set(sessionId, sizeKey);
      void getApi().Resize(sessionId, cols, rows).catch(() => {});
    }
  }, []);

  const handlePaneCwdChange = useCallback((sessionId: string, dir: string) => {
    setSessions((prev) => {
      const cur = prev[sessionId];
      if (!cur || (cur.termCwd === dir && cur.dir === dir)) return prev;
      return { ...prev, [sessionId]: { ...cur, termCwd: dir, dir } };
    });
  }, []);

  const handleSftpDirChange = useCallback((sessionId: string, dir: string) => {
    setSessions((prev) => {
      const cur = prev[sessionId];
      if (!cur || cur.sftpDir === dir) return prev;
      return { ...prev, [sessionId]: { ...cur, sftpDir: dir } };
    });
  }, []);

  const openSftpAtDir = useCallback(
    (dir: string) => {
      const leaf = activeLeafRef.current;
      const targetSession = leaf ? sessionsRef.current[leaf.sessionId] : undefined;
      if (!targetSession || targetSession.kind === 'local' || targetSession.state !== 'connected') {
        return;
      }
      const cleanDir = dir.trim();
      if (cleanDir) {
        setSessions((prev) => {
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
    [],
  );

  const handleTerminalProgress = useCallback((sessionId: string, progress: TabProgressState | null) => {
    setSessions((prev) => {
      const cur = prev[sessionId];
      if (!cur) return prev;
      const next = progress && progress.state !== 0 ? progress : null;
      if (
        cur.tabProgress?.state === next?.state &&
        cur.tabProgress?.progress === next?.progress
      ) {
        return prev;
      }
      return { ...prev, [sessionId]: { ...cur, tabProgress: next } };
    });
  }, []);

  const handleTerminalBell = useCallback((sessionId: string) => {
    const ownerTab = tabsRef.current.find((t) =>
      collectLeaves(t.root).some((l) => l.sessionId === sessionId),
    );
    if (!ownerTab || ownerTab.id === activeTabIdRef.current) return;
    setSessions((prev) => {
      const cur = prev[sessionId];
      if (!cur || cur.hasBell) return prev;
      return { ...prev, [sessionId]: { ...cur, hasBell: true } };
    });
  }, []);

  const handleTerminalTitle = useCallback((sessionId: string, title: string) => {
    const clean = title.trim();
    setSessions((prev) => {
      const cur = prev[sessionId];
      if (!cur || cur.dynamicTitle === clean) return prev;
      return { ...prev, [sessionId]: { ...cur, dynamicTitle: clean } };
    });
  }, []);

  const handleProbeSession = useCallback(
    async (sessionId: string) => {
      if (!hasDesktopBridge()) return;
      const sess = sessionsRef.current[sessionId];
      if (!sess || sess.kind === 'local' || sess.state !== 'connected') return;
      const api = getApi();
      if (typeof api.ProbeSession !== 'function') return;
      try {
        const ms = await api.ProbeSession(sessionId);
        const rounded = Math.max(0, Math.round(ms));
        telemetryStore.setLatency(sessionId, rounded);
        toast(`连接正常 · 延迟 ${rounded} ms`);
      } catch (ex) {
        toast(`连接探测失败：${errorMessage(ex)}`);
      }
    },
    [toast],
  );

  const handleProbeTab = useCallback(
    (tabId: string) => {
      const tab = tabsRef.current.find((t) => t.id === tabId);
      if (!tab) return;
      const leaves = collectLeaves(tab.root);
      const activeLeafForTab = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
      const activeSess = activeLeafForTab ? sessionsRef.current[activeLeafForTab.sessionId] : undefined;
      const targetLeaf =
        activeSess && activeSess.kind !== 'local' && activeSess.state === 'connected'
          ? activeLeafForTab
          : leaves.find((l) => {
              const s = sessionsRef.current[l.sessionId];
              return s && s.kind !== 'local' && s.state === 'connected';
            });
      if (targetLeaf) {
        void handleProbeSession(targetLeaf.sessionId);
      }
    },
    [handleProbeSession],
  );

  const recordClosedTab = useCallback((tab: WorkspaceTab) => {
    const leaves = collectLeaves(tab.root);
    const leaf = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
    const sess = leaf ? sessionsRef.current[leaf.sessionId] : undefined;
    if (!sess) return;
    if (sess.kind === 'local') {
      const shellId = sess.localShell?.id;
      if (!shellId) return;
      const snap: ClosedTabSnapshot = {
        id: randomId(),
        title: sess.localShell?.name || tab.title || '本地终端',
        kind: 'local',
        localShellId: shellId,
        closedAt: Date.now(),
      };
      setClosedTabs((prev) =>
        [snap, ...prev.filter((item) => !(item.kind === 'local' && item.localShellId === shellId))].slice(0, 5),
      );
    } else if (sess.profile.id) {
      const profileId = sess.profile.id;
      const snap: ClosedTabSnapshot = {
        id: randomId(),
        title: sess.profile.name || sess.profile.host || tab.title,
        kind: 'ssh',
        profileId,
        closedAt: Date.now(),
      };
      setClosedTabs((prev) =>
        [snap, ...prev.filter((item) => !(item.kind === 'ssh' && item.profileId === profileId))].slice(0, 5),
      );
    }
  }, []);

  const handleReopenClosedTab = useCallback(
    (snap: ClosedTabSnapshot) => {
      setClosedTabs((prev) => prev.filter((item) => item.id !== snap.id));
      if (snap.kind === 'local') {
        openLocalTerminal(snap.localShellId);
        return;
      }
      if (snap.profileId) {
        const profile = profilesRef.current.find((p) => p.id === snap.profileId);
        if (profile) {
          connectOrPromptProfile(profile, true);
        } else {
          toast('该主机配置已不存在');
        }
      }
    },
    [connectOrPromptProfile, openLocalTerminal, toast],
  );

  const closeSessionBackend = useCallback((sessionId: string) => {
    const rTimer = reconnectTimersRef.current.get(sessionId);
    if (rTimer !== undefined) {
      window.clearTimeout(rTimer);
      reconnectTimersRef.current.delete(sessionId);
    }
    const attempt = connectingRef.current.get(sessionId);
    attempt?.controller.abort();
    if (attempt?.requestedProfile) void getApi().CancelVisibleConnect(attempt.requestedProfile).catch(() => {});
    connectingRef.current.delete(sessionId);
    const ws = wsMapRef.current.get(sessionId);
    if (ws) {
      ws.close();
      wsMapRef.current.delete(sessionId);
    }
    if (hasDesktopBridge()) {
      void getApi().Disconnect(sessionId).catch(() => {});
    }
    writeChainsRef.current.delete(sessionId);
    lastSizeRef.current.delete(sessionId);
    telemetryStore.clearSession(sessionId);
    transferStore.clearForSession(sessionId);
    setTunnelsCountBySession((prev) => {
      if (!(sessionId in prev)) return prev;
      const next = { ...prev };
      delete next[sessionId];
      return next;
    });
    setVerifyQueue((q) => q.filter((r) => r.id !== sessionId));
    setChallengeQueue((q) => q.filter((r) => r.id !== sessionId));
    setSessions((prev) => {
      const next = { ...prev };
      delete next[sessionId];
      return next;
    });
  }, []);

  const handleCloseTab = useCallback(
    (tabId: string) => {
      const curTabs = tabsRef.current;
      const idx = curTabs.findIndex((t) => t.id === tabId);
      if (idx < 0) return;
      const tab = curTabs[idx];
      recordClosedTab(tab);
      for (const leaf of collectLeaves(tab.root)) {
        closeSessionBackend(leaf.sessionId);
      }
      const next = curTabs.filter((t) => t.id !== tabId);
      setTabs(next);
      if (activeTabIdRef.current === tabId) {
        const fallback = next[Math.min(idx, next.length - 1)]?.id ?? null;
        setActiveTabId(fallback);
        setSearchOpen(false);
        if (!fallback && (drawerRef.current === 'sftp' || drawerRef.current === 'tunnels')) {
          setDrawer('none');
        }
      }
    },
    [closeSessionBackend, recordClosedTab],
  );

  const handleCloseOtherTabs = useCallback(
    (keepTabId: string) => {
      for (const tab of tabsRef.current) {
        if (tab.id !== keepTabId) {
          recordClosedTab(tab);
          for (const leaf of collectLeaves(tab.root)) {
            closeSessionBackend(leaf.sessionId);
          }
        }
      }
      setTabs((prev) => prev.filter((t) => t.id === keepTabId));
      setActiveTabId(keepTabId);
    },
    [closeSessionBackend, recordClosedTab],
  );

  const handleCloseAllTabs = useCallback(() => {
    for (const tab of tabsRef.current) {
      recordClosedTab(tab);
      for (const leaf of collectLeaves(tab.root)) {
        closeSessionBackend(leaf.sessionId);
      }
    }
    setTabs([]);
    setActiveTabId(null);
    setSearchOpen(false);
    setDrawer((cur) => (cur === 'sftp' || cur === 'tunnels' ? 'none' : cur));
  }, [closeSessionBackend, recordClosedTab]);

  const handleCloneTab = useCallback(
    (tabId: string) => {
      const tab = tabsRef.current.find((t) => t.id === tabId);
      if (!tab) return;
      const leaves = collectLeaves(tab.root);
      const srcLeaf = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
      const src = srcLeaf ? sessionsRef.current[srcLeaf.sessionId] : undefined;
      if (!src) return;
      if (src.kind === 'local') {
        openLocalTerminal(src.localShell?.id, undefined, src.dir && src.dir !== '.' ? src.dir : '');
        return;
      }
      openSession(src.profile, src.secret ?? '', Boolean(src.remember ?? src.profile.remembered));
    },
    [openLocalTerminal, openSession],
  );

  const handleSplitPane = useCallback(
    (tabId: string, paneId: string, direction: 'horizontal' | 'vertical') => {
      const tab = tabsRef.current.find((t) => t.id === tabId);
      if (!tab) return;
      const leaves = collectLeaves(tab.root);
      if (leaves.length >= 6) {
        toast('单个标签最多支持 6 个分屏');
        return;
      }
      const sourceLeaf = leaves.find((l) => l.paneId === paneId);
      const sourceSession = sourceLeaf ? sessionsRef.current[sourceLeaf.sessionId] : undefined;
      if (!sourceSession) return;

      setPaletteOpen(false);
      setSplitPicker({
        target: { tabId, paneId, direction },
        source: sourceSession.profile,
        sourceLocalShell: sourceSession.kind === 'local' ? sourceSession.localShell : undefined,
      });
    },
    [toast],
  );

  const chooseSplitProfile = (profile: Profile) => {
    if (!splitPicker) return;
    const {target} = splitPicker;
    const tab = tabsRef.current.find(t => t.id === target.tabId);
    const leaf = tab && collectLeaves(tab.root).find(l => l.paneId === target.paneId);
    const source = leaf && sessionsRef.current[leaf.sessionId];
    if (!source) return;
    if (profile.auth === 'agent' || profile.remembered) {
      openSession(profile, '', Boolean(profile.remembered), '', target);
    } else if ((profile === source.profile || sameSessionTarget(profile, source.profile)) && source.secret) {
      openSession(profile, source.secret, false, '', target);
    } else {
      setHostModal({open: true, profile, split: target});
    }
  };

  const handleClosePane = useCallback(
    (tabId: string, paneId: string) => {
      const tab = tabsRef.current.find((t) => t.id === tabId);
      if (!tab) return;
      const leaves = collectLeaves(tab.root);
      if (leaves.length <= 1) {
        handleCloseTab(tabId);
        return;
      }
      const target = leaves.find((l) => l.paneId === paneId);
      if (target) closeSessionBackend(target.sessionId);
      const nextRoot = removePaneNode(tab.root, paneId);
      if (!nextRoot) {
        handleCloseTab(tabId);
        return;
      }
      const nextLeaves = collectLeaves(nextRoot);
      setTabs((prev) =>
        prev.map((t) =>
          t.id === tabId
            ? {
                ...t,
                root: nextRoot,
                activePaneId: t.activePaneId === paneId ? nextLeaves[0].paneId : t.activePaneId,
                broadcast: nextLeaves.length > 1 ? t.broadcast : false,
                zoomedPaneId:
                  nextLeaves.length <= 1 || t.zoomedPaneId === paneId ? null : t.zoomedPaneId,
              }
            : t,
        ),
      );
    },
    [closeSessionBackend, handleCloseTab],
  );

  const handleDetachPane = useCallback((tabId: string, paneId: string) => {
    const tab = tabsRef.current.find((t) => t.id === tabId);
    if (!tab) return;
    const leaves = collectLeaves(tab.root);
    if (leaves.length <= 1) return;
    const target = leaves.find((l) => l.paneId === paneId);
    if (!target) return;
    const sess = sessionsRef.current[target.sessionId];
    const title = sess ? sess.profile.name || sess.profile.host : tab.title;
    const color = sess?.profile.color;
    const newTabId = randomId();
    setTabs((prev) => normalizeZoomedTabs(detachPaneToTab(prev, tabId, paneId, newTabId, title, color)));
    setActiveTabId(newTabId);
    setSearchOpen(false);
    requestAnimationFrame(() => terminalBus.get(target.sessionId)?.focus());
  }, []);

  const handleToggleZoomPane = useCallback((paneId: string) => {
    let focusSessionId: string | null = null;
    setTabs((prev) =>
      prev.map((t) => {
        const leaves = collectLeaves(t.root);
        const leaf = leaves.find((l) => l.paneId === paneId);
        if (!leaf) return t;
        if (leaves.length <= 1) {
          return t.zoomedPaneId ? { ...t, zoomedPaneId: null } : t;
        }
        const nextZoom = t.zoomedPaneId === paneId ? null : paneId;
        focusSessionId = leaf.sessionId;
        return {
          ...t,
          activePaneId: paneId,
          zoomedPaneId: nextZoom,
        };
      }),
    );
    requestAnimationFrame(() => {
      terminalBus.fitAll();
      if (focusSessionId) terminalBus.get(focusSessionId)?.focus();
    });
  }, []);

  const handleEqualizeSplit = useCallback((splitId: string) => {
    setTabs((prev) =>
      prev.map((t) =>
        t.id === activeTabIdRef.current ? { ...t, root: equalizeSplitAt(t.root, splitId) } : t,
      ),
    );
    requestAnimationFrame(() => terminalBus.fitAll());
  }, []);

  const handleReconnectPane = useCallback(
    (tabId: string, paneId: string, oldSessionId: string, attemptCount = 0) => {
      const old = sessionsRef.current[oldSessionId];
      if (!old) return;
      if (old.kind === 'local') {
        const shell = old.localShell ?? resolveTargetLocalShell();
        const cwd = old.dir && old.dir !== '.' ? old.dir : '';
        const newSessionId = randomId();
        closeSessionBackend(oldSessionId);
        const rec: SessionRecord = {
          id: newSessionId,
          kind: 'local',
          localShell: shell,
          profile: {
            id: '',
            name: shell.name,
            host: 'local',
            port: 0,
            user: '',
            auth: 'agent',
            icon: shell.icon || 'terminal',
          },
          state: 'connected',
          startedAt: Date.now(),
          dir: cwd,
          termCwd: cwd || undefined,
          cols: old.cols,
          rows: old.rows,
          hasConnected: true,
        };
        setSessions((prev) => ({ ...prev, [newSessionId]: rec }));
        setTabs((prev) =>
          prev.map((t) => (t.id === tabId ? { ...t, root: replacePaneSession(t.root, paneId, newSessionId) } : t)),
        );
        startLocalConnection(newSessionId, shell, cwd);
        return;
      }
      const latestProfile = profilesRef.current.find((p) => p.id === old.profile.id) ?? old.profile;
      const secret = reconnectSecret(old, latestProfile);
      if (secret === null) {
        cancelAutoReconnect(oldSessionId);
        if (attemptCount === 0) {
          setHostModal({ open: true, profile: latestProfile });
        }
        return;
      }
      const remember = Boolean(latestProfile.remembered);
      const sameTarget = sameSessionTarget(old.profile, latestProfile);
      const newSessionId = randomId();
      closeSessionBackend(oldSessionId);
      const rec: SessionRecord = {
        id: newSessionId,
        kind: 'ssh',
        profile: latestProfile,
        state: 'connecting',
        startedAt: Date.now(),
        dir: sameTarget ? old.dir : '.',
        termCwd: sameTarget ? old.termCwd : undefined,
        sftpDir: sameTarget ? old.sftpDir : undefined,
        cols: old.cols,
        rows: old.rows,
        endMessage: undefined,
        hasConnected: Boolean(old.hasConnected),
        reconnectAttempt: attemptCount,
        connectSteps: [
          {
            stage: 'dial',
            text: attemptCount > 0 ? `正在自动重连 (${attemptCount}/3)...` : '正在重新连接...',
            status: 'active',
          },
        ],
        secret,
        remember,
      };
      setSessions((prev) => ({ ...prev, [newSessionId]: rec }));
      setTabs((prev) =>
        prev.map((t) => (t.id === tabId ? { ...t, root: replacePaneSession(t.root, paneId, newSessionId) } : t)),
      );
      startSSHConnection(newSessionId, latestProfile, secret, remember);
    },
    [cancelAutoReconnect, closeSessionBackend, resolveTargetLocalShell, setHostModal, startLocalConnection, startSSHConnection],
  );
  reconnectPaneRef.current = handleReconnectPane;

  const handleReconnectTab = useCallback(
    (tabId: string) => {
      const tab = tabsRef.current.find((t) => t.id === tabId);
      if (!tab) return;
      const leaves = collectLeaves(tab.root);
      const activeLeafForTab = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
      const activeSess = activeLeafForTab ? sessionsRef.current[activeLeafForTab.sessionId] : undefined;
      const targetLeaf =
        activeSess && activeSess.kind !== 'local'
          ? activeLeafForTab
          : leaves.find((l) => sessionsRef.current[l.sessionId]?.kind !== 'local') ?? activeLeafForTab;
      if (targetLeaf) {
        handleReconnectPane(tab.id, targetLeaf.paneId, targetLeaf.sessionId, 0);
      }
    },
    [handleReconnectPane],
  );

  const sendCommandToActive = useCallback(
    (cmd: string, execute: boolean) => {
      const curTabId = activeTabIdRef.current;
      const curLeaf = activeLeafRef.current;
      if (!curTabId || !curLeaf) return;
      const activeSess = sessionsRef.current[curLeaf.sessionId];
      const eol = activeSess?.kind === 'local' ? '\r' : '\n';
      const payload = execute ? cmd + eol : cmd;
      handlePaneInput(curTabId, curLeaf.paneId, curLeaf.sessionId, payload);
      terminalBus.get(curLeaf.sessionId)?.focus();
    },
    [handlePaneInput],
  );

  const restoreActiveTerminalFocus = useCallback(() => {
    requestAnimationFrame(() => {
      if (document.querySelector('.modal-backdrop, .spotlight-backdrop, dialog[open]')) return;
      const leaf = activeLeafRef.current;
      if (leaf) terminalBus.get(leaf.sessionId)?.focus();
    });
  }, []);

  const handleRunPaletteSnippet = useCallback(
    (snippet: Snippet, execute = false) => {
      if (extractSnippetVarSpecs(snippet.command).length > 0) {
        setSnippetVarPrompt({ snippet, mode: execute ? 'run' : 'insert' });
        return;
      }
      sendCommandToActive(snippet.command, Boolean(execute));
    },
    [sendCommandToActive],
  );

  const updateSettings = useCallback(async (changes: Partial<AppSettings>) => {
    settingsRevisionRef.current += 1;
    const touchesAppearance = 'theme' in changes || 'terminalTheme' in changes;
    if (touchesAppearance) {
      const nextTheme = changes.theme ?? settingsRef.current.theme;
      const nextTerm = changes.terminalTheme ?? settingsRef.current.terminalTheme;
      writeCachedAppearance(nextTheme, nextTerm);
    }
    setSettings((current) => ({ ...current, ...changes }));
    if (!hasDesktopBridge()) return;
    settingsWrite.current = settingsWrite.current.then(async () => {
      const saved = await getApi().UpdatePreferences(changes);
      setSettings((current) => {
        const keys = Object.keys(changes) as (keyof AppSettings)[];
        const confirmed = keys.filter((key) => current[key] === changes[key]);
        const next = { ...current, ...Object.fromEntries(confirmed.map((key) => [key, saved[key]])) };
        if (touchesAppearance) {
          writeCachedAppearance(next.theme, next.terminalTheme);
        }
        return next;
      });
    }).catch((error) => toast(`保存设置失败：${errorMessage(error)}`));
    await settingsWrite.current;
  }, [toast]);

  const handleFontZoom = useCallback(
    (delta: number) => {
      const nextSize =
        delta === 0
          ? DEFAULT_SETTINGS.fontSize
          : Math.max(10, Math.min(28, settingsRef.current.fontSize + delta));
      void updateSettings({ fontSize: nextSize });
      toast(`终端字号 ${nextSize}px`);
    },
    [toast, updateSettings],
  );

  // Global keyboard shortcuts (Ctrl/Alt+1..9, Ctrl+Tab, split-pane ergonomics & directional focus)
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const mod = e.ctrlKey || e.metaKey;
      if ((!mod && !e.altKey) || e.defaultPrevented || e.isComposing) return;
      if (document.querySelector('.modal-backdrop, dialog[open]')) return;
      const key = e.key.toLowerCase();

      if (e.altKey && !mod && !e.shiftKey) {
        if (document.querySelector('.spotlight-backdrop')) return;
        const digitMatch = /^Digit([1-9])$/.exec(e.code) ?? /^([1-9])$/.exec(e.key);
        if (digitMatch) {
          const idx = Number(digitMatch[1]) - 1;
          if (tabsRef.current[idx]) {
            e.preventDefault();
            activateTab(tabsRef.current[idx]);
          }
          return;
        }
        const dirMap: Record<string, FocusDirection> = {
          ArrowLeft: 'left',
          ArrowRight: 'right',
          ArrowUp: 'up',
          ArrowDown: 'down',
        };
        const dir = dirMap[e.key];
        if (dir) {
          const tab = tabsRef.current.find((t) => t.id === activeTabIdRef.current);
          if (tab && tab.root.type === 'split' && !tab.zoomedPaneId) {
            const nextPaneId = findAdjacentPane(tab.root, tab.activePaneId, dir);
            if (nextPaneId) {
              e.preventDefault();
              setTabs((prev) =>
                prev.map((t) => (t.id === tab.id ? { ...t, activePaneId: nextPaneId } : t)),
              );
              const targetLeaf = collectLeaves(tab.root).find((l) => l.paneId === nextPaneId);
              if (targetLeaf) {
                requestAnimationFrame(() => terminalBus.get(targetLeaf.sessionId)?.focus());
              }
            }
          }
          return;
        }
        return;
      }

      if (!mod || e.altKey) return;
      if (!e.shiftKey && key === 'k') {
        e.preventDefault();
        setPaletteOpen((v) => !v);
        return;
      }
      if (document.querySelector('.spotlight-backdrop')) return;
      if (!e.shiftKey && key === 'n') {
        e.preventDefault();
        setHostModal({ open: true, profile: null });
      } else if (!e.shiftKey && key === 'b') {
        e.preventDefault();
        toggleSidebar();
      } else if (e.key === ',') {
        e.preventDefault();
        setSettingsModal({ open: true, tab: 'appearance' });
      } else if (e.shiftKey && key === 't') {
        e.preventDefault();
        openLocalTerminal();
      } else if (e.shiftKey && key === 'f') {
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
      } else if (!e.shiftKey && (/^Digit[1-9]$/.test(e.code) || (e.key >= '1' && e.key <= '9'))) {
        const idx = Number(e.code.startsWith('Digit') ? e.code.slice(5) : e.key) - 1;
        if (tabsRef.current[idx]) {
          e.preventDefault();
          activateTab(tabsRef.current[idx]);
        }
      } else if (e.key === 'Tab' && tabsRef.current.length > 1) {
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
    handleClosePane,
    handleSplitPane,
    handleToggleZoomPane,
    openLocalTerminal,
    openTerminalSearch,
    setHostModal,
    toggleSidebar,
  ]);

  const dismissConfirmDelete = useCallback(() => setConfirmDelete(null), []);
  useDismissibleLayer(Boolean(confirmDelete), dismissConfirmDelete, {
    closeOnEscape: true,
    closeOnResize: false,
    closeOnOutsideClick: false,
    closeOnWindowBlur: false,
  });

  const existingGroups = useMemo(
    () => [...new Set(profiles.map((p) => p.group?.trim()).filter((g): g is string => Boolean(g)))],
    [profiles],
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
    if (andConnect && promptForVisibleConnect.current === stored.id && hostModal.profile && sameSessionTarget(stored, hostModal.profile)) {
      requestedProfile = stored.id;
      promptForVisibleConnect.current = '';
    }
    setHostModal({ open: false, profile: null });
    if (andConnect) {
      openSession(stored, secret, remember, requestedProfile, hostModal.split);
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
    [reloadData, toast],
  );

  const handleMovePane = useCallback((source: PaneSource, target: PaneSource, edge: Edge) => {
    const splitId = randomId();
    const from = tabsRef.current.find((tab) => tab.id === source.tabId);
    const moved = from && collectLeaves(from.root).find((leaf) => leaf.paneId === source.paneId);
    setTabs((prev) => normalizeZoomedTabs(movePane(prev, source, target, edge, splitId), new Set([target.tabId])));
    setActiveTabId(target.tabId);
    if (moved) requestAnimationFrame(() => terminalBus.get(moved.sessionId)?.term.focus());
  }, []);

  const paneDrag = usePaneDrag(tabs, handleMovePane);

  const handleSaveProfileTunnels = useCallback(
    async (p: Profile, tunnels: TunnelRule[]) => {
      await getApi().SaveProfile({ ...p, tunnels });
      await reloadData();
    },
    [reloadData],
  );

  const toggleDrawer = useCallback((mode: DrawerMode) => {
    const leaf = activeLeafRef.current;
    const sess = leaf ? sessionsRef.current[leaf.sessionId] : undefined;
    if (sess?.kind === 'local' && (mode === 'sftp' || mode === 'tunnels')) {
      return;
    }
    setDrawer((prev) => (prev === mode ? 'none' : mode));
  }, []);

  const handleSelectTab = useCallback(
    (id: string) => {
      const target = tabsRef.current.find((t) => t.id === id);
      if (target) activateTab(target);
      else {
        setActiveTabId(id);
        setSearchOpen(false);
      }
    },
    [activateTab],
  );

  const handleSplitFromToolbar = useCallback(
    (dir: 'horizontal' | 'vertical', tabId?: string) => {
      const targetId = tabId ?? activeTabIdRef.current;
      const tab = targetId ? tabsRef.current.find((t) => t.id === targetId) : undefined;
      if (tab) handleSplitPane(tab.id, tab.activePaneId, dir);
    },
    [handleSplitPane],
  );

  const handleToggleBroadcast = useCallback(() => {
    const curId = activeTabIdRef.current;
    if (!curId) return;
    setTabs((prev) => prev.map((t) => (t.id === curId ? { ...t, broadcast: !t.broadcast } : t)));
  }, []);

  const handleOpenPalette = useCallback(() => setPaletteOpen(true), []);
  const handleCloseDrawer = useCallback(() => setDrawer('none'), []);
  const handleCloseSearch = useCallback(() => setSearchOpen(false), []);
  const handleOpenTunnels = useCallback(() => toggleDrawer('tunnels'), [toggleDrawer]);
  const handleToggleSftp = useCallback(() => toggleDrawer('sftp'), [toggleDrawer]);
  const handleOpenAgentSettings = useCallback(() => setSettingsModal({ open: true, tab: 'agent' }), []);
  const handleOpenSftpDrawer = useCallback(() => setDrawer('sftp'), []);
  const handleOpenImportSSH = useCallback(() => setImportOpen(true), []);
  const handleAddHost = useCallback(() => setHostModal({ open: true, profile: null }), [setHostModal]);
  const handleEditHost = useCallback((p: Profile) => setHostModal({ open: true, profile: p }), [setHostModal]);
  const handleRequestDeleteHost = useCallback((p: Profile) => setConfirmDelete(p), []);
  const handleOpenSettings = useCallback(
    (tab: SettingsTab = 'appearance') => setSettingsModal({ open: true, tab }),
    [],
  );
  const handleReorderGroups = useCallback(
    (next: string[]) => {
      void updateSettings({ groupOrder: next });
    },
    [updateSettings],
  );
  const handleConnectHost = useCallback(
    (p: Profile) => connectOrPromptProfile(p, false),
    [connectOrPromptProfile],
  );
  const handleConnectNewSession = useCallback(
    (p: Profile) => connectOrPromptProfile(p, true),
    [connectOrPromptProfile],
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
  const handleToggleHideIp = useCallback(() => {
    void updateSettings({ hideHostIp: !settingsRef.current.hideHostIp });
  }, [updateSettings]);
  const handleToggleTheme = useCallback(() => {
    const nextDark = !effectiveDarkRef.current;
    void updateSettings({
      theme: nextDark ? 'dark' : 'light',
      terminalTheme: syncTerminalThemeForAppearance(settingsRef.current.terminalTheme, nextDark),
    });
  }, [updateSettings]);

  const handleFocusPane = useCallback((tabId: string, paneId: string) => {
    setTabs((prev) =>
      prev.map((t) => (t.id === tabId && t.activePaneId !== paneId ? { ...t, activePaneId: paneId } : t)),
    );
  }, []);
  const handleRatioChange = useCallback((tabId: string, splitId: string, ratio: number) => {
    setTabs((prev) =>
      prev.map((t) => (t.id === tabId ? { ...t, root: updateSplitRatio(t.root, splitId, ratio) } : t)),
    );
  }, []);
  const handleProbeSessionVoid = useCallback(
    (sid: string) => {
      void handleProbeSession(sid);
    },
    [handleProbeSession],
  );
  const handleEditLatestProfile = useCallback(
    (profile: Profile) => {
      const latest = profilesRef.current.find((p) => p.id === profile.id) ?? profile;
      setHostModal({ open: true, profile: latest });
    },
    [setHostModal],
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

  const activeSessionId = activeSession?.id;
  const handleActiveSftpDirChange = useCallback(
    (dir: string) => {
      if (activeSessionId) handleSftpDirChange(activeSessionId, dir);
    },
    [activeSessionId, handleSftpDirChange],
  );
  const handleCdInTerminal = useCallback(
    (dir: string) => {
      sendCommandToActive(`cd ${shellQuoteArg(dir)}`, true);
    },
    [sendCommandToActive],
  );
  const handleInsertPathToTerminal = useCallback(
    (quoted: string) => {
      sendCommandToActive(quoted, false);
    },
    [sendCommandToActive],
  );
  const handleEditRemoteFile = useCallback(
    (remotePath: string) => {
      if (activeSessionId) setEditorTarget({ sessionId: activeSessionId, remotePath });
    },
    [activeSessionId],
  );
  const handleActiveTunnelsChanged = useCallback(
    (count: number) => {
      if (activeSessionId) updateTunnelsCount(activeSessionId, count);
    },
    [activeSessionId, updateTunnelsCount],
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
        tabs={tabs}
        activeTabId={activeTabId}
        sessions={sessions}
        drawer={drawer}
        hideHostIp={Boolean(settings.hideHostIp)}
        onSelectTab={handleSelectTab}
        onCloseTab={handleCloseTab}
        onCloseOtherTabs={handleCloseOtherTabs}
        onCloseAllTabs={handleCloseAllTabs}
        onCloneTab={handleCloneTab}
        onReconnectTab={handleReconnectTab}
        onProbeTab={handleProbeTab}
        tabMetaById={tabMetaById}
        onDetachPane={handleDetachPane}
        onSplit={handleSplitFromToolbar}
        onToggleBroadcast={handleToggleBroadcast}
        onOpenSearch={openTerminalSearch}
        onToggleDrawer={toggleDrawer}
        onOpenPalette={handleOpenPalette}
      />

      <div className="app-body">
        <Sidebar
          open={sidebarOpen}
          onWidthTransitionEnd={finishSidebarTransition}
          livePanesByProfile={livePanesByProfile}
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
          {activeTab?.broadcast && (
            <div className="broadcast-banner">
              <Radio size={13} />
              <span>广播输入已开启：您的按键将同步发送到当前标签的 {activeLeaves.length} 个分屏</span>
              <button
                type="button"
                className="btn btn-sm"
                style={{ height: 20, padding: '0 8px', fontSize: 11 }}
                onClick={() =>
                  setTabs((prev) => prev.map((t) => (t.id === activeTab.id ? { ...t, broadcast: false } : t)))
                }
              >
                关闭广播
              </button>
            </div>
          )}

          <div
            className={`stage-wrap drawer-phase-${drawerPhase} ${drawerPhase === 'opening' || drawerPhase === 'open' ? 'has-drawer-open' : ''} ${drawerPhase === 'opening' || drawerPhase === 'closing' ? 'is-drawer-transitioning' : ''}`.trim()}
          >
            <div className="terminal-stage">
              {tabs.length === 0 ? (
                <WelcomeView
                  hasProfiles={profiles.length > 0}
                  onQuickConnect={handleQuickConnect}
                  onNewConnection={handleAddHost}
                  onImportSSH={handleOpenImportSSH}
                />
              ) : (
                <Suspense fallback={null}>
                  <SplitWorkspace
                    tabs={tabs}
                    activeTabId={activeTabId}
                    paneDrag={paneDrag}
                    profiles={profiles}
                    sessions={sessions}
                    settings={workspaceSettings}
                    zoomedPaneId={activeTab?.zoomedPaneId ?? null}
                    onFocusPane={handleFocusPane}
                    onRatioChange={handleRatioChange}
                    onEqualizeSplit={handleEqualizeSplit}
                    onToggleZoomPane={handleToggleZoomPane}
                    onPaneInput={handlePaneInput}
                    onPaneResize={handlePaneResize}
                    onPaneCwdChange={handlePaneCwdChange}
                    onSyncSftpCwd={openSftpAtDir}
                    onProbeSession={handleProbeSessionVoid}
                    onTerminalProgress={handleTerminalProgress}
                    onTerminalBell={handleTerminalBell}
                    onTerminalTitle={handleTerminalTitle}
                    onReconnectPane={handleReconnectPane}
                    onCancelAutoReconnect={cancelAutoReconnect}
                    onEditProfile={handleEditLatestProfile}
                    onClosePane={handleClosePane}
                    onDetachPane={handleDetachPane}
                    onSplitPane={handleSplitPane}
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
                        profile={activeProfile}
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
                        onInsertCommand={sendCommandToActive}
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
            jumpHostName={jumpHostName}
            showTelemetry={settings.showTelemetry}
            hideHostIp={Boolean(settings.hideHostIp)}
            activeTunnelsCount={activeSession ? tunnelsCountBySession[activeSession.id] ?? 0 : 0}
            agentStatus={agentStatus}
            onOpenTunnels={handleOpenTunnels}
            onOpenAgentSettings={handleOpenAgentSettings}
            onOpenSftpAtDir={openSftpAtDir}
            onProbeSession={handleProbeSessionVoid}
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
            tabs={tabs}
            activeTabId={activeTabId}
            onSelectTab={handleSelectTab}
            closedTabs={closedTabs}
            onReopenClosedTab={handleReopenClosedTab}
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
            onCloseRestoreFocus={restoreActiveTerminalFocus}
            onConnectProfile={splitPicker ? chooseSplitProfile : connectOrPromptProfile}
            onQuickConnect={(target) => handleQuickConnect(target, splitPicker?.target)}
            onOpenLocalTerminal={(shellId) => openLocalTerminal(shellId, splitPicker?.target)}
            onRunSnippet={handleRunPaletteSnippet}
            onNewHost={() => setHostModal({ open: true, profile: null, split: splitPicker?.target })}
            onImportSSH={handleOpenImportSSH}
            onSplit={(dir) => activeTab && activeLeaf && handleSplitPane(activeTab.id, activeLeaf.paneId, dir)}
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
            activeSessionId={activeSession?.state === 'connected' && activeSession.kind !== 'local' ? activeSession.id : undefined}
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
              restoreActiveTerminalFocus();
            }}
            onConfirm={(resolved, mode) => {
              setSnippetVarPrompt(null);
              sendCommandToActive(resolved, mode === 'run');
            }}
          />
        </Suspense>
      )}

      {confirmDelete && (
        <div id="confirmDeleteDialog" className="modal-backdrop" onClick={dismissConfirmDelete}>
          <div className="modal-sheet" role="dialog" aria-modal="true" style={{ maxWidth: 400 }} onClick={(e) => e.stopPropagation()}>
            <div className="modal-header">
              <h2>删除主机</h2>
              <button type="button" className="icon-btn" aria-label="关闭" onClick={dismissConfirmDelete}>
                <X size={15} />
              </button>
            </div>
            <div className="modal-body">
              <p style={{ margin: 0 }}>
                确定删除主机「<b>{confirmDelete.name}</b>」及其保存的加密凭据？
              </p>
            </div>
            <div className="modal-footer">
              <button type="button" className="btn" onClick={dismissConfirmDelete}>
                取消
              </button>
              <button type="button" className="btn btn-danger-solid" onClick={() => void handleDeleteHost(confirmDelete)}>
                确认删除
              </button>
            </div>
          </div>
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
