//go:build windows

package main

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/haoch1/Shell/internal/security"
)

func TestAgentMirrorLabelForVisibleSessions(t *testing.T) {
	for _, tc := range []struct {
		source, mode string
		gui          bool
		want         string
	}{
		{"mcp", "silent", true, ""},
		{"mcp", "visible", false, ""},
		{"mcp", "visible", true, "MCP · Client"},
		{"http", "visible", true, "MCP · Client"},
	} {
		if label := agentMirrorLabel(tc.source, "Client", tc.mode, tc.gui); label != tc.want {
			t.Errorf("%s/%s/gui=%t: got %q, want %q", tc.source, tc.mode, tc.gui, label, tc.want)
		}
	}
	label := agentMirrorLabel("mcp", "\x1b[35mClient\x1b[0m\r\n\a", "visible", true)
	if !strings.HasPrefix(label, "MCP · ") || !strings.Contains(label, "Client") || strings.IndexFunc(label, unicode.IsControl) >= 0 {
		t.Errorf("unsafe or unreadable client label: %q", label)
	}
}

func TestTerminalMirrorFormattedOutput(t *testing.T) {
	const secret = "sk-test-0123456789abcdefghijklmnopqrstuv"
	cfg := security.DefaultRedactionConfig()
	line := mirrorCommandLine("MCP · Client", "echo "+secret+" \x1b[35mhello\x1b[0m\a\r", cfg)
	if strings.Contains(line, secret) || !strings.Contains(line, "[REDACTED:") || !strings.Contains(line, "[MCP · Client]") || !strings.Contains(line, "hello") {
		t.Fatal("command line lost its source, command text, or secret mask")
	}
	result := mirrorCommandResult("first\nsecond\x1b[35m\a", "notice\r\nnext", 7, 48, nil, cfg)
	for _, want := range []string{"first\r\nsecond", "notice\r\nnext", "[exit 7 · 48ms]"} {
		if !strings.Contains(result, want) {
			t.Errorf("result missing %q: %q", want, result)
		}
	}
	sgr := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, formatted := range []string{line, result} {
		if !sgr.MatchString(formatted) || strings.Contains(formatted, "\x1b[35m") {
			t.Error("expected only Shell styling to remain")
		}
		plain := strings.ReplaceAll(sgr.ReplaceAllString(formatted, ""), "\r\n", "")
		if strings.IndexFunc(plain, unicode.IsControl) >= 0 {
			t.Errorf("terminal control survived formatting: %q", plain)
		}
	}

	// The selected terminal receives both frames in order, even without a Wails context.
	selected := &termWSConn{outCh: make(chan []byte, 2), done: make(chan struct{})}
	other := &termWSConn{outCh: make(chan []byte, 2), done: make(chan struct{})}
	entry := &liveSession{}
	app := &App{
		live: map[string]*liveSession{"selected": entry},
		ws:   &termWSServer{conns: map[string]*termWSConn{"selected": selected, "other": other}},
	}
	app.mirrorToTerminal("selected", entry, line)
	app.mirrorToTerminal("selected", entry, result)
	app.live["selected"] = &liveSession{}
	app.mirrorToTerminal("selected", entry, "stale session")
	if len(other.outCh) != 0 || len(selected.outCh) != 2 {
		t.Fatal("mirror wrote to the wrong terminal or dropped a frame")
	}
	if string(<-selected.outCh) != line || string(<-selected.outCh) != result {
		t.Fatal("mirror reordered or changed display frames")
	}
}

func TestTerminalMirrorRedactsStreamAndTransportError(t *testing.T) {
	const secret = "sk-test-0123456789abcdefghijklmnopqrstuv"
	// A color change mid-token must leave the visible credential fully masked.
	styled := "sk-\x1b[35mtest-0123456789abcdefghijklmnopqrstuv\x1b[0m"
	cfg := security.DefaultRedactionConfig()
	line := mirrorCommandLine("MCP · Client", "echo "+styled, cfg)
	result := mirrorCommandResult(styled, "", 0, 2, nil, cfg)
	failed := mirrorCommandResult("", "", -1, 3, errors.New("fixture transport error: "+secret), cfg)
	for _, displayed := range []string{line, result, failed} {
		if strings.Contains(displayed, "0123456789abcdefghijklmnopqrstuv") || !strings.Contains(displayed, "[REDACTED:") {
			t.Fatal("formatted output exposed a credential or omitted its mask")
		}
	}
	if !strings.Contains(failed, "fixture transport error") || strings.Contains(failed, "[exit 0") {
		t.Fatal("transport error was hidden or reported as success")
	}
}

func TestTerminalMirrorRejectsControlAndBidiInClientName(t *testing.T) {
	const bidi = "Bad\u202eName"
	label := agentMirrorLabel("mcp", bidi, "visible", true)
	if !utf8.ValidString(label) || strings.ContainsRune(label, '\u202e') {
		t.Fatalf("expected bidi control removed from label: %q", label)
	}
}
