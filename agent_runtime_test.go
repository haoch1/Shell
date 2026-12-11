//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haoch1/Shell/internal/agentbridge"
	"github.com/haoch1/Shell/internal/local"
	"github.com/haoch1/Shell/internal/security"
)

func TestAgentBridgeConfigAndTokenLifecycle(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	app := &App{}
	app.bridge = agentbridge.New(app, "test")
	t.Cleanup(func() { app.stopAgentBridge(true) })
	for _, badPort := range []int{0, 1023, 65536} {
		view, err := app.SaveAgentConfig(local.AgentConfig{Port: badPort})
		if err != nil || view.Port != 17822 || view.Running {
			t.Fatalf("invalid port %d did not use the default: port=%d, err=%v", badPort, view.Port, err)
		}
	}
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := local.DefaultAgentConfig()
	cfg.Enabled, cfg.Port = true, probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	first, err := app.SaveAgentConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	changed := cfg
	changed.Port = busy.Addr().(*net.TCPAddr).Port
	if _, err := app.SaveAgentConfig(changed); err == nil {
		t.Fatal("accepted an occupied port")
	}
	after, err := app.GetAgentStatus()
	saved, readErr := local.LoadAgentConfig()
	if err != nil || readErr != nil || !after.Running || after.Port != cfg.Port || saved.Port != cfg.Port {
		t.Fatalf("failed rebind changed listener or saved port: running=%t, ports=%d/%d, err=%v/%v", after.Running, after.Port, saved.Port, err, readErr)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := app.SaveAgentConfig(cfg); err != nil {
				t.Errorf("save: %v", err)
			}
		})
		wg.Go(func() {
			if _, err := app.RotateAgentToken(); err != nil {
				t.Errorf("rotate: %v", err)
			}
		})
	}
	wg.Wait()
	discovery, token, err := local.ReadBridgeCredentials()
	if err != nil || discovery.Port != cfg.Port || token == first.Token {
		t.Fatalf("discovery and latest rotation disagree: port=%d err=%v", discovery.Port, err)
	}
	for _, tc := range []struct {
		token string
		code  int
	}{{token, http.StatusOK}, {first.Token, http.StatusUnauthorized}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/v1/health", cfg.Port), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tc.token)
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.code {
			t.Fatalf("health status=%d, want %d", resp.StatusCode, tc.code)
		}
	}
	app.stopAgentBridge(true)
	if _, err := app.SaveAgentConfig(cfg); err == nil {
		t.Fatal("shutdown allowed a pending settings save to restart the bridge")
	}
	if _, _, err := local.ReadBridgeCredentials(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shutdown left a published runtime: %v", err)
	}
}

func TestLocalTerminalAgentToolsPolicyRedactionAndRecentOutput(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	app := newApp()
	defer app.disconnectAllSessions()

	const sid = "local-agent-test-1"
	if _, err := app.StartLocalTerminal(sid, "cmd", t.TempDir(), 90, 28); err != nil {
		t.Fatalf("StartLocalTerminal(cmd) failed: %v", err)
	}

	// 1. Default trusted policy allows read-only local shell_exec and redacts secrets in stdout.
	secretToken := "sk-live-abcdef1234567890abcdef1234567890"
	out := app.CallTool(context.Background(), "mcp", "Test MCP Client", "shell_exec", map[string]any{
		"sessionId": sid,
		"command":   "echo LOCAL_OK token=" + secretToken,
	})
	if out.IsError {
		t.Fatalf("local shell_exec failed: %s", out.Text)
	}
	var res struct {
		SessionID     string `json:"sessionId"`
		ExitCode      int    `json:"exitCode"`
		Stdout        string `json:"stdout"`
		Stderr        string `json:"stderr"`
		RedactedCount int    `json:"redactedCount"`
	}
	if err := json.Unmarshal([]byte(out.Text), &res); err != nil {
		t.Fatalf("invalid shell_exec json: %v (%s)", err, out.Text)
	}
	if res.SessionID != sid || res.ExitCode != 0 || !strings.Contains(res.Stdout, "LOCAL_OK") {
		t.Fatalf("unexpected local shell_exec result: %+v", res)
	}
	if strings.Contains(res.Stdout, secretToken) || res.RedactedCount == 0 {
		t.Fatalf("expected secret in local shell_exec stdout to be redacted, got %+v", res)
	}

	// 2. Policy enforcement: readonly mode blocks mutating local commands and DenyPatterns block matches.
	roCfg := local.DefaultAgentConfig()
	roCfg.Policy.Mode = security.ModeReadOnly
	roCfg.Policy.DenyPatterns = []string{"whoami*"}
	app.setCachedAgentConfig(roCfg)

	deniedMut := app.CallTool(context.Background(), "mcp", "Test MCP Client", "shell_exec", map[string]any{
		"sessionId": sid,
		"command":   "mkdir forbidden_dir_test",
	})
	if !deniedMut.IsError || deniedMut.Decision != "policy-deny" {
		t.Fatalf("expected readonly mode to deny mutating local command, got %+v", deniedMut)
	}
	deniedPat := app.CallTool(context.Background(), "mcp", "Test MCP Client", "shell_exec", map[string]any{
		"sessionId": sid,
		"command":   "whoami",
	})
	if !deniedPat.IsError || deniedPat.Decision != "policy-deny" {
		t.Fatalf("expected DenyPatterns to block local command, got %+v", deniedPat)
	}
	deniedSend := app.CallTool(context.Background(), "mcp", "Test MCP Client", "shell_send_terminal", map[string]any{
		"sessionId": sid,
		"command":   "mkdir blocked_pty_dir",
	})
	if !deniedSend.IsError || deniedSend.Decision != "policy-deny" {
		t.Fatalf("expected readonly mode to deny mutating shell_send_terminal, got %+v", deniedSend)
	}

	// 3. Allowed shell_send_terminal writes to ConPTY with \r and shell_read_terminal reads redacted ring output.
	allowCfg := local.DefaultAgentConfig()
	app.setCachedAgentConfig(allowCfg)

	sent := app.CallTool(context.Background(), "mcp", "Test MCP Client", "shell_send_terminal", map[string]any{
		"sessionId": sid,
		"command":   "echo RING_READ_OK_42 key=" + secretToken,
		"enter":     true,
	})
	if sent.IsError {
		t.Fatalf("local shell_send_terminal failed: %s", sent.Text)
	}

	deadline := time.Now().Add(6 * time.Second)
	var readOut string
	var readRedacted int
	for time.Now().Before(deadline) {
		r := app.CallTool(context.Background(), "mcp", "Test MCP Client", "shell_read_terminal", map[string]any{
			"sessionId": sid,
			"lines":     50,
		})
		if !r.IsError && strings.Contains(r.Text, "RING_READ_OK_42") {
			readOut = r.Text
			readRedacted = r.RedactedCount
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if !strings.Contains(readOut, "RING_READ_OK_42") {
		t.Fatalf("shell_read_terminal did not observe local PTY output; last=%q", readOut)
	}
	if strings.Contains(readOut, secretToken) || readRedacted == 0 {
		t.Fatalf("expected secret in local PTY output to be redacted; out=%q redacted=%d", readOut, readRedacted)
	}
}
