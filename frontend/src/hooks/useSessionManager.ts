import { useCallback, useEffect, useMemo, useRef, useState, type Dispatch, type MutableRefObject, type SetStateAction } from 'react';
import type {
  AppSettings,
  ChallengeRequest,
  ClosedTabSnapshot,
  ConnectStep,
  HostVerifyRequest,
  LocalShellProfile,
  Profile,
  SessionRecord,
  TabProgressState,
  WorkspaceTab,
} from '../types/shell';
import { errorMessage, getApi, hasDesktopBridge } from '../lib/bridge';
import { encodeBase64, terminalBus, UTF8_ENCODER } from '../lib/terminalBus';
import { connectIfOpen, reconnectSecret, sameSessionTarget } from '../lib/sessionAttempt';
import { telemetryStore, transferStore } from '../lib/runtimeStores';
import {
  collectLeaves,
  randomId,
  removePaneNode,
  replacePaneSession,
  splitPaneNode,
  updateSplitRatio,
} from '../lib/utils';
import {
  connectedProfilePanes,
  detachPaneToTab,
  equalizeSplitAt,
  movePane,
  type Edge,
  type PaneSource,
} from '../lib/paneLayout';
import type { TabVisualMeta } from '../components/Titlebar';
import { useLatestRef } from './useLatestRef';

export interface SplitTarget {
  tabId: string;
  paneId: string;
  direction: 'horizontal' | 'vertical';
}

export interface SplitPickerState {
  target: SplitTarget;
  source: Profile;
  sourceLocalShell?: LocalShellProfile;
}

type CreateSessionOptions =
  | {
      kind: 'ssh';
      id: string;
      profile: Profile;
      secret: string;
      remember: boolean;
      cols?: number;
      rows?: number;
      dir?: string;
      termCwd?: string;
      sftpDir?: string;
      hasConnected?: boolean;
      reconnectAttempt?: number;
      initText?: string;
    }
  | {
      kind: 'local';
      id: string;
      shell: LocalShellProfile;
      cwd?: string;
      cols?: number;
      rows?: number;
    };

export function createSessionRecord(opts: CreateSessionOptions): SessionRecord {
  if (opts.kind === 'local') {
    const cwd = opts.cwd || '';
    return {
      id: opts.id,
      kind: 'local',
      localShell: opts.shell,
      profile: {
        id: '',
        name: opts.shell.name,
        host: 'local',
        port: 0,
        user: '',
        auth: 'agent',
        icon: opts.shell.icon || 'terminal',
      },
      state: 'connected',
      startedAt: Date.now(),
      dir: cwd,
      termCwd: cwd || undefined,
      cols: opts.cols ?? 100,
      rows: opts.rows ?? 32,
      hasConnected: true,
    };
  }
  return {
    id: opts.id,
    kind: 'ssh',
    profile: opts.profile,
    state: 'connecting',
    startedAt: Date.now(),
    dir: opts.dir ?? '.',
    termCwd: opts.termCwd,
    sftpDir: opts.sftpDir,
    cols: opts.cols ?? 100,
    rows: opts.rows ?? 32,
    endMessage: undefined,
    hasConnected: Boolean(opts.hasConnected),
    reconnectAttempt: opts.reconnectAttempt,
    connectSteps: [{ stage: 'dial', text: opts.initText ?? '正在初始化连接...', status: 'active' }],
    secret: opts.secret,
    remember: opts.remember,
  };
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

interface UseSessionManagerOptions {
  profiles: Profile[];
  profilesRef: MutableRefObject<Profile[]>;
  setProfiles: Dispatch<SetStateAction<Profile[]>>;
  localShellsRef: MutableRefObject<LocalShellProfile[]>;
  settings: AppSettings;
  settingsRef: MutableRefObject<AppSettings>;
  setHostModal: (next: { open: boolean; profile: Profile | null; split?: SplitTarget }, requestedProfile?: string) => void;
  setPaletteOpen: Dispatch<SetStateAction<boolean>>;
  splitPicker: SplitPickerState | null;
  setSplitPicker: Dispatch<SetStateAction<SplitPickerState | null>>;
  setSearchOpen: Dispatch<SetStateAction<boolean>>;
  setVerifyQueue: Dispatch<SetStateAction<HostVerifyRequest[]>>;
  setChallengeQueue: Dispatch<SetStateAction<ChallengeRequest[]>>;
  onClearSshDrawers: () => void;
  toast: (text: string) => void;
}

export function useSessionManager({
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
}: UseSessionManagerOptions) {
  const [tabs, setTabs] = useState<WorkspaceTab[]>([]);
  const [activeTabId, setActiveTabId] = useState<string | null>(null);
  const [sessions, setSessions] = useState<Record<string, SessionRecord>>({});
  const [closedTabs, setClosedTabs] = useState<ClosedTabSnapshot[]>([]);
  const [tunnelsCountBySession, setTunnelsCountBySession] = useState<Record<string, number>>({});

  const writeChainsRef = useRef<Map<string, Promise<void>>>(new Map());
  const wsMapRef = useRef<Map<string, WebSocket>>(new Map());
  const connectingRef = useRef(new Map<string, { controller: AbortController; requestedProfile: string }>());
  const reconnectTimersRef = useRef<Map<string, number>>(new Map());
  const reconnectPaneRef = useRef<(tabId: string, paneId: string, oldSessionId: string, attempt?: number) => void>(
    () => {},
  );
  const lastSizeRef = useRef<Map<string, string>>(new Map());
  const lastConnectAtRef = useRef<Map<string, number>>(new Map());

  const sessionsRef = useLatestRef(sessions);
  const tabsRef = useLatestRef(tabs);
  const activeTabIdRef = useLatestRef(activeTabId);

  const updateTunnelsCount = useCallback((sessionId: string, count: number) => {
    setTunnelsCountBySession((prev) => (prev[sessionId] === count ? prev : { ...prev, [sessionId]: count }));
  }, []);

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
  }, [sessionsRef]);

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
    [sessionsRef, settingsRef, tabsRef],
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
    [tabsRef, toast],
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
    [
      attachSessionWS,
      fitAndSyncSessionSize,
      scheduleAfterPaint,
      scheduleAutoReconnect,
      sessionsRef,
      setChallengeQueue,
      setProfiles,
      setVerifyQueue,
      updateTunnelsCount,
    ],
  );

  const openSession = useCallback(
    (profile: Profile, secret = '', remember = Boolean(profile.remembered), requestedProfile = '', split?: SplitTarget) => {
      if (split && !validateSplitTarget(split)) return;
      const sessionId = randomId();
      const paneId = randomId();
      const tabId = split?.tabId ?? randomId();
      const rec = createSessionRecord({
        kind: 'ssh',
        id: sessionId,
        profile,
        secret,
        remember,
      });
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
            title: profile.name || profile.host,
            color: profile.color,
            root: { type: 'leaf', paneId, sessionId },
            activePaneId: paneId,
            broadcast: false,
          },
        ]);
      }
      setActiveTabId(tabId);
      startSSHConnection(sessionId, profile, secret, remember, requestedProfile);
    },
    [startSSHConnection, validateSplitTarget],
  );

  const resolveTargetLocalShell = useCallback(
    (shellId?: string): LocalShellProfile => {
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
    },
    [localShellsRef, settingsRef],
  );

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
      const rec = createSessionRecord({
        kind: 'local',
        id: sessionId,
        shell,
        cwd,
      });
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
    [openSession, sessionsRef, setHostModal, setSearchOpen, tabsRef],
  );

  // Active tab & session derivation
  const activeTab = useMemo(() => tabs.find((t) => t.id === activeTabId) ?? null, [tabs, activeTabId]);
  const activeLeaves = useMemo(() => (activeTab ? collectLeaves(activeTab.root) : []), [activeTab]);
  const activeLeaf = useMemo(
    () => activeLeaves.find((l) => l.paneId === activeTab?.activePaneId) ?? activeLeaves[0] ?? null,
    [activeLeaves, activeTab?.activePaneId],
  );
  const activeLeafRef = useLatestRef(activeLeaf);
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
  }, [activeTabId, sessionsRef, tabsRef]);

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

  const activateTab = useCallback(
    (tab: WorkspaceTab) => {
      setActiveTabId(tab.id);
      setSearchOpen(false);
      requestAnimationFrame(() => {
        const leaves = collectLeaves(tab.root);
        const leaf = leaves.find((l) => l.paneId === tab.activePaneId) ?? leaves[0];
        if (leaf) terminalBus.get(leaf.sessionId)?.focus();
      });
    },
    [setSearchOpen],
  );

  const writeSessionInput = useCallback(
    (sessionId: string, data: string | Uint8Array) => {
      const s = sessionsRef.current[sessionId];
      if (!s || s.state === 'closed') return;
      const bytes = typeof data === 'string' ? UTF8_ENCODER.encode(data) : data;
      const ws = wsMapRef.current.get(sessionId);
      if (ws && ws.readyState === WebSocket.OPEN) {
        for (let start = 0; start < bytes.length; start += 32768) {
          ws.send(bytes.subarray(start, start + 32768));
        }
        return;
      }
      if (s.state !== 'connected' || !hasDesktopBridge()) return;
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
    },
    [sessionsRef],
  );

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
    [tabsRef, writeSessionInput],
  );

  const handlePaneResize = useCallback(
    (sessionId: string, cols: number, rows: number) => {
      const sizeKey = `${cols}x${rows}`;
      setSessions((prev) => {
        const cur = prev[sessionId];
        if (!cur || (cur.cols === cols && cur.rows === rows)) return prev;
        return { ...prev, [sessionId]: { ...cur, cols, rows } };
      });
      if (
        hasDesktopBridge() &&
        sessionsRef.current[sessionId]?.state === 'connected' &&
        lastSizeRef.current.get(sessionId) !== sizeKey
      ) {
        lastSizeRef.current.set(sessionId, sizeKey);
        void getApi().Resize(sessionId, cols, rows).catch(() => {});
      }
    },
    [sessionsRef],
  );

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

  const handleTerminalProgress = useCallback((sessionId: string, progress: TabProgressState | null) => {
    setSessions((prev) => {
      const cur = prev[sessionId];
      if (!cur) return prev;
      const next = progress && progress.state !== 0 ? progress : null;
      if (cur.tabProgress?.state === next?.state && cur.tabProgress?.progress === next?.progress) {
        return prev;
      }
      return { ...prev, [sessionId]: { ...cur, tabProgress: next } };
    });
  }, []);

  const handleTerminalBell = useCallback(
    (sessionId: string) => {
      const ownerTab = tabsRef.current.find((t) => collectLeaves(t.root).some((l) => l.sessionId === sessionId));
      if (!ownerTab || ownerTab.id === activeTabIdRef.current) return;
      setSessions((prev) => {
        const cur = prev[sessionId];
        if (!cur || cur.hasBell) return prev;
        return { ...prev, [sessionId]: { ...cur, hasBell: true } };
      });
    },
    [activeTabIdRef, tabsRef],
  );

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
    [sessionsRef, toast],
  );

  const handleProbeSessionVoid = useCallback(
    (sid: string) => {
      void handleProbeSession(sid);
    },
    [handleProbeSession],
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
    [handleProbeSession, sessionsRef, tabsRef],
  );

  const recordClosedTab = useCallback(
    (tab: WorkspaceTab) => {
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
    },
    [sessionsRef],
  );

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
    [connectOrPromptProfile, openLocalTerminal, profilesRef, toast],
  );

  const closeSessionBackend = useCallback(
    (sessionId: string) => {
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
    },
    [setChallengeQueue, setVerifyQueue],
  );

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
        if (!fallback) {
          onClearSshDrawers();
        }
      }
    },
    [activeTabIdRef, closeSessionBackend, onClearSshDrawers, recordClosedTab, setSearchOpen, tabsRef],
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
    [closeSessionBackend, recordClosedTab, tabsRef],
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
    onClearSshDrawers();
  }, [closeSessionBackend, onClearSshDrawers, recordClosedTab, setSearchOpen, tabsRef]);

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
    [openLocalTerminal, openSession, sessionsRef, tabsRef],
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
    [sessionsRef, setPaletteOpen, setSplitPicker, tabsRef, toast],
  );

  const chooseSplitProfile = useCallback(
    (profile: Profile) => {
      if (!splitPicker) return;
      const { target } = splitPicker;
      const tab = tabsRef.current.find((t) => t.id === target.tabId);
      const leaf = tab && collectLeaves(tab.root).find((l) => l.paneId === target.paneId);
      const source = leaf && sessionsRef.current[leaf.sessionId];
      if (!source) return;
      if (profile.auth === 'agent' || profile.remembered) {
        openSession(profile, '', Boolean(profile.remembered), '', target);
      } else if ((profile === source.profile || sameSessionTarget(profile, source.profile)) && source.secret) {
        openSession(profile, source.secret, false, '', target);
      } else {
        setHostModal({ open: true, profile, split: target });
      }
    },
    [openSession, sessionsRef, setHostModal, splitPicker, tabsRef],
  );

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
                zoomedPaneId: nextLeaves.length <= 1 || t.zoomedPaneId === paneId ? null : t.zoomedPaneId,
              }
            : t,
        ),
      );
    },
    [closeSessionBackend, handleCloseTab, tabsRef],
  );

  const handleDetachPane = useCallback(
    (tabId: string, paneId: string) => {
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
    },
    [sessionsRef, setSearchOpen, tabsRef],
  );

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

  const handleEqualizeSplit = useCallback(
    (splitId: string) => {
      setTabs((prev) =>
        prev.map((t) => (t.id === activeTabIdRef.current ? { ...t, root: equalizeSplitAt(t.root, splitId) } : t)),
      );
      requestAnimationFrame(() => terminalBus.fitAll());
    },
    [activeTabIdRef],
  );

  const handleReconnectPane = useCallback(
    (tabId: string, paneId: string, oldSessionId: string, attemptCount = 0) => {
      const old = sessionsRef.current[oldSessionId];
      if (!old) return;
      if (old.kind === 'local') {
        const shell = old.localShell ?? resolveTargetLocalShell();
        const cwd = old.dir && old.dir !== '.' ? old.dir : '';
        const newSessionId = randomId();
        closeSessionBackend(oldSessionId);
        const rec = createSessionRecord({
          kind: 'local',
          id: newSessionId,
          shell,
          cwd,
          cols: old.cols,
          rows: old.rows,
        });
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
      const rec = createSessionRecord({
        kind: 'ssh',
        id: newSessionId,
        profile: latestProfile,
        secret,
        remember,
        cols: old.cols,
        rows: old.rows,
        dir: sameTarget ? old.dir : '.',
        termCwd: sameTarget ? old.termCwd : undefined,
        sftpDir: sameTarget ? old.sftpDir : undefined,
        hasConnected: Boolean(old.hasConnected),
        reconnectAttempt: attemptCount,
        initText: attemptCount > 0 ? `正在自动重连 (${attemptCount}/3)...` : '正在重新连接...',
      });
      setSessions((prev) => ({ ...prev, [newSessionId]: rec }));
      setTabs((prev) =>
        prev.map((t) => (t.id === tabId ? { ...t, root: replacePaneSession(t.root, paneId, newSessionId) } : t)),
      );
      startSSHConnection(newSessionId, latestProfile, secret, remember);
    },
    [
      cancelAutoReconnect,
      closeSessionBackend,
      profilesRef,
      resolveTargetLocalShell,
      sessionsRef,
      setHostModal,
      startLocalConnection,
      startSSHConnection,
    ],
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
    [handleReconnectPane, sessionsRef, tabsRef],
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
    [activeLeafRef, activeTabIdRef, handlePaneInput, sessionsRef],
  );

  const restoreActiveTerminalFocus = useCallback(() => {
    requestAnimationFrame(() => {
      if (document.querySelector('.modal-backdrop, .spotlight-backdrop, dialog[open]')) return;
      const leaf = activeLeafRef.current;
      if (leaf) terminalBus.get(leaf.sessionId)?.focus();
    });
  }, [activeLeafRef]);

  const handleMovePane = useCallback(
    (source: PaneSource, target: PaneSource, edge: Edge) => {
      const splitId = randomId();
      const from = tabsRef.current.find((tab) => tab.id === source.tabId);
      const moved = from && collectLeaves(from.root).find((leaf) => leaf.paneId === source.paneId);
      setTabs((prev) => normalizeZoomedTabs(movePane(prev, source, target, edge, splitId), new Set([target.tabId])));
      setActiveTabId(target.tabId);
      if (moved) requestAnimationFrame(() => terminalBus.get(moved.sessionId)?.focus());
    },
    [tabsRef],
  );

  const handleSelectTab = useCallback(
    (id: string) => {
      const target = tabsRef.current.find((t) => t.id === id);
      if (target) activateTab(target);
      else {
        setActiveTabId(id);
        setSearchOpen(false);
      }
    },
    [activateTab, setSearchOpen, tabsRef],
  );

  const handleSplitFromToolbar = useCallback(
    (dir: 'horizontal' | 'vertical', tabId?: string) => {
      const targetId = tabId ?? activeTabIdRef.current;
      const tab = targetId ? tabsRef.current.find((t) => t.id === targetId) : undefined;
      if (tab) handleSplitPane(tab.id, tab.activePaneId, dir);
    },
    [activeTabIdRef, handleSplitPane, tabsRef],
  );

  const handleToggleBroadcast = useCallback(() => {
    const curId = activeTabIdRef.current;
    if (!curId) return;
    setTabs((prev) => prev.map((t) => (t.id === curId ? { ...t, broadcast: !t.broadcast } : t)));
  }, [activeTabIdRef]);

  const handleFocusPane = useCallback((tabId: string, paneId: string) => {
    setTabs((prev) =>
      prev.map((t) => (t.id === tabId && t.activePaneId !== paneId ? { ...t, activePaneId: paneId } : t)),
    );
  }, []);

  const handleRatioChange = useCallback((tabId: string, splitId: string, ratio: number) => {
    setTabs((prev) => prev.map((t) => (t.id === tabId ? { ...t, root: updateSplitRatio(t.root, splitId, ratio) } : t)));
  }, []);

  return {
    tabs,
    setTabs,
    tabsRef,
    activeTabId,
    setActiveTabId,
    activeTabIdRef,
    sessions,
    setSessions,
    sessionsRef,
    closedTabs,
    tunnelsCountBySession,
    updateTunnelsCount,
    wsMapRef,
    activeTab,
    activeLeaves,
    activeLeaf,
    activeLeafRef,
    activeSession,
    activeProfile,
    jumpHostName,
    livePanesByProfile,
    tabMetaById,
    cancelAutoReconnect,
    scheduleAutoReconnect,
    openSession,
    openLocalTerminal,
    connectOrPromptProfile,
    activateTab,
    handlePaneInput,
    handlePaneResize,
    handlePaneCwdChange,
    handleSftpDirChange,
    handleTerminalProgress,
    handleTerminalBell,
    handleTerminalTitle,
    handleProbeSession,
    handleProbeSessionVoid,
    handleProbeTab,
    handleReopenClosedTab,
    handleCloseTab,
    handleCloseOtherTabs,
    handleCloseAllTabs,
    handleCloneTab,
    handleSplitPane,
    chooseSplitProfile,
    handleClosePane,
    handleDetachPane,
    handleToggleZoomPane,
    handleEqualizeSplit,
    handleReconnectPane,
    handleReconnectTab,
    sendCommandToActive,
    restoreActiveTerminalFocus,
    handleMovePane,
    handleSelectTab,
    handleSplitFromToolbar,
    handleToggleBroadcast,
    handleFocusPane,
    handleRatioChange,
  };
}
