// Package agentbridge exposes Shell to external AI Agents (Antigravity, Claude Code, Cursor, Codex, etc.)
// over Model Context Protocol (MCP Streamable HTTP JSON-RPC 2.0) and a localhost REST API,
// protected by loopback-only binding, Origin validation, DPAPI Bearer tokens, command policy, redaction, and audit logs.
package agentbridge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ToolSpec defines one MCP / Agent callable tool.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// ToolCallOutcome carries the result returned by Shell's unified guarded tool dispatcher.
type ToolCallOutcome struct {
	Text          string `json:"text"`
	IsError       bool   `json:"isError"`
	Risk          string `json:"risk,omitempty"`
	Decision      string `json:"decision,omitempty"`
	RedactedCount int    `json:"redactedCount,omitempty"`
}

// Handler bridges MCP / REST calls into the running Shell App instance.
type Handler interface {
	ListTools() []ToolSpec
	CallTool(ctx context.Context, source, clientName, toolName string, args map[string]any) ToolCallOutcome
}

// Server serves MCP Streamable HTTP (/mcp) and REST (/api/v1/*) strictly on 127.0.0.1.
type Server struct {
	lifecycle sync.Mutex // Serialize listener changes independently of request authentication.
	mu        sync.Mutex
	srv       *http.Server
	listeners []net.Listener
	port      int
	pipeID    string
	token     atomic.Pointer[string]
	handler   Handler
	version   string
}

func New(handler Handler, version string) *Server {
	return &Server{handler: handler, version: version}
}

func (s *Server) Start(port int, token string) (int, string, error) {
	return s.StartWithConfig(port, token, nil)
}

// StartWithConfig reserves a changed port before committing the desktop configuration.
// A bind or configuration error leaves the existing listener and token in service.
func (s *Server) StartWithConfig(port int, token string, saveConfig func() error) (int, string, error) {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if port < 1024 || port > 65535 {
		port = 17822
	}
	s.mu.Lock()
	if s.srv != nil && s.port == port {
		pipeID := s.pipeID
		s.mu.Unlock()
		if saveConfig != nil {
			if err := saveConfig(); err != nil {
				return 0, "", err
			}
		}
		s.SetToken(token)
		return port, pipeID, nil
	}
	s.mu.Unlock()
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return 0, "", fmt.Errorf("无法在 127.0.0.1:%d 启动本地 MCP 服务：%w", port, err)
	}
	if saveConfig != nil {
		if err := saveConfig(); err != nil {
			_ = ln.Close()
			return 0, "", err
		}
	}
	s.stop()
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", s.handleMCP)
	mux.HandleFunc("/api/v1/health", s.handleHealth)
	mux.HandleFunc("/api/v1/tools", s.handleRESTTools)
	mux.HandleFunc("/api/v1/call", s.handleRESTCall)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	pipe, pipeID, _ := listenDesktopPipe() // TCP remains available if local IPC is unavailable.
	listeners := []net.Listener{ln}
	if pipe != nil {
		listeners = append(listeners, pipe)
	}
	s.mu.Lock()
	s.srv, s.listeners, s.port, s.pipeID = srv, listeners, port, pipeID
	s.mu.Unlock()
	s.SetToken(token)
	go srv.Serve(ln)
	if pipe != nil {
		go srv.Serve(pipe)
	}
	return port, pipeID, nil
}

func (s *Server) SetToken(token string) {
	if token == "" {
		s.token.Store(nil)
		return
	}
	t := token
	s.token.Store(&t)
}

func (s *Server) Running() (bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv != nil, s.port
}

func (s *Server) Stop() {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.stop()
}

func (s *Server) stop() {
	s.mu.Lock()
	srv := s.srv
	listeners := s.listeners
	s.srv, s.listeners, s.port, s.pipeID = nil, nil, 0, ""
	s.mu.Unlock()
	s.SetToken("")
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
	for _, ln := range listeners {
		_ = ln.Close()
	}
}

// validateSecurity enforces MCP spec Origin validation (DNS rebinding protection) and Bearer token authentication.
func (s *Server) validateSecurity(w http.ResponseWriter, r *http.Request) bool {
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		validOrigin := err == nil &&
			(u.Scheme == "http" || u.Scheme == "https") &&
			u.User == nil && u.Opaque == "" && u.Path == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
		host := ""
		if validOrigin {
			host = strings.ToLower(u.Hostname())
		}
		if !validOrigin || (host != "localhost" && host != "127.0.0.1" && host != "::1") {
			http.Error(w, "Forbidden Origin", http.StatusForbidden)
			return false
		}
	}
	expectedPtr := s.token.Load()
	if expectedPtr == nil || *expectedPtr == "" {
		http.Error(w, "Bridge token unavailable", http.StatusServiceUnavailable)
		return false
	}
	expected := *expectedPtr
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	provided := ""
	if len(auth) >= 7 && strings.EqualFold(auth[:7], "bearer ") {
		provided = strings.TrimSpace(auth[7:])
	}
	if len(provided) != len(expected) || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="Shell MCP"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type healthResponse struct {
	OK       bool   `json:"ok"`
	Service  string `json:"service"`
	Protocol string `json:"protocol"`
	Port     int    `json:"port"`
}

type toolsListResponse struct {
	Tools []ToolSpec `json:"tools"`
}

type errorResponse struct {
	Error string `json:"error"`
}

type mcpInitResult struct {
	ProtocolVersion string          `json:"protocolVersion"`
	Capabilities    mcpCapabilities `json:"capabilities"`
	ServerInfo      mcpServerInfo   `json:"serverInfo"`
	Instructions    string          `json:"instructions"`
}

type mcpCapabilities struct {
	Tools mcpToolsCap `json:"tools"`
}

type mcpToolsCap struct {
	ListChanged bool `json:"listChanged"`
}

type mcpServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type mcpTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpCallResult struct {
	Content [1]mcpTextContent `json:"content"`
	IsError bool              `json:"isError"`
}

var emptyObjectResult = struct{}{}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !s.validateSecurity(w, r) {
		return
	}
	_, port := s.Running()
	writeJSON(w, http.StatusOK, healthResponse{
		OK:       true,
		Service:  "shell-mcp-bridge",
		Protocol: "2025-03-26",
		Port:     port,
	})
}

func (s *Server) handleRESTTools(w http.ResponseWriter, r *http.Request) {
	if !s.validateSecurity(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, toolsListResponse{Tools: s.handler.ListTools()})
}

func (s *Server) handleRESTCall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.validateSecurity(w, r) {
		return
	}
	var body struct {
		Name       string         `json:"name"`
		Arguments  map[string]any `json:"arguments"`
		ClientName string         `json:"clientName"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil || body.Name == "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid tool call payload"})
		return
	}
	client := strings.TrimSpace(body.ClientName)
	if client == "" {
		client = strings.TrimSpace(r.Header.Get("X-Client-Name"))
	}
	if client == "" {
		client = "HTTP Agent"
	}
	out := s.handler.CallTool(r.Context(), "http", client, body.Name, body.Arguments)
	status := http.StatusOK
	if out.IsError {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, out)
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if !s.validateSecurity(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		// Streamable HTTP optional GET probe -> cleanly indicate stateless POST JSON-RPC support.
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "failed to read body"}})
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		writeJSON(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32600, Message: "invalid JSON-RPC 2.0 request"}})
		return
	}

	// JSON-RPC Notification (no ID -> 202 Accepted per MCP Streamable HTTP spec)
	if req.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	clientName := strings.TrimSpace(r.Header.Get("X-MCP-Client"))
	if clientName == "" {
		clientName = strings.TrimSpace(r.Header.Get("User-Agent"))
	}
	if clientName == "" {
		clientName = "MCP Agent"
	}

	resp := s.dispatchMCP(r.Context(), req, clientName)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) dispatchMCP(ctx context.Context, req rpcRequest, clientName string) rpcResponse {
	switch req.Method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		proto := "2025-03-26"
		if initParams.ProtocolVersion == "2024-11-05" {
			proto = "2024-11-05"
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: mcpInitResult{
				ProtocolVersion: proto,
				Capabilities:    mcpCapabilities{Tools: mcpToolsCap{ListChanged: false}},
				ServerInfo:      mcpServerInfo{Name: "Shell SSH Client", Version: s.version},
				Instructions:    "Shell SSH Client MCP Bridge. You can pass `host` (saved host name, IP, or ID) directly to shell_exec, shell_sftp_*, or shell_server_stats for automatic zero-friction connection & persistent-channel execution. Outputs are automatically redacted for secrets/PII.",
			},
		}

	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: emptyObjectResult}

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  toolsListResponse{Tools: s.handler.ListTools()},
		}

	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "missing tool name"}}
		}
		out := s.handler.CallTool(ctx, "mcp", clientName, p.Name, p.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: mcpCallResult{
				Content: [1]mcpTextContent{{Type: "text", Text: out.Text}},
				IsError: out.IsError,
			},
		}

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}
