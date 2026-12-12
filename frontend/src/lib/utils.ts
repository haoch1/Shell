import type { Profile, SplitNode } from '../types/shell';

export function randomId(): string {
  const bytes = new Uint32Array(3);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (n) => n.toString(16).padStart(8, '0')).join('');
}

export function profileSearchText(p: Profile): string {
  return `${p.name} ${p.host} ${p.user} ${p.group ?? ''} ${(p.tags ?? []).join(' ')}`.toLowerCase();
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B';
  if (bytes < 1024) return `${bytes} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let v = bytes / 1024;
  let u = 0;
  while (v >= 1024 && u < units.length - 1) {
    v /= 1024;
    u++;
  }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[u]}`;
}

export function formatDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return '00:00';
  const s = Math.floor(seconds);
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  const pad = (n: number) => String(n).padStart(2, '0');
  if (d > 0) return `${d}d ${pad(h)}h`;
  if (h > 0) return `${pad(h)}:${pad(m)}:${pad(sec)}`;
  return `${pad(m)}:${pad(sec)}`;
}

let cachedYear = new Date().getFullYear();
let cachedYearCheckedAt = Date.now();

function getCurrentYear(): number {
  const now = Date.now();
  if (now - cachedYearCheckedAt > 60_000) {
    cachedYear = new Date(now).getFullYear();
    cachedYearCheckedAt = now;
  }
  return cachedYear;
}

export function formatModTime(unixSec: number): string {
  if (!unixSec) return '—';
  const d = new Date(unixSec * 1000);
  const sameYear = d.getFullYear() === getCurrentYear();
  const pad = (n: number) => String(n).padStart(2, '0');
  if (sameYear) {
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

export function formatRelativeTime(unixSec?: number): string {
  if (!unixSec) return '';
  const diff = Math.max(0, Math.floor(Date.now() / 1000) - unixSec);
  if (diff < 60) return '刚刚';
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`;
  if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`;
  if (diff < 86400 * 30) return `${Math.floor(diff / 86400)} 天前`;
  const d = new Date(unixSec * 1000);
  return `${d.getFullYear()}/${d.getMonth() + 1}/${d.getDate()}`;
}

/**
 * Returns an empty string for plain-text IP privacy hiding (no dot placeholders).
 */
export function maskHostAddress(_host: string): string {
  return '';
}

/**
 * Formats an IPv4, IPv6, or long hostname for clean single-line display in cards and sidebars.
 * - When hideIp is true: returns '' so host IPs/ports are completely omitted without dot placeholders
 * - IPv4: shown in full ("56.10.113.238" or "56.10.113.238:58222")
 * - IPv6: middle-elided cleanly on colon boundaries ("2406:da18…4e21" or "2406:da18…4e21 :58222")
 * - Long domain (>22 chars): clean middle-elide preserving prefix & domain suffix
 */
export function formatHostDisplay(host: string, port?: number, hideIp?: boolean): string {
  const clean = (host || '').trim().replace(/^\[|\]$/g, '');
  if (!clean) return '';
  if (hideIp) {
    return '';
  }
  const hasCustomPort = Boolean(port && port !== 22);
  const colonCount = (clean.match(/:/g) || []).length;

  // IPv6 address
  if (colonCount >= 2) {
    let display = clean;
    if (clean.length > 16) {
      const parts = clean.split(':').filter(Boolean);
      if (parts.length >= 3) {
        const prefix = `${parts[0]}:${parts[1]}`;
        const suffix = parts[parts.length - 1];
        display = clean.endsWith('::') ? `${prefix}::` : `${prefix}…${suffix}`;
      } else if (parts.length === 2) {
        display = `${parts[0]}::${parts[1]}`;
      }
    }
    return hasCustomPort ? `${display} :${port}` : display;
  }

  // IPv4 address (max 15 chars, always fits cleanly)
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(clean)) {
    return hasCustomPort ? `${clean}:${port}` : clean;
  }

  // Hostname / FQDN
  let display = clean;
  if (clean.length > 22) {
    display = `${clean.slice(0, 10)}…${clean.slice(-10)}`;
  }
  return hasCustomPort ? `${display}:${port}` : display;
}

/**
 * Resolves a human-friendly display label for a host profile while respecting hideHostIp privacy.
 */
export function resolveHostDisplayName(
  profile: (Pick<Profile, 'name' | 'host' | 'port'> & { user?: string }) | null | undefined,
  hideHostIp?: boolean,
  fallback?: string,
): string {
  if (!profile) return fallback ?? '';
  const name = (profile.name || '').trim();
  const host = (profile.host || '').trim();
  if (name && (!hideHostIp || name !== host)) {
    return name;
  }
  if (hideHostIp) {
    return (profile.user || '').trim() || (fallback !== undefined ? fallback : 'SSH 主机');
  }
  return formatHostDisplay(profile.host, profile.port, false) || name || host || (fallback ?? '');
}

/**
 * Parses quick-connect inputs such as:
 * - "root@10.0.0.5"
 * - "ubuntu@server.example.com:2222"
 * - "ssh -p 2222 deploy@192.168.1.10"
 * - "192.168.1.10"
 */
export function parseQuickConnect(raw: string): { user: string; host: string; port: number } | null {
  let s = raw.trim();
  if (!s) return null;
  if (s.toLowerCase().startsWith('ssh ')) {
    s = s.slice(4).trim();
  }
  let port = 22;
  const pMatch = s.match(/(?:^|\s)-p\s*(\d{1,5})(?:\s|$)/);
  if (pMatch) {
    port = Number(pMatch[1]);
    s = s.replace(pMatch[0], ' ').trim();
  }
  // Take last token (e.g. after flags)
  const tokens = s.split(/\s+/).filter((t) => !t.startsWith('-'));
  const target = tokens[tokens.length - 1];
  if (!target) return null;

  let user = 'root';
  let hostPart = target;
  if (target.includes('@')) {
    const idx = target.lastIndexOf('@');
    user = target.slice(0, idx).trim() || 'root';
    hostPart = target.slice(idx + 1).trim();
  }
  if (!hostPart) return null;

  // Handle [ipv6]:port or host:port
  if (hostPart.startsWith('[')) {
    const closeIdx = hostPart.indexOf(']');
    if (closeIdx > 1) {
      const rest = hostPart.slice(closeIdx + 1);
      if (rest.startsWith(':')) {
        const parsed = Number(rest.slice(1));
        if (Number.isInteger(parsed) && parsed >= 1 && parsed <= 65535) port = parsed;
      }
      hostPart = hostPart.slice(1, closeIdx);
    }
  } else {
    const colonCount = (hostPart.match(/:/g) || []).length;
    if (colonCount === 1) {
      const [h, p] = hostPart.split(':');
      const parsed = Number(p);
      if (h && Number.isInteger(parsed) && parsed >= 1 && parsed <= 65535) {
        hostPart = h;
        port = parsed;
      }
    }
  }
  if (!hostPart || hostPart.includes(' ')) return null;
  if (!Number.isInteger(port) || port < 1 || port > 65535) return null;
  return { user, host: hostPart, port };
}

export interface SnippetVarSpec {
  name: string;
  defaultValue: string;
}

const SNIPPET_VAR_RE = /\{\{([a-zA-Z_][a-zA-Z0-9_-]*)(?::((?:(?!\}\})[^\r\n])*))?\}\}/g;

/**
 * Extracts unique {{variable}} and {{variable:default}} placeholder specs from a snippet command
 * in order of first appearance (ignoring Go template {{.Field}} syntax).
 */
export function extractSnippetVarSpecs(command: string): SnippetVarSpec[] {
  const specs: SnippetVarSpec[] = [];
  const byName = new Map<string, SnippetVarSpec>();
  SNIPPET_VAR_RE.lastIndex = 0;
  let m: RegExpExecArray | null;
  while ((m = SNIPPET_VAR_RE.exec(command)) !== null) {
    const name = m[1];
    const defaultValue = m[2] ?? '';
    const existing = byName.get(name);
    if (!existing) {
      const spec: SnippetVarSpec = { name, defaultValue };
      byName.set(name, spec);
      specs.push(spec);
    } else if (!existing.defaultValue && defaultValue) {
      existing.defaultValue = defaultValue;
    }
  }
  return specs;
}

/** Extracts unique {{variable}} names (without :default) from a snippet command. */
export function extractSnippetVars(command: string): string[] {
  return extractSnippetVarSpecs(command).map((s) => s.name);
}

/**
 * Replaces {{name}} and {{name:default}} placeholders using values[name] when non-empty,
 * otherwise falling back to the placeholder's defaultValue (or '' if neither).
 */
export function applySnippetVars(command: string, values: Record<string, string>): string {
  const defaultByName = new Map<string, string>();
  for (const spec of extractSnippetVarSpecs(command)) {
    if (spec.defaultValue) {
      defaultByName.set(spec.name, spec.defaultValue);
    }
  }
  return command.replace(SNIPPET_VAR_RE, (_, name: string, fallback: string | undefined) => {
    const provided = values[name];
    if (provided !== undefined && provided !== '') {
      return provided;
    }
    if (fallback !== undefined) {
      return fallback;
    }
    return defaultByName.get(name) ?? '';
  });
}

const SAFE_POSIX_ARG_RE = /^[A-Za-z0-9_./:@%+=,-]+$/;

/**
 * Escapes an argument for POSIX shells using single-quote escaping, safe for inserting
 * remote file paths into SSH terminals.
 */
export function shellQuoteArg(s: string): string {
  if (!s) return "''";
  if (SAFE_POSIX_ARG_RE.test(s)) return s;
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

function quoteSSHPathArg(s: string): string {
  if (!s) return "''";
  // Preserve leading ~/ tilde expansion for simple OpenSSH identity paths like ~/.ssh/id_ed25519
  if (/^~\/[A-Za-z0-9_./:@%+=,-]+$/.test(s)) return s;
  return shellQuoteArg(s);
}

function formatJumpEndpoint(jump: Profile): string {
  const rawHost = (jump.host || '').trim().replace(/^\[|\]$/g, '');
  if (!rawHost) return '';
  const isIPv6 = rawHost.includes(':');
  const port = jump.port && Number.isInteger(jump.port) && jump.port >= 1 && jump.port <= 65535 && jump.port !== 22
    ? jump.port
    : undefined;
  const hostPart = isIPv6 ? `[${rawHost}]` : rawHost;
  const userPart = (jump.user || '').trim();
  const base = userPart ? `${userPart}@${hostPart}` : hostPart;
  return port ? `${base}:${port}` : base;
}

/**
 * Builds a clean, copy-ready OpenSSH CLI invocation for a saved profile (with optional ProxyJump).
 */
export function formatSSHCommand(profile: Profile, jumpProfile?: Profile): string {
  const parts: string[] = ['ssh'];
  const port = profile.port;
  if (port && Number.isInteger(port) && port >= 1 && port <= 65535 && port !== 22) {
    parts.push('-p', String(port));
  }
  const keyPath = profile.auth === 'key' ? (profile.keyPath || '').trim() : '';
  if (keyPath) {
    parts.push('-i', quoteSSHPathArg(keyPath));
  }
  if (profile.forwardAgent) {
    parts.push('-A');
  }
  if (jumpProfile) {
    const jumpSpec = formatJumpEndpoint(jumpProfile);
    if (jumpSpec) {
      parts.push('-J', shellQuoteArg(jumpSpec));
    }
  }
  const cleanHost = (profile.host || '').trim().replace(/^\[|\]$/g, '');
  const cleanUser = (profile.user || '').trim();
  if (cleanHost) {
    const target = cleanUser ? `${cleanUser}@${cleanHost}` : cleanHost;
    parts.push(shellQuoteArg(target));
  }
  return parts.join(' ');
}

// --- Split Pane Tree Utilities ---

export function collectLeaves(node: SplitNode): { paneId: string; sessionId: string }[] {
  if (node.type === 'leaf') return [{ paneId: node.paneId, sessionId: node.sessionId }];
  return [...collectLeaves(node.first), ...collectLeaves(node.second)];
}

export function splitPaneNode(
  node: SplitNode,
  targetPaneId: string,
  direction: 'horizontal' | 'vertical',
  newPaneId: string,
  newSessionId: string,
): SplitNode {
  if (node.type === 'leaf') {
    if (node.paneId !== targetPaneId) return node;
    return {
      type: 'split',
      id: randomId(),
      direction,
      ratio: 0.5,
      first: node,
      second: { type: 'leaf', paneId: newPaneId, sessionId: newSessionId },
    };
  }
  return {
    ...node,
    first: splitPaneNode(node.first, targetPaneId, direction, newPaneId, newSessionId),
    second: splitPaneNode(node.second, targetPaneId, direction, newPaneId, newSessionId),
  };
}

export function removePaneNode(node: SplitNode, targetPaneId: string): SplitNode | null {
  if (node.type === 'leaf') {
    return node.paneId === targetPaneId ? null : node;
  }
  const first = removePaneNode(node.first, targetPaneId);
  const second = removePaneNode(node.second, targetPaneId);
  if (!first && !second) return null;
  if (!first) return second;
  if (!second) return first;
  return { ...node, first, second };
}

export function updateSplitRatio(node: SplitNode, splitId: string, ratio: number): SplitNode {
  if (node.type === 'leaf') return node;
  const clamped = Math.max(0.18, Math.min(0.82, ratio));
  if (node.id === splitId) {
    return { ...node, ratio: clamped };
  }
  return {
    ...node,
    first: updateSplitRatio(node.first, splitId, clamped),
    second: updateSplitRatio(node.second, splitId, clamped),
  };
}

export function replacePaneSession(node: SplitNode, targetPaneId: string, newSessionId: string): SplitNode {
  if (node.type === 'leaf') {
    return node.paneId === targetPaneId ? { ...node, sessionId: newSessionId } : node;
  }
  return {
    ...node,
    first: replacePaneSession(node.first, targetPaneId, newSessionId),
    second: replacePaneSession(node.second, targetPaneId, newSessionId),
  };
}
