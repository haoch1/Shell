import { useEffect, type Dispatch, type MutableRefObject, type SetStateAction } from 'react';
import type {
  AgentApprovalRequest,
  AgentStatusView,
  AppSettings,
  ChallengeRequest,
  ConnectStage,
  ConnectStep,
  HostVerifyRequest,
  Profile,
  SessionRecord,
  TransferProgress,
  WorkspaceTab,
} from '../types/shell';
import { getApi, hasDesktopBridge, onDesktopEvent } from '../lib/bridge';
import { decodeBase64, terminalBus } from '../lib/terminalBus';
import { telemetryStore, transferStore } from '../lib/runtimeStores';
import { collectLeaves } from '../lib/utils';
import { detectOSIconFromText } from '../components/HostIcon';
import type { SettingsTab } from '../components/SettingsModal';

interface UseDesktopEventsOptions {
  sessionsRef: MutableRefObject<Record<string, SessionRecord>>;
  setSessions: Dispatch<SetStateAction<Record<string, SessionRecord>>>;
  tabsRef: MutableRefObject<WorkspaceTab[]>;
  setTabs: Dispatch<SetStateAction<WorkspaceTab[]>>;
  setActiveTabId: Dispatch<SetStateAction<string | null>>;
  profilesRef: MutableRefObject<Profile[]>;
  setProfiles: Dispatch<SetStateAction<Profile[]>>;
  settingsRef: MutableRefObject<AppSettings>;
  wsMapRef: MutableRefObject<Map<string, WebSocket>>;
  activeSession: SessionRecord | undefined;
  showTelemetry: boolean;
  setVerifyQueue: Dispatch<SetStateAction<HostVerifyRequest[]>>;
  setChallengeQueue: Dispatch<SetStateAction<ChallengeRequest[]>>;
  setApprovalQueue: Dispatch<SetStateAction<AgentApprovalRequest[]>>;
  setAgentStatus: Dispatch<SetStateAction<AgentStatusView | null>>;
  setSearchOpen: Dispatch<SetStateAction<boolean>>;
  setHostModal: (next: { open: boolean; profile: Profile | null }) => void;
  setSettingsModal: Dispatch<SetStateAction<{ open: boolean; tab: SettingsTab }>>;
  applyExternalSettings: (next: AppSettings | null | undefined) => void;
  connectOrPromptProfile: (profile: Profile, forceNew?: boolean, requestedProfile?: string) => void;
  scheduleAutoReconnect: (
    sessionId: string,
    cleanMsg: string,
    nextAttempt: number,
    failedSteps?: ConnectStep[],
  ) => boolean;
  toast: (text: string) => void;
}

export function useDesktopEvents({
  sessionsRef,
  setSessions,
  tabsRef,
  setTabs,
  setActiveTabId,
  profilesRef,
  setProfiles,
  settingsRef,
  wsMapRef,
  activeSession,
  showTelemetry,
  setVerifyQueue,
  setChallengeQueue,
  setApprovalQueue,
  setAgentStatus,
  setSearchOpen,
  setHostModal,
  setSettingsModal,
  applyExternalSettings,
  connectOrPromptProfile,
  scheduleAutoReconnect,
  toast,
}: UseDesktopEventsOptions) {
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
            setTabs((prev) => prev.map((t) => (t.id === tab.id ? { ...t, activePaneId: leaf.paneId } : t)));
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
        applyExternalSettings(next);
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
  }, [
    applyExternalSettings,
    connectOrPromptProfile,
    profilesRef,
    scheduleAutoReconnect,
    sessionsRef,
    setActiveTabId,
    setAgentStatus,
    setApprovalQueue,
    setChallengeQueue,
    setHostModal,
    setSearchOpen,
    setSessions,
    setSettingsModal,
    setTabs,
    setVerifyQueue,
    settingsRef,
    tabsRef,
    toast,
    wsMapRef,
  ]);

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
  }, [sessionsRef]);

  // Non-overlapping, zero-sleep live server telemetry polling + automatic OS distro icon detection
  useEffect(() => {
    if (
      !hasDesktopBridge() ||
      !showTelemetry ||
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
  }, [activeSession?.id, activeSession?.kind, activeSession?.state, profilesRef, setProfiles, showTelemetry]);
}
