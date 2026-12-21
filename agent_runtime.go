package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/haoch1/Shell/internal/agentbridge"
	"github.com/haoch1/Shell/internal/local"
	"github.com/haoch1/Shell/internal/localpty"
	"github.com/haoch1/Shell/internal/remote"
	"github.com/haoch1/Shell/internal/security"
	"github.com/haoch1/Shell/internal/termbuf"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/crypto/ssh"
)

// AgentStatusView describes the running state and config of Shell's Agent/MCP bridge.
type AgentStatusView struct {
	Enabled   bool                     `json:"enabled"`
	Running   bool                     `json:"running"`
	Port      int                      `json:"port"`
	ExecMode  string                   `json:"execMode"` // "silent" or "visible"
	Token     string                   `json:"token"`
	ExePath   string                   `json:"exePath"`
	Policy    security.PolicyConfig    `json:"policy"`
	Redaction security.RedactionConfig `json:"redaction"`
}

func (a *App) getCachedAgentConfig() local.AgentConfig {
	a.agentCfgMu.RLock()
	if a.agentCfgLoaded {
		cfg := a.agentCfg
		a.agentCfgMu.RUnlock()
		return cfg
	}
	a.agentCfgMu.RUnlock()

	a.agentCfgMu.Lock()
	defer a.agentCfgMu.Unlock()
	if !a.agentCfgLoaded {
		cfg, err := local.LoadAgentConfig()
		if err != nil {
			cfg = local.DefaultAgentConfig()
		}
		a.agentCfg, a.agentCfgLoaded = cfg, true
	}
	return a.agentCfg
}

func (a *App) setCachedAgentConfig(cfg local.AgentConfig) {
	a.agentCfgMu.Lock()
	a.agentCfg, a.agentCfgLoaded = cfg, true
	a.agentCfgMu.Unlock()
}

func (a *App) initAgentBridge() {
	a.agentLifecycleMu.Lock()
	defer a.agentLifecycleMu.Unlock()
	if a.agentStopped {
		return
	}
	cfg, err := local.LoadAgentConfig()
	if err != nil {
		return
	}
	a.setCachedAgentConfig(cfg)
	if !cfg.Enabled {
		local.ClearBridgeRuntime()
		return
	}
	token, err := local.EnsureAgentToken()
	if err != nil {
		local.ClearBridgeRuntime()
		return
	}
	port, pipeID, err := a.bridge.Start(cfg.Port, token)
	if err != nil || local.WriteBridgeRuntime(port, pipeID) != nil {
		local.ClearBridgeRuntime()
	}
}

func (a *App) stopAgentBridge(clearRuntime bool) {
	a.agentLifecycleMu.Lock()
	defer a.agentLifecycleMu.Unlock()
	a.agentStopped = true
	if a.bridge != nil {
		a.bridge.Stop()
	}
	if clearRuntime {
		local.ClearBridgeRuntime()
	}
}

func (a *App) GetAgentStatus() (AgentStatusView, error) {
	a.agentLifecycleMu.Lock()
	defer a.agentLifecycleMu.Unlock()
	if a.agentStopped {
		return AgentStatusView{}, errors.New("Shell 正在退出")
	}
	cfg, err := local.LoadAgentConfig()
	if err != nil {
		return AgentStatusView{}, err
	}
	a.setCachedAgentConfig(cfg)
	token, err := local.EnsureAgentToken()
	if err != nil {
		return AgentStatusView{}, err
	}
	return a.agentStatusView(cfg, token), nil
}

func (a *App) agentStatusView(cfg local.AgentConfig, token string) AgentStatusView {
	running, port := a.bridge.Running()
	if port == 0 {
		port = cfg.Port
	}
	exePath, _ := os.Executable()
	return AgentStatusView{
		Enabled: cfg.Enabled, Running: running, Port: port, ExecMode: cfg.ExecMode,
		Token: token, ExePath: exePath, Policy: cfg.Policy, Redaction: cfg.Redaction,
	}
}

func (a *App) SaveAgentConfig(cfg local.AgentConfig) (AgentStatusView, error) {
	a.agentLifecycleMu.Lock()
	defer a.agentLifecycleMu.Unlock()
	if a.agentStopped {
		return AgentStatusView{}, errors.New("Shell 正在退出")
	}
	cfg = local.NormalizeAgentConfig(cfg)
	save := func() error {
		saved, err := local.SaveAgentConfig(cfg)
		if err == nil {
			cfg = saved
			a.setCachedAgentConfig(saved)
		}
		return err
	}
	if !cfg.Enabled {
		if err := save(); err != nil {
			return AgentStatusView{}, err
		}
		a.bridge.Stop()
		local.ClearBridgeRuntime()
	}
	token, err := local.EnsureAgentToken()
	if err != nil {
		return AgentStatusView{}, err
	}
	if cfg.Enabled {
		port, pipeID, err := a.bridge.StartWithConfig(cfg.Port, token, save)
		if err != nil {
			return AgentStatusView{}, err
		}
		if err := local.WriteBridgeRuntime(port, pipeID); err != nil {
			local.ClearBridgeRuntime()
			return AgentStatusView{}, fmt.Errorf("无法发布本地 MCP 连接信息：%w", err)
		}
	}
	return a.agentStatusView(cfg, token), nil
}

func (a *App) RotateAgentToken() (string, error) {
	a.agentLifecycleMu.Lock()
	defer a.agentLifecycleMu.Unlock()
	if a.agentStopped {
		return "", errors.New("Shell 正在退出")
	}
	token, err := local.RotateAgentToken()
	if err != nil {
		return "", err
	}
	a.bridge.SetToken(token)
	return token, nil
}

func (a *App) TestRedaction(sample string, cfg security.RedactionConfig) security.RedactResult {
	return security.Redact(sample, cfg)
}
func (a *App) TestCommandPolicy(command string, cfg security.PolicyConfig, hostAccess string) security.Evaluation {
	return security.EvaluateCommand(command, cfg, hostAccess)
}
func (a *App) AuditLogs(limit int) ([]security.AuditEntry, error) { return security.ListAudit(limit) }
func (a *App) ClearAuditLogs() error                              { return security.ClearAudit() }

// --- Universal SSH Config Importer Wails Bindings ---

func (a *App) PickAndParseImportFiles() (local.ImportPreviewResult, error) {
	paths, err := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "选择 SSH 配置文件",
		Filters: []runtime.FileFilter{
			{
				DisplayName: "所有支持的 SSH 配置 (*.xsh;*.xts;*.zip;*.mxtsessions;*.json;*.sessions;*.csv;*.xml;*.ini;*.reg;*.yaml;*.yml;config)",
				Pattern:     "*.xsh;*.xts;*.zip;*.mxtsessions;*.json;*.sessions;*.csv;*.xml;*.ini;*.reg;*.yaml;*.yml;*.conf;*.txt",
			},
			{DisplayName: "所有文件 (*.*)", Pattern: "*.*"},
		},
	})
	if err != nil || len(paths) == 0 {
		return local.ImportPreviewResult{}, err
	}
	return local.ParseImportFiles(paths)
}

func (a *App) ParseImportFilePaths(paths []string) (local.ImportPreviewResult, error) {
	return local.ParseImportFiles(paths)
}

func (a *App) DiscoverLocalSSHConfigImport() (local.ImportPreviewResult, error) {
	entries, err := local.DiscoverSSHConfig()
	if err != nil {
		return local.ImportPreviewResult{}, err
	}
	return local.ImportPreviewResult{
		DetectedFormat: "本机 OpenSSH (~/.ssh/config)",
		Hosts:          local.SSHConfigHostsToImported(entries),
	}, nil
}

func (a *App) CommitImportedHosts(entries []local.ImportedHost, overrideGroup string) ([]ProfileView, error) {
	saved, err := local.ImportParsedHosts(entries, overrideGroup)
	if err != nil {
		return nil, err
	}
	a.invalidateProfileCache()
	out, err := profileViewsBatch(saved)
	if err != nil {
		out = make([]ProfileView, 0, len(saved))
		for _, p := range saved {
			out = append(out, toProfileView(p, false, p.HasProxyPassword))
		}
	}
	return out, nil
}

func isShellWrapperProgram(prog string) bool {
	switch strings.ToLower(strings.TrimSpace(prog)) {
	case "sh", "bash", "zsh", "dash", "ash", "ksh", "csh", "tcsh", "fish",
		"eval", "exec", "source", ".", "xargs",
		"python", "python3", "perl", "ruby", "node", "php",
		"cmd", "cmd.exe", "powershell", "pwsh",
		"su", "sudo", "doas":
		return true
	default:
		return false
	}
}

func sessionApprovalCacheKey(sessionID, toolKind, source, clientName, command string, eval security.Evaluation) string {
	if sessionID == "" || toolKind == "" || command == "" || eval.Risk == "danger" || len(eval.Segments) == 0 {
		return ""
	}
	hasCaution := false
	for _, seg := range eval.Segments {
		if seg.Risk == "danger" || seg.Wrapped || seg.HasRedir {
			return ""
		}
		prog := strings.ToLower(strings.TrimSpace(seg.Program))
		if isShellWrapperProgram(prog) {
			return ""
		}
		if seg.Risk != "safe" {
			if prog == "" || prog == "find" || prog == "awk" || prog == "gawk" {
				return ""
			}
			hasCaution = true
		}
	}
	if !hasCaution {
		return ""
	}
	return sessionID + "|" + toolKind + "|" + strconv.Quote(source) + "|" + strconv.Quote(clientName) + "|" + command
}

func sftpApprovalCacheKey(sessionID, canonicalPath string, write bool) string {
	if write {
		return sessionID + "|sftp-write|" + canonicalPath
	}
	return sessionID + "|sftp-read|" + canonicalPath
}

func splitRawRemoteParent(rawPath string) (dir, base string, ok bool) {
	if rawPath == "" || strings.HasSuffix(rawPath, "/") || strings.ContainsRune(rawPath, 0) {
		return "", "", false
	}
	if idx := strings.LastIndexByte(rawPath, '/'); idx >= 0 {
		dir = strings.TrimRight(rawPath[:idx], "/")
		if dir == "" {
			dir = "/"
		}
		base = rawPath[idx+1:]
	} else {
		dir, base = ".", rawPath
	}
	if base == "" || base == "." || base == ".." {
		return "", "", false
	}
	return dir, base, true
}

func mergePathEvaluations(a, b security.Evaluation) security.Evaluation {
	if b.Decision == security.DecisionDeny {
		return b
	}
	if a.Decision == security.DecisionDeny {
		return a
	}
	if b.Decision == security.DecisionAsk {
		return b
	}
	return a
}

func evaluateRemoteSFTPPath(rawPath string, write bool, cfg security.PolicyConfig, hostAccess string, realPath func(string) (string, error)) (security.Evaluation, string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || strings.ContainsRune(rawPath, 0) {
		return security.Evaluation{}, "", errors.New("请输入有效的远端文件路径")
	}
	rawEval := security.EvaluatePath(rawPath, write, cfg, hostAccess)
	if rawEval.Decision == security.DecisionDeny {
		return rawEval, rawPath, nil
	}
	if realPath == nil {
		return security.Evaluation{}, "", errors.New("无法解析远端规范路径")
	}
	if !write {
		canonical, err := realPath(rawPath)
		if err != nil {
			return security.Evaluation{}, "", err
		}
		if !path.IsAbs(canonical) {
			return security.Evaluation{}, "", errors.New("远端未返回绝对规范路径")
		}
		canonEval := security.EvaluatePath(canonical, false, cfg, hostAccess)
		if canonEval.Decision == security.DecisionDeny {
			return canonEval, canonical, nil
		}
		return mergePathEvaluations(rawEval, canonEval), canonical, nil
	}

	dirPart, baseName, ok := splitRawRemoteParent(rawPath)
	if !ok {
		return security.Evaluation{}, "", errors.New("请输入有效的远端文件路径")
	}
	canonDir, err := realPath(dirPart)
	if err != nil {
		return security.Evaluation{}, "", fmt.Errorf("无法解析目标目录路径：%w", err)
	}
	if !path.IsAbs(canonDir) {
		return security.Evaluation{}, "", errors.New("远端未返回绝对规范目录")
	}
	canonical := path.Join(canonDir, baseName)
	canonEval := security.EvaluatePath(canonical, true, cfg, hostAccess)
	if canonEval.Decision == security.DecisionDeny {
		return canonEval, canonical, nil
	}
	resolvedLeaf, leafErr := realPath(canonical)
	if errors.Is(leafErr, os.ErrNotExist) {
		return mergePathEvaluations(rawEval, canonEval), canonical, nil
	}
	if leafErr != nil {
		return security.Evaluation{}, "", leafErr
	}
	if !path.IsAbs(resolvedLeaf) {
		return security.Evaluation{}, "", errors.New("远端未返回绝对规范路径")
	}
	leafEval := security.EvaluatePath(resolvedLeaf, true, cfg, hostAccess)
	return mergePathEvaluations(mergePathEvaluations(rawEval, canonEval), leafEval), resolvedLeaf, nil
}

func recheckRemoteSFTPPath(rawPath, canonicalPath string, write bool, cfg security.PolicyConfig, hostAccess string, realPath func(string) (string, error)) error {
	eval, resolved, err := evaluateRemoteSFTPPath(rawPath, write, cfg, hostAccess, realPath)
	if err != nil {
		return err
	}
	if eval.Decision == security.DecisionDeny {
		return errors.New(eval.Reason)
	}
	if resolved != canonicalPath {
		return errors.New("远端文件路径已变更，请重新发起请求")
	}
	return nil
}

// --- Interactive Approval Gate ---

func (a *App) ResolveAgentApproval(id, decision string) {
	deliverReply(&a.mu, a.approvals, id, decision)
}

func (a *App) requestApproval(ctx context.Context, source, clientName, host, sessionID, tool, summary string, eval security.Evaluation, cacheKey string) (string, bool) {
	if eval.Risk != "danger" && cacheKey != "" {
		a.mu.Lock()
		cached := a.sessionApprovals[cacheKey]
		a.mu.Unlock()
		if cached {
			return "session-allow", true
		}
	}
	reqID := newTransferID()
	ch, cleanup := registerWaiter(&a.mu, a.approvals, reqID)
	defer cleanup()

	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "agent:approval", map[string]any{
			"id": reqID, "source": source, "clientName": clientName, "host": host,
			"sessionId": sessionID, "tool": tool, "summary": summary,
			"risk": eval.Risk, "reason": eval.Reason, "segments": eval.Segments,
			"canRememberSession": eval.Risk != "danger" && cacheKey != "",
		})
	}
	a.showMainWindow()

	timer := time.NewTimer(120 * time.Second)
	defer timer.Stop()
	select {
	case dec := <-ch:
		switch dec {
		case "allow_session":
			if eval.Risk != "danger" && cacheKey != "" {
				a.mu.Lock()
				a.sessionApprovals[cacheKey] = true
				a.mu.Unlock()
			}
			return "session-allow", true
		case "allow_once":
			return "user-allow", true
		default:
			return "user-deny", false
		}
	case <-timer.C:
		return "user-deny", false
	case <-ctx.Done():
		return "user-deny", false
	}
}

// --- MCP Unified Tool Registry ---

func prop(typ, desc string) map[string]any {
	m := map[string]any{"type": typ}
	if desc != "" {
		m["description"] = desc
	}
	return m
}
func strProp(desc string) map[string]any  { return prop("string", desc) }
func intProp(desc string) map[string]any  { return prop("integer", desc) }
func boolProp(desc string) map[string]any { return prop("boolean", desc) }
func enumProp(vals ...string) map[string]any {
	return map[string]any{"type": "string", "enum": vals}
}
func objSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}
func sessionProps(sidDesc, hostDesc string, extra map[string]any) map[string]any {
	p := map[string]any{"sessionId": strProp(sidDesc), "host": strProp(hostDesc)}
	for k, v := range extra {
		p[k] = v
	}
	return p
}
func mcpTool(name, desc string, schema map[string]any) agentbridge.ToolSpec {
	return agentbridge.ToolSpec{Name: name, Description: desc, InputSchema: schema}
}

const (
	sftpHostDesc = "Saved host name, IP, or profile ID (auto-connects/reuses in one call)"
	optHostDesc  = "Optional host name, IP, or profile ID"
	optSIDDesc   = "Active sessionId (optional if host is provided or only one session is open)"
)

var mcpToolSpecs = []agentbridge.ToolSpec{
	mcpTool("shell_list_hosts",
		"List saved SSH host profiles (including activeSessionId if already connected; never returns passwords or keys).",
		objSchema(nil)),
	mcpTool("shell_list_sessions",
		"List active SSH sessions (both GUI tabs and background MCP sessions) with sessionId, host, mode, and latency.",
		objSchema(nil)),
	mcpTool("shell_connect",
		"Optional: pre-connect to a saved host by ID, display name, or IP and return sessionId (reuses active sessions/jump hosts and pre-warms the exec channel). You do NOT need to call shell_connect before shell_exec, shell_sftp_*, or shell_server_stats—pass host directly to those tools in a single call to save a round-trip.",
		objSchema(map[string]any{"host": strProp("Saved profile ID, display name, or hostname/IP")}, "host")),
	mcpTool("shell_exec",
		"Execute a shell command over a fast persistent 1-RTT SSH exec channel. Preferred single-call pattern: pass host directly (auto-reuses existing sessions & jump hosts or auto-connects—no need to call shell_connect first), or pass sessionId. Output is automatically redacted.",
		objSchema(sessionProps(optSIDDesc,
			"Saved host name, IP, or profile ID (preferred: auto-reuses or auto-connects in one call without calling shell_connect first)",
			map[string]any{
				"command":    strProp("POSIX shell command or multi-line script to run"),
				"timeoutSec": intProp("Optional timeout in seconds (default 30, max 120)"),
			}), "command")),
	mcpTool("shell_read_terminal",
		"Read the most recent cleaned lines from an active interactive terminal buffer (redacted).",
		objSchema(sessionProps(optSIDDesc, optHostDesc, map[string]any{
			"lines": intProp("Number of recent lines to read (default 80, max 400)"),
		}))),
	mcpTool("shell_send_terminal",
		"Type and execute a command visibly inside the live interactive PTY terminal.",
		objSchema(sessionProps("Active sessionId", optHostDesc, map[string]any{
			"command": strProp("Command to send to the terminal"),
			"enter":   boolProp("Whether to press Enter after the command (default true)"),
		}), "command")),
	mcpTool("shell_sftp_list",
		"List files and directories at a remote path over SFTP. Pass host directly in a single call (auto-connects/reuses—no need to call shell_connect first) or pass sessionId.",
		objSchema(sessionProps("", sftpHostDesc, map[string]any{"path": strProp("Remote directory path (default '.')")}))),
	mcpTool("shell_sftp_read",
		"Read a UTF-8 remote text file over SFTP (sensitive paths blocked & secrets redacted). Pass host directly in a single call (auto-connects/reuses—no need to call shell_connect first) or pass sessionId.",
		objSchema(sessionProps("", sftpHostDesc, map[string]any{"path": strProp("Remote file path")}), "path")),
	mcpTool("shell_sftp_write",
		"Write or update a UTF-8 remote text file atomically over SFTP. Pass host directly in a single call (auto-connects/reuses—no need to call shell_connect first) or pass sessionId.",
		objSchema(sessionProps("", sftpHostDesc, map[string]any{
			"path":    strProp("Remote file path"),
			"content": strProp("Full text content to save"),
		}), "path", "content")),
	mcpTool("shell_server_stats",
		"Fetch live CPU, memory, root disk, load average, uptime, and network metrics. Pass host directly in a single call (auto-connects/reuses—no need to call shell_connect first) or pass sessionId.",
		objSchema(sessionProps("", sftpHostDesc, nil))),
	mcpTool("shell_tunnels",
		"List active port forwarding tunnels (-L/-R/-D), or start/stop a tunnel on an active session.",
		objSchema(sessionProps("", optHostDesc, map[string]any{
			"action": enumProp("list", "start", "stop"), "tunnelId": strProp(""),
			"mode": enumProp("local", "remote", "dynamic"), "bindHost": strProp(""),
			"bindPort": intProp(""), "targetHost": strProp(""), "targetPort": intProp(""), "name": strProp(""),
		}))),
}

func (a *App) ListTools() []agentbridge.ToolSpec { return mcpToolSpecs }

func (a *App) mirrorToTerminal(sessionID string, entry *liveSession, text string) {
	a.mu.Lock()
	current := a.live[sessionID]
	a.mu.Unlock()
	if entry == nil || current != entry || text == "" {
		return
	}
	a.sendTerminalOutput(sessionID, []byte(text))
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

var mirrorEscapes = regexp.MustCompile(`(?:\x1b\[|\x{009b})[0-?]*[ -/]*[@-~]|(?:\x1b[P\]X^_]|[\x{0090}\x{0098}\x{009d}-\x{009f}])[^\x07\x1b\x{009c}]*(?:\x07|\x1b\\|\x{009c}|$)|\x1b[ -/]*[0-~]`)

func mirrorPlainText(text string) string {
	hasSpecial := false
	for i := 0; i < len(text); i++ {
		if c := text[i]; (c < 0x20 && c != '\n') || c >= 0x7f {
			hasSpecial = true
			break
		}
	}
	if !hasSpecial {
		return text
	}
	if strings.IndexByte(text, 0x1b) >= 0 || strings.ContainsAny(text, "\u0090\u0098\u009b\u009d\u009e\u009f") {
		text = mirrorEscapes.ReplaceAllString(text, "")
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r):
			return -1
		default:
			return r
		}
	}, text)
}

func agentMirrorLabel(source, clientName, execMode string, isGUI bool) string {
	if !isGUI || execMode != "visible" {
		return ""
	}
	return "MCP · " + truncateUTF8(strings.Join(strings.Fields(mirrorPlainText(clientName)), " "), 128)
}

func mirrorCommandLine(label, command string, cfg security.RedactionConfig) string {
	label = security.Redact(label, cfg).Text
	command = security.Redact(mirrorPlainText(command), cfg).Text
	return fmt.Sprintf("\r\n\x1b[38;5;75m[%s]\x1b[0m \x1b[1m$ %s\x1b[0m\r\n", label, strings.ReplaceAll(command, "\n", "\r\n"))
}

func mirrorCommandResult(stdout, stderr string, exitCode int, durationMs int64, execErr error, cfg security.RedactionConfig) string {
	var b strings.Builder
	writePreview := func(redacted, color string, limit int) {
		redacted = strings.ReplaceAll(redacted, "\r\n", "\n")
		text := mirrorPlainText(redacted)
		if text != redacted {
			text = security.Redact(text, cfg).Text
		}
		text = strings.TrimRight(text, "\n")
		if text == "" {
			return
		}
		if len(text) > limit {
			text = truncateUTF8(text, limit) + "\n…(已截断显示)"
		}
		b.WriteString(color)
		b.WriteString(strings.ReplaceAll(text, "\n", "\r\n"))
		b.WriteString("\r\n")
		if color != "" {
			b.WriteString("\x1b[0m")
		}
	}
	if execErr != nil {
		if stderr == "" {
			stderr = security.Redact(mirrorPlainText(execErr.Error()), cfg).Text
		}
		if exitCode == 0 {
			exitCode = -1
		}
	}
	writePreview(stdout, "", 8192)
	writePreview(stderr, "\x1b[31m", 4096)
	fmt.Fprintf(&b, "\x1b[90m[exit %d · %dms]\x1b[0m\r\n", exitCode, durationMs)
	return b.String()
}

// --- Jump Pool & File Caches ---

const defaultJumpIdleTimeout = 10 * time.Minute

type pooledJump struct {
	key             string
	profileID       string
	chainProfileIDs []string
	client          *ssh.Client
	closeFn         func()
	refCount        int
	retired         bool
	closed          bool
	idleTimer       *time.Timer
}

func collectJumpChainProfileIDs(cfg remote.Config) []string {
	var ids []string
	seen := make(map[string]struct{}, 4)
	for cur, depth := &cfg, 0; cur != nil && depth < 16; cur, depth = cur.Jump, depth+1 {
		if id := strings.TrimSpace(cur.ProfileID); id != "" {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (e *pooledJump) containsProfile(profileID string) bool {
	if profileID == "" || e.profileID == profileID {
		return true
	}
	for _, id := range e.chainProfileIDs {
		if id == profileID {
			return true
		}
	}
	return false
}

type jumpDialAttempt struct {
	done  chan struct{}
	entry *pooledJump
	err   error
	retry bool
}

type profileSnapshot struct {
	list []local.Profile
	byID map[string]local.Profile
}

type fileStat struct {
	missing bool
	size    int64
	modTime time.Time
	ok      bool
}

func statFile(p string) fileStat {
	info, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return fileStat{missing: true, ok: true}
	}
	if err != nil {
		return fileStat{}
	}
	return fileStat{size: info.Size(), modTime: info.ModTime(), ok: true}
}

func (s fileStat) equal(o fileStat) bool {
	return s.ok && o.ok && s.missing == o.missing && (s.missing || (s.size == o.size && s.modTime.Equal(o.modTime)))
}

type fileCache[T any] struct {
	mu     sync.RWMutex
	gen    uint64
	loaded bool
	path   string
	stat   fileStat
	val    T
}

func (c *fileCache[T]) invalidate() {
	c.mu.Lock()
	var zero T
	c.gen++
	c.loaded, c.path, c.stat, c.val = false, "", fileStat{}, zero
	c.mu.Unlock()
}

func (c *fileCache[T]) seed(fileName string, val T) {
	pPath, err := local.ConfigFile(fileName)
	if err != nil {
		return
	}
	st := statFile(pPath)
	if !st.ok {
		return
	}
	c.mu.Lock()
	if c.gen == 0 && !c.loaded {
		c.loaded, c.path, c.stat, c.val = true, pPath, st, val
	}
	c.mu.Unlock()
}

func (c *fileCache[T]) get(fileName string, load func() (T, error)) (T, error) {
	pPath, pathErr := local.ConfigFile(fileName)
	var before fileStat
	if pathErr == nil {
		before = statFile(pPath)
	}
	c.mu.RLock()
	startGen := c.gen
	if pathErr == nil && c.loaded && c.path == pPath && before.equal(c.stat) {
		val := c.val
		c.mu.RUnlock()
		return val, nil
	}
	c.mu.RUnlock()

	val, err := load()
	if err != nil {
		var zero T
		return zero, err
	}
	if pathErr == nil {
		if after := statFile(pPath); before.equal(after) {
			c.mu.Lock()
			if c.gen == startGen {
				c.loaded, c.path, c.stat, c.val = true, pPath, after, val
			}
			c.mu.Unlock()
		}
	}
	return val, nil
}

func (a *App) invalidateProfileCache()               { a.profCache.invalidate() }
func (a *App) invalidateSettingsCache()              { a.settingsCache.invalidate(); invalidateUpdaterProxyCache() }
func (a *App) seedSettingsCache(st local.AppSettings) { a.settingsCache.seed("settings.json", st) }

func (a *App) loadProfileCache() (profileSnapshot, error) {
	return a.profCache.get("profiles.json", func() (profileSnapshot, error) {
		rows, err := local.Profiles()
		if err != nil {
			return profileSnapshot{}, err
		}
		byID := make(map[string]local.Profile, len(rows))
		for _, p := range rows {
			byID[p.ID] = p
		}
		return profileSnapshot{list: rows, byID: byID}, nil
	})
}

func (a *App) getCachedProfiles() ([]local.Profile, error) {
	c, err := a.loadProfileCache()
	if err != nil {
		return nil, err
	}
	return append([]local.Profile(nil), c.list...), nil
}

func (a *App) getCachedProfileByID(id string) (local.Profile, bool, error) {
	c, err := a.loadProfileCache()
	if err != nil {
		return local.Profile{}, false, err
	}
	p, ok := c.byID[id]
	return p, ok, nil
}

func (a *App) getCachedSettings() (local.AppSettings, error) {
	return a.settingsCache.get("settings.json", local.LoadSettings)
}

func jumpTargetKey(cfg remote.Config) string {
	port := cfg.Port
	if port == 0 {
		port = 22
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s:%d|%s|%s|%s|%s|%s:%d|%s",
		cfg.ProfileID, strings.ToLower(strings.TrimSpace(cfg.Host)), port,
		strings.TrimSpace(cfg.User), strings.ToLower(strings.TrimSpace(cfg.Auth)), cfg.KeyPath,
		strings.ToLower(strings.TrimSpace(cfg.Proxy.Type)), strings.ToLower(strings.TrimSpace(cfg.Proxy.Host)),
		cfg.Proxy.Port, cfg.Proxy.User)
	if cfg.Proxy.Password != "" {
		sum := sha256.Sum256([]byte(cfg.Proxy.Password))
		b.WriteByte('|')
		b.WriteString(hex.EncodeToString(sum[:8]))
	}
	if cfg.Jump != nil {
		b.WriteString("->")
		b.WriteString(jumpTargetKey(*cfg.Jump))
	}
	return b.String()
}

func (a *App) forEachRemoteSessionLocked(fn func(id string, e *liveSession, isGUI bool) bool) {
	for id, e := range a.live {
		if e != nil && e.session != nil && !e.session.IsClosed() && !fn(id, e, true) {
			return
		}
	}
	for id, e := range a.headless {
		if e != nil && e.session != nil && !e.session.IsClosed() && !fn(id, e, false) {
			return
		}
	}
}

func (a *App) isDeadJumpClient(c *ssh.Client) bool {
	if c == nil {
		return true
	}
	a.jumpMu.Lock()
	_, dead := a.deadJumpClients[c]
	a.jumpMu.Unlock()
	return dead
}

func (a *App) findLiveJumpClient(profileID string) *ssh.Client {
	if profileID == "" {
		return nil
	}
	jp, ok, err := a.getCachedProfileByID(profileID)
	if err != nil || !ok {
		return nil
	}
	var candidates []*ssh.Client
	a.mu.Lock()
	a.forEachRemoteSessionLocked(func(_ string, e *liveSession, _ bool) bool {
		if sameSessionTarget(jp, e.profile) {
			if c := e.session.Client(); c != nil {
				candidates = append(candidates, c)
			}
		}
		return true
	})
	a.mu.Unlock()
	for _, c := range candidates {
		if !a.isDeadJumpClient(c) {
			return c
		}
	}
	return nil
}

func (a *App) borrowPooledJumpLocked(e *pooledJump) {
	e.refCount++
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
}

func (a *App) closeJumpLocked(e *pooledJump) func() {
	if a.jumpPool[e.key] == e {
		delete(a.jumpPool, e.key)
	}
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
	if e.closed {
		return nil
	}
	e.closed = true
	return e.closeFn
}

func runClosers(fns ...func()) {
	for _, fn := range fns {
		if fn != nil {
			fn()
		}
	}
}

func (a *App) makeJumpRelease(e *pooledJump) func() {
	var once sync.Once
	return func() { once.Do(func() { a.releasePooledJump(e) }) }
}

func (a *App) releasePooledJump(e *pooledJump) {
	var toClose func()
	a.jumpMu.Lock()
	if e.refCount > 0 {
		e.refCount--
	}
	if e.refCount == 0 && !e.closed {
		if e.retired {
			toClose = a.closeJumpLocked(e)
		} else {
			timeout := a.jumpIdleTimeout
			if timeout <= 0 {
				timeout = defaultJumpIdleTimeout
			}
			if e.idleTimer != nil {
				e.idleTimer.Stop()
			}
			e.idleTimer = time.AfterFunc(timeout, func() { a.evictIdleJumpEntry(e) })
		}
	}
	a.jumpMu.Unlock()
	runClosers(toClose)
}

func (a *App) evictIdleJumpEntry(e *pooledJump) {
	var toClose func()
	a.jumpMu.Lock()
	if !e.closed && e.refCount == 0 {
		e.idleTimer = nil
		toClose = a.closeJumpLocked(e)
	}
	a.jumpMu.Unlock()
	runClosers(toClose)
}

func (a *App) evictJumpEntry(e *pooledJump) {
	a.jumpMu.Lock()
	toClose := a.closeJumpLocked(e)
	a.jumpMu.Unlock()
	runClosers(toClose)
}

func (a *App) evictDeadJumpClient(_ remote.Config, dead *ssh.Client) bool {
	if dead == nil {
		return false
	}
	var toClose func()
	found := false
	a.jumpMu.Lock()
	for _, e := range a.jumpPool {
		if e.client == dead {
			toClose = a.closeJumpLocked(e)
			found = true
			break
		}
	}
	if !found {
		if a.deadJumpClients == nil {
			a.deadJumpClients = make(map[*ssh.Client]struct{})
		}
		if len(a.deadJumpClients) >= 32 {
			clear(a.deadJumpClients)
		}
		a.deadJumpClients[dead] = struct{}{}
	}
	a.jumpMu.Unlock()
	runClosers(toClose)
	return true
}

func (a *App) retirePooledJumpsByProfile(profileID string) {
	var toClose []func()
	a.jumpMu.Lock()
	for k, e := range a.jumpPool {
		if e.containsProfile(profileID) {
			delete(a.jumpPool, k)
			e.retired = true
			if e.refCount == 0 {
				toClose = append(toClose, a.closeJumpLocked(e))
			} else if e.idleTimer != nil {
				e.idleTimer.Stop()
				e.idleTimer = nil
			}
		}
	}
	a.jumpMu.Unlock()
	runClosers(toClose...)
}

func (a *App) closeAllPooledJumps() {
	var toClose []func()
	a.jumpMu.Lock()
	a.jumpGen++
	for _, e := range a.jumpPool {
		e.retired = true
		toClose = append(toClose, a.closeJumpLocked(e))
	}
	clear(a.deadJumpClients)
	a.jumpMu.Unlock()
	runClosers(toClose...)
}

func (a *App) loadJumpCredential(jumpCfg *remote.Config) error {
	if jumpCfg.ProfileID == "" || (jumpCfg.Auth != "password" && jumpCfg.Auth != "key") || jumpCfg.Password != "" || jumpCfg.Passphrase != "" {
		return nil
	}
	jp, ok, err := a.getCachedProfileByID(jumpCfg.ProfileID)
	if err != nil || !ok {
		return err
	}
	sec, err := local.LoadSecret(jp)
	if err != nil {
		return fmt.Errorf("读取跳板机凭据失败：%w", err)
	}
	applyAuthSecret(jumpCfg, sec)
	return nil
}

func (a *App) dialNewPooledJump(ctx context.Context, key string, jumpCfg remote.Config, cb remote.Callbacks) (*pooledJump, error) {
	if err := a.loadJumpCredential(&jumpCfg); err != nil {
		return nil, err
	}
	jumpCfg.DialJump, jumpCfg.OnJumpDead = a.dialJumpClient, a.evictDeadJumpClient
	if jumpCfg.KeepAliveSec <= 0 {
		jumpCfg.KeepAliveSec = 30
	}
	lifeCtx, cancelLife := context.WithCancel(a.baseContext())
	client, rawClose, err := remote.DialClient(lifeCtx, ctx, jumpCfg, cb)
	if err != nil {
		cancelLife()
		return nil, err
	}
	return &pooledJump{
		key: key, profileID: jumpCfg.ProfileID, chainProfileIDs: collectJumpChainProfileIDs(jumpCfg),
		client: client,
		closeFn: func() {
			cancelLife()
			if rawClose != nil {
				rawClose()
			}
		},
	}, nil
}

func (a *App) dialJumpClient(ctx context.Context, jumpCfg remote.Config, cb remote.Callbacks) (*ssh.Client, bool, func(), error) {
	if liveClient := a.findLiveJumpClient(jumpCfg.ProfileID); liveClient != nil {
		return liveClient, false, nil, nil
	}
	key := jumpTargetKey(jumpCfg)
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, nil, err
		}
		a.jumpMu.Lock()
		if a.jumpPool == nil {
			a.jumpPool = make(map[string]*pooledJump)
		}
		if a.jumpDials == nil {
			a.jumpDials = make(map[string]*jumpDialAttempt)
		}
		if entry := a.jumpPool[key]; entry != nil && !entry.closed && !entry.retired {
			a.borrowPooledJumpLocked(entry)
			a.jumpMu.Unlock()
			return entry.client, false, a.makeJumpRelease(entry), nil
		}
		if inflight := a.jumpDials[key]; inflight != nil {
			a.jumpMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, false, nil, ctx.Err()
			case <-inflight.done:
			}
			if inflight.retry {
				continue
			}
			if inflight.err != nil {
				return nil, false, nil, inflight.err
			}
			a.jumpMu.Lock()
			if entry := inflight.entry; entry != nil && !entry.closed && !entry.retired && a.jumpPool[key] == entry {
				a.borrowPooledJumpLocked(entry)
				a.jumpMu.Unlock()
				return entry.client, false, a.makeJumpRelease(entry), nil
			}
			a.jumpMu.Unlock()
			continue
		}
		startGen := a.jumpGen
		attempt := &jumpDialAttempt{done: make(chan struct{})}
		a.jumpDials[key] = attempt
		a.jumpMu.Unlock()

		entry, dialErr := a.dialNewPooledJump(ctx, key, jumpCfg, cb)
		attempt.entry, attempt.err = entry, dialErr
		attempt.retry = dialErr != nil && ctx.Err() != nil

		a.jumpMu.Lock()
		delete(a.jumpDials, key)
		var release func()
		if dialErr == nil && entry != nil {
			a.borrowPooledJumpLocked(entry)
			if a.jumpGen == startGen {
				a.jumpPool[key] = entry
			} else {
				entry.retired = true
			}
			release = a.makeJumpRelease(entry)
		}
		close(attempt.done)
		a.jumpMu.Unlock()

		if dialErr != nil {
			return nil, false, nil, dialErr
		}
		go func(e *pooledJump) { _ = e.client.Wait(); a.evictJumpEntry(e) }(entry)
		return entry.client, false, release, nil
	}
}

func (a *App) findSavedProfile(target string) (*local.Profile, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, errors.New("未指定目标主机")
	}
	profs, err := a.getCachedProfiles()
	if err != nil {
		return nil, err
	}
	return matchSavedProfile(profs, target)
}

func matchSavedProfile(profs []local.Profile, target string) (*local.Profile, error) {
	var match *local.Profile
	ambiguous := false
	for i := range profs {
		p := &profs[i]
		if p.ID == target {
			return p, nil
		}
		if strings.EqualFold(p.Name, target) || strings.EqualFold(p.Host, target) {
			ambiguous = match != nil
			match = p
		}
	}
	if ambiguous {
		return nil, errors.New("多个连接资料匹配这个目标，请使用已保存的主机 ID")
	}
	if match != nil {
		return match, nil
	}
	return nil, fmt.Errorf("未找到匹配的已保存主机：%s", target)
}

func sameSessionTarget(p, q local.Profile) bool {
	return p.ID != "" && p.ID == q.ID && strings.EqualFold(p.Host, q.Host) && p.Port == q.Port &&
		p.User == q.User && p.Auth == q.Auth && p.KeyPath == q.KeyPath && p.JumpHostID == q.JumpHostID &&
		p.ProxyType == q.ProxyType && p.ProxyHost == q.ProxyHost && p.ProxyPort == q.ProxyPort &&
		p.ProxyUser == q.ProxyUser && p.HasProxyPassword == q.HasProxyPassword &&
		p.ForwardAgent == q.ForwardAgent && p.AgentAccess == q.AgentAccess &&
		p.StartupCommand == q.StartupCommand
}

func (a *App) findExistingSessionForProfile(p local.Profile) (sid string, entry *liveSession, isGUI bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forEachRemoteSessionLocked(func(id string, e *liveSession, gui bool) bool {
		if sameSessionTarget(p, e.profile) {
			sid, entry, isGUI = id, e, gui
			return false
		}
		return true
	})
	return
}

func (a *App) connectHeadlessProfile(ctx context.Context, p local.Profile) (string, *liveSession, error) {
	return a.connectHeadlessOnce(ctx, p, a.dialHeadlessProfile)
}

func (a *App) dialHeadlessProfile(ctx context.Context, p local.Profile) (string, *liveSession, error) {
	var secret string
	if p.ID != "" && (p.Auth == "password" || p.Auth == "key") {
		var err error
		if secret, err = local.LoadSecret(p); err != nil {
			return "", nil, fmt.Errorf("读取已保存的凭据失败：%w", err)
		}
	}
	cfg, err := a.buildRemoteConfig(p, secret, 0, 0, true)
	if err != nil {
		return "", nil, err
	}
	cfg.StartupCommand = ""

	var b [6]byte
	_, _ = rand.Read(b[:])
	sid := "mcp-" + hex.EncodeToString(b[:])

	sessCtx, cancel := context.WithCancel(a.baseContext())
	if err := ctx.Err(); err != nil {
		cancel()
		return "", nil, err
	}
	stopRequestCancel := context.AfterFunc(ctx, cancel)
	defer stopRequestCancel()

	cb := a.sshAuthCallbacks(sessCtx, sid, p.Host, true)
	cb.End = func(error) {
		cancel()
		a.mu.Lock()
		delete(a.headless, sid)
		a.clearSessionApprovalsLocked(sid)
		a.mu.Unlock()
	}
	s, err := remote.ConnectHeadless(sessCtx, cfg, cb)
	if err != nil {
		cancel()
		return "", nil, err
	}
	entry := &liveSession{cancel: cancel, session: s, profile: p}
	a.mu.Lock()
	if !stopRequestCancel() || ctx.Err() != nil || sessCtx.Err() != nil {
		a.mu.Unlock()
		cancel()
		s.Close()
		return "", nil, context.Canceled
	}
	a.headless[sid] = entry
	a.mu.Unlock()
	return sid, entry, nil
}

func (a *App) connectVisibleProfile(ctx context.Context, p local.Profile) (string, *liveSession, error) {
	a.showMainWindow()
	if a.ctx == nil {
		return "", nil, errors.New("前台窗口尚未就绪")
	}
	waitCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	sid, entry, err := a.waitVisibleConnect(waitCtx, p, func() { runtime.EventsEmit(a.ctx, "agent:connect_profile", p.ID, true) })
	if errors.Is(err, context.DeadlineExceeded) {
		return "", nil, fmt.Errorf("等待前台打开「%s」超时：%w", p.Name, err)
	}
	if err == nil {
		runtime.EventsEmit(a.ctx, "agent:focus_session", sid)
	}
	return sid, entry, err
}

func (a *App) resolveSessionByIDOrSingle(requestedID string) (string, *liveSession, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if requestedID = strings.TrimSpace(requestedID); requestedID != "" {
		if e := a.live[requestedID]; e != nil && e.session != nil && !e.session.IsClosed() {
			return requestedID, e, true, nil
		}
		if e := a.headless[requestedID]; e != nil && e.session != nil && !e.session.IsClosed() {
			return requestedID, e, false, nil
		}
		return "", nil, false, fmt.Errorf("未找到活动的 SSH 会话：%s", requestedID)
	}
	var chosenID string
	var chosen *liveSession
	chosenGUI, count := false, 0
	a.forEachRemoteSessionLocked(func(id string, e *liveSession, gui bool) bool {
		chosenID, chosen, chosenGUI = id, e, gui
		count++
		return true
	})
	if count == 0 {
		return "", nil, false, errors.New("当前没有已连接的 SSH 会话，请传入 host 参数（将自动连接）或先调用 shell_connect")
	}
	if count > 1 {
		return "", nil, false, errors.New("当前存在多个活动会话，请传入 sessionId 或 host 参数指定目标主机")
	}
	return chosenID, chosen, chosenGUI, nil
}

func (a *App) resolveOrConnectSession(ctx context.Context, reqSessionID, reqHost string, cfg local.AgentConfig, requirePTY bool) (string, *liveSession, bool, error) {
	reqSessionID, reqHost = strings.TrimSpace(reqSessionID), strings.TrimSpace(reqHost)
	visible := cfg.ExecMode == "visible" || requirePTY

	if reqSessionID != "" {
		if sid, entry, isGUI, err := a.resolveSessionByIDOrSingle(reqSessionID); err == nil {
			return a.useLiveAgentSession(ctx, sid, entry, isGUI, visible)
		} else if reqHost == "" {
			reqHost = reqSessionID
		} else {
			return "", nil, false, err
		}
	}
	if reqHost != "" {
		prof, err := a.findSavedProfile(reqHost)
		if err != nil {
			return "", nil, false, err
		}
		if prof.AgentAccess == "deny" {
			return "", nil, false, errors.New("该主机已禁止 Agent 访问")
		}
		if sid, entry, isGUI := a.findExistingSessionForProfile(*prof); entry != nil {
			if visible && isGUI && a.ctx != nil {
				a.showMainWindow()
				runtime.EventsEmit(a.ctx, "agent:focus_session", sid)
				return sid, entry, true, nil
			}
			if !visible {
				return sid, entry, isGUI, nil
			}
		}
		if visible {
			sid, entry, err := a.connectVisibleProfile(ctx, *prof)
			return sid, entry, true, err
		}
		sid, entry, err := a.connectHeadlessProfile(ctx, *prof)
		return sid, entry, false, err
	}
	sid, entry, isGUI, err := a.resolveSessionByIDOrSingle("")
	if err != nil {
		return "", nil, false, err
	}
	return a.useLiveAgentSession(ctx, sid, entry, isGUI, visible)
}

func (a *App) useLiveAgentSession(ctx context.Context, sid string, entry *liveSession, isGUI, visible bool) (string, *liveSession, bool, error) {
	p := entry.profile
	if p.AgentAccess == "deny" {
		return "", nil, false, errors.New("该主机已禁止 Agent 访问")
	}
	if p.ID != "" {
		current, ok, err := a.getCachedProfileByID(p.ID)
		if err != nil {
			return "", nil, false, err
		}
		if !ok || !sameSessionTarget(p, current) {
			return "", nil, false, errors.New("主机资料或 Agent 权限已更改，请使用最新资料重新连接")
		}
	}
	if visible && !isGUI {
		if p.ID == "" {
			return "", nil, false, errors.New("后台会话缺少前台连接所需的主机资料")
		}
		guiID, gui, err := a.connectVisibleProfile(ctx, p)
		return guiID, gui, true, err
	}
	if visible && isGUI && a.ctx != nil {
		a.showMainWindow()
		runtime.EventsEmit(a.ctx, "agent:focus_session", sid)
	}
	return sid, entry, isGUI, nil
}

// --- Tool Argument & Outcome Helpers ---

func strArg(args map[string]any, key string) string {
	if s, ok := args[key].(string); ok {
		return s
	}
	return ""
}

func intArg(args map[string]any, key string, def int) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

func boolArg(args map[string]any, key string, def bool) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return def
}

func mustJSONText(v any) string { b, _ := json.Marshal(v); return string(b) }
func elapsedMs(start time.Time) *int64 {
	ms := time.Since(start).Milliseconds()
	return &ms
}
func defaultAccess(s string) string {
	if s == "" {
		return "inherit"
	}
	return s
}

func okOutcome(text, risk, dec string, redacted int) agentbridge.ToolCallOutcome {
	return agentbridge.ToolCallOutcome{Text: text, Risk: risk, Decision: dec, RedactedCount: redacted}
}
func jsonOutcome(v any, risk, dec string) agentbridge.ToolCallOutcome {
	return agentbridge.ToolCallOutcome{Text: mustJSONText(v), Risk: risk, Decision: dec}
}
func errOutcome(msg, risk, dec string) agentbridge.ToolCallOutcome {
	return agentbridge.ToolCallOutcome{Text: msg, IsError: true, Risk: risk, Decision: dec}
}
func denyOutcome(msg, risk string) agentbridge.ToolCallOutcome {
	return agentbridge.ToolCallOutcome{Text: msg, IsError: true, Risk: risk, Decision: "policy-deny"}
}

type ptyExecer interface {
	ExecInPTY(ctx context.Context, command string, maxBytes int64, onChunk func(preview string)) (termbuf.PTYExecResult, error)
	RecentOutput(maxLines int) string
	Write(data []byte) error
}

func (a *App) resolveToolSession(ctx context.Context, args map[string]any, cfg local.AgentConfig, audit *security.AuditEntry, allowLocal, requirePTY bool) (sid string, entry *liveSession, isGUI, isLocal bool, err error) {
	reqSID, reqHost := strings.TrimSpace(strArg(args, "sessionId")), strings.TrimSpace(strArg(args, "host"))
	if allowLocal && reqHost == "" {
		if localEntry, ok := a.lookupLocalSession(reqSID); ok {
			audit.SessionID, audit.Host = reqSID, localEntry.profile.Name
			return reqSID, localEntry, true, true, nil
		}
	}
	sessionStart := time.Now()
	sid, entry, isGUI, err = a.resolveOrConnectSession(ctx, reqSID, reqHost, cfg, requirePTY)
	if audit.Phases != nil {
		audit.Phases.SessionMs = elapsedMs(sessionStart)
	}
	if err == nil {
		audit.SessionID, audit.Host = sid, entry.profile.Name
	}
	return sid, entry, isGUI, false, err
}

func (a *App) authorizeEval(ctx context.Context, source, clientName, host, sid, toolName, summary, denyPrefix, rejectMsg, cacheKey string, eval security.Evaluation, phases *security.AuditPhases) (string, *agentbridge.ToolCallOutcome) {
	if eval.Decision == security.DecisionDeny {
		out := denyOutcome(denyPrefix+eval.Reason, eval.Risk)
		return "policy-deny", &out
	}
	if eval.Decision != security.DecisionAsk {
		return "auto-allow", nil
	}
	t0 := time.Now()
	d, ok := a.requestApproval(ctx, source, clientName, host, sid, toolName, summary, eval, cacheKey)
	if phases != nil {
		phases.ApprovalMs = elapsedMs(t0)
	}
	if !ok {
		out := errOutcome(rejectMsg, eval.Risk, d)
		return d, &out
	}
	return d, nil
}

func (a *App) authorizeShellCommand(
	ctx context.Context, source, clientName, toolName, sid, cacheKind string,
	profile local.Profile, cmd, sigInput, denyMsg string, policy security.PolicyConfig, phases *security.AuditPhases,
) (security.Evaluation, string, *agentbridge.ToolCallOutcome) {
	eval := security.EvaluateCommand(cmd, policy, profile.AgentAccess)
	sig := sessionApprovalCacheKey(sid, cacheKind, source, clientName, sigInput, eval)
	dec, blocked := a.authorizeEval(ctx, source, clientName, profile.Name, sid, toolName, cmd, "策略已拦截：", denyMsg, sig, eval, phases)
	return eval, dec, blocked
}

func (a *App) authorizeSFTPFile(
	ctx context.Context, source, clientName, toolName, sid string, entry *liveSession,
	rawPath string, write bool, cfg local.AgentConfig, summary func(string) string, denyPrefix, rejectMsg string,
) (canonical string, eval security.Evaluation, decLabel string, blocked *agentbridge.ToolCallOutcome) {
	var pathErr error
	eval, canonical, pathErr = evaluateRemoteSFTPPath(rawPath, write, cfg.Policy, entry.profile.AgentAccess, entry.session.RealPath)
	if pathErr != nil {
		out := errOutcome(pathErr.Error(), "", "")
		return "", eval, "", &out
	}
	if eval.Decision == security.DecisionDeny {
		out := denyOutcome(denyPrefix+eval.Reason, eval.Risk)
		return "", eval, "policy-deny", &out
	}
	decLabel = "auto-allow"
	if eval.Decision == security.DecisionAsk {
		decLabel, blocked = a.authorizeEval(ctx, source, clientName, entry.profile.Name, sid, toolName, summary(canonical), denyPrefix, rejectMsg, sftpApprovalCacheKey(sid, canonical, write), eval, nil)
		if blocked != nil {
			return "", eval, decLabel, blocked
		}
		if err := recheckRemoteSFTPPath(rawPath, canonical, write, cfg.Policy, entry.profile.AgentAccess, entry.session.RealPath); err != nil {
			out := errOutcome(err.Error(), eval.Risk, "path-rejected")
			return "", eval, "path-rejected", &out
		}
	}
	return canonical, eval, decLabel, nil
}

func (a *App) CallTool(ctx context.Context, source, clientName, toolName string, args map[string]any) agentbridge.ToolCallOutcome {
	t0 := time.Now()
	cfg := a.getCachedAgentConfig()
	audit := security.AuditEntry{Source: source, ClientName: clientName, Tool: toolName, Risk: "safe", Decision: "auto-allow"}
	finish := func(out agentbridge.ToolCallOutcome) agentbridge.ToolCallOutcome {
		audit.DurationMs, audit.OK, audit.RedactedCount = time.Since(t0).Milliseconds(), !out.IsError, out.RedactedCount
		if out.IsError {
			audit.Error = out.Text
		}
		if out.Risk != "" {
			audit.Risk = out.Risk
		}
		if out.Decision != "" {
			audit.Decision = out.Decision
		}
		go func(entry security.AuditEntry) { _ = security.AppendAudit(entry) }(audit)
		return out
	}

	switch toolName {
	case "shell_list_hosts":
		audit.Summary = "list saved hosts"
		profs, err := a.getCachedProfiles()
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		activeByProfile := make(map[string]string)
		a.mu.Lock()
		a.forEachRemoteSessionLocked(func(id string, e *liveSession, isGUI bool) bool {
			if e.profile.ID != "" && (isGUI || activeByProfile[e.profile.ID] == "") {
				activeByProfile[e.profile.ID] = id
			}
			return true
		})
		a.mu.Unlock()
		type safeHost struct {
			ID              string   `json:"id"`
			Name            string   `json:"name"`
			Group           string   `json:"group,omitempty"`
			Host            string   `json:"host"`
			Port            int      `json:"port"`
			User            string   `json:"user"`
			Tags            []string `json:"tags,omitempty"`
			AgentAccess     string   `json:"agentAccess"`
			ActiveSessionID string   `json:"activeSessionId,omitempty"`
		}
		var list []safeHost
		for _, p := range profs {
			if p.AgentAccess == "deny" {
				continue
			}
			list = append(list, safeHost{
				ID: p.ID, Name: p.Name, Group: p.Group, Host: p.Host, Port: p.Port, User: p.User,
				Tags: p.Tags, AgentAccess: defaultAccess(p.AgentAccess), ActiveSessionID: activeByProfile[p.ID],
			})
		}
		red := security.Redact(mustJSONText(list), cfg.Redaction)
		return finish(okOutcome(red.Text, "", "", red.Count))

	case "shell_list_sessions":
		audit.Summary = "list active sessions"
		type sessInfo struct {
			SessionID   string `json:"sessionId"`
			Name        string `json:"name"`
			Host        string `json:"host"`
			Port        int    `json:"port"`
			User        string `json:"user"`
			Mode        string `json:"mode"`
			LatencyMs   int64  `json:"latencyMs"`
			AgentAccess string `json:"agentAccess"`
		}
		a.mu.Lock()
		list := make([]sessInfo, 0, len(a.live)+len(a.headless))
		appendMap := func(m map[string]*liveSession, mode string) {
			for id, e := range m {
				if e == nil || e.session == nil || e.profile.AgentAccess == "deny" {
					continue
				}
				list = append(list, sessInfo{
					SessionID: id, Name: e.profile.Name, Host: e.profile.Host, Port: e.profile.Port,
					User: e.profile.User, Mode: mode, LatencyMs: e.session.LatencyMs(),
					AgentAccess: defaultAccess(e.profile.AgentAccess),
				})
			}
		}
		appendMap(a.live, "visible")
		appendMap(a.headless, "silent")
		a.mu.Unlock()
		return finish(jsonOutcome(list, "", ""))

	case "shell_connect":
		audit.Phases = &security.AuditPhases{}
		target := strings.TrimSpace(strArg(args, "host"))
		audit.Summary = "connect " + target
		matched, err := a.findSavedProfile(target)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		audit.Host = matched.Name
		eval := security.EvaluateMutatingTool("打开主机 "+matched.Name+" 的 SSH 会话", cfg.Policy, matched.AgentAccess)
		decLabel, blocked := a.authorizeEval(ctx, source, clientName, matched.Name, "", toolName,
			"连接主机 "+matched.User+"@"+matched.Host, "", "用户已拒绝连接请求", "", eval, audit.Phases)
		if blocked != nil {
			return finish(*blocked)
		}
		sessionStart := time.Now()
		existingID, existingEntry, existingGUI := a.findExistingSessionForProfile(*matched)
		mode := cfg.ExecMode
		if mode == "" {
			mode = "silent"
		}
		var (
			sid     string
			entry   *liveSession
			connErr error
			reused  bool
		)
		if existingEntry != nil && (mode != "visible" || existingGUI) {
			sid, entry, reused = existingID, existingEntry, true
			if mode == "visible" && a.ctx != nil {
				a.showMainWindow()
				runtime.EventsEmit(a.ctx, "agent:focus_session", sid)
			}
		} else if mode == "visible" {
			sid, entry, connErr = a.connectVisibleProfile(ctx, *matched)
		} else {
			sid, entry, connErr = a.connectHeadlessProfile(ctx, *matched)
		}
		audit.Phases.SessionMs = elapsedMs(sessionStart)
		if connErr != nil {
			return finish(errOutcome(connErr.Error(), eval.Risk, decLabel))
		}
		if entry != nil && entry.session != nil {
			go entry.session.WarmExecWorker()
		}
		audit.SessionID = sid
		return finish(jsonOutcome(map[string]any{
			"sessionId": sid, "name": matched.Name, "host": matched.Host, "port": matched.Port,
			"user": matched.User, "mode": mode, "reused": reused || existingID == sid,
		}, eval.Risk, decLabel))

	case "shell_exec":
		audit.Phases = &security.AuditPhases{}
		cmd := strings.TrimSpace(strArg(args, "command"))
		audit.Summary = cmd
		if cmd == "" {
			return finish(denyOutcome("策略已拦截：命令为空", "safe"))
		}
		sid, entry, isGUI, isLoc, err := a.resolveToolSession(ctx, args, cfg, &audit, true, false)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		eval, decLabel, blocked := a.authorizeShellCommand(ctx, source, clientName, toolName, sid, "exec", entry.profile, cmd, cmd, "用户已拒绝执行命令："+cmd, cfg.Policy, audit.Phases)
		if blocked != nil {
			return finish(*blocked)
		}
		timeoutSec := intArg(args, "timeoutSec", 45)
		if timeoutSec < 3 || timeoutSec > 120 {
			timeoutSec = 45
		}
		execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		defer cancel()
		remoteStart := time.Now()

		var (
			res          remote.ExecResult
			interactive  bool
			stillRunning bool
			execErr      error
			canMirror    bool
		)
		var pty ptyExecer
		var busyErr error
		if isLoc && cfg.ExecMode == "visible" {
			pty, busyErr = entry.localPTY, localpty.ErrPTYBusy
		} else if !isLoc && isGUI && cfg.ExecMode == "visible" && entry.session != nil {
			pty, busyErr = entry.session, remote.ErrPTYBusy
		}
		usedPTY := false
		if pty != nil {
			ptyRes, ptyErr := pty.ExecInPTY(execCtx, cmd, 256<<10, nil)
			if ptyErr == nil {
				res = remote.ExecResult{Stdout: ptyRes.Output, ExitCode: ptyRes.ExitCode, DurationMs: ptyRes.DurationMs}
				interactive, stillRunning, usedPTY = true, ptyRes.StillRunning, true
			} else if !errors.Is(ptyErr, busyErr) {
				execErr, usedPTY = ptyErr, true
				res = remote.ExecResult{Stdout: ptyRes.Output, ExitCode: ptyRes.ExitCode, DurationMs: ptyRes.DurationMs}
			}
		}
		if !usedPTY {
			if isLoc {
				res.Stdout, res.Stderr, res.ExitCode, res.DurationMs, execErr = local.RunLocalShellCommand(
					execCtx, entry.localShell.Command, entry.localShell.ID, entry.localShell.Args, entry.localCwd, cmd,
				)
			} else {
				label := agentMirrorLabel(source, clientName, cfg.ExecMode, isGUI)
				canMirror = label != "" && entry.session != nil && entry.session.IsPromptIdle()
				if canMirror {
					a.mirrorToTerminal(sid, entry, mirrorCommandLine(label, cmd, cfg.Redaction))
				}
				res, execErr = entry.session.ExecDetailed(execCtx, cmd, 256<<10)
			}
		}
		audit.Phases.RemoteMs = elapsedMs(remoteStart)
		rOut, rErr := security.Redact(res.Stdout, cfg.Redaction), security.Redact(res.Stderr, cfg.Redaction)
		totalRedacted := rOut.Count + rErr.Count
		if canMirror {
			dur := res.DurationMs
			if execErr != nil && dur == 0 && audit.Phases.RemoteMs != nil {
				dur = *audit.Phases.RemoteMs
			}
			a.mirrorToTerminal(sid, entry, mirrorCommandResult(rOut.Text, rErr.Text, res.ExitCode, dur, execErr, cfg.Redaction))
		}
		if execErr != nil && res.ExitCode < 0 && !stillRunning {
			out := errOutcome(execErr.Error(), eval.Risk, decLabel)
			out.RedactedCount = totalRedacted
			return finish(out)
		}
		payload := map[string]any{
			"sessionId": sid, "interactive": interactive, "exitCode": res.ExitCode, "durationMs": res.DurationMs,
			"stdout": rOut.Text, "stderr": rErr.Text, "redactedCount": totalRedacted,
		}
		if stillRunning {
			payload["stillRunning"] = true
			payload["note"] = "命令仍在交互终端中运行或等待用户键入确认/密码，请提示用户在左侧终端查看并交互。"
		}
		return finish(okOutcome(mustJSONText(payload), eval.Risk, decLabel, totalRedacted))

	case "shell_read_terminal":
		lines := intArg(args, "lines", 80)
		audit.Summary = fmt.Sprintf("read last %d terminal lines", lines)
		_, entry, _, isLoc, err := a.resolveToolSession(ctx, args, cfg, &audit, true, false)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		if entry.profile.AgentAccess == "deny" {
			return finish(denyOutcome("该主机已禁止 Agent 访问", "danger"))
		}
		var pty ptyExecer = entry.session
		if isLoc {
			pty = entry.localPTY
		}
		red := security.Redact(pty.RecentOutput(lines), cfg.Redaction)
		return finish(okOutcome(red.Text, "", "", red.Count))

	case "shell_send_terminal":
		cmd, enter := strArg(args, "command"), boolArg(args, "enter", true)
		audit.Summary = "pty: " + strings.TrimSpace(cmd)
		sid, entry, _, isLoc, err := a.resolveToolSession(ctx, args, cfg, &audit, true, true)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		payload := cmd
		if enter {
			if isLoc {
				payload = strings.TrimRight(payload, "\r\n") + "\r"
			} else if !strings.HasSuffix(payload, "\n") {
				payload += "\n"
			}
		}
		eval, decLabel, blocked := a.authorizeShellCommand(ctx, source, clientName, toolName, sid, "pty", entry.profile, cmd, payload, "用户已拒绝发送到终端", cfg.Policy, nil)
		if blocked != nil {
			return finish(*blocked)
		}
		var pty ptyExecer = entry.session
		msg := "已将命令发送到交互终端。"
		if isLoc {
			pty, msg = entry.localPTY, "已将命令发送到本机交互终端。"
		}
		if err := pty.Write([]byte(payload)); err != nil {
			return finish(errOutcome(err.Error(), eval.Risk, decLabel))
		}
		return finish(okOutcome(msg, eval.Risk, decLabel, 0))

	case "shell_sftp_list":
		dir := strings.TrimSpace(strArg(args, "path"))
		if dir == "" {
			dir = "."
		}
		audit.Summary = "sftp ls " + dir
		_, entry, _, _, err := a.resolveToolSession(ctx, args, cfg, &audit, false, false)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		eval, canonicalDir, pathErr := evaluateRemoteSFTPPath(dir, false, cfg.Policy, entry.profile.AgentAccess, entry.session.RealPath)
		if pathErr != nil {
			return finish(errOutcome(pathErr.Error(), "", ""))
		}
		if eval.Decision == security.DecisionDeny {
			return finish(denyOutcome(eval.Reason, eval.Risk))
		}
		items, err := entry.session.ListCanonical(ctx, canonicalDir)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		return finish(jsonOutcome(items, "", ""))

	case "shell_sftp_read":
		p := strings.TrimSpace(strArg(args, "path"))
		audit.Summary = "sftp read " + p
		if p == "" {
			return finish(errOutcome("请输入远端文件路径", "", ""))
		}
		sid, entry, _, _, err := a.resolveToolSession(ctx, args, cfg, &audit, false, false)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		canonical, _, decLabel, blocked := a.authorizeSFTPFile(ctx, source, clientName, toolName, sid, entry, p, false, cfg,
			func(c string) string { return "读取文件 " + c }, "敏感路径已拦截：", "用户已拒绝读取文件")
		if blocked != nil {
			return finish(*blocked)
		}
		text, err := entry.session.ReadText(canonical)
		if err != nil {
			return finish(errOutcome(err.Error(), "", decLabel))
		}
		red := security.Redact(text, cfg.Redaction)
		return finish(okOutcome(red.Text, "", decLabel, red.Count))

	case "shell_sftp_write":
		p, content := strings.TrimSpace(strArg(args, "path")), strArg(args, "content")
		audit.Summary = fmt.Sprintf("sftp write %s (%d bytes)", p, len(content))
		if p == "" {
			return finish(errOutcome("请输入远端文件路径", "", ""))
		}
		sid, entry, _, _, err := a.resolveToolSession(ctx, args, cfg, &audit, false, false)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		canonical, eval, decLabel, blocked := a.authorizeSFTPFile(ctx, source, clientName, toolName, sid, entry, p, true, cfg,
			func(c string) string { return fmt.Sprintf("写入远端文件 %s (%d 字节)", c, len(content)) }, "", "用户已拒绝写入远端文件")
		if blocked != nil {
			return finish(*blocked)
		}
		if err := entry.session.WriteText(canonical, content); err != nil {
			return finish(errOutcome(err.Error(), eval.Risk, decLabel))
		}
		return finish(okOutcome("已原子写入远端文件："+canonical, eval.Risk, decLabel, 0))

	case "shell_server_stats":
		audit.Summary = "server telemetry stats"
		_, entry, _, _, err := a.resolveToolSession(ctx, args, cfg, &audit, false, false)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		if entry.profile.AgentAccess == "deny" {
			return finish(denyOutcome("该主机已禁止 Agent 访问", "danger"))
		}
		stats, err := entry.session.FetchStats(ctx)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		return finish(jsonOutcome(stats, "", ""))

	case "shell_tunnels":
		action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
		if action == "" {
			action = "list"
		}
		audit.Summary = "tunnels " + action
		sid, entry, _, _, err := a.resolveToolSession(ctx, args, cfg, &audit, false, false)
		if err != nil {
			return finish(errOutcome(err.Error(), "", ""))
		}
		if entry.profile.AgentAccess == "deny" {
			return finish(denyOutcome("该主机已禁止 Agent 访问", "danger"))
		}
		if action == "list" {
			return finish(jsonOutcome(entry.session.ListTunnels(), "", ""))
		}
		eval := security.EvaluateMutatingTool("端口转发操作 ("+action+")", cfg.Policy, entry.profile.AgentAccess)
		decLabel, blocked := a.authorizeEval(ctx, source, clientName, entry.profile.Name, sid, toolName,
			fmt.Sprintf("端口转发 %s (%s :%d)", action, strArg(args, "mode"), intArg(args, "bindPort", 0)),
			"", "用户已拒绝端口转发操作", "", eval, nil)
		if blocked != nil {
			return finish(*blocked)
		}
		if action == "stop" {
			entry.session.StopTunnel(strArg(args, "tunnelId"))
			return finish(okOutcome("已停止端口转发", eval.Risk, decLabel, 0))
		}
		tid := strArg(args, "tunnelId")
		if tid == "" {
			var b [6]byte
			_, _ = rand.Read(b[:])
			tid = "mcp-" + hex.EncodeToString(b[:])
		}
		st, err := entry.session.StartTunnel(remote.TunnelSpec{
			ID: tid, Name: strArg(args, "name"), Mode: strArg(args, "mode"),
			BindHost: strArg(args, "bindHost"), BindPort: intArg(args, "bindPort", 0),
			TargetHost: strArg(args, "targetHost"), TargetPort: intArg(args, "targetPort", 0),
		})
		if err != nil {
			return finish(errOutcome(err.Error(), eval.Risk, decLabel))
		}
		return finish(jsonOutcome(st, eval.Risk, decLabel))

	default:
		return finish(errOutcome("未知工具："+toolName, "", ""))
	}
}

func (a *App) lookupLocalSession(sessionID string) (*liveSession, bool) {
	if sessionID = strings.TrimSpace(sessionID); sessionID == "" {
		return nil, false
	}
	a.mu.Lock()
	e := a.live[sessionID]
	a.mu.Unlock()
	if e != nil && e.isLocal && e.localPTY != nil {
		return e, true
	}
	return nil, false
}
