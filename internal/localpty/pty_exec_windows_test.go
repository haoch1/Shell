//go:build windows

package localpty

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLocalPTY_ExecInPTYRealConPTY(t *testing.T) {
	cmdShell, err := ResolveShell("cmd")
	if err != nil {
		t.Fatalf("ResolveShell(cmd) failed: %v", err)
	}

	sess, err := Start(Options{
		Command: cmdShell.Command,
		Args:    cmdShell.Args,
		Cwd:     t.TempDir(),
		Cols:    90,
		Rows:    28,
	})
	if err != nil {
		t.Fatalf("Start(cmd.exe) failed: %v", err)
	}
	defer sess.Close()

	// Wait for cmd.exe ConPTY initial prompt to settle.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && !sess.IsPromptIdle() {
		time.Sleep(50 * time.Millisecond)
	}
	if !sess.IsPromptIdle() {
		t.Fatalf("cmd.exe ConPTY never reached idle prompt; recent=%q", sess.RecentOutput(20))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	// Test both standard output and long soft-wrapped command line (>90 cols)
	res, err := sess.ExecInPTY(ctx, "echo SHELL_LIVE_CONPTY_OK", 64<<10, nil)
	if err != nil {
		t.Fatalf("ExecInPTY failed: %v", err)
	}
	if !res.Interactive || res.StillRunning || !strings.Contains(res.Output, "SHELL_LIVE_CONPTY_OK") {
		t.Fatalf("unexpected ConPTY ExecInPTY result: %+v", res)
	}

	longArg := strings.Repeat("A", 75)
	resWrap, err := sess.ExecInPTY(ctx, "echo WRAP_OK_"+longArg, 64<<10, nil)
	if err != nil {
		t.Fatalf("ExecInPTY(wrapped) failed: %v", err)
	}
	if !resWrap.Interactive || !strings.Contains(resWrap.Output, "WRAP_OK_"+longArg) {
		t.Fatalf("unexpected wrapped ConPTY ExecInPTY result: %+v", resWrap)
	}

	// Output > maxBytes (small 1 KiB cap) must still detect prompt in the 8 KiB sliding tail instead of timing out!
	resBig, err := sess.ExecInPTY(ctx, `for /L %i in (1,1,80) do @echo LINE_%i_012345678901234567890123456789`, 1024, nil)
	if err != nil {
		t.Fatalf("ExecInPTY(oversized) failed: %v", err)
	}
	if resBig.StillRunning {
		t.Fatalf("ExecInPTY(oversized) timed out instead of detecting prompt in sliding tail: %+v", resBig)
	}
	if !strings.Contains(resBig.Output, "已截断") {
		t.Fatalf("expected truncation marker for oversized output, got %q", resBig.Output)
	}

	// Exiting the local shell mid-command must return promptly via <-s.done instead of hanging until deadline!
	exitCtx, exitCancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer exitCancel()
	t0 := time.Now()
	_, err = sess.ExecInPTY(exitCtx, "exit", 4096, nil)
	if err == nil {
		t.Fatal("expected error when local shell exits mid-command")
	}
	if time.Since(t0) > 3500*time.Millisecond {
		t.Fatalf("ExecInPTY took too long to return after shell exit: %v", time.Since(t0))
	}
}
