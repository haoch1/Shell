package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// sshExecWorker keeps a single lightweight non-interactive `/bin/sh -s` SSH channel open
// so repeated MCP / telemetry commands execute in 1 RTT instead of 3-4 RTTs per channel open.
type sshExecWorker struct {
	sess   *ssh.Session
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *bufio.Reader
	closed atomic.Bool
}

// limitedBuffer caps captured bytes while continuing to accept writes so SSH channels never stall on flow control.
type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.limit > 0 {
		remain := l.limit - int64(l.buf.Len())
		if remain > 0 {
			if int64(len(p)) > remain {
				l.buf.Write(p[:remain])
				l.truncated = true
			} else {
				l.buf.Write(p)
			}
		} else if len(p) > 0 {
			l.truncated = true
		}
	}
	return len(p), nil
}

const execWorkerReadySentinel = "__SH_READY__"

// ExitStatusError represents a remote command that exited with a non-zero status code.
type ExitStatusError struct {
	Code   int
	Stderr string
}

func (e *ExitStatusError) Error() string {
	if e == nil {
		return ""
	}
	msg := strings.TrimSpace(e.Stderr)
	if msg != "" {
		return fmt.Sprintf("命令退出码 %d：%s", e.Code, msg)
	}
	return fmt.Sprintf("命令退出码 %d", e.Code)
}

func startExecWorker(ctx context.Context, client *ssh.Client) (*sshExecWorker, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Bind channel setup cancellation to the caller/session ctx rather than the 5s warm
	// timeout so a slow shell startup never tears down the shared *ssh.Client transport.
	finishSetup, err := sshChannelSetup(ctx, client)
	if err != nil {
		return nil, err
	}
	sess, err := client.NewSession()
	if err != nil {
		return nil, finishSetup(err)
	}
	ready := false
	defer func() {
		if !ready {
			_ = sess.Close()
		}
	}()
	stdin, err := sess.StdinPipe()
	if err != nil {
		return nil, finishSetup(err)
	}
	stdoutPipe, err := sess.StdoutPipe()
	if err != nil {
		return nil, finishSetup(err)
	}
	stderrPipe, err := sess.StderrPipe()
	if err != nil {
		return nil, finishSetup(err)
	}
	if err := finishSetup(sess.Start("sh -s")); err != nil {
		return nil, err
	}
	w := &sshExecWorker{
		sess:   sess,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdoutPipe, 32<<10),
		stderr: bufio.NewReaderSize(stderrPipe, 16<<10),
	}

	stop := context.AfterFunc(initCtx, func() {
		w.close()
	})
	defer stop()

	// Verify startup readiness once so noPersistentExec only triggers on init failure.
	if _, err := io.WriteString(w.stdin, "printf '\\n"+execWorkerReadySentinel+"\\n'\n"); err != nil {
		w.close()
		if initCtx.Err() != nil {
			return nil, initCtx.Err()
		}
		return nil, err
	}
	discard := limitedBuffer{limit: 4096}
	if _, err := readUntilMarker(w.stdout, execWorkerReadySentinel, &discard); err != nil {
		w.close()
		if initCtx.Err() != nil {
			return nil, initCtx.Err()
		}
		return nil, err
	}
	if !stop() || initCtx.Err() != nil {
		w.close()
		return nil, initCtx.Err()
	}
	ready = true
	return w, nil
}

func (w *sshExecWorker) isClosed() bool {
	return w == nil || w.closed.Load()
}

func (w *sshExecWorker) close() {
	if w == nil || !w.closed.CompareAndSwap(false, true) {
		return
	}
	_ = w.stdin.Close()
	_ = w.sess.Close()
}

// readUntilMarker streams lines in fixed chunks so huge single-line outputs never allocate unbounded memory.
func readUntilMarker(r *bufio.Reader, marker string, dst *limitedBuffer) (string, error) {
	markerBytes := []byte(marker)
	atLineStart := true
	for {
		frag, err := r.ReadSlice('\n')
		if atLineStart {
			if idx := bytes.Index(frag, markerBytes); idx >= 0 {
				if idx > 0 {
					_, _ = dst.Write(frag[:idx])
				}
				tail := strings.TrimSpace(string(frag[idx+len(markerBytes):]))
				for errors.Is(err, bufio.ErrBufferFull) {
					var more []byte
					more, err = r.ReadSlice('\n')
					tail += strings.TrimSpace(string(more))
				}
				return tail, nil
			}
		}
		if len(frag) > 0 {
			_, _ = dst.Write(frag)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			atLineStart = false
			continue
		}
		if err != nil {
			return "", err
		}
		atLineStart = true
	}
}

func (w *sshExecWorker) run(ctx context.Context, command string, maxBytes int64) (ExecResult, bool, error) {
	if w.isClosed() {
		return ExecResult{ExitCode: -1}, false, errors.New("worker closed")
	}
	t0 := time.Now()
	var nonceBytes [12]byte
	_, _ = rand.Read(nonceBytes[:])
	token := "__SH_MCP_END_" + hex.EncodeToString(nonceBytes[:]) + "__"
	stdoutMarker := token + ":"
	stderrMarker := token

	// Frame the command inside a POSIX subshell so cd/export/umask/set -e/exit never pollute or kill the worker.
	script := fmt.Sprintf("(\n%s\n)\n__sh_ec=$?\nprintf '\\n%s%%d\\n' \"$__sh_ec\"\nprintf '\\n%s\\n' >&2\n", command, stdoutMarker, stderrMarker)

	stop := context.AfterFunc(ctx, func() {
		w.close()
	})
	defer stop()

	writtenN, err := io.WriteString(w.stdin, script)
	if err != nil {
		w.close()
		return ExecResult{ExitCode: -1, DurationMs: time.Since(t0).Milliseconds()}, writtenN > 0, err
	}

	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	outBuf := limitedBuffer{limit: maxBytes}
	errBuf := limitedBuffer{limit: max(1, maxBytes/2)}
	var outErr, errErr error
	exitCode := 0

	var wg sync.WaitGroup
	wg.Add(2)

	// Read stdout until stdoutMarker line
	go func() {
		defer wg.Done()
		codeStr, err := readUntilMarker(w.stdout, stdoutMarker, &outBuf)
		if err != nil {
			outErr = err
			return
		}
		if n, pErr := strconv.Atoi(codeStr); pErr == nil {
			exitCode = n
		}
	}()

	// Read stderr until stderrMarker line
	go func() {
		defer wg.Done()
		_, err := readUntilMarker(w.stderr, stderrMarker, &errBuf)
		if err != nil {
			errErr = err
		}
	}()

	wg.Wait()

	stdoutStr := outBuf.buf.String()
	stderrStr := errBuf.buf.String()
	if ctx.Err() != nil {
		w.close()
		return ExecResult{
			Stdout:     strings.TrimSuffix(stdoutStr, "\n"),
			Stderr:     strings.TrimSuffix(stderrStr, "\n"),
			ExitCode:   -1,
			DurationMs: time.Since(t0).Milliseconds(),
		}, true, ctx.Err()
	}
	if outErr != nil || errErr != nil {
		w.close()
		readErr := outErr
		if readErr == nil {
			readErr = errErr
		}
		return ExecResult{
			Stdout:     strings.TrimSuffix(stdoutStr, "\n"),
			Stderr:     strings.TrimSuffix(stderrStr, "\n"),
			ExitCode:   -1,
			DurationMs: time.Since(t0).Milliseconds(),
		}, true, readErr
	}

	// Trim the single sentinel leading newline we injected before the marker (unless truncated beforehand).
	if !outBuf.truncated {
		stdoutStr = strings.TrimSuffix(stdoutStr, "\n")
	}
	if !errBuf.truncated {
		stderrStr = strings.TrimSuffix(stderrStr, "\n")
	}
	return ExecResult{
		Stdout:     stdoutStr,
		Stderr:     stderrStr,
		ExitCode:   exitCode,
		DurationMs: time.Since(t0).Milliseconds(),
	}, true, nil
}

// ConnectHeadless establishes a lightweight background SSH transport (with ProxyJump & proxy support)
// without allocating an interactive PTY, optimized for silent MCP execution even when minimized to tray.
func ConnectHeadless(ctx context.Context, cfg Config, cb Callbacks) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	client, ownedJumps, releaseJumps, stops, err := dialSSHClient(ctx, ctx, cfg, cb, nil, 0)
	if err != nil {
		return nil, err
	}

	keepCtx, stopKeep := context.WithCancel(ctx)
	s := &Session{
		client:       client,
		jumpClients:  ownedJumps,
		releaseJumps: releaseJumps,
		stops:        stops,
		sessionCtx:   keepCtx,
		stopKeep:     stopKeep,
		closedCh:     make(chan struct{}),
		tunnels:      make(map[string]*activeTunnel),
	}
	// Pre-warm the persistent `sh -s` worker concurrently while returning to the caller.
	s.startWarmExecWorkerAsync()

	keepSec := cfg.KeepAliveSec
	if keepSec <= 0 {
		keepSec = 30
	}
	go s.keepAliveLoop(keepCtx, time.Duration(keepSec)*time.Second, cb.Latency)

	go func() {
		err := client.Wait()
		s.closeWithReason(err)
		if cb.End != nil {
			if s.userClosed.Load() {
				err = nil
			} else if reason := s.closeReason.Load(); reason != nil && *reason != nil {
				err = *reason
			} else if ctx.Err() != nil {
				err = ctx.Err()
			}
			cb.End(err)
		}
	}()
	return s, nil
}

// execOneShot runs a command over a dedicated SSH session channel (used for concurrent calls or fallback).
func (s *Session) execOneShot(ctx context.Context, command string, maxBytes int64) (ExecResult, error) {
	return s.execOneShotWithSetupCtx(ctx, ctx, command, maxBytes)
}

func (s *Session) execOneShotWithSetupCtx(setupCtx, runCtx context.Context, command string, maxBytes int64) (ExecResult, error) {
	if s.closed.Load() {
		return ExecResult{}, net.ErrClosed
	}
	if setupCtx == nil {
		setupCtx = runCtx
	}
	if err := runCtx.Err(); err != nil {
		return ExecResult{}, err
	}
	t0 := time.Now()
	finishSetup, err := sshChannelSetup(setupCtx, s.client)
	if err != nil {
		return ExecResult{}, err
	}
	sess, err := s.client.NewSession()
	if err != nil {
		return ExecResult{}, finishSetup(err)
	}
	defer sess.Close()

	stdout, err := sess.StdoutPipe()
	if err != nil {
		return ExecResult{}, finishSetup(err)
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		return ExecResult{}, finishSetup(err)
	}
	if err := finishSetup(sess.Start(command)); err != nil {
		return ExecResult{}, err
	}
	stop := context.AfterFunc(runCtx, func() { sess.Close() })
	defer stop()

	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	outBuf := limitedBuffer{limit: maxBytes}
	errBuf := limitedBuffer{limit: max(1, maxBytes/2)}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = copyWithPool(&outBuf, stdout)
	}()
	go func() {
		defer wg.Done()
		_, _ = copyWithPool(&errBuf, stderr)
	}()
	wg.Wait()

	waitErr := sess.Wait()
	res := ExecResult{
		Stdout:     outBuf.buf.String(),
		Stderr:     errBuf.buf.String(),
		ExitCode:   0,
		DurationMs: time.Since(t0).Milliseconds(),
	}
	if waitErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitStatus()
			waitErr = nil
		} else {
			res.ExitCode = -1
		}
	}
	if runCtx.Err() != nil {
		return res, runCtx.Err()
	}
	return res, waitErr
}
