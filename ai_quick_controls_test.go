//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/haoch1/Shell/internal/agentbridge"
	"github.com/haoch1/Shell/internal/local"
	"github.com/haoch1/Shell/internal/security"
)

func TestSetAIModelPreservesProviderSettings(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	app := &App{}
	want := local.AISettings{
		Mode: "api", Endpoint: "https://provider.example/v1/", Model: "first", APIKey: "fixture-key",
		CLICommand: `C:\Fixture\CLI.exe`, CLIArgs: "--fixture", CLIModel: "cli-first",
	}
	if err := local.SaveAI(want); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		got, err := local.LoadAI()
		if err != nil || got != want {
			t.Fatalf("unexpected persisted AI settings (read error: %v)", err)
		}
	}
	for _, selection := range [][3]string{
		{"api", "https://provider.example/other", "wrong"},
		{"cli", want.CLICommand, "wrong"},
		{"other", want.Endpoint, "wrong"},
		{"api", " /// ", "wrong"},
		{"api", want.Endpoint, " "},
		{"api", want.Endpoint, "invalid\nmodel"},
	} {
		if _, err := app.SetAIModel(selection[0], selection[1], selection[2]); err == nil {
			t.Fatalf("accepted invalid %s model selection", selection[0])
		}
		check()
	}
	view, err := app.SetAIModel("api", " https://provider.example/v1/// ", "api-second")
	if err != nil || !view.HasKey || view.Model != "api-second" || view.Mode != "api" {
		t.Fatalf("API model selection failed: %v", err)
	}
	want.Model = "api-second"
	check()

	want.Mode = "cli"
	if err := local.SaveAI(want); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SetAIModel("api", want.Endpoint, "stale-api"); err == nil {
		t.Fatal("applied an API selection after a switch to CLI")
	}
	if _, err := app.SetAIModel("cli", `C:\Other\CLI.exe`, "wrong"); err == nil {
		t.Fatal("matched a different CLI installation with the same filename")
	}
	check()
	for _, model := range []string{"cli-second", ""} {
		view, err := app.SetAIModel("cli", strings.ToLower(want.CLICommand), model)
		if err != nil || !view.Ready || view.Mode != "cli" || view.CLIModel != model {
			t.Fatalf("CLI model selection failed: %v", err)
		}
		want.CLIModel = model
		check()
	}
}

func TestAIModelAndProviderSaveAreSerialized(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	app := &App{}
	for range 8 {
		const endpoint = "https://provider.example/v1"
		if err := app.SaveAIConfig(AIConfigInput{Mode: "api", Endpoint: endpoint, Model: "original", APIKey: "fixture"}); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		picked := make(chan error, 1)
		go func() {
			<-start
			_, err := app.SetAIModel("api", endpoint, "picked")
			picked <- err
		}()
		close(start)
		err := app.SaveAIConfig(AIConfigInput{Mode: "cli", CLICommand: "fixture", CLIModel: "cli-new"})
		pickErr := <-picked
		if err != nil {
			t.Fatal(err)
		}
		wantModel := "original"
		if pickErr == nil {
			wantModel = "picked"
		}
		s, err := local.LoadAI()
		if err != nil || s.Mode != "cli" || s.Model != wantModel || s.CLIModel != "cli-new" || s.APIKey != "fixture" {
			t.Fatalf("concurrent saves lost a committed change: %v", err)
		}
	}
}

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

func TestQuickControlsPreserveDamagedSettings(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", root)
	app := &App{}
	app.bridge = agentbridge.New(app, "fixture")
	for _, tc := range []struct {
		file string
		set  func() error
	}{
		{filepath.Join("security", "ai.dpapi"), func() error {
			_, err := app.SetAIModel("api", "https://provider.example/v1", "second")
			return err
		}},
		{filepath.Join("config", "agent.json"), func() error {
			_, err := app.SetAgentPermissionMode("readonly")
			return err
		}},
	} {
		p := filepath.Join(root, "Shell", tc.file)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		damaged := []byte("malformed fixture")
		if err := os.WriteFile(p, damaged, 0600); err != nil {
			t.Fatal(err)
		}
		if err := tc.set(); err == nil {
			t.Fatalf("updated unreadable settings: %s", tc.file)
		}
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, damaged) {
			t.Fatalf("replaced unreadable %s: %v", tc.file, err)
		}
	}
}
