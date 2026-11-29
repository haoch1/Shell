import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import {
  AlertCircle, ArrowUp, Check, ChevronRight, Copy, Loader2,
  RotateCcw, Settings, Shield, Sparkles, Square, Terminal, X,
} from 'lucide-react';
import type { AgentStatusView, AgentStepEvent, AgentTurn, AIConfigView, PermissionMode } from '../types/shell';
import { copyToClipboard, errorMessage, getApi, onDesktopEvent } from '../lib/bridge';
import { AI_CLI_PRESETS, AI_PRESETS } from '../lib/aiPresets';
import { getCachedAIModels, loadAIModelsCache, normalizeModelCacheKey, writeCachedAIModels, writeCachedSelectedAIModel } from '../lib/aiModelCache';
import { Select, type SelectOption } from './ui/Select';

interface AIDrawerProps {
  configVersion?: number;
  activeSessionId?: string;
  activeSessionName?: string;
  isLocalSession?: boolean;
  hasActiveSession: boolean;
  permissionMode?: PermissionMode;
  onAgentStatusChanged: (status: AgentStatusView) => void;
  osHint?: string;
  initialExplainText?: string;
  onClearInitialExplain: () => void;
  onClose: () => void;
  onOpenAISettings: () => void;
  onOpenAgentSecurity: () => void;
  onInsertCommand: (cmd: string, execute: boolean) => void;
  onToast: (msg: string) => void;
}

interface ToolStep {
  id: string;
  step: number;
  tool: string;
  label: string;
  status: 'running' | 'done' | 'error';
  output?: string;
  error?: string;
  redactedCount?: number;
  durationMs?: number;
  exitCode?: number;
  interactive?: boolean;
  stillRunning?: boolean;
  expanded: boolean;
}

interface ChatMessage {
  id: string;
  sessionId: string;
  role: 'user' | 'assistant';
  content: string;
  selectionLines?: number;
  steps?: ToolStep[];
  running?: boolean;
  error?: string;
  retryGoal?: string;
  retryHistory?: AgentTurn[];
}

const MAX_SELECTION_CHARS = 6000;
const PERMISSION_OPTIONS = [
  { value: 'readonly', label: '只读' },
  { value: 'smart', label: '智能确认' },
  { value: 'ask_all', label: '每次确认' },
  { value: 'trusted', label: '自动放行' },
  { value: 'full_auto', label: '完全托管' },
] as const;

const countLines = (s: string) => (s.trim() ? s.trim().split(/\r?\n/).length : 0);
const truncateSelection = (raw: string) => {
  const s = raw.trim();
  return s.length <= MAX_SELECTION_CHARS ? s : `${s.slice(0, MAX_SELECTION_CHARS)}\n…(已截断)`;
};

function formatDurationMs(ms?: number): string {
  if (typeof ms !== 'number' || ms < 0) return '';
  if (ms < 1000) return `${Math.round(ms)}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

function formatToolStepLabel(tool: string, argsJson?: string): string {
  let args: Record<string, unknown> = {};
  if (argsJson) {
    try {
      const p = JSON.parse(argsJson);
      if (p && typeof p === 'object') args = p as Record<string, unknown>;
    } catch { /* ignore */ }
  }
  const str = (k: string) => (typeof args[k] === 'string' ? (args[k] as string).trim() : '');
  switch (tool) {
    case 'shell_exec': return str('command') ? `$ ${str('command').replace(/\s+/g, ' ')}` : '$ (执行命令)';
    case 'shell_sftp_read': return `读取 ${str('path') || '文件'}`;
    case 'shell_sftp_write': return `写入 ${str('path') || '文件'}`;
    case 'shell_sftp_list': return `浏览 ${str('path') || '.'}`;
    case 'shell_read_terminal': return '读取终端输出';
    case 'shell_send_terminal': return `发送到终端：${str('command').replace(/\s+/g, ' ') || '…'}`;
    case 'shell_server_stats': return '获取主机监控指标';
    case 'shell_list_hosts': return '查询已保存主机';
    case 'shell_list_sessions': return '查询活动会话';
    case 'shell_connect': return `连接 ${str('host') || '主机'}`;
    case 'shell_tunnels': return `端口转发 (${str('action') || 'list'})`;
    default: return tool;
  }
}

interface ParsedToolMeta {
  durationMs?: number;
  exitCode?: number;
  interactive?: boolean;
  stillRunning?: boolean;
}

function parseToolStepMeta(tool: string, output?: string): ParsedToolMeta {
  if (tool !== 'shell_exec' || !output) return {};
  try {
    const p = JSON.parse(output) as Record<string, unknown>;
    if (p && typeof p === 'object') {
      return {
        durationMs: typeof p.durationMs === 'number' ? p.durationMs : undefined,
        exitCode: typeof p.exitCode === 'number' ? p.exitCode : undefined,
        interactive: typeof p.interactive === 'boolean' ? p.interactive : undefined,
        stillRunning: Boolean(p.stillRunning),
      };
    }
  } catch { /* ignore */ }
  return {};
}

function formatToolStepBody(tool: string, output?: string, error?: string, stillRunning?: boolean): string {
  if (error) return error;
  if (!output) return '(无输出)';
  if (tool === 'shell_exec') {
    try {
      const p = JSON.parse(output) as {
        stdout?: string;
        stderr?: string;
        exitCode?: number;
        durationMs?: number;
        stillRunning?: boolean;
        note?: string;
      };
      if (p && typeof p === 'object' && ('stdout' in p || 'stderr' in p || 'exitCode' in p || 'stillRunning' in p)) {
        const parts: string[] = [];
        const out = (p.stdout || '').replace(/\r?\n$/, '');
        const err = (p.stderr || '').replace(/\r?\n$/, '');
        if (out) parts.push(out);
        if (err) parts.push(`[stderr]\n${err}`);
        const code = typeof p.exitCode === 'number' ? p.exitCode : 0;
        const dur = typeof p.durationMs === 'number' ? ` · ${formatDurationMs(p.durationMs)}` : '';
        if (p.stillRunning || stillRunning) {
          parts.push(`[正在左侧终端运行或等待输入${dur}]`);
        } else if (code !== 0 || parts.length === 0) {
          parts.push(`[exit ${code}${dur}]`);
        }
        return parts.join('\n');
      }
    } catch {
      const unesc = (s: string) => s.replace(/\\n/g, '\n').replace(/\\r/g, '').replace(/\\t/g, '\t').replace(/\\"/g, '"').replace(/\\\\/g, '\\');
      const mOut = output.match(/"stdout"\s*:\s*"((?:\\.|[^"\\])*)/);
      const mErr = output.match(/"stderr"\s*:\s*"((?:\\.|[^"\\])*)/);
      const parts = [mOut?.[1] && unesc(mOut[1]).replace(/\r?\n$/, ''), mErr?.[1] && `[stderr]\n${unesc(mErr[1]).replace(/\r?\n$/, '')}`].filter(Boolean);
      if (parts.length > 0) return `${parts.join('\n')}\n…(已截断预览)`;
    }
  }
  return output;
}

const AIReplyMarkdown = React.lazy(async () => {
  const { AIReplyMarkdown } = await import('./AIReplyMarkdown');
  return { default: AIReplyMarkdown };
});

export const AIDrawer: React.FC<AIDrawerProps> = ({
  configVersion = 0,
  activeSessionId,
  activeSessionName,
  hasActiveSession,
  permissionMode,
  onAgentStatusChanged,
  initialExplainText,
  onClearInitialExplain,
  onClose,
  onOpenAISettings,
  onOpenAgentSecurity,
  onInsertCommand,
  onToast,
}) => {
  const [config, setConfig] = useState<AIConfigView | null>(null);
  const [configLoaded, setConfigLoaded] = useState(false);
  const [modelCache, setModelCache] = useState(() => loadAIModelsCache());
  const [loadingModelKey, setLoadingModelKey] = useState('');
  const [savingPreference, setSavingPreference] = useState(false);
  const [copiedReplyId, setCopiedReplyId] = useState<string | null>(null);
  const modelRequests = useRef(new Set<string>());
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const sessionId = activeSessionId || '';
  const [drafts, setDrafts] = useState<Record<string, { prompt: string; selection: string }>>({});
  const prompt = drafts[sessionId]?.prompt || '';
  const attachedSelection = drafts[sessionId]?.selection || '';
  const updateDraft = useCallback((target: string, patch: { prompt?: string; selection?: string }) => {
    setDrafts((prev) => ({ ...prev, [target]: { ...(prev[target] ?? { prompt: '', selection: '' }), ...patch } }));
  }, []);
  const visibleMessages = React.useMemo(() => messages.filter((m) => m.sessionId === sessionId), [messages, sessionId]);
  const [runningSession, setRunningSession] = useState<string | null>(null);
  const running = runningSession !== null;
  const runningHere = runningSession === sessionId;

  const messagesRef = useRef(messages);
  messagesRef.current = messages;
  const activeAssistantIdRef = useRef<string | null>(null);
  const nextTurn = useRef(0);
  const historyIdxRef = useRef<Record<string, number>>({});
  const explainTarget = useRef<{ text: string; sessionId: string; handled: boolean } | null>(null);
  const threadRef = useRef<HTMLDivElement>(null);
  const textareaRef = useRef<HTMLTextAreaElement>(null);

  useEffect(() => {
    let alive = true;
    setConfigLoaded(false);
    setModelCache(loadAIModelsCache());
    void getApi().AIConfig()
      .then((c) => { if (alive) { setConfig(c); setConfigLoaded(true); } })
      .catch(() => { if (alive) { setConfig(null); setConfigLoaded(true); } });
    return () => { alive = false; };
  }, [configVersion]);

  useEffect(() => onDesktopEvent<[AgentStepEvent]>('ai:agent_step', (ev) => {
    const targetId = activeAssistantIdRef.current;
    if (!targetId) return;
    setMessages((prev) => prev.map((msg) => {
      if (msg.id !== targetId) return msg;
      const steps = msg.steps ? [...msg.steps] : [];
      if (ev.kind === 'tool_call') {
        const tool = ev.tool || 'tool';
        steps.push({
          id: `${ev.step}-${steps.length}-${Date.now()}`,
          step: ev.step,
          tool,
          label: formatToolStepLabel(tool, ev.arguments),
          status: 'running',
          interactive: tool === 'shell_exec' && hasActiveSession,
          expanded: false,
        });
        return { ...msg, steps };
      }
      if (ev.kind === 'tool_output') {
        for (let i = steps.length - 1; i >= 0; i--) {
          if (steps[i].status === 'running' && (!ev.tool || steps[i].tool === ev.tool)) {
            steps[i] = { ...steps[i], interactive: true, output: ev.output };
            break;
          }
        }
        return { ...msg, steps };
      }
      if (ev.kind === 'tool_result') {
        let idx = -1;
        for (let i = steps.length - 1; i >= 0; i--) {
          if (steps[i].status === 'running' && (!ev.tool || steps[i].tool === ev.tool)) {
            idx = i;
            break;
          }
        }
        if (idx === -1) {
          for (let i = steps.length - 1; i >= 0; i--) {
            if (steps[i].status === 'running') {
              idx = i;
              break;
            }
          }
        }
        if (idx >= 0) {
          const hasErr = Boolean(ev.error);
          const meta = parseToolStepMeta(steps[idx].tool, ev.output);
          steps[idx] = {
            ...steps[idx],
            status: hasErr ? 'error' : 'done',
            output: ev.output,
            error: ev.error,
            redactedCount: ev.redactedCount,
            durationMs: meta.durationMs ?? steps[idx].durationMs,
            exitCode: meta.exitCode ?? steps[idx].exitCode,
            interactive: meta.interactive ?? steps[idx].interactive,
            stillRunning: meta.stillRunning ?? false,
            expanded: hasErr || Boolean(meta.stillRunning),
          };
        }
        return { ...msg, steps };
      }
      if (ev.kind === 'final' && ev.output) return { ...msg, content: ev.output };
      return msg;
    }));
  }), [hasActiveSession]);

  useEffect(() => {
    const el = threadRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [visibleMessages]);

  useLayoutEffect(() => {
    const ta = textareaRef.current;
    if (!ta) return;
    ta.style.height = '0px';
    ta.style.height = `${ta.scrollHeight + ta.offsetHeight - ta.clientHeight}px`;
  }, [prompt]);

  const aiReady = Boolean(config?.ready);
  const modelMode = config?.mode ?? 'api';
  const modelTarget = modelMode === 'cli' ? config?.cliCommand ?? '' : config?.endpoint ?? '';
  const currentModel = modelMode === 'cli' ? config?.cliModel ?? '' : config?.model ?? '';
  const modelCacheKey = normalizeModelCacheKey(modelMode, modelTarget);
  const modelRequestKey = `${modelMode}:${modelCacheKey}`;
  const modelOptions = useMemo<SelectOption[]>(() => {
    const preset = modelMode === 'cli'
      ? AI_CLI_PRESETS.find((p) => p.command === modelCacheKey)
      : AI_PRESETS.find((p) => p.endpoint === modelCacheKey);
    const listed = getCachedAIModels(modelCache, modelMode, modelCacheKey) ?? preset?.models ?? [];
    const options: SelectOption[] = Array.from(new Set([currentModel, ...listed].filter(Boolean)))
      .map((value) => ({ value, label: value }));
    if (modelMode === 'cli') {
      options.unshift({ value: '', label: 'CLI 默认模型' });
    } else if (!currentModel) {
      options.unshift({ value: '', label: '选择模型', disabled: true });
    }
    if (loadingModelKey === modelRequestKey) {
      options.push({ value: '· loading ·', label: '正在读取模型…', disabled: true });
    }
    return options;
  }, [currentModel, loadingModelKey, modelCache, modelCacheKey, modelMode, modelRequestKey]);

  const permissionOptions = useMemo<SelectOption[]>(
    () => PERMISSION_OPTIONS.map((opt) => ({ value: opt.value, label: opt.label })),
    [],
  );

  async function loadModels(open: boolean) {
    if (!open || !config || !modelCacheKey || modelRequests.current.has(modelRequestKey)) return;
    const fetchModels = getApi().FetchAIModels;
    if (!fetchModels) return;
    modelRequests.current.add(modelRequestKey);
    setLoadingModelKey(modelRequestKey);
    try {
      const models = await fetchModels({
        mode: modelMode,
        endpoint: config.endpoint,
        model: config.model,
        apiKey: '',
        keepKey: config.hasKey,
        cliCommand: config.cliCommand ?? '',
        cliArgs: config.cliArgs ?? '',
        cliModel: config.cliModel ?? '',
      });
      setModelCache(writeCachedAIModels(loadAIModelsCache(), modelMode, modelCacheKey, models));
    } catch (err) {
      modelRequests.current.delete(modelRequestKey);
      onToast(errorMessage(err));
    } finally {
      setLoadingModelKey((key) => key === modelRequestKey ? '' : key);
    }
  }

  async function changeModel(model: string) {
    if (!configLoaded || !modelCacheKey || model === currentModel || running || savingPreference) return;
    setSavingPreference(true);
    try {
      setConfig(await getApi().SetAIModel(modelMode, modelTarget, model));
      setModelCache(writeCachedSelectedAIModel(loadAIModelsCache(), modelMode, modelCacheKey, model));
    } catch (err) {
      onToast(errorMessage(err));
    } finally {
      setSavingPreference(false);
    }
  }

  async function changePermission(value: string) {
    const option = PERMISSION_OPTIONS.find(({ value: mode }) => mode === value);
    if (!option || option.value === permissionMode || running || savingPreference) return;
    setSavingPreference(true);
    try {
      onAgentStatusChanged(await getApi().SetAgentPermissionMode(option.value));
    } catch (err) {
      onToast(errorMessage(err));
    } finally {
      setSavingPreference(false);
    }
  }

  const executeAgentTurn = useCallback(async (assistantId: string, goal: string, history: AgentTurn[]) => {
    if (activeAssistantIdRef.current) return;
    activeAssistantIdRef.current = assistantId;
    setRunningSession(sessionId);
    try {
      const finalText = await getApi().RunAIAgent(sessionId, goal, history);
      setMessages((prev) => prev.map((m) => m.id === assistantId ? {
        ...m,
        running: false,
        error: undefined,
        content: finalText || m.content || '已完成执行。',
        steps: m.steps?.map((s) => (s.status === 'running' ? { ...s, status: 'done' } : s)),
      } : m));
    } catch (e) {
      const errText = errorMessage(e);
      setMessages((prev) => prev.map((m) => m.id === assistantId ? {
        ...m,
        running: false,
        error: errText,
        steps: m.steps?.map((s) => (s.status === 'running' ? { ...s, status: 'error', expanded: true } : s)),
      } : m));
    } finally {
      if (activeAssistantIdRef.current === assistantId) {
        activeAssistantIdRef.current = null;
        setRunningSession(null);
      }
    }
  }, [sessionId]);

  const sendMessage = useCallback(async (rawText: string, rawSelection?: string) => {
    if (!configLoaded || savingPreference || activeAssistantIdRef.current) return;
    const selection = truncateSelection(rawSelection ?? attachedSelection);
    const userText = rawText.trim();
    if (!userText && !selection) return;
    if (!aiReady) {
      if (selection) updateDraft(sessionId, { selection });
      onOpenAISettings();
      return;
    }

    const displayText = userText || '分析并排查这段终端输出的问题';
    const goal = selection ? `${displayText}\n\n终端选区内容：\n\`\`\`\n${selection}\n\`\`\`` : displayText;
    const history: AgentTurn[] = messagesRef.current
      .filter((m) => m.sessionId === sessionId && !m.running && !m.error && m.content.trim() !== '')
      .slice(-6)
      .map((m) => ({ role: m.role, content: m.content }));

    const turn = ++nextTurn.current;
    const assistantId = `a-${turn}`;
    setMessages((prev) => [
      ...prev,
      { id: `u-${turn}`, sessionId, role: 'user', content: displayText, selectionLines: selection ? countLines(selection) : undefined },
      { id: assistantId, sessionId, role: 'assistant', content: '', steps: [], running: true, retryGoal: goal, retryHistory: history },
    ]);
    historyIdxRef.current[sessionId] = -1;
    updateDraft(sessionId, { prompt: '', selection: '' });
    await executeAgentTurn(assistantId, goal, history);
  }, [aiReady, attachedSelection, configLoaded, executeAgentTurn, onOpenAISettings, savingPreference, sessionId, updateDraft]);

  useEffect(() => {
    if (!initialExplainText) {
      explainTarget.current = null;
      return;
    }
    if (explainTarget.current?.text !== initialExplainText) {
      explainTarget.current = { text: initialExplainText, sessionId, handled: false };
    }
    const selection = explainTarget.current;
    if (!configLoaded || savingPreference || selection.handled) return;
    selection.handled = true;
    const truncated = truncateSelection(initialExplainText);
    onClearInitialExplain();
    if (selection.sessionId === sessionId && aiReady && !running) void sendMessage('分析并排查这段终端输出的问题', truncated);
    else updateDraft(selection.sessionId, { selection: truncated });
  }, [aiReady, configLoaded, initialExplainText, onClearInitialExplain, running, savingPreference, sendMessage, sessionId, updateDraft]);

  const toggleStep = (msgId: string, stepId: string) => {
    setMessages((prev) => prev.map((m) => m.id === msgId
      ? { ...m, steps: m.steps?.map((s) => (s.id === stepId ? { ...s, expanded: !s.expanded } : s)) }
      : m));
  };

  const handleComposerKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing && e.keyCode !== 229) {
      e.preventDefault();
      if (!running) void sendMessage(prompt);
      return;
    }
    const userPrompts = visibleMessages.filter((m) => m.role === 'user').map((m) => m.content);
    if (userPrompts.length === 0 || prompt.includes('\n')) return;
    const curIdx = historyIdxRef.current[sessionId] ?? -1;
    if (e.key === 'ArrowUp' && (prompt === '' || curIdx >= 0) && e.currentTarget.selectionStart === 0 && e.currentTarget.selectionEnd === 0) {
      const nextIdx = Math.min(userPrompts.length - 1, curIdx + 1);
      historyIdxRef.current[sessionId] = nextIdx;
      updateDraft(sessionId, { prompt: userPrompts[userPrompts.length - 1 - nextIdx] });
      e.preventDefault();
    } else if (e.key === 'ArrowDown' && curIdx >= 0) {
      const nextIdx = curIdx - 1;
      historyIdxRef.current[sessionId] = nextIdx;
      updateDraft(sessionId, { prompt: nextIdx < 0 ? '' : userPrompts[userPrompts.length - 1 - nextIdx] });
      e.preventDefault();
    }
  };

  const attachedLines = countLines(attachedSelection);
  const canSend = Boolean(prompt.trim() || attachedSelection.trim());

  return (
    <section
      id="aiDrawer"
      className="right-drawer ai-drawer"
      aria-label="AI 助手"
      data-session-name={activeSessionName || ''}
    >
      <div className="drawer-header">
        <div className="drawer-title">
          <Sparkles size={15} strokeWidth={1.8} style={{ color: 'var(--purple)' }} />
          <span>AI 助手</span>
        </div>
        <div style={{ display: 'flex', gap: 2 }}>
          <button
            type="button"
            className="icon-btn"
            title="新建对话"
            disabled={visibleMessages.length === 0 || runningHere}
            onClick={() => {
              setMessages((prev) => prev.filter((m) => m.sessionId !== sessionId));
              historyIdxRef.current[sessionId] = -1;
              updateDraft(sessionId, { prompt: '', selection: '' });
            }}
          >
            <RotateCcw size={14} />
          </button>
          <button type="button" className="icon-btn" title="安全与 MCP 设置" onClick={onOpenAgentSecurity}>
            <Shield size={14} />
          </button>
          <button id="aiSettingsBtn" type="button" className="icon-btn" title="配置 AI 模型" onClick={onOpenAISettings}>
            <Settings size={14} />
          </button>
          <button type="button" className="icon-btn" title="关闭" onClick={onClose}>
            <X size={14} />
          </button>
        </div>
      </div>

      {configLoaded && !aiReady && (
        <div className="ai-setup-banner">
          <div className="soft-card" style={{ padding: '9px 11px', flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between' }}>
            <span style={{ fontSize: 12, color: 'var(--ink-secondary)' }}>先配置 API 或本地 CLI 即可使用</span>
            <button type="button" className="btn btn-primary btn-sm" onClick={onOpenAISettings}>去配置</button>
          </div>
        </div>
      )}

      <div ref={threadRef} className="ai-thread">
        {visibleMessages.map((msg) => (
          msg.role === 'user' ? (
            <div key={msg.id} className="ai-msg-user">
              {msg.selectionLines ? (
                <span className="ai-msg-sel-tag"><Terminal size={11} />终端选区 · {msg.selectionLines} 行</span>
              ) : null}
              <div className="ai-msg-user-bubble">{msg.content}</div>
            </div>
          ) : (
            <div key={msg.id} className="ai-msg-assistant">
              {msg.steps && msg.steps.length > 0 && (
                <div className="ai-steps-list">
                  {msg.steps.map((st) => {
                    const hasBody = st.status !== 'running' || Boolean(st.output);
                    const durText = formatDurationMs(st.durationMs);
                    return (
                      <div key={st.id} className={`ai-step-item ${st.status === 'error' ? 'is-error' : st.stillRunning ? 'is-waiting' : ''}`}>
                        <button type="button" className="ai-step-row" title={st.label} onClick={() => hasBody && toggleStep(msg.id, st.id)}>
                          <span className={`ai-step-icon ${st.stillRunning ? 'is-waiting' : `is-${st.status}`}`}>
                            {st.status === 'running'
                              ? <Loader2 size={12} className="spin" />
                              : st.stillRunning
                                ? <Terminal size={12} />
                                : st.status === 'error'
                                  ? <AlertCircle size={12} />
                                  : <Check size={12} />}
                          </span>
                          <span className="ai-step-label mono">{st.label}</span>
                          {st.status === 'running' && (st.tool === 'shell_exec' || st.tool === 'shell_send_terminal') && (
                            <span className="ai-step-badge is-live">终端执行中</span>
                          )}
                          {st.stillRunning && <span className="ai-step-badge is-waiting">终端交互中</span>}
                          {st.status === 'done' && !st.stillRunning && typeof st.exitCode === 'number' && st.exitCode !== 0 && (
                            <span className="ai-step-badge is-err">exit {st.exitCode}</span>
                          )}
                          {durText && st.status !== 'running' && <span className="ai-step-time">{durText}</span>}
                          {(st.redactedCount ?? 0) > 0 && <span className="ai-step-badge">脱敏 {st.redactedCount}</span>}
                          {hasBody && <ChevronRight size={12} className={`ai-step-chevron ${st.expanded ? 'is-open' : ''}`} />}
                        </button>
                        {st.expanded && hasBody && (
                          <pre className={`ai-step-body mono ${st.error ? 'is-error' : ''}`}>
                            {formatToolStepBody(st.tool, st.output, st.error, st.stillRunning)}
                          </pre>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}

              {msg.content && (
                <React.Suspense fallback={null}>
                  <AIReplyMarkdown text={msg.content} hasActiveSession={hasActiveSession && !msg.running && !msg.error}
                    onInsertCommand={onInsertCommand} onToast={onToast} />
                </React.Suspense>
              )}

              {msg.content && !msg.running && !msg.error && (
                <div className="ai-msg-actions">
                  <button
                    type="button"
                    className="ai-msg-action-btn"
                    title="复制完整回复"
                    onClick={async () => {
                      const ok = await copyToClipboard(msg.content);
                      if (ok) {
                        setCopiedReplyId(msg.id);
                        window.setTimeout(() => setCopiedReplyId((cur) => (cur === msg.id ? null : cur)), 1500);
                      } else {
                        onToast('无法复制到剪贴板');
                      }
                    }}
                  >
                    {copiedReplyId === msg.id ? <><Check size={11} />已复制</> : <><Copy size={11} />复制</>}
                  </button>
                </div>
              )}

              {msg.running && (
                <div className="ai-running-row">
                  <Loader2 size={12.5} className="spin" />
                  <span>
                    {msg.steps?.some((s) => s.status === 'running' && s.interactive)
                      ? '正在终端实时执行…'
                      : '思考与执行中…'}
                  </span>
                </div>
              )}

              {msg.error && (
                <div className="ai-error-row">
                  <span>{msg.error}</span>
                  <button
                    type="button"
                    className="btn btn-sm btn-ghost"
                    disabled={running || !configLoaded || savingPreference}
                    onClick={() => {
                      if (activeAssistantIdRef.current || !msg.retryGoal) return;
                      if (!aiReady) { onOpenAISettings(); return; }
                      setMessages((prev) => prev.map((m) => m.id === msg.id ? { ...m, running: true, error: undefined, content: '', steps: [] } : m));
                      void executeAgentTurn(msg.id, msg.retryGoal, msg.retryHistory || []);
                    }}
                  >
                    重试
                  </button>
                </div>
              )}
            </div>
          )
        ))}
      </div>

      <div className="ai-composer">
        <div className="ai-composer-card">
          {attachedLines > 0 && (
            <div className="ai-attach-row">
              <div className="ai-attach-chip">
                <Terminal size={11.5} />
                <span>已附终端选区 · {attachedLines} 行</span>
                <button type="button" className="ai-attach-clear" aria-label="移除终端选区" onClick={() => updateDraft(sessionId, { selection: '' })}>
                  <X size={11} />
                </button>
              </div>
            </div>
          )}
          <textarea
            ref={textareaRef}
            id="aiPromptInput"
            className="ai-composer-input"
            rows={2}
            placeholder="输入需求，按 Enter 直接执行…"
            value={prompt}
            onChange={(e) => {
              historyIdxRef.current[sessionId] = -1;
              updateDraft(sessionId, { prompt: e.target.value });
            }}
            onKeyDown={handleComposerKeyDown}
          />
          <div className="ai-composer-bar">
            <div className="ai-composer-selects">
              <Select
                id="aiModelSelect"
                size="sm"
                side="top"
                className="ai-composer-select ai-model-select"
                ariaLabel="AI 模型"
                title={modelMode === 'cli' ? `CLI · ${modelTarget} · ${currentModel || '默认模型'}` : currentModel || 'AI 模型'}
                value={currentModel}
                options={modelOptions}
                disabled={!configLoaded || !modelCacheKey || running || savingPreference}
                onOpenChange={(open) => void loadModels(open)}
                onValueChange={(value) => void changeModel(value)}
              />
              <Select
                id="aiPermissionSelect"
                size="sm"
                side="top"
                className={`ai-composer-select ai-policy-select ${permissionMode === 'full_auto' ? 'is-full-auto' : permissionMode === 'readonly' ? 'is-readonly' : ''}`}
                ariaLabel="全局执行权限"
                title="全局执行权限"
                placeholder="执行权限"
                value={permissionMode ?? ''}
                options={permissionOptions}
                disabled={running || savingPreference}
                onValueChange={(value) => void changePermission(value)}
              />
            </div>
            <button
              id="aiSubmitBtn"
              type="button"
              className={`btn btn-sm ai-send-btn ${runningHere ? 'btn-danger-solid is-stop' : 'btn-primary'}`}
              disabled={!runningHere && (!configLoaded || running || savingPreference || !canSend)}
              title={runningHere ? '停止执行' : running ? '其他会话正在执行' : '发送并执行 (Enter · Shift+Enter 换行)'}
              aria-label={runningHere ? '停止执行' : '发送并执行'}
              onClick={() => (runningHere ? void getApi().CancelAI().catch(() => {}) : void sendMessage(prompt))}
            >
              {runningHere ? (<><Square size={10} fill="currentColor" />停止</>) : <ArrowUp size={14} strokeWidth={2.3} />}
            </button>
          </div>
        </div>
      </div>
    </section>
  );
};
