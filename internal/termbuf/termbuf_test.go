package termbuf

import (
	"bytes"
	"strings"
	"testing"
)

func TestRingDECPrivateModeStateMachine(t *testing.T) {
	cases := []struct {
		name      string
		chunks    []string
		wantAlt   bool
		wantPaste bool
	}{
		{"plain", []string{"root@host:~# "}, false, false},
		{"sgr colors ignored", []string{"\x1b[32mhello\x1b[0m\r\n"}, false, false},
		{"enter alt 1049", []string{"\x1b[?1049hvim"}, true, false},
		{"exit alt 1049", []string{"\x1b[?1049hvim", "\x1b[?1049l$ "}, false, false},
		{"enter alt 47 and 1047", []string{"\x1b[?47h", "\x1b[?47l", "\x1b[?1047h"}, true, false},
		{"split chunk inside sequence", []string{"\x1b", "[", "?", "1049", "h$ "}, true, false},
		{"combined alt and paste", []string{"\x1b[?1000;1049;2004h"}, true, true},
		{"disable paste only", []string{"\x1b[?1049;2004h", "\x1b[?2004l"}, true, false},
		{"interrupted escape", []string{"\x1b[?1049\x1b[?2004h"}, false, true},
		{"back to back esc", []string{"\x1b\x1b[?1049h"}, true, false},
		{"rollover past cap preserves mode", []string{"\x1b[?1049h", strings.Repeat("a", 1200), "\r\n$ "}, true, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRing(512)
			for _, c := range tc.chunks {
				r.Append([]byte(c))
			}
			if r.InAltScreen() != tc.wantAlt {
				t.Fatalf("InAltScreen = %v, want %v", r.InAltScreen(), tc.wantAlt)
			}
			if r.BracketedPaste() != tc.wantPaste {
				t.Fatalf("BracketedPaste = %v, want %v", r.BracketedPaste(), tc.wantPaste)
			}
		})
	}
}

func TestRingAppendZeroAllocs(t *testing.T) {
	r := NewRing(64 << 10)
	// Warm up ring backing slice once.
	r.Append([]byte("init"))
	chunk := bytes.Repeat([]byte("\x1b[32mhello world\x1b[0m\r\n"), 200)
	allocs := testing.AllocsPerRun(200, func() {
		r.Append(chunk)
	})
	if allocs != 0 {
		t.Fatalf("Ring.Append allocated %.1f times per call (expected 0)", allocs)
	}
}

func TestHelpers(t *testing.T) {
	if got := ExtractLastNonEmptyLine("line1\nline2\n   \n\n"); got != "line2" {
		t.Fatalf("ExtractLastNonEmptyLine = %q, want %q", got, "line2")
	}
	if got := ExtractLastNonEmptyLine("only"); got != "only" {
		t.Fatalf("ExtractLastNonEmptyLine(single) = %q", got)
	}
	if got := ExtractLastNonEmptyLine("  \n\t\n"); got != "" {
		t.Fatalf("ExtractLastNonEmptyLine(blank) = %q", got)
	}
	if got := ExpandCSICursorRight("a\x1b[3Cb\x1b[Cc\x1b[20Cd"); got != "a   b c d" {
		t.Fatalf("ExpandCSICursorRight = %q", got)
	}
	if ok, code := DetectOSCDone([]byte("ok\r\n\x1b]133;D;7\x07$ ")); !ok || code != 7 {
		t.Fatalf("DetectOSCDone = (%v, %d), want (true, 7)", ok, code)
	}
	if ok, _ := DetectOSCDone([]byte("plain text no osc")); ok {
		t.Fatal("DetectOSCDone matched plain text")
	}
}
