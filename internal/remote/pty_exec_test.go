package remote

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestCleanPTYTextAndPromptDetection(t *testing.T) {
	// 1. ANSI colors, title OSC, and spinner carriage-return overwrites collapse cleanly.
	raw := []byte("\x1b]0;user@srv:~\x07ls -la\r\n" +
		"\x1b[32mhello\x1b[0m\x1b[2Cworld\r\n" +
		"Downloading 10%\rDownloading 50%\rDownloading 100%\r\n" +
		"user@srv:~/app$ ")
	cleaned := cleanPTYText(raw)
	if strings.Contains(cleaned, "10%") || !strings.Contains(cleaned, "Downloading 100%") {
		t.Fatalf("expected spinner carriage-return overwrite to keep final line, got %q", cleaned)
	}
	if !strings.Contains(cleaned, "hello  world") {
		t.Fatalf("expected CSI cursor-forward to render spaces cleanly, got %q", cleaned)
	}

	lastLine := extractLastNonEmptyLine(cleaned)
	if !looksLikeInteractivePromptLine(lastLine, "user@srv:~$ ") {
		t.Fatalf("expected prompt %q after cd to be detected as idle shell prompt", lastLine)
	}
	stripped := stripEchoAndPrompt(cleaned, "ls -la", lastLine)
	if stripped != "hello  world\nDownloading 100%" {
		t.Fatalf("unexpected stripped output: %q", stripped)
	}

	// 2. Password, confirmation [Y/n], and shell continuation prompts MUST NOT be treated as finished!
	for _, nonDone := range []string{
		"[sudo] password for alice: ",
		"Do you want to continue? [Y/n] ",
		"Are you sure you want to continue connecting (yes/no/[fingerprint])? ",
		"Enter passphrase for key '/root/.ssh/id_ed25519': ",
		"Delete file? ",
		"> ",
		"dquote> ",
	} {
		if looksLikeInteractivePromptLine(nonDone, "alice@host:~$ ") {
			t.Fatalf("must NOT mistake interactive/continuation prompt %q for finished command prompt", nonDone)
		}
	}

	// 3. Passive OSC 133/633;D extraction.
	if ok, code := detectOSCDone([]byte("ok\r\n\x1b]133;D;2\x07alice@host:~$ ")); !ok || code != 2 {
		t.Fatalf("expected OSC 133;D;2 -> (true, 2), got (%v, %d)", ok, code)
	}
	if ok, code := detectOSCDone([]byte("ok\r\n\x1b]633;D\x1b\\alice@host:~$ ")); !ok || code != 0 {
		t.Fatalf("expected OSC 633;D -> (true, 0), got (%v, %d)", ok, code)
	}
}

func TestSessionExecInPTYInteractiveLifecycle(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	s := &Session{
		input:    pw,
		ptyReady: make(chan struct{}),
	}
	close(s.ptyReady)

	// Simulate an interactive shell sitting at its initial prompt.
	s.appendRing([]byte("deploy@prod:~$ "))
	if !s.IsPromptIdle() {
		t.Fatal("expected initial prompt session to report idle")
	}

	// Simulated remote shell goroutine reading stdin and writing live PTY bytes back to s.appendRing.
	go func() {
		buf := make([]byte, 512)
		for {
			n, err := pr.Read(buf)
			if err != nil {
				return
			}
			in := string(buf[:n])
			switch {
			case strings.Contains(in, "uname -a"):
				s.appendRing([]byte("uname -a\r\nLinux prod 6.8.0 x86_64\r\ndeploy@prod:~$ "))
			case strings.Contains(in, "false_osc"):
				s.appendRing([]byte("false_osc\r\npermission denied\r\n\x1b]133;D;1\x07deploy@prod:~$ "))
			case strings.Contains(in, "wait_prompt"):
				s.appendRing([]byte("wait_prompt\r\nContinue? [Y/n] "))
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	var streamed []string
	res, err := s.ExecInPTY(ctx, "uname -a", 64<<10, func(preview string) {
		streamed = append(streamed, preview)
	})
	if err != nil {
		t.Fatalf("ExecInPTY(uname -a) failed: %v", err)
	}
	if !res.Interactive || res.StillRunning || res.ExitCode != 0 || !strings.Contains(res.Output, "Linux prod 6.8.0 x86_64") {
		t.Fatalf("unexpected ExecInPTY result: %+v", res)
	}

	// OSC 133;D exit code propagation.
	resOSC, err := s.ExecInPTY(ctx, "false_osc", 64<<10, nil)
	if err != nil {
		t.Fatalf("ExecInPTY(false_osc) failed: %v", err)
	}
	if resOSC.ExitCode != 1 || !strings.Contains(resOSC.Output, "permission denied") {
		t.Fatalf("expected OSC exit code 1 with captured output, got %+v", resOSC)
	}

	// Timeout while command asks [Y/n] MUST return StillRunning=true and preserve partial output (without error!).
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer waitCancel()
	resWait, err := s.ExecInPTY(waitCtx, "wait_prompt", 64<<10, nil)
	if err != nil {
		t.Fatalf("expected timeout during interactive prompt to return nil error + StillRunning, got %v", err)
	}
	if !resWait.StillRunning || !strings.Contains(resWait.Output, "Continue? [Y/n]") {
		t.Fatalf("expected StillRunning=true with [Y/n] output, got %+v", resWait)
	}

	// Alt-screen fullscreen TUI (vim) must immediately refuse PTY injection with ErrPTYBusy.
	s.appendRing([]byte("\x1b[?1049h~ VIM"))
	if _, err := s.ExecInPTY(ctx, "pwd", 64<<10, nil); err != ErrPTYBusy {
		t.Fatalf("expected ErrPTYBusy while inside alternate-screen TUI, got %v", err)
	}
}
