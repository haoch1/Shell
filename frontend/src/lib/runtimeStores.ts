import { useCallback, useSyncExternalStore } from 'react';
import type { ServerStats, TransferProgress } from '../types/shell';

export interface NetRate {
  rxPerSec: number;
  txPerSec: number;
}

export interface SessionTelemetry {
  stats?: ServerStats;
  netRate?: NetRate;
  latencyMs?: number;
}

export interface ToastItem {
  id: string;
  text: string;
  kind: 'ok' | 'err' | 'info';
}

// --- Transfer progress store (isolates 10–30 Hz sftp:progress updates from root App) ---

type Listener = () => void;

const MAX_TRANSFERS = 16;
let transferList: TransferProgress[] = [];
const transferListeners = new Set<Listener>();

function emitTransfers(): void {
  for (const listener of transferListeners) {
    listener();
  }
}

export const transferStore = {
  upsert(p: TransferProgress): void {
    const idx = transferList.findIndex((item) => item.transferId === p.transferId);
    if (idx >= 0) {
      const next = transferList.slice();
      next[idx] = p;
      transferList = next;
    } else {
      transferList = [...transferList.slice(-(MAX_TRANSFERS - 1)), p];
    }
    emitTransfers();
  },

  remove(id: string): void {
    const idx = transferList.findIndex((item) => item.transferId === id);
    if (idx < 0) return;
    transferList = transferList.filter((item) => item.transferId !== id);
    emitTransfers();
  },

  clearFinished(): void {
    const next = transferList.filter((item) => item.status === 'running');
    if (next.length === transferList.length) return;
    transferList = next;
    emitTransfers();
  },

  clearForSession(sessionId: string): void {
    if (!sessionId) return;
    const next = transferList.filter((item) => item.sessionId !== sessionId);
    if (next.length === transferList.length) return;
    transferList = next;
    emitTransfers();
  },

  getSnapshot(): TransferProgress[] {
    return transferList;
  },

  subscribe(listener: Listener): () => void {
    transferListeners.add(listener);
    return () => {
      transferListeners.delete(listener);
    };
  },
};

export function useTransfers(): TransferProgress[] {
  return useSyncExternalStore(
    transferStore.subscribe,
    transferStore.getSnapshot,
    transferStore.getSnapshot,
  );
}

// --- Per-session telemetry & latency store (isolates 6s stats & latency pings from root App) ---

const EMPTY_TELEMETRY: SessionTelemetry = Object.freeze({});
const telemetryBySession = new Map<string, SessionTelemetry>();
const telemetryListeners = new Map<string, Set<Listener>>();

function emitSessionTelemetry(sessionId: string): void {
  const listeners = telemetryListeners.get(sessionId);
  if (!listeners) return;
  for (const listener of listeners) {
    listener();
  }
}

export const telemetryStore = {
  setStats(sessionId: string, stats: ServerStats, netRate?: NetRate): void {
    if (!sessionId) return;
    const prev = telemetryBySession.get(sessionId);
    const nextNet = netRate ?? prev?.netRate;
    const next: SessionTelemetry = {
      stats,
      netRate: nextNet,
      latencyMs: prev?.latencyMs,
    };
    telemetryBySession.set(sessionId, next);
    emitSessionTelemetry(sessionId);
  },

  setLatency(sessionId: string, latencyMs: number | undefined): void {
    if (!sessionId) return;
    const prev = telemetryBySession.get(sessionId);
    if (prev ? prev.latencyMs === latencyMs : latencyMs === undefined) {
      return;
    }
    const next: SessionTelemetry = {
      stats: prev?.stats,
      netRate: prev?.netRate,
      latencyMs,
    };
    if (next.stats === undefined && next.netRate === undefined && next.latencyMs === undefined) {
      telemetryBySession.delete(sessionId);
    } else {
      telemetryBySession.set(sessionId, next);
    }
    emitSessionTelemetry(sessionId);
  },

  clearSession(sessionId: string): void {
    if (!sessionId) return;
    if (!telemetryBySession.delete(sessionId)) return;
    emitSessionTelemetry(sessionId);
  },

  getSession(sessionId: string): SessionTelemetry {
    if (!sessionId) return EMPTY_TELEMETRY;
    return telemetryBySession.get(sessionId) ?? EMPTY_TELEMETRY;
  },

  subscribe(sessionId: string, listener: Listener): () => void {
    if (!sessionId) return () => {};
    let set = telemetryListeners.get(sessionId);
    if (!set) {
      set = new Set();
      telemetryListeners.set(sessionId, set);
    }
    set.add(listener);
    return () => {
      const cur = telemetryListeners.get(sessionId);
      if (!cur) return;
      cur.delete(listener);
      if (cur.size === 0) {
        telemetryListeners.delete(sessionId);
      }
    };
  },
};

const noopSubscribe = () => () => {};
const getEmptyTelemetry = (): SessionTelemetry => EMPTY_TELEMETRY;

export function useSessionTelemetry(sessionId?: string | null): SessionTelemetry {
  const sid = sessionId || '';
  const subscribe = useCallback(
    (listener: Listener) => (sid ? telemetryStore.subscribe(sid, listener) : noopSubscribe()),
    [sid],
  );
  const getSnapshot = useCallback(
    () => (sid ? telemetryStore.getSession(sid) : EMPTY_TELEMETRY),
    [sid],
  );
  return useSyncExternalStore(subscribe, getSnapshot, getEmptyTelemetry);
}

// --- Toast store (isolates transient notifications from root App) ---

const MAX_TOASTS = 3;
let toastSeq = 0;
let toastList: ToastItem[] = [];
const toastTimers = new Map<string, ReturnType<typeof setTimeout>>();
const toastListeners = new Set<Listener>();

function emitToasts(): void {
  for (const listener of toastListeners) {
    listener();
  }
}

export const toastStore = {
  push(text: string, kind: 'ok' | 'err' | 'info' = 'info', durationMs = 2800): void {
    if (!text) return;
    const id = `${Date.now()}-${++toastSeq}`;
    const dropped = toastList.length >= MAX_TOASTS ? toastList.slice(0, toastList.length - (MAX_TOASTS - 1)) : [];
    for (const item of dropped) {
      const timer = toastTimers.get(item.id);
      if (timer !== undefined) {
        clearTimeout(timer);
        toastTimers.delete(item.id);
      }
    }
    toastList = [...toastList.slice(-(MAX_TOASTS - 1)), { id, text, kind }];
    emitToasts();
    if (durationMs > 0) {
      const timer = setTimeout(() => {
        toastTimers.delete(id);
        toastStore.dismiss(id);
      }, durationMs);
      toastTimers.set(id, timer);
    }
  },

  dismiss(id: string): void {
    const timer = toastTimers.get(id);
    if (timer !== undefined) {
      clearTimeout(timer);
      toastTimers.delete(id);
    }
    const next = toastList.filter((t) => t.id !== id);
    if (next.length === toastList.length) return;
    toastList = next;
    emitToasts();
  },

  getSnapshot(): ToastItem[] {
    return toastList;
  },

  subscribe(listener: Listener): () => void {
    toastListeners.add(listener);
    return () => {
      toastListeners.delete(listener);
    };
  },
};

export function useToasts(): ToastItem[] {
  return useSyncExternalStore(
    toastStore.subscribe,
    toastStore.getSnapshot,
    toastStore.getSnapshot,
  );
}
