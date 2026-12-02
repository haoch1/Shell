package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
		a.agentCfg = cfg
		a.agentCfgLoaded = true
	}
	return a.agentCfg
}

func (a *App) setCachedAgentConfig(cfg local.AgentConfig) {
	a.agentCfgMu.Lock()
	a.agentCfg = cfg
	a.agentCfgLoaded = true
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
	if err != nil {
		local.ClearBridgeRuntime()
		return
	}
	if err := local.WriteBridgeRuntime(port, pipeID); err != nil {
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
		Enabled:   cfg.Enabled,
		Running:   running,
		Port:      port,
		ExecMode:  cfg.ExecMode,
		Token:     token,
		ExePath:   exePath,
		Policy:    cfg.Policy,
		Redaction: cfg.Redaction,
	}
}

func (a *App) SetAgentPermissionMode(mode string) (AgentStatusView, error) {
	a.agentLifecycleMu.Lock()
	defer a.agentLifecycleMu.Unlock()
	if a.agentStopped {
		return AgentStatusView{}, errors.New("Shell 正在退出")
	}
	cfg, err := local.SetAgentPermissionMode(security.PermissionMode(mode))
	if err != nil {
		return AgentStatusView{}, err
	}
	a.setCachedAgentConfig(cfg)
	return a.agentStatusView(cfg, ""), nil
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

func (a *App) AuditLogs(limit int) ([]security.AuditEntry, error) {
	return security.ListAudit(limit)
}

func (a *App) ClearAuditLogs() error {
	return security.ClearAudit()
}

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
	hosts := make([]local.ImportedHost, 0, len(entries))
	for _, e := range entries {
		auth := "agent"
		if e.IdentityFile != "" {
			auth = "key"
		}
		hosts = append(hosts, local.ImportedHost{
			Name:         e.Alias,
			Host:         e.HostName,
			Port:         e.Port,
			User:         e.User,
			Auth:         auth,
			KeyPath:      e.IdentityFile,
			ProxyJump:    e.ProxyJump,
			ForwardAgent: e.ForwardAgent,
			KeepAliveSec: e.KeepAliveSec,
			Tunnels:      e.Tunnels,
			SourceFormat: "OpenSSH",
			AlreadySaved: e.AlreadySaved,
		})
	}
	return local.ImportPreviewResult{
		DetectedFormat: "本机 OpenSSH (~/.ssh/config)",
		Hosts:          hosts,
	}, nil
}

func (a *App) CommitImportedHosts(entries []local.ImportedHost, overrideGroup string) ([]ProfileView, error) {
	saved, err := local.ImportParsedHosts(entries, overrideGroup)
	if err != nil {
		return nil, err
	}
	a.invalidateProfileCache()
	out := make([]ProfileView, 0, len(saved))
	for _, p := range saved {
		if v, err := view(p); err == nil {
			out = append(out, v)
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

// Remember only the exact command and caller. For a PTY, command is the bytes
// sent to the terminal, including the Enter keystroke when requested.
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

func splitRawRemoteParent(rawPath string) (dir string, base string, ok bool) {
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
		dir = "."
		base = rawPath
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

// evaluateRemoteSFTPPath evaluates both the raw path and its canonical remote path (resolved via
// SFTP RealPath) against DeniedPaths so relative paths (.ssh/id_rsa) and symlink escapes
// (/tmp/x -> /etc/shadow, /tmp/linkdir/authorized_keys) are strictly blocked before approval/IO.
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

	// Resolve parent directory without lexically collapsing ".." before remote symlinks.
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
	// If the target already exists as a symlink, also evaluate its resolved target so policy denies before prompting.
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
	a.mu.Lock()
	ch := a.approvals[id]
	a.mu.Unlock()
	if ch != nil {
		select {
		case ch <- decision:
		default:
		}
	}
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
	var b [8]byte
	_, _ = rand.Read(b[:])
	reqID := hex.EncodeToString(b[:])

	ch := make(chan string, 1)
	a.mu.Lock()
	a.approvals[reqID] = ch
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.approvals[reqID] == ch {
			delete(a.approvals, reqID)
		}
		a.mu.Unlock()
	}()

	// Bring window forward if user approval is required so the prompt isn't missed in tray.
	a.ShowMainWindow()
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "agent:approval", map[string]any{
			"id":                 reqID,
			"source":             source,
			"clientName":         clientName,
			"host":               host,
			"sessionId":          sessionID,
			"tool":               tool,
			"summary":            summary,
			"risk":               eval.Risk,
			"reason":             eval.Reason,
			"segments":           eval.Segments,
			"canRememberSession": eval.Risk != "danger" && cacheKey != "",
		})
	}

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

func (a *App) ListTools() []agentbridge.ToolSpec {
	return []agentbridge.ToolSpec{
		{
			Name:        "shell_list_hosts",
			Description: "List saved SSH host profiles (including activeSessionId if already connected; never returns passwords or keys).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "shell_list_sessions",
			Description: "List active SSH sessions (both GUI tabs and background MCP sessions) with sessionId, host, mode, and latency.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "shell_connect",
			Description: "Optional: pre-connect to a saved host by ID, display name, or IP and return sessionId (reuses active sessions/jump hosts and pre-warms the exec channel). You do NOT need to call shell_connect before shell_exec, shell_sftp_*, or shell_server_stats—pass host directly to those tools in a single call to save a round-trip.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"host": map[string]any{"type": "string", "description": "Saved profile ID, display name, or hostname/IP"},
				},
				"required": []string{"host"},
			},
		},
		{
			Name:        "shell_exec",
			Description: "Execute a shell command over a fast persistent 1-RTT SSH exec channel. Preferred single-call pattern: pass host directly (auto-reuses existing sessions & jump hosts or auto-connects—no need to call shell_connect first), or pass sessionId. Output is automatically redacted.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sessionId":  map[string]any{"type": "string", "description": "Active sessionId (optional if host is provided or only one session is open)"},
					"host":       map[string]any{"type": "string", "description": "Saved host name, IP, or profile ID (preferred: auto-reuses or auto-connects in one call without calling shell_connect first)"},
					"command":    map[string]any{"type": "string", "description": "POSIX shell command or multi-line script to run"},
					"timeoutSec": map[string]any{"type": "integer", "description": "Optional timeout in seconds (default 30, max 120)"},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "shell_read_terminal",
			Description: "Read the most recent cleaned lines from an active interactive terminal buffer (redacted).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sessionId": map[string]any{"type": "string", "description": "Active sessionId (optional if host is provided or only one session is open)"},
					"host":      map[string]any{"type": "string", "description": "Optional host name, IP, or profile ID"},
					"lines":     map[string]any{"type": "integer", "description": "Number of recent lines to read (default 80, max 400)"},
				},
			},
		},
		{
			Name:        "shell_send_terminal",
			Description: "Type and execute a command visibly inside the live interactive PTY terminal.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sessionId": map[string]any{"type": "string", "description": "Active sessionId"},
					"host":      map[string]any{"type": "string", "description": "Optional host name, IP, or profile ID"},
					"command":   map[string]any{"type": "string", "description": "Command to send to the terminal"},
					"enter":     map[string]any{"type": "boolean", "description": "Whether to press Enter after the command (default true)"},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "shell_sftp_list",
			Description: "List files and directories at a remote path over SFTP. Pass host directly in a single call (auto-connects/reuses—no need to call shell_connect first) or pass sessionId.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sessionId": map[string]any{"type": "string"},
					"host":      map[string]any{"type": "string", "description": "Saved host name, IP, or profile ID (auto-connects/reuses in one call)"},
					"path":      map[string]any{"type": "string", "description": "Remote directory path (default '.')"},
				},
			},
		},
		{
			Name:        "shell_sftp_read",
			Description: "Read a UTF-8 remote text file over SFTP (sensitive paths blocked & secrets redacted). Pass host directly in a single call (auto-connects/reuses—no need to call shell_connect first) or pass sessionId.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sessionId": map[string]any{"type": "string"},
					"host":      map[string]any{"type": "string", "description": "Saved host name, IP, or profile ID (auto-connects/reuses in one call)"},
					"path":      map[string]any{"type": "string", "description": "Remote file path"},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "shell_sftp_write",
			Description: "Write or update a UTF-8 remote text file atomically over SFTP. Pass host directly in a single call (auto-connects/reuses—no need to call shell_connect first) or pass sessionId.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sessionId": map[string]any{"type": "string"},
					"host":      map[string]any{"type": "string", "description": "Saved host name, IP, or profile ID (auto-connects/reuses in one call)"},
					"path":      map[string]any{"type": "string", "description": "Remote file path"},
					"content":   map[string]any{"type": "string", "description": "Full text content to save"},
				},
				"required": []string{"path", "content"},
			},
		},
		{
			Name:        "shell_server_stats",
			Description: "Fetch live CPU, memory, root disk, load average, uptime, and network metrics. Pass host directly in a single call (auto-connects/reuses—no need to call shell_connect first) or pass sessionId.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sessionId": map[string]any{"type": "string"},
					"host":      map[string]any{"type": "string", "description": "Saved host name, IP, or profile ID (auto-connects/reuses in one call)"},
				},
			},
		},
		{
			Name:        "shell_tunnels",
			Description: "List active port forwarding tunnels (-L/-R/-D), or start/stop a tunnel on an active session.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sessionId":  map[string]any{"type": "string"},
					"host":       map[string]any{"type": "string", "description": "Optional host name, IP, or profile ID"},
					"action":     map[string]any{"type": "string", "enum": []string{"list", "start", "stop"}},
					"tunnelId":   map[string]any{"type": "string"},
					"mode":       map[string]any{"type": "string", "enum": []string{"local", "remote", "dynamic"}},
					"bindHost":   map[string]any{"type": "string"},
					"bindPort":   map[string]any{"type": "integer"},
					"targetHost": map[string]any{"type": "string"},
					"targetPort": map[string]any{"type": "integer"},
					"name":       map[string]any{"type": "string"},
				},
			},
		},
	}
}

func (a *App) mirrorToTerminal(sessionID string, entry *liveSession, text string) {
	a.mu.Lock()
	current := a.live[sessionID]
	a.mu.Unlock()
	if entry == nil || current != entry || text == "" {
		return
	}
	data := []byte(text)
	if a.ws != nil && a.ws.SendOutput(sessionID, data) {
		return
	}
	if a.ctx != nil {
		runtime.EventsEmit(a.ctx, "ssh:data", sessionID, base64.StdEncoding.EncodeToString(data))
	}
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

// Consume CSI and terminal control strings (OSC, DCS, SOS, PM, APC), including C1 forms.
var mirrorEscapes = regexp.MustCompile(`(?:\x1b\[|\x{009b})[0-?]*[ -/]*[@-~]|(?:\x1b[P\]X^_]|[\x{0090}\x{0098}\x{009d}-\x{009f}])[^\x07\x1b\x{009c}]*(?:\x07|\x1b\\|\x{009c}|$)|\x1b[ -/]*[0-~]`)

func mirrorPlainText(text string) string {
	if mirrorEscapes.MatchString(text) {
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
	if !isGUI {
		return ""
	}
	if execMode != "visible" {
		return ""
	}
	name := strings.Join(strings.Fields(mirrorPlainText(clientName)), " ")
	return "MCP · " + truncateUTF8(name, 128)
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
			// Removing control sequences can join fragments of a secret.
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
			exitCode = -1 // A transport failure may return a zero-value result without an exit status.
		}
	}
	writePreview(stdout, "", 8192)
	writePreview(stderr, "\x1b[31m", 4096)
	fmt.Fprintf(&b, "\x1b[90m[exit %d · %dms]\x1b[0m\r\n", exitCode, durationMs)
	return b.String()
}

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
	lastUsed        time.Time
}

func collectJumpChainProfileIDs(cfg remote.Config) []string {
	var ids []string
	seen := make(map[string]struct{}, 4)
	for cur, depth := &cfg, 0; cur != nil && depth < 16; cur, depth = cur.Jump, depth+1 {
		id := strings.TrimSpace(cur.ProfileID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

func (e *pooledJump) containsProfile(profileID string) bool {
	if profileID == "" {
		return true
	}
	if e.profileID == profileID {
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

type profileCacheState struct {
	loaded  bool
	path    string
	missing bool
	modTime time.Time
	size    int64
	list    []local.Profile
	byID    map[string]local.Profile
}

type settingsCacheState struct {
	loaded  bool
	path    string
	missing bool
	modTime time.Time
	size    int64
	val     local.AppSettings
}

func shellStoreFilePath(name string) (string, error) {
	return local.ConfigFile(name)
}

func (a *App) invalidateProfileCache() {
	a.cacheMu.Lock()
	a.profGen++
	a.profCache = profileCacheState{}
	a.cacheMu.Unlock()
}

func (a *App) invalidateSettingsCache() {
	a.cacheMu.Lock()
	a.settingsGen++
	a.settingsCache = settingsCacheState{}
	a.cacheMu.Unlock()
}

func (a *App) loadProfileCache() (profileCacheState, error) {
	pPath, pathErr := shellStoreFilePath("profiles.json")
	if pathErr == nil {
		info, statErr := os.Stat(pPath)
		missing := errors.Is(statErr, os.ErrNotExist)
		if statErr == nil || missing {
			a.cacheMu.RLock()
			c := a.profCache
			a.cacheMu.RUnlock()
			if c.loaded && c.path == pPath && c.missing == missing &&
				(missing || (c.size == info.Size() && c.modTime.Equal(info.ModTime()))) {
				return c, nil
			}
		}
	}

	a.cacheMu.RLock()
	startGen := a.profGen
	a.cacheMu.RUnlock()

	var beforeInfo os.FileInfo
	var beforeErr error
	if pathErr == nil {
		beforeInfo, beforeErr = os.Stat(pPath)
	}

	rows, err := local.Profiles()
	if err != nil {
		return profileCacheState{}, err
	}
	byID := make(map[string]local.Profile, len(rows))
	for _, p := range rows {
		byID[p.ID] = p
	}
	next := profileCacheState{
		loaded: true,
		path:   pPath,
		list:   rows,
		byID:   byID,
	}

	canCache := false
	if pathErr == nil {
		afterInfo, afterErr := os.Stat(pPath)
		beforeMissing := errors.Is(beforeErr, os.ErrNotExist)
		afterMissing := errors.Is(afterErr, os.ErrNotExist)
		if beforeMissing && afterMissing {
			next.missing = true
			canCache = true
		} else if beforeErr == nil && afterErr == nil &&
			beforeInfo.Size() == afterInfo.Size() && beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
			next.size = afterInfo.Size()
			next.modTime = afterInfo.ModTime()
			canCache = true
		}
	}

	if canCache {
		a.cacheMu.Lock()
		if a.profGen == startGen {
			a.profCache = next
		}
		a.cacheMu.Unlock()
	}
	return next, nil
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
	sPath, pathErr := shellStoreFilePath("settings.json")
	if pathErr == nil {
		info, statErr := os.Stat(sPath)
		missing := errors.Is(statErr, os.ErrNotExist)
		if statErr == nil || missing {
			a.cacheMu.RLock()
			c := a.settingsCache
			a.cacheMu.RUnlock()
			if c.loaded && c.path == sPath && c.missing == missing &&
				(missing || (c.size == info.Size() && c.modTime.Equal(info.ModTime()))) {
				return c.val, nil
			}
		}
	}

	a.cacheMu.RLock()
	startGen := a.settingsGen
	a.cacheMu.RUnlock()

	var beforeInfo os.FileInfo
	var beforeErr error
	if pathErr == nil {
		beforeInfo, beforeErr = os.Stat(sPath)
	}

	val, err := local.LoadSettings()
	if err != nil {
		return val, err
	}

	if pathErr == nil {
		afterInfo, afterErr := os.Stat(sPath)
		beforeMissing := errors.Is(beforeErr, os.ErrNotExist)
		afterMissing := errors.Is(afterErr, os.ErrNotExist)
		next := settingsCacheState{
			loaded: true,
			path:   sPath,
			val:    val,
		}
		canCache := false
		if beforeMissing && afterMissing {
			next.missing = true
			canCache = true
		} else if beforeErr == nil && afterErr == nil &&
			beforeInfo.Size() == afterInfo.Size() && beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
			next.size = afterInfo.Size()
			next.modTime = afterInfo.ModTime()
			canCache = true
		}
		if canCache {
			a.cacheMu.Lock()
			if a.settingsGen == startGen {
				a.settingsCache = next
			}
			a.cacheMu.Unlock()
		}
	}
	return val, nil
}

func jumpTargetKey(cfg remote.Config) string {
	port := cfg.Port
	if port == 0 {
		port = 22
	}
	var b strings.Builder
	b.WriteString(cfg.ProfileID)
	b.WriteByte('|')
	b.WriteString(strings.ToLower(strings.TrimSpace(cfg.Host)))
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(port))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(cfg.User))
	b.WriteByte('|')
	b.WriteString(strings.ToLower(strings.TrimSpace(cfg.Auth)))
	b.WriteByte('|')
	b.WriteString(cfg.KeyPath)
	b.WriteByte('|')
	b.WriteString(strings.ToLower(strings.TrimSpace(cfg.Proxy.Type)))
	b.WriteByte('|')
	b.WriteString(strings.ToLower(strings.TrimSpace(cfg.Proxy.Host)))
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(cfg.Proxy.Port))
	b.WriteByte('|')
	b.WriteString(cfg.Proxy.User)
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

func (a *App) isDeadJumpClient(c *ssh.Client) bool {
	if c == nil {
		return true
	}
	a.jumpMu.Lock()
	_, dead := a.deadJumpClients[c]
	a.jumpMu.Unlock()
	return dead
}

// findLiveJumpClient returns an existing live *ssh.Client from a.live or a.headless matching the jump profile.
func (a *App) findLiveJumpClient(profileID string) *ssh.Client {
	if profileID == "" {
		return nil
	}
	jp, ok, err := a.getCachedProfileByID(profileID)
	if err != nil || !ok {
		return nil
	}
	a.mu.Lock()
	var candidates []*ssh.Client
	for _, e := range a.live {
		if e != nil && e.session != nil && sameSessionTarget(jp, e.profile) {
			if c := e.session.Client(); c != nil {
				candidates = append(candidates, c)
			}
		}
	}
	for _, e := range a.headless {
		if e != nil && e.session != nil && sameSessionTarget(jp, e.profile) {
			if c := e.session.Client(); c != nil {
				candidates = append(candidates, c)
			}
		}
	}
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
	e.lastUsed = time.Now()
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
}

func (a *App) makeJumpRelease(e *pooledJump) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			a.releasePooledJump(e)
		})
	}
}

func (a *App) releasePooledJump(e *pooledJump) {
	var toClose func()
	a.jumpMu.Lock()
	if e.refCount > 0 {
		e.refCount--
	}
	e.lastUsed = time.Now()
	if e.refCount == 0 && !e.closed {
		if e.retired {
			e.closed = true
			if a.jumpPool[e.key] == e {
				delete(a.jumpPool, e.key)
			}
			toClose = e.closeFn
		} else {
			timeout := a.jumpIdleTimeout
			if timeout <= 0 {
				timeout = defaultJumpIdleTimeout
			}
			if e.idleTimer != nil {
				e.idleTimer.Stop()
			}
			e.idleTimer = time.AfterFunc(timeout, func() {
				a.evictIdleJumpEntry(e)
			})
		}
	}
	a.jumpMu.Unlock()
	if toClose != nil {
		toClose()
	}
}

func (a *App) evictIdleJumpEntry(e *pooledJump) {
	var toClose func()
	a.jumpMu.Lock()
	if !e.closed && e.refCount == 0 {
		e.closed = true
		e.idleTimer = nil
		if a.jumpPool[e.key] == e {
			delete(a.jumpPool, e.key)
		}
		toClose = e.closeFn
	}
	a.jumpMu.Unlock()
	if toClose != nil {
		toClose()
	}
}

func (a *App) evictJumpEntry(e *pooledJump) {
	var toClose func()
	a.jumpMu.Lock()
	if a.jumpPool[e.key] == e {
		delete(a.jumpPool, e.key)
	}
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
	if !e.closed {
		e.closed = true
		toClose = e.closeFn
	}
	a.jumpMu.Unlock()
	if toClose != nil {
		toClose()
	}
}

func (a *App) evictDeadJumpClient(_ remote.Config, dead *ssh.Client) bool {
	if dead == nil {
		return false
	}
	var toClose func()
	foundInPool := false
	a.jumpMu.Lock()
	for k, e := range a.jumpPool {
		if e.client == dead {
			delete(a.jumpPool, k)
			if e.idleTimer != nil {
				e.idleTimer.Stop()
				e.idleTimer = nil
			}
			if !e.closed {
				e.closed = true
				toClose = e.closeFn
			}
			foundInPool = true
			break
		}
	}
	if !foundInPool {
		if a.deadJumpClients == nil {
			a.deadJumpClients = make(map[*ssh.Client]struct{})
		}
		if len(a.deadJumpClients) >= 32 {
			clear(a.deadJumpClients)
		}
		a.deadJumpClients[dead] = struct{}{}
	}
	a.jumpMu.Unlock()
	if toClose != nil {
		toClose()
	}
	return true
}

func (a *App) retirePooledJumpsByProfile(profileID string) {
	var toClose []func()
	a.jumpMu.Lock()
	for k, e := range a.jumpPool {
		if e.containsProfile(profileID) {
			delete(a.jumpPool, k)
			e.retired = true
			if e.idleTimer != nil {
				e.idleTimer.Stop()
				e.idleTimer = nil
			}
			if e.refCount == 0 && !e.closed {
				e.closed = true
				toClose = append(toClose, e.closeFn)
			}
		}
	}
	a.jumpMu.Unlock()
	for _, fn := range toClose {
		if fn != nil {
			fn()
		}
	}
}

func (a *App) closeAllPooledJumps() {
	var toClose []func()
	a.jumpMu.Lock()
	a.jumpGen++
	for k, e := range a.jumpPool {
		delete(a.jumpPool, k)
		e.retired = true
		if e.idleTimer != nil {
			e.idleTimer.Stop()
			e.idleTimer = nil
		}
		if !e.closed {
			e.closed = true
			toClose = append(toClose, e.closeFn)
		}
	}
	clear(a.deadJumpClients)
	a.jumpMu.Unlock()
	for _, fn := range toClose {
		if fn != nil {
			fn()
		}
	}
}

func (a *App) loadJumpCredential(jumpCfg *remote.Config) error {
	if jumpCfg.ProfileID != "" && (jumpCfg.Auth == "password" || jumpCfg.Auth == "key") && jumpCfg.Password == "" && jumpCfg.Passphrase == "" {
		jp, ok, err := a.getCachedProfileByID(jumpCfg.ProfileID)
		if err != nil {
			return err
		}
		if ok {
			sec, err := local.LoadSecret(jp)
			if err != nil {
				return fmt.Errorf("读取跳板机凭据失败：%w", err)
			}
			if jumpCfg.Auth == "key" {
				jumpCfg.Passphrase = sec
			} else if jumpCfg.Auth == "password" {
				jumpCfg.Password = sec
			}
		}
	}
	return nil
}

func (a *App) dialNewPooledJump(ctx context.Context, key string, jumpCfg remote.Config, cb remote.Callbacks) (*pooledJump, error) {
	if err := a.loadJumpCredential(&jumpCfg); err != nil {
		return nil, err
	}
	jumpCfg.DialJump = a.dialJumpClient
	jumpCfg.OnJumpDead = a.evictDeadJumpClient
	if jumpCfg.KeepAliveSec <= 0 {
		jumpCfg.KeepAliveSec = 30
	}

	lifeCtx, cancelLife := context.WithCancel(a.baseContext())
	client, rawClose, err := remote.DialClient(lifeCtx, ctx, jumpCfg, cb)
	if err != nil {
		cancelLife()
		return nil, err
	}
	closeFn := func() {
		cancelLife()
		if rawClose != nil {
			rawClose()
		}
	}
	return &pooledJump{
		key:             key,
		profileID:       jumpCfg.ProfileID,
		chainProfileIDs: collectJumpChainProfileIDs(jumpCfg),
		client:          client,
		closeFn:         closeFn,
		lastUsed:        time.Now(),
	}, nil
}

// dialJumpClient implements ControlMaster / sshpool-style jump transport reuse:
// 1) Reuse a live GUI or headless session's *ssh.Client if already connected to the jump host.
// 2) Otherwise reuse (or singleflight-dial into) App.jumpPool with idle eviction & liveness tracking.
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
		attempt.entry = entry
		attempt.err = dialErr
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
		go func(e *pooledJump) {
			_ = e.client.Wait()
			a.evictJumpEntry(e)
		}(entry)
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
	// Prefer live GUI tab first
	for id, e := range a.live {
		if e != nil && e.session != nil && !e.session.IsClosed() && sameSessionTarget(p, e.profile) {
			return id, e, true
		}
	}
	for id, e := range a.headless {
		if e != nil && e.session != nil && !e.session.IsClosed() && sameSessionTarget(p, e.profile) {
			return id, e, false
		}
	}
	return "", nil, false
}

// connectHeadlessProfile dials a pooled background SSH transport without touching the GUI (works even in tray).
func (a *App) connectHeadlessProfile(ctx context.Context, p local.Profile) (string, *liveSession, error) {
	return a.connectHeadlessOnce(ctx, p, a.dialHeadlessProfile)
}

func (a *App) dialHeadlessProfile(ctx context.Context, p local.Profile) (string, *liveSession, error) {
	var secret string
	if p.ID != "" && (p.Auth == "password" || p.Auth == "key") {
		var err error
		secret, err = local.LoadSecret(p)
		if err != nil {
			return "", nil, fmt.Errorf("读取已保存的凭据失败：%w", err)
		}
	}
	settings, _ := a.getCachedSettings()
	keepAlive := p.KeepAliveSec
	if keepAlive == 0 && settings.DefaultKeepAlive > 0 {
		keepAlive = settings.DefaultKeepAlive
	}
	visited := map[string]bool{}
	if p.ID != "" {
		visited[p.ID] = true
	}
	jumpCfg, err := a.resolveJumpChain(p.JumpHostID, settings, visited, 1)
	if err != nil {
		return "", nil, err
	}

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
	cfg := remote.Config{
		Host:         p.Host,
		User:         p.User,
		Port:         p.Port,
		Auth:         p.Auth,
		KeyPath:      p.KeyPath,
		KeepAliveSec: keepAlive,
		ForwardAgent: p.ForwardAgent,
		Proxy:        effectiveProxyConfig(p, settings),
		Jump:         jumpCfg,
		ProfileID:    p.ID,
		DialJump:     a.dialJumpClient,
		OnJumpDead:   a.evictDeadJumpClient,
	}
	if p.Auth == "key" {
		cfg.Passphrase = secret
	} else if p.Auth == "password" {
		cfg.Password = secret
	}

	s, err := remote.ConnectHeadless(sessCtx, cfg, remote.Callbacks{
		Verify: func(host, algorithm, fingerprint string) bool {
			if a.ctx == nil {
				return false
			}
			a.ShowMainWindow()
			return a.confirm(sessCtx, sid, host, algorithm, fingerprint)
		},
		VerifyChanged: func(host, algorithm, newFingerprint, oldFingerprint string) bool {
			if a.ctx == nil {
				return false
			}
			a.ShowMainWindow()
			return a.confirmChanged(sessCtx, sid, host, algorithm, newFingerprint, oldFingerprint)
		},
		Challenge: func(user, instruction string, questions []string, echo []bool) ([]string, error) {
			if a.ctx == nil {
				return nil, errors.New("后台静默模式无法完成交互式 2FA 认证")
			}
			a.ShowMainWindow()
			return a.challenge(sessCtx, sid, p.Host, user, instruction, questions, echo)
		},
		ChallengeWithHost: func(host, user, instruction string, questions []string, echo []bool) ([]string, error) {
			if a.ctx == nil {
				return nil, errors.New("后台静默模式无法完成交互式 2FA 认证")
			}
			if strings.TrimSpace(host) == "" {
				host = p.Host
			}
			a.ShowMainWindow()
			return a.challenge(sessCtx, sid, host, user, instruction, questions, echo)
		},
		End: func(error) {
			cancel()
			a.mu.Lock()
			delete(a.headless, sid)
			a.clearSessionApprovalsLocked(sid)
			a.mu.Unlock()
		},
	})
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

// connectVisibleProfile brings the GUI window up, opens/focuses the host tab, and waits until connected.
func (a *App) connectVisibleProfile(ctx context.Context, p local.Profile) (string, *liveSession, error) {
	a.ShowMainWindow()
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

func (a *App) resolveLiveSession(requestedID string) (string, *liveSession, error) {
	sid, entry, _, err := a.resolveSessionByIDOrSingle(requestedID)
	return sid, entry, err
}

func (a *App) resolveSessionByIDOrSingle(requestedID string) (string, *liveSession, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	requestedID = strings.TrimSpace(requestedID)
	if requestedID != "" {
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
	chosenGUI := false
	count := 0
	for id, e := range a.live {
		if e != nil && e.session != nil && !e.session.IsClosed() {
			chosenID = id
			chosen = e
			chosenGUI = true
			count++
		}
	}
	for id, e := range a.headless {
		if e != nil && e.session != nil && !e.session.IsClosed() {
			chosenID = id
			chosen = e
			chosenGUI = false
			count++
		}
	}
	if count == 0 {
		return "", nil, false, errors.New("当前没有已连接的 SSH 会话，请传入 host 参数（将自动连接）或先调用 shell_connect")
	}
	if count > 1 {
		return "", nil, false, errors.New("当前存在多个活动会话，请传入 sessionId 或 host 参数指定目标主机")
	}
	return chosenID, chosen, chosenGUI, nil
}

// resolveOrConnectSession resolves by sessionId, by host (auto-reusing or auto-connecting according to ExecMode),
// or falls back to the sole open session.
func (a *App) resolveOrConnectSession(ctx context.Context, reqSessionID, reqHost string, cfg local.AgentConfig, requirePTY bool) (string, *liveSession, bool, error) {
	reqSessionID = strings.TrimSpace(reqSessionID)
	reqHost = strings.TrimSpace(reqHost)
	visible := cfg.ExecMode == "visible" || requirePTY

	if reqSessionID != "" {
		sid, entry, isGUI, err := a.resolveSessionByIDOrSingle(reqSessionID)
		if err == nil {
			return a.useLiveAgentSession(ctx, sid, entry, isGUI, visible)
		}
		// Allow caller passing a host name into sessionId gracefully
		if reqHost == "" {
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
				a.ShowMainWindow()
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
		a.ShowMainWindow()
		runtime.EventsEmit(a.ctx, "agent:focus_session", sid)
	}
	return sid, entry, isGUI, nil
}

func strArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	if v, ok := args[key].(string); ok {
		return v
	}
	return ""
}

func intArg(args map[string]any, key string, def int) int {
	if args == nil {
		return def
	}
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return def
}

func boolArg(args map[string]any, key string, def bool) bool {
	if args == nil {
		return def
	}
	if v, ok := args[key].(bool); ok {
		return v
	}
	return def
}

func mustJSONText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func elapsedMs(start time.Time) *int64 {
	ms := time.Since(start).Milliseconds()
	return &ms
}

func (a *App) CallTool(ctx context.Context, source, clientName, toolName string, args map[string]any) agentbridge.ToolCallOutcome {
	t0 := time.Now()
	cfg := a.getCachedAgentConfig()

	audit := security.AuditEntry{
		Source:     source,
		ClientName: clientName,
		Tool:       toolName,
		Risk:       "safe",
		Decision:   "auto-allow",
	}
	finish := func(out agentbridge.ToolCallOutcome) agentbridge.ToolCallOutcome {
		audit.DurationMs = time.Since(t0).Milliseconds()
		audit.OK = !out.IsError
		if out.IsError {
			audit.Error = out.Text
		}
		if out.Risk != "" {
			audit.Risk = out.Risk
		}
		if out.Decision != "" {
			audit.Decision = out.Decision
		}
		audit.RedactedCount = out.RedactedCount
		go func(entry security.AuditEntry) {
			_ = security.AppendAudit(entry)
		}(audit)
		return out
	}

	switch toolName {
	case "shell_list_hosts":
		audit.Summary = "list saved hosts"
		profs, err := a.getCachedProfiles()
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		activeByProfile := make(map[string]string)
		a.mu.Lock()
		for id, e := range a.headless {
			if e != nil && e.session != nil && !e.session.IsClosed() && e.profile.ID != "" {
				activeByProfile[e.profile.ID] = id
			}
		}
		for id, e := range a.live {
			if e != nil && e.session != nil && !e.session.IsClosed() && e.profile.ID != "" {
				activeByProfile[e.profile.ID] = id
			}
		}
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
			access := p.AgentAccess
			if access == "" {
				access = "inherit"
			}
			list = append(list, safeHost{
				ID: p.ID, Name: p.Name, Group: p.Group, Host: p.Host,
				Port: p.Port, User: p.User, Tags: p.Tags, AgentAccess: access,
				ActiveSessionID: activeByProfile[p.ID],
			})
		}
		red := security.Redact(mustJSONText(list), cfg.Redaction)
		return finish(agentbridge.ToolCallOutcome{Text: red.Text, RedactedCount: red.Count})

	case "shell_list_sessions":
		audit.Summary = "list active sessions"
		a.mu.Lock()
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
		list := make([]sessInfo, 0, len(a.live)+len(a.headless))
		appendSessions := func(m map[string]*liveSession, mode string) {
			for id, e := range m {
				if e == nil || e.session == nil || e.profile.AgentAccess == "deny" {
					continue
				}
				access := e.profile.AgentAccess
				if access == "" {
					access = "inherit"
				}
				list = append(list, sessInfo{
					SessionID: id, Name: e.profile.Name, Host: e.profile.Host,
					Port: e.profile.Port, User: e.profile.User, Mode: mode,
					LatencyMs: e.session.LatencyMs(), AgentAccess: access,
				})
			}
		}
		appendSessions(a.live, "visible")
		appendSessions(a.headless, "silent")
		a.mu.Unlock()
		return finish(agentbridge.ToolCallOutcome{Text: mustJSONText(list)})

	case "shell_connect":
		audit.Phases = &security.AuditPhases{}
		target := strings.TrimSpace(strArg(args, "host"))
		audit.Summary = "connect " + target
		matched, err := a.findSavedProfile(target)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.Host = matched.Name
		eval := security.EvaluateMutatingTool("打开主机 "+matched.Name+" 的 SSH 会话", cfg.Policy, matched.AgentAccess)
		if eval.Decision == security.DecisionDeny {
			return finish(agentbridge.ToolCallOutcome{Text: eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
		}
		decLabel := "auto-allow"
		if eval.Decision == security.DecisionAsk {
			approvalStart := time.Now()
			d, ok := a.requestApproval(ctx, source, clientName, matched.Name, "", toolName, "连接主机 "+matched.User+"@"+matched.Host, eval, "")
			audit.Phases.ApprovalMs = elapsedMs(approvalStart)
			decLabel = d
			if !ok {
				return finish(agentbridge.ToolCallOutcome{Text: "用户已拒绝连接请求", IsError: true, Risk: eval.Risk, Decision: decLabel})
			}
		}
		sessionStart := time.Now()
		existingID, existingEntry, existingGUI := a.findExistingSessionForProfile(*matched)
		var sid string
		var entry *liveSession
		var connErr error
		mode := cfg.ExecMode
		if mode == "" {
			mode = "silent"
		}
		reused := false
		if existingEntry != nil && (mode != "visible" || existingGUI) {
			sid = existingID
			entry = existingEntry
			reused = true
			if mode == "visible" && a.ctx != nil {
				a.ShowMainWindow()
				runtime.EventsEmit(a.ctx, "agent:focus_session", sid)
			}
		} else if mode == "visible" {
			sid, entry, connErr = a.connectVisibleProfile(ctx, *matched)
		} else {
			sid, entry, connErr = a.connectHeadlessProfile(ctx, *matched)
		}
		audit.Phases.SessionMs = elapsedMs(sessionStart)
		if connErr != nil {
			return finish(agentbridge.ToolCallOutcome{Text: connErr.Error(), IsError: true, Risk: eval.Risk, Decision: decLabel})
		}
		if entry != nil && entry.session != nil {
			go entry.session.WarmExecWorker()
		}
		audit.SessionID = sid
		return finish(agentbridge.ToolCallOutcome{
			Text: mustJSONText(map[string]any{
				"sessionId": sid,
				"name":      matched.Name,
				"host":      matched.Host,
				"port":      matched.Port,
				"user":      matched.User,
				"mode":      mode,
				"reused":    reused || existingID == sid,
			}),
			Risk:     eval.Risk,
			Decision: decLabel,
		})

	case "shell_exec":
		audit.Phases = &security.AuditPhases{}
		cmd := strings.TrimSpace(strArg(args, "command"))
		audit.Summary = cmd
		if cmd == "" {
			return finish(agentbridge.ToolCallOutcome{Text: "策略已拦截：命令为空", IsError: true, Risk: "safe", Decision: "policy-deny"})
		}
		reqSID := strings.TrimSpace(strArg(args, "sessionId"))
		reqHost := strings.TrimSpace(strArg(args, "host"))
		if reqHost == "" {
			if localEntry, ok := a.lookupLocalSession(reqSID); ok {
				audit.SessionID = reqSID
				audit.Host = localEntry.profile.Name
				eval := security.EvaluateCommand(cmd, cfg.Policy, localEntry.profile.AgentAccess)
				if eval.Decision == security.DecisionDeny {
					return finish(agentbridge.ToolCallOutcome{Text: "策略已拦截：" + eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
				}
				decLabel := "auto-allow"
				if eval.Decision == security.DecisionAsk {
					sig := sessionApprovalCacheKey(reqSID, "exec", source, clientName, cmd, eval)
					approvalStart := time.Now()
					d, approved := a.requestApproval(ctx, source, clientName, localEntry.profile.Name, reqSID, toolName, cmd, eval, sig)
					audit.Phases.ApprovalMs = elapsedMs(approvalStart)
					decLabel = d
					if !approved {
						return finish(agentbridge.ToolCallOutcome{Text: "用户已拒绝执行命令：" + cmd, IsError: true, Risk: eval.Risk, Decision: decLabel})
					}
				}
				timeoutSec := intArg(args, "timeoutSec", 45)
				if timeoutSec < 3 || timeoutSec > 120 {
					timeoutSec = 45
				}
				execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
				defer cancel()
				remoteStart := time.Now()
				var (
					stdout       string
					stderr       string
					exitCode     int
					durMs        int64
					interactive  bool
					stillRunning bool
					execErr      error
				)
				useInteractive := cfg.ExecMode == "visible"
				if useInteractive {
					ptyRes, ptyErr := localEntry.localPTY.ExecInPTY(execCtx, cmd, 256<<10, nil)
					if ptyErr == nil {
						stdout = ptyRes.Output
						exitCode = ptyRes.ExitCode
						durMs = ptyRes.DurationMs
						interactive = true
						stillRunning = ptyRes.StillRunning
					} else if !errors.Is(ptyErr, localpty.ErrPTYBusy) {
						execErr = ptyErr
						stdout = ptyRes.Output
						exitCode = ptyRes.ExitCode
						durMs = ptyRes.DurationMs
					} else {
						useInteractive = false
					}
				}
				if !useInteractive {
					// Fallback for busy/TUI terminals: run quietly without dumping raw text onto active TUI.
					stdout, stderr, exitCode, durMs, execErr = local.RunLocalShellCommand(
						execCtx,
						localEntry.localShell.Command,
						localEntry.localShell.ID,
						localEntry.localShell.Args,
						localEntry.localCwd,
						cmd,
					)
				}
				audit.Phases.RemoteMs = elapsedMs(remoteStart)
				rOut := security.Redact(stdout, cfg.Redaction)
				rErr := security.Redact(stderr, cfg.Redaction)
				totalRedacted := rOut.Count + rErr.Count
				if execErr != nil && exitCode < 0 && !stillRunning {
					return finish(agentbridge.ToolCallOutcome{Text: execErr.Error(), IsError: true, Risk: eval.Risk, Decision: decLabel, RedactedCount: totalRedacted})
				}
				payload := map[string]any{
					"sessionId":     reqSID,
					"interactive":   interactive,
					"exitCode":      exitCode,
					"durationMs":    durMs,
					"stdout":        rOut.Text,
					"stderr":        rErr.Text,
					"redactedCount": totalRedacted,
				}
				if stillRunning {
					payload["stillRunning"] = true
					payload["note"] = "命令仍在交互终端中运行或等待用户键入确认/密码，请提示用户在左侧终端查看并交互。"
				}
				return finish(agentbridge.ToolCallOutcome{Text: mustJSONText(payload), Risk: eval.Risk, Decision: decLabel, RedactedCount: totalRedacted})
			}
		}
		sessionStart := time.Now()
		sid, entry, isGUI, err := a.resolveOrConnectSession(ctx, reqSID, reqHost, cfg, false)
		audit.Phases.SessionMs = elapsedMs(sessionStart)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.SessionID = sid
		audit.Host = entry.profile.Name
		eval := security.EvaluateCommand(cmd, cfg.Policy, entry.profile.AgentAccess)
		if eval.Decision == security.DecisionDeny {
			return finish(agentbridge.ToolCallOutcome{Text: "策略已拦截：" + eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
		}
		decLabel := "auto-allow"
		if eval.Decision == security.DecisionAsk {
			sig := sessionApprovalCacheKey(sid, "exec", source, clientName, cmd, eval)
			approvalStart := time.Now()
			d, ok := a.requestApproval(ctx, source, clientName, entry.profile.Name, sid, toolName, cmd, eval, sig)
			audit.Phases.ApprovalMs = elapsedMs(approvalStart)
			decLabel = d
			if !ok {
				return finish(agentbridge.ToolCallOutcome{Text: "用户已拒绝执行命令：" + cmd, IsError: true, Risk: eval.Risk, Decision: decLabel})
			}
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
		)
		useInteractive := isGUI && cfg.ExecMode == "visible" && entry.session != nil
		if useInteractive {
			ptyRes, ptyErr := entry.session.ExecInPTY(execCtx, cmd, 256<<10, nil)
			if ptyErr == nil {
				res = remote.ExecResult{
					Stdout:     ptyRes.Output,
					ExitCode:   ptyRes.ExitCode,
					DurationMs: ptyRes.DurationMs,
				}
				interactive = true
				stillRunning = ptyRes.StillRunning
			} else if !errors.Is(ptyErr, remote.ErrPTYBusy) {
				execErr = ptyErr
				res = remote.ExecResult{
					Stdout:     ptyRes.Output,
					ExitCode:   ptyRes.ExitCode,
					DurationMs: ptyRes.DurationMs,
				}
			} else {
				useInteractive = false
			}
		}
		if !useInteractive {
			label := agentMirrorLabel(source, clientName, cfg.ExecMode, isGUI)
			canMirror := label != "" && entry.session != nil && entry.session.IsPromptIdle()
			if canMirror {
				a.mirrorToTerminal(sid, entry, mirrorCommandLine(label, cmd, cfg.Redaction))
			}
			res, execErr = entry.session.ExecDetailed(execCtx, cmd, 256<<10)
			if canMirror {
				rOutTmp := security.Redact(res.Stdout, cfg.Redaction)
				rErrTmp := security.Redact(res.Stderr, cfg.Redaction)
				dur := res.DurationMs
				if execErr != nil && dur == 0 && audit.Phases.RemoteMs != nil {
					dur = *audit.Phases.RemoteMs
				}
				a.mirrorToTerminal(sid, entry, mirrorCommandResult(rOutTmp.Text, rErrTmp.Text, res.ExitCode, dur, execErr, cfg.Redaction))
			}
		}
		audit.Phases.RemoteMs = elapsedMs(remoteStart)
		rOut := security.Redact(res.Stdout, cfg.Redaction)
		rErr := security.Redact(res.Stderr, cfg.Redaction)
		totalRedacted := rOut.Count + rErr.Count
		payload := map[string]any{
			"sessionId":     sid,
			"interactive":   interactive,
			"exitCode":      res.ExitCode,
			"durationMs":    res.DurationMs,
			"stdout":        rOut.Text,
			"stderr":        rErr.Text,
			"redactedCount": totalRedacted,
		}
		if stillRunning {
			payload["stillRunning"] = true
			payload["note"] = "命令仍在交互终端中运行或等待用户键入确认/密码，请提示用户在左侧终端查看并交互。"
		}
		if execErr != nil && res.ExitCode < 0 && !stillRunning {
			return finish(agentbridge.ToolCallOutcome{Text: execErr.Error(), IsError: true, Risk: eval.Risk, Decision: decLabel, RedactedCount: totalRedacted})
		}
		return finish(agentbridge.ToolCallOutcome{Text: mustJSONText(payload), Risk: eval.Risk, Decision: decLabel, RedactedCount: totalRedacted})

	case "shell_read_terminal":
		lines := intArg(args, "lines", 80)
		audit.Summary = fmt.Sprintf("read last %d terminal lines", lines)
		reqSID := strings.TrimSpace(strArg(args, "sessionId"))
		reqHost := strings.TrimSpace(strArg(args, "host"))
		if reqHost == "" {
			if localEntry, ok := a.lookupLocalSession(reqSID); ok {
				audit.SessionID = reqSID
				audit.Host = localEntry.profile.Name
				if localEntry.profile.AgentAccess == "deny" {
					return finish(agentbridge.ToolCallOutcome{Text: "该主机已禁止 Agent 访问", IsError: true, Risk: "danger", Decision: "policy-deny"})
				}
				raw := localEntry.localPTY.RecentOutput(lines)
				red := security.Redact(raw, cfg.Redaction)
				return finish(agentbridge.ToolCallOutcome{Text: red.Text, RedactedCount: red.Count})
			}
		}
		sid, entry, _, err := a.resolveOrConnectSession(ctx, reqSID, reqHost, cfg, false)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.SessionID = sid
		audit.Host = entry.profile.Name
		if entry.profile.AgentAccess == "deny" {
			return finish(agentbridge.ToolCallOutcome{Text: "该主机已禁止 Agent 访问", IsError: true, Risk: "danger", Decision: "policy-deny"})
		}
		raw := entry.session.RecentOutput(lines)
		red := security.Redact(raw, cfg.Redaction)
		return finish(agentbridge.ToolCallOutcome{Text: red.Text, RedactedCount: red.Count})

	case "shell_send_terminal":
		cmd := strArg(args, "command")
		enter := boolArg(args, "enter", true)
		audit.Summary = "pty: " + strings.TrimSpace(cmd)
		reqSID := strings.TrimSpace(strArg(args, "sessionId"))
		reqHost := strings.TrimSpace(strArg(args, "host"))
		if reqHost == "" {
			if localEntry, ok := a.lookupLocalSession(reqSID); ok {
				audit.SessionID = reqSID
				audit.Host = localEntry.profile.Name
				eval := security.EvaluateCommand(cmd, cfg.Policy, localEntry.profile.AgentAccess)
				if eval.Decision == security.DecisionDeny {
					return finish(agentbridge.ToolCallOutcome{Text: "策略已拦截：" + eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
				}
				payload := cmd
				if enter {
					payload = strings.TrimRight(payload, "\r\n") + "\r"
				}
				decLabel := "auto-allow"
				if eval.Decision == security.DecisionAsk {
					sig := sessionApprovalCacheKey(reqSID, "pty", source, clientName, payload, eval)
					d, approved := a.requestApproval(ctx, source, clientName, localEntry.profile.Name, reqSID, toolName, cmd, eval, sig)
					decLabel = d
					if !approved {
						return finish(agentbridge.ToolCallOutcome{Text: "用户已拒绝发送到终端", IsError: true, Risk: eval.Risk, Decision: decLabel})
					}
				}
				if err := localEntry.localPTY.Write([]byte(payload)); err != nil {
					return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true, Risk: eval.Risk, Decision: decLabel})
				}
				return finish(agentbridge.ToolCallOutcome{Text: "已将命令发送到本机交互终端。", Risk: eval.Risk, Decision: decLabel})
			}
		}
		sid, entry, _, err := a.resolveOrConnectSession(ctx, reqSID, reqHost, cfg, true)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.SessionID = sid
		audit.Host = entry.profile.Name
		eval := security.EvaluateCommand(cmd, cfg.Policy, entry.profile.AgentAccess)
		if eval.Decision == security.DecisionDeny {
			return finish(agentbridge.ToolCallOutcome{Text: "策略已拦截：" + eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
		}
		payload := cmd
		if enter && !strings.HasSuffix(payload, "\n") {
			payload += "\n"
		}
		decLabel := "auto-allow"
		if eval.Decision == security.DecisionAsk {
			sig := sessionApprovalCacheKey(sid, "pty", source, clientName, payload, eval)
			d, ok := a.requestApproval(ctx, source, clientName, entry.profile.Name, sid, toolName, cmd, eval, sig)
			decLabel = d
			if !ok {
				return finish(agentbridge.ToolCallOutcome{Text: "用户已拒绝发送到终端", IsError: true, Risk: eval.Risk, Decision: decLabel})
			}
		}
		if err := entry.session.Write([]byte(payload)); err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true, Risk: eval.Risk, Decision: decLabel})
		}
		return finish(agentbridge.ToolCallOutcome{Text: "已将命令发送到交互终端。", Risk: eval.Risk, Decision: decLabel})

	case "shell_sftp_list":
		dir := strings.TrimSpace(strArg(args, "path"))
		if dir == "" {
			dir = "."
		}
		audit.Summary = "sftp ls " + dir
		sid, entry, _, err := a.resolveOrConnectSession(ctx, strArg(args, "sessionId"), strArg(args, "host"), cfg, false)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.SessionID = sid
		audit.Host = entry.profile.Name
		eval, canonicalDir, pathErr := evaluateRemoteSFTPPath(dir, false, cfg.Policy, entry.profile.AgentAccess, entry.session.RealPath)
		if pathErr != nil {
			return finish(agentbridge.ToolCallOutcome{Text: pathErr.Error(), IsError: true})
		}
		if eval.Decision == security.DecisionDeny {
			return finish(agentbridge.ToolCallOutcome{Text: eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
		}
		items, err := entry.session.List(canonicalDir)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		return finish(agentbridge.ToolCallOutcome{Text: mustJSONText(items)})

	case "shell_sftp_read":
		p := strings.TrimSpace(strArg(args, "path"))
		audit.Summary = "sftp read " + p
		if p == "" {
			return finish(agentbridge.ToolCallOutcome{Text: "请输入远端文件路径", IsError: true})
		}
		sid, entry, _, err := a.resolveOrConnectSession(ctx, strArg(args, "sessionId"), strArg(args, "host"), cfg, false)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.SessionID = sid
		audit.Host = entry.profile.Name
		eval, canonicalPath, pathErr := evaluateRemoteSFTPPath(p, false, cfg.Policy, entry.profile.AgentAccess, entry.session.RealPath)
		if pathErr != nil {
			return finish(agentbridge.ToolCallOutcome{Text: pathErr.Error(), IsError: true})
		}
		if eval.Decision == security.DecisionDeny {
			return finish(agentbridge.ToolCallOutcome{Text: "敏感路径已拦截：" + eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
		}
		decLabel := "auto-allow"
		if eval.Decision == security.DecisionAsk {
			d, ok := a.requestApproval(ctx, source, clientName, entry.profile.Name, sid, toolName, "读取文件 "+canonicalPath, eval, sftpApprovalCacheKey(sid, canonicalPath, false))
			decLabel = d
			if !ok {
				return finish(agentbridge.ToolCallOutcome{Text: "用户已拒绝读取文件", IsError: true, Risk: eval.Risk, Decision: decLabel})
			}
		}
		if err := recheckRemoteSFTPPath(p, canonicalPath, false, cfg.Policy, entry.profile.AgentAccess, entry.session.RealPath); err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true, Risk: eval.Risk, Decision: "path-rejected"})
		}
		text, err := entry.session.ReadText(canonicalPath)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true, Decision: decLabel})
		}
		red := security.Redact(text, cfg.Redaction)
		return finish(agentbridge.ToolCallOutcome{Text: red.Text, Decision: decLabel, RedactedCount: red.Count})

	case "shell_sftp_write":
		p := strings.TrimSpace(strArg(args, "path"))
		content := strArg(args, "content")
		audit.Summary = fmt.Sprintf("sftp write %s (%d bytes)", p, len(content))
		if p == "" {
			return finish(agentbridge.ToolCallOutcome{Text: "请输入远端文件路径", IsError: true})
		}
		sid, entry, _, err := a.resolveOrConnectSession(ctx, strArg(args, "sessionId"), strArg(args, "host"), cfg, false)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.SessionID = sid
		audit.Host = entry.profile.Name
		eval, canonicalPath, pathErr := evaluateRemoteSFTPPath(p, true, cfg.Policy, entry.profile.AgentAccess, entry.session.RealPath)
		if pathErr != nil {
			return finish(agentbridge.ToolCallOutcome{Text: pathErr.Error(), IsError: true})
		}
		if eval.Decision == security.DecisionDeny {
			return finish(agentbridge.ToolCallOutcome{Text: eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
		}
		decLabel := "auto-allow"
		if eval.Decision == security.DecisionAsk {
			d, ok := a.requestApproval(ctx, source, clientName, entry.profile.Name, sid, toolName, fmt.Sprintf("写入远端文件 %s (%d 字节)", canonicalPath, len(content)), eval, sftpApprovalCacheKey(sid, canonicalPath, true))
			decLabel = d
			if !ok {
				return finish(agentbridge.ToolCallOutcome{Text: "用户已拒绝写入远端文件", IsError: true, Risk: eval.Risk, Decision: decLabel})
			}
		}
		if err := recheckRemoteSFTPPath(p, canonicalPath, true, cfg.Policy, entry.profile.AgentAccess, entry.session.RealPath); err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true, Risk: eval.Risk, Decision: "path-rejected"})
		}
		if err := entry.session.WriteText(canonicalPath, content); err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true, Risk: eval.Risk, Decision: decLabel})
		}
		return finish(agentbridge.ToolCallOutcome{Text: "已原子写入远端文件：" + canonicalPath, Risk: eval.Risk, Decision: decLabel})

	case "shell_server_stats":
		audit.Summary = "server telemetry stats"
		sid, entry, _, err := a.resolveOrConnectSession(ctx, strArg(args, "sessionId"), strArg(args, "host"), cfg, false)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.SessionID = sid
		audit.Host = entry.profile.Name
		if entry.profile.AgentAccess == "deny" {
			return finish(agentbridge.ToolCallOutcome{Text: "该主机已禁止 Agent 访问", IsError: true, Risk: "danger", Decision: "policy-deny"})
		}
		stats, err := entry.session.FetchStats(ctx)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		return finish(agentbridge.ToolCallOutcome{Text: mustJSONText(stats)})

	case "shell_tunnels":
		action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
		if action == "" {
			action = "list"
		}
		audit.Summary = "tunnels " + action
		sid, entry, _, err := a.resolveOrConnectSession(ctx, strArg(args, "sessionId"), strArg(args, "host"), cfg, false)
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true})
		}
		audit.SessionID = sid
		audit.Host = entry.profile.Name
		if entry.profile.AgentAccess == "deny" {
			return finish(agentbridge.ToolCallOutcome{Text: "该主机已禁止 Agent 访问", IsError: true, Risk: "danger", Decision: "policy-deny"})
		}
		if action == "list" {
			return finish(agentbridge.ToolCallOutcome{Text: mustJSONText(entry.session.ListTunnels())})
		}
		eval := security.EvaluateMutatingTool("端口转发操作 ("+action+")", cfg.Policy, entry.profile.AgentAccess)
		if eval.Decision == security.DecisionDeny {
			return finish(agentbridge.ToolCallOutcome{Text: eval.Reason, IsError: true, Risk: eval.Risk, Decision: "policy-deny"})
		}
		decLabel := "auto-allow"
		if eval.Decision == security.DecisionAsk {
			d, ok := a.requestApproval(ctx, source, clientName, entry.profile.Name, sid, toolName, fmt.Sprintf("端口转发 %s (%s :%d)", action, strArg(args, "mode"), intArg(args, "bindPort", 0)), eval, "")
			decLabel = d
			if !ok {
				return finish(agentbridge.ToolCallOutcome{Text: "用户已拒绝端口转发操作", IsError: true, Risk: eval.Risk, Decision: decLabel})
			}
		}
		if action == "stop" {
			entry.session.StopTunnel(strArg(args, "tunnelId"))
			return finish(agentbridge.ToolCallOutcome{Text: "已停止端口转发", Risk: eval.Risk, Decision: decLabel})
		}
		tid := strArg(args, "tunnelId")
		if tid == "" {
			var b [6]byte
			_, _ = rand.Read(b[:])
			tid = "mcp-" + hex.EncodeToString(b[:])
		}
		st, err := entry.session.StartTunnel(remote.TunnelSpec{
			ID:         tid,
			Name:       strArg(args, "name"),
			Mode:       strArg(args, "mode"),
			BindHost:   strArg(args, "bindHost"),
			BindPort:   intArg(args, "bindPort", 0),
			TargetHost: strArg(args, "targetHost"),
			TargetPort: intArg(args, "targetPort", 0),
		})
		if err != nil {
			return finish(agentbridge.ToolCallOutcome{Text: err.Error(), IsError: true, Risk: eval.Risk, Decision: decLabel})
		}
		return finish(agentbridge.ToolCallOutcome{Text: mustJSONText(st), Risk: eval.Risk, Decision: decLabel})

	default:
		return finish(agentbridge.ToolCallOutcome{Text: "未知工具：" + toolName, IsError: true})
	}
}

func (a *App) lookupLocalSession(sessionID string) (*liveSession, bool) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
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
