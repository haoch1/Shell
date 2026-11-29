//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/haoch1/Shell/internal/agentbridge"
	"github.com/haoch1/Shell/internal/local"
	"github.com/haoch1/Shell/internal/security"
)

func TestSetAgentPermissionModePreservesBridgeState(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	app := &App{}
	app.bridge = agentbridge.New(app, "fixture")
	// This represents an enabled desktop configuration whose listener is currently down.
	want := local.DefaultAgentConfig()
	want.Enabled, want.Port, want.ExecMode = true, 24459, "visible"
	want.Policy.Mode = security.ModeFullAuto
	want.Policy.DenyPatterns = []string{"fixture-rule"}
	want.Redaction.CustomPatterns = []string{"fixture-mask"}
	if _, err := local.SaveAgentConfig(want); err != nil {
		t.Fatal(err)
	}
	app.setCachedAgentConfig(want)
	check := func() {
		t.Helper()
		got, err := local.LoadAgentConfig()
		if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(app.getCachedAgentConfig(), want) {
			t.Fatalf("persisted or cached policy differs from expected configuration: %v", err)
		}
		if running, _ := app.bridge.Running(); running {
			t.Fatal("permission selection started the MCP bridge")
		}
	}
	for _, mode := range []string{"", "unknown"} {
		if _, err := app.SetAgentPermissionMode(mode); err == nil {
			t.Fatalf("accepted unavailable quick mode %q", mode)
		}
		check()
	}
	tokenPath := filepath.Join(root, "Shell", "security", "agent-token.dpapi")
	var originalToken []byte
	for i, mode := range []security.PermissionMode{security.ModeReadOnly, security.ModeAskAll, security.ModeSmart, security.ModeTrusted, security.ModeFullAuto} {
		if i == 1 {
			if _, err := local.EnsureAgentToken(); err != nil {
				t.Fatal(err)
			}
			var err error
			originalToken, err = os.ReadFile(tokenPath)
			if err != nil {
				t.Fatal(err)
			}
		}
		view, err := app.SetAgentPermissionMode(string(mode))
		if err != nil || view.Policy.Mode != mode || !view.Enabled || view.Running || view.Port != want.Port || view.Token != "" {
			t.Fatalf("bad permission status for %s: %v", mode, err)
		}
		want.Policy.Mode = mode
		check()
		token, err := os.ReadFile(tokenPath)
		if originalToken == nil {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("created a token while changing permission: %v", err)
			}
		} else if err != nil || !bytes.Equal(token, originalToken) {
			t.Fatalf("changed an existing token: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "Shell", "runtime", "bridge.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published a discovery record for a stopped listener: %v", err)
	}
}

func TestQuickControlsPreserveDamagedAgentConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	app := &App{}
	app.bridge = agentbridge.New(app, "fixture")
	p := filepath.Join(root, "Shell", "config", "agent.json")
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	damaged := []byte("malformed fixture")
	if err := os.WriteFile(p, damaged, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SetAgentPermissionMode("readonly"); err == nil {
		t.Fatal("updated unreadable agent.json")
	}
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, damaged) {
		t.Fatalf("replaced unreadable agent.json: %v", err)
	}
}
