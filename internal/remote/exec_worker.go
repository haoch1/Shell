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

	"github.com/haoch1/Shell/internal/termbuf"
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
	if msg := strings.TrimSpace(e.Stderr); msg != "" {
		return fmt.Sprintf("命令退出码 %d：%s", e.Code, msg)
	}
	return fmt.Sprintf("命令退出码 %d", e.Code)
}

func startExecWorker(ctx context.Context, client *ssh.Client) (*sshExecWorker, error) {
	ctx = nonNilCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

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
	stop := context.AfterFunc(initCtx, w.close)
	defer stop()

	failInit := func(err error) (*sshExecWorker, error) {
		w.close()
		if initCtx.Err() != nil {
			return nil, initCtx.Err()
		}
		return nil, err
	}
	if _, err := io.WriteString(w.stdin, "printf '\\n"+execWorkerReadySentinel+"\\n'\n"); err != nil {
		return failInit(err)
	}
	discard := termbuf.LimitedBuffer{Limit: 4096}
	if _, err := readUntilMarker(w.stdout, execWorkerReadySentinel, &discard); err != nil {
		return failInit(err)
	}
	if !stop() || initCtx.Err() != nil {
		return failInit(initCtx.Err())
	}
	ready = true
	return w, nil
}

func (w *sshExecWorker) isClosed() bool { return w == nil || w.closed.Load() }

func (w *sshExecWorker) close() {
	if w == nil || !w.closed.CompareAndSwap(false, true) {
		return
	}
	_ = w.stdin.Close()
	_ = w.sess.Close()
}

func readUntilMarker(r *bufio.Reader, marker string, dst *termbuf.LimitedBuffer) (string, error) {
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
	stdoutMarker, stderrMarker := token+":", token

	script := fmt.Sprintf("(\n%s\n)\n__sh_ec=$?\nprintf '\\n%s%%d\\n' \"$__sh_ec\"\nprintf '\\n%s\\n' >&2\n", command, stdoutMarker, stderrMarker)
	stop := context.AfterFunc(ctx, w.close)
	defer stop()

	writtenN, err := io.WriteString(w.stdin, script)
	if err != nil {
		w.close()
		return ExecResult{ExitCode: -1, DurationMs: time.Since(t0).Milliseconds()}, writtenN > 0, err
	}
	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	outBuf := termbuf.LimitedBuffer{Limit: maxBytes}
	errBuf := termbuf.LimitedBuffer{Limit: max(1, maxBytes/2)}
	var outErr, errErr error
	exitCode := 0

	var wg sync.WaitGroup
	wg.Add(2)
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
	go func() {
		defer wg.Done()
		_, errErr = readUntilMarker(w.stderr, stderrMarker, &errBuf)
	}()
	wg.Wait()

	stdoutStr, stderrStr := outBuf.String(), errBuf.String()
	failErr := ctx.Err()
	if failErr == nil {
		failErr = outErr
	}
	if failErr == nil {
		failErr = errErr
	}
	if failErr != nil {
		w.close()
		return ExecResult{
			Stdout: strings.TrimSuffix(stdoutStr, "\n"), Stderr: strings.TrimSuffix(stderrStr, "\n"),
			ExitCode: -1, DurationMs: time.Since(t0).Milliseconds(),
		}, true, failErr
	}
	if !outBuf.Truncated {
		stdoutStr = strings.TrimSuffix(stdoutStr, "\n")
	}
	if !errBuf.Truncated {
		stderrStr = strings.TrimSuffix(stderrStr, "\n")
	}
	return ExecResult{Stdout: stdoutStr, Stderr: stderrStr, ExitCode: exitCode, DurationMs: time.Since(t0).Milliseconds()}, true, nil
}

// ConnectHeadless establishes a lightweight background SSH transport without allocating an interactive PTY.
func ConnectHeadless(ctx context.Context, cfg Config, cb Callbacks) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, ownedJumps, releaseJumps, stops, err := dialSSHClient(ctx, ctx, cfg, cb, nil, 0)
	if err != nil {
		return nil, err
	}
	s := newSession(ctx, client, ownedJumps, releaseJumps, stops, false)
	s.warmExecWorker(true)
	keepSec := cfg.KeepAliveSec
	if keepSec <= 0 {
		keepSec = 30
	}
	go s.keepAliveLoop(s.sessionCtx, time.Duration(keepSec)*time.Second, cb.Latency)
	go s.watchExit(ctx, client.Wait, cb.End)
	return s, nil
}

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
	outBuf := termbuf.LimitedBuffer{Limit: maxBytes}
	errBuf := termbuf.LimitedBuffer{Limit: max(1, maxBytes/2)}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = copyWithPool(&outBuf, stdout) }()
	go func() { defer wg.Done(); _, _ = copyWithPool(&errBuf, stderr) }()
	wg.Wait()

	waitErr := sess.Wait()
	res := ExecResult{Stdout: outBuf.String(), Stderr: errBuf.String(), DurationMs: time.Since(t0).Milliseconds()}
	if waitErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode, waitErr = exitErr.ExitStatus(), nil
		} else {
			res.ExitCode = -1
		}
	}
	if runCtx.Err() != nil {
		return res, runCtx.Err()
	}
	return res, waitErr
}
