package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// --- Requirement 1: Persistent sh -s Exec Worker Tests ---

type customExecServer struct {
	listener     net.Listener
	server       *ssh.ServerConfig
	shOpens      atomic.Int32
	oneShotOpens atomic.Int32
	oneShotCmds  []string
	mu           sync.Mutex
	onSh         func(ch ssh.Channel)
	onOneShot    func(ch ssh.Channel, cmd string)
	onShell      func(ch ssh.Channel)
	onKeepAlive  func(req *ssh.Request)
	onGlobal     func(req *ssh.Request) bool
	onChannel    func(ch ssh.NewChannel) bool
	onRequest    func(req *ssh.Request) bool
	clientVer    atomic.Value
	workers      sync.WaitGroup
	clients      sync.Map
}

func startCustomExecSSH(t *testing.T, host ssh.Signer, cfgFn func(*ssh.ServerConfig)) *customExecServer {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sc := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if meta.User() == "test" && string(pass) == "unit-password" {
				return nil, nil
			}
			return nil, errors.New("bad password")
		},
	}
	if cfgFn != nil {
		cfgFn(sc)
	}
	sc.AddHostKey(host)
	srv := &customExecServer{listener: l, server: sc}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			sock, err := l.Accept()
			if err != nil {
				return
			}
			srv.clients.Store(sock, true)
			srv.workers.Add(1)
			go func() {
				defer srv.workers.Done()
				defer srv.clients.Delete(sock)
				defer sock.Close()
				conn, channels, requests, err := ssh.NewServerConn(sock, srv.server)
				if err != nil {
					return
				}
				srv.clientVer.Store(string(conn.ClientVersion()))
				defer conn.Close()
				go func() {
					for req := range requests {
						if srv.onGlobal != nil && srv.onGlobal(req) {
							continue
						}
						if req.Type == "keepalive@openssh.com" {
							if srv.onKeepAlive != nil {
								srv.onKeepAlive(req)
							} else {
								req.Reply(true, nil)
							}
						} else {
							req.Reply(false, nil)
						}
					}
				}()
				for c := range channels {
					if srv.onChannel != nil && srv.onChannel(c) {
						continue
					}
					if c.ChannelType() != "session" {
						c.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, reqs, err := c.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer ch.Close()
						for req := range reqs {
							if srv.onRequest != nil && srv.onRequest(req) {
								continue
							}
							switch req.Type {
							case "pty-req", "env":
								req.Reply(true, nil)
							case "shell":
								req.Reply(true, nil)
								if srv.onShell != nil {
									srv.onShell(ch)
								} else {
									_, _ = io.Copy(ch, ch)
								}
								return
							case "exec":
								var p struct{ Command string }
								if ssh.Unmarshal(req.Payload, &p) != nil {
									req.Reply(false, nil)
									continue
								}
								req.Reply(true, nil)
								if p.Command == "sh -s" {
									srv.shOpens.Add(1)
									if srv.onSh != nil {
										srv.onSh(ch)
									}
								} else {
									srv.oneShotOpens.Add(1)
									srv.mu.Lock()
									srv.oneShotCmds = append(srv.oneShotCmds, p.Command)
									srv.mu.Unlock()
									if srv.onOneShot != nil {
										srv.onOneShot(ch, p.Command)
									} else {
										_, _ = io.WriteString(ch, "oneshot:"+p.Command)
										_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
									}
								}
								return
							default:
								req.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		l.Close()
		<-stopped
		srv.clients.Range(func(k, _ any) bool { k.(net.Conn).Close(); return true })
		srv.workers.Wait()
	})
	return srv
}

// emulateSubshellSh simulates a stateful POSIX `sh -s` worker where `( ... )` runs in an isolated
// subshell (so `cd`, `export`, `exit N` do NOT mutate outer state), while `{ ... }` would leak.
func emulateSubshellSh(ch ssh.Channel, onCommand func(cmd string, inSubshell bool, cwd *string, env map[string]string) (stdout, stderr string, exitCode int, crash bool)) {
	r := bufio.NewReader(ch)
	cwd := "/home/test"
	env := map[string]string{}
	inBlock := false
	inSubshell := false
	var cmdLines []string
	var lastOut, lastErr string
	lastEC := 0
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.Contains(trimmed, execWorkerReadySentinel):
			_, _ = io.WriteString(ch, "\n"+execWorkerReadySentinel+"\n")
		case trimmed == "(":
			inBlock = true
			inSubshell = true
			cmdLines = nil
		case trimmed == "{":
			inBlock = true
			inSubshell = false
			cmdLines = nil
		case (trimmed == ")" || trimmed == "}") && inBlock:
			inBlock = false
			cmd := strings.Join(cmdLines, "\n")
			subCwd := cwd
			subEnv := make(map[string]string, len(env))
			for k, v := range env {
				subEnv[k] = v
			}
			var crash bool
			if inSubshell {
				lastOut, lastErr, lastEC, crash = onCommand(cmd, true, &subCwd, subEnv)
			} else {
				lastOut, lastErr, lastEC, crash = onCommand(cmd, false, &cwd, env)
			}
			if crash {
				return
			}
		case inBlock:
			cmdLines = append(cmdLines, trimmed)
		case strings.HasPrefix(trimmed, "printf '\\n__SH_MCP_END_") && strings.Contains(trimmed, ":%d"):
			start := strings.Index(trimmed, "__SH_MCP_END_")
			end := strings.Index(trimmed, ":%d")
			if start >= 0 && end > start {
				marker := trimmed[start:end]
				_, _ = io.WriteString(ch, fmt.Sprintf("%s\n%s:%d\n", lastOut, marker, lastEC))
			}
		case strings.HasPrefix(trimmed, "printf '\\n__SH_MCP_END_") && strings.Contains(trimmed, ">&2"):
			start := strings.Index(trimmed, "__SH_MCP_END_")
			end := strings.Index(trimmed[start:], "\\n'")
			if start >= 0 && end > 0 {
				marker := trimmed[start : start+end]
				_, _ = io.WriteString(ch.Stderr(), fmt.Sprintf("%s\n%s\n", lastErr, marker))
			}
		}
	}
}

func TestExecWorkerSubshellIsolationNonZeroExitAndNoDoubleExec(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	hostKey, _ := signer(t)
	userKey, _ := signer(t)

	var crashCount atomic.Int32
	srv := startCustomExecSSH(t, hostKey, nil)
	srv.onSh = func(ch ssh.Channel) {
		emulateSubshellSh(ch, func(cmd string, inSubshell bool, cwd *string, env map[string]string) (string, string, int, bool) {
			if !inSubshell {
				return "", "expected subshell framing", 99, false
			}
			switch {
			case strings.HasPrefix(cmd, "cd /tmp"):
				*cwd = "/tmp"
				env["LEAK"] = "yes"
				return "changed:" + *cwd, "", 0, false
			case cmd == "pwd":
				return *cwd + ":" + env["LEAK"], "", 0, false
			case cmd == "exit 7":
				return "", "boom", 7, false
			case strings.Contains(cmd, "authorized_keys"):
				return "", "permission denied on ~/.ssh", 1, false
			case cmd == "crash-after-write":
				crashCount.Add(1)
				_, _ = io.WriteString(ch.Stderr(), "syntax error\n")
				return "", "", -1, true
			default:
				return "ok:" + cmd, "", 0, false
			}
		})
	}

	port := srv.listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	s, err := ConnectHeadless(ctx, Config{
		Host: "127.0.0.1", Port: port, User: "test", Password: "unit-password", Auth: "password",
	}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.WarmExecWorker()

	// Verify ClientVersion updated to SSH-2.0-Shell_1.6.
	if ver, _ := srv.clientVer.Load().(string); ver != "SSH-2.0-Shell_1.6" {
		t.Fatalf("ClientVersion = %q, want SSH-2.0-Shell_1.6", ver)
	}

	// 1. Subshell isolation: `cd /tmp && export LEAK=yes` must NOT pollute subsequent `pwd`.
	out1, err := s.Exec(ctx, "cd /tmp && export LEAK=yes", 4096)
	if err != nil || out1 != "changed:/tmp" {
		t.Fatalf("cd command failed: out=%q err=%v", out1, err)
	}
	out2, err := s.Exec(ctx, "pwd", 4096)
	if err != nil || out2 != "/home/test:" {
		t.Fatalf("subshell state leaked across calls: out=%q err=%v", out2, err)
	}

	// 2. Non-zero exit returns *ExitStatusError from Exec, and InstallPublicKey MUST fail!
	_, err = s.Exec(ctx, "exit 7", 4096)
	var exitErr *ExitStatusError
	if !errors.As(err, &exitErr) || exitErr.Code != 7 || exitErr.Stderr != "boom" {
		t.Fatalf("expected *ExitStatusError{Code:7, Stderr:boom}, got %T %v", err, err)
	}
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(userKey.PublicKey())))
	if err := s.InstallPublicKey(ctx, pubLine); err == nil {
		t.Fatal("InstallPublicKey returned nil on non-zero exit code")
	} else if !errors.As(err, &exitErr) || exitErr.Code != 1 {
		t.Fatalf("InstallPublicKey expected *ExitStatusError{Code:1}, got %T %v", err, err)
	}

	// 3. Worker crash AFTER io.WriteString(stdin, script) MUST NOT re-execute via execOneShot
	// and MUST NOT flip noPersistentExec; next call spawns a fresh sh -s worker cleanly.
	_, err = s.ExecDetailed(ctx, "crash-after-write", 4096)
	if err == nil {
		t.Fatal("expected error when worker crashed mid-command")
	}
	if srv.oneShotOpens.Load() != 0 {
		t.Fatalf("command already written to worker was double-executed via execOneShot (count=%d)", srv.oneShotOpens.Load())
	}
	if s.noPersistentExec.Load() {
		t.Fatal("runtime worker crash must not permanently flip noPersistentExec")
	}
	if crashCount.Load() != 1 {
		t.Fatalf("expected crash-after-write to execute once, got %d", crashCount.Load())
	}
	// Next call opens a fresh sh -s worker and succeeds without falling back to one-shot.
	resNext, err := s.ExecDetailed(ctx, "after-recovery", 4096)
	if err != nil || resNext.Stdout != "ok:after-recovery" {
		t.Fatalf("next ExecDetailed after crash recovery failed: res=%+v err=%v", resNext, err)
	}
	if srv.shOpens.Load() != 2 || srv.oneShotOpens.Load() != 0 {
		t.Fatalf("expected 2 sh -s opens and 0 one-shot opens, got sh=%d oneshot=%d", srv.shOpens.Load(), srv.oneShotOpens.Load())
	}
}

func TestExecWorkerReadySentinelFailureFlipsNoPersistentExec(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	hostKey, _ := signer(t)

	srv := startCustomExecSSH(t, hostKey, nil)
	// Simulate a restricted/non-POSIX shell that closes immediately without printing __SH_READY__.
	srv.onSh = func(ch ssh.Channel) {
		_, _ = io.WriteString(ch.Stderr(), "sh: restricted\n")
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{127}))
	}
	srv.onOneShot = func(ch ssh.Channel, cmd string) {
		if cmd == "fail-oneshot" {
			_, _ = io.WriteString(ch.Stderr(), "bad oneshot")
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{3}))
			return
		}
		_, _ = io.WriteString(ch, "oneshot-ok:"+cmd)
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
	}

	port := srv.listener.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	s, err := ConnectHeadless(ctx, Config{
		Host: "127.0.0.1", Port: port, User: "test", Password: "unit-password", Auth: "password",
	}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.WarmExecWorker()

	if !s.noPersistentExec.Load() {
		t.Fatal("expected noPersistentExec=true after __SH_READY__ init failure")
	}
	out, err := s.Exec(ctx, "hello", 4096)
	if err != nil || out != "oneshot-ok:hello" {
		t.Fatalf("oneshot fallback failed: out=%q err=%v", out, err)
	}
	// Non-zero exit on one-shot path also returns *ExitStatusError uniformly!
	_, err = s.Exec(ctx, "fail-oneshot", 4096)
	var exitErr *ExitStatusError
	if !errors.As(err, &exitErr) || exitErr.Code != 3 {
		t.Fatalf("expected *ExitStatusError{Code:3} from oneshot Exec, got %T %v", err, err)
	}
}

// --- Requirement 2: Keepalive, Dead-Link Reason, RTT, TestConnection, ChallengeWithHost, StartupCommand ---

func TestKeepAliveSingleInFlightAndCloseReason(t *testing.T) {
	// 1. Unit-test runKeepAliveLoop directly: a stalled SendRequest must NOT pile up across ticks,
	// and must trigger onDead(ErrKeepAliveTimeout) once missed >= 2.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var closed atomic.Bool
	var probeCalls atomic.Int32
	unblockProbe := make(chan struct{})
	defer close(unblockProbe)

	deadCh := make(chan error, 1)
	go runKeepAliveLoop(ctx, 30*time.Millisecond, 25*time.Millisecond, &closed, func() error {
		probeCalls.Add(1)
		<-unblockProbe
		return nil
	}, func(err error) {
		deadCh <- err
	}, nil)

	select {
	case err := <-deadCh:
		if !errors.Is(err, ErrKeepAliveTimeout) {
			t.Fatalf("expected ErrKeepAliveTimeout, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("keepalive did not fire onDead on stalled probe")
	}
	if calls := probeCalls.Load(); calls != 1 {
		t.Fatalf("expected at most 1 in-flight probe across missed ticks, got %d", calls)
	}

	// 2. Verify Session.closeWithReason delivers ErrKeepAliveTimeout to cb.End (not nil!),
	// while Session.Close() delivers nil, and closedCh closes cleanly.
	t.Setenv("LOCALAPPDATA", t.TempDir())
	hostKey, _ := signer(t)
	srv := startCustomExecSSH(t, hostKey, nil)
	port := srv.listener.Addr().(*net.TCPAddr).Port

	endCh := make(chan error, 2)
	s, err := Connect(context.Background(), Config{
		Host: "127.0.0.1", Port: port, User: "test", Password: "unit-password", Auth: "password",
	}, Callbacks{
		Verify: func(_, _, _ string) bool {
			// Slow interactive host-key prompt must NOT pollute s.LatencyMs()!
			time.Sleep(80 * time.Millisecond)
			return true
		},
		End: func(err error) { endCh <- err },
	})
	if err != nil {
		t.Fatal(err)
	}
	// Interactive dial wall time must NOT be stored as latencyMs.
	if got := s.LatencyMs(); got != 0 {
		t.Fatalf("expected initial LatencyMs() == 0 before non-interactive probe, got %d", got)
	}
	// Non-interactive Probe populates LatencyMs().
	rtt, err := s.Probe(context.Background())
	if err != nil || rtt < 1 || s.LatencyMs() != rtt {
		t.Fatalf("Probe failed or did not update LatencyMs: rtt=%d stored=%d err=%v", rtt, s.LatencyMs(), err)
	}

	// Simulate keepalive timeout disconnect via closeWithReason.
	s.closeWithReason(ErrKeepAliveTimeout)
	select {
	case <-s.closedCh:
	case <-time.After(time.Second):
		t.Fatal("s.closedCh was not closed")
	}
	select {
	case endErr := <-endCh:
		if !errors.Is(endErr, ErrKeepAliveTimeout) {
			t.Fatalf("expected cb.End(ErrKeepAliveTimeout), got %v", endErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cb.End did not fire after closeWithReason")
	}

	// Headless session also propagates closeWithReason(ErrKeepAliveTimeout) to cb.End.
	headlessEnd := make(chan error, 2)
	sh, err := ConnectHeadless(context.Background(), Config{
		Host: "127.0.0.1", Port: port, User: "test", Password: "unit-password", Auth: "password",
	}, Callbacks{
		Verify: func(_, _, _ string) bool { return true },
		End:    func(err error) { headlessEnd <- err },
	})
	if err != nil {
		t.Fatal(err)
	}
	if sh.LatencyMs() != 0 {
		t.Fatalf("expected headless initial LatencyMs() == 0, got %d", sh.LatencyMs())
	}
	sh.closeWithReason(ErrKeepAliveTimeout)
	select {
	case endErr := <-headlessEnd:
		if !errors.Is(endErr, ErrKeepAliveTimeout) {
			t.Fatalf("expected headless cb.End(ErrKeepAliveTimeout), got %v", endErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("headless cb.End did not fire")
	}
}

func TestDisconnectClosesReverseTunnelDuringPendingGlobalRequest(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	key, _ := signer(t)
	for _, graceful := range []bool{false, true} {
		t.Run(fmt.Sprintf("graceful=%t", graceful), func(t *testing.T) {
			srv := startCustomExecSSH(t, key, nil)
			pending := make(chan struct{})
			srv.onGlobal = func(req *ssh.Request) bool {
				switch req.Type {
				case "tcpip-forward":
					req.Reply(true, nil)
				case "test-probe":
					close(pending)
				default:
					return false
				}
				return true
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s, err := ConnectHeadless(ctx, Config{
				Host: "127.0.0.1", Port: srv.listener.Addr().(*net.TCPAddr).Port, User: "test", Auth: "password", Password: "unit-password",
			}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.StartTunnel(TunnelSpec{ID: "reverse", Mode: "remote", BindPort: 13000, TargetPort: 13001}); err != nil {
				t.Fatal(err)
			}
			probeDone := make(chan error, 1)
			go func() {
				_, _, err := s.client.SendRequest("test-probe", true, nil)
				probeDone <- err
			}()
			receive(t, pending)
			closed := make(chan struct{})
			go func() {
				if graceful {
					s.Close()
				} else {
					s.closeWithReason(ErrKeepAliveTimeout)
				}
				close(closed)
			}()
			receive(t, closed)
			if err := receive(t, probeDone); err == nil || len(s.ListTunnels()) != 0 {
				t.Fatalf("shutdown left an active reverse tunnel or probe: %v", err)
			}
		})
	}
}

func TestSSHExecChannelSetupCancellation(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	key, _ := signer(t)
	for _, worker := range []bool{false, true} {
		for _, stallOpen := range []bool{false, true} {
			t.Run(fmt.Sprintf("worker=%t/open=%t", worker, stallOpen), func(t *testing.T) {
				srv := startCustomExecSSH(t, key, nil)
				stalled := make(chan struct{}, 1)
				srv.onChannel = func(ssh.NewChannel) bool {
					if stallOpen {
						stalled <- struct{}{}
					}
					return stallOpen
				}
				srv.onRequest = func(req *ssh.Request) bool {
					if req.Type == "exec" {
						stalled <- struct{}{}
						return true
					}
					return false
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				client, closeClient, err := DialClient(ctx, ctx, Config{
					Host: "127.0.0.1", Port: srv.listener.Addr().(*net.TCPAddr).Port, User: "test", Auth: "password", Password: "unit-password",
				}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
				if err != nil {
					t.Fatal(err)
				}
				defer closeClient()
				setup, cancelSetup := context.WithCancel(ctx)
				defer cancelSetup()
				done := make(chan error, 1)
				go func() {
					if worker {
						_, err := startExecWorker(setup, client)
						done <- err
					} else {
						s := &Session{client: client}
						_, err := s.execOneShot(setup, "printf test", 256)
						done <- err
					}
				}()
				receive(t, stalled)
				cancelSetup()
				if err := receive(t, done); !errors.Is(err, context.Canceled) {
					t.Fatalf("setup returned %v", err)
				}
			})
		}
	}
}

func TestPTYShellStartRespectsSetupDeadline(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	key, _ := signer(t)
	srv := startCustomExecSSH(t, key, nil)
	stalled := make(chan struct{})
	srv.onRequest = func(req *ssh.Request) bool {
		if req.Type == "shell" {
			close(stalled)
			return true
		}
		return false
	}
	oldTimeout := sshHandshakeTimeout
	sshHandshakeTimeout = 750 * time.Millisecond
	defer func() { sshHandshakeTimeout = oldTimeout }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Connect(ctx, Config{
			Host: "127.0.0.1", Port: srv.listener.Addr().(*net.TCPAddr).Port, User: "test", Auth: "password", Password: "unit-password",
		}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
		done <- err
	}()
	receive(t, stalled)
	if err := receive(t, done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("PTY setup returned %v", err)
	}
}

func TestTestConnectionAndChallengeWithHostAndInteractiveDeadline(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	bastionKey, _ := signer(t)
	targetKey, _ := signer(t)

	// Bastion listens on 127.0.0.2 so bastion and target have distinct host names with zero DNS/IPv6 delay.
	bLn, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Fatal(err)
	}
	bastion := startSSHWithForwarding(t, bLn, bastionKey, targetKey.PublicKey())
	bastionSC := &ssh.ServerConfig{
		KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := ask("bastion", "enter otp", []string{"OTP"}, []bool{false})
			if err != nil || len(ans) != 1 || ans[0] != "bastion-code" {
				return nil, errors.New("bad bastion otp")
			}
			return nil, nil
		},
	}
	bastionSC.AddHostKey(bastionKey)
	bastion.server.Store(bastionSC)

	// Target also requires keyboard-interactive challenge.
	target := startForwardingSSH(t, targetKey, targetKey.PublicKey())
	targetSC := &ssh.ServerConfig{
		KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			ans, err := ask("target", "enter code", []string{"Code"}, []bool{false})
			if err != nil || len(ans) != 1 || ans[0] != "target-code" {
				return nil, errors.New("bad target code")
			}
			return nil, nil
		},
	}
	targetSC.AddHostKey(targetKey)
	target.server.Store(targetSC)

	bPort := bastion.listener.Addr().(*net.TCPAddr).Port
	tPort := target.listener.Addr().(*net.TCPAddr).Port

	// Shrink non-interactive handshake timeout to 400ms to verify interactive Verify & ChallengeWithHost
	// pause/clear the raw socket deadline rather than killing slow user input (550ms > 400ms)!
	oldTimeout := sshHandshakeTimeout
	sshHandshakeTimeout = 400 * time.Millisecond
	t.Cleanup(func() { sshHandshakeTimeout = oldTimeout })

	var mu sync.Mutex
	var challengedHosts []string
	cfg := Config{
		Host: "127.0.0.1",
		Port: tPort,
		User: "test",
		Auth: "password",
		Jump: &Config{
			Host: "127.0.0.2",
			Port: bPort,
			User: "test",
			Auth: "password",
		},
	}

	rtt, err := TestConnection(context.Background(), cfg, Callbacks{
		Verify: func(_, _, _ string) bool {
			time.Sleep(550 * time.Millisecond) // > 400ms handshake timeout!
			return true
		},
		ChallengeWithHost: func(host, _ string, _ string, _ []string, _ []bool) ([]string, error) {
			time.Sleep(550 * time.Millisecond) // > 400ms handshake timeout!
			mu.Lock()
			challengedHosts = append(challengedHosts, host)
			mu.Unlock()
			if host == "127.0.0.2" {
				return []string{"bastion-code"}, nil
			}
			return []string{"target-code"}, nil
		},
	})
	if err != nil {
		t.Fatalf("TestConnection with slow interactive prompts failed: %v", err)
	}
	if rtt < 1 || rtt >= 300 {
		t.Fatalf("expected clean non-interactive keepalive RTT ms (1..299), got %d", rtt)
	}
	if len(challengedHosts) != 2 || challengedHosts[0] != "127.0.0.2" || challengedHosts[1] != "127.0.0.1" {
		t.Fatalf("ChallengeWithHost hosts = %v, want [127.0.0.2 127.0.0.1]", challengedHosts)
	}
}

func TestPromptAwareStartupCommand(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	hostKey, _ := signer(t)

	oldQuiet, oldMax := startupQuietSettle, startupMaxWait
	startupQuietSettle = 120 * time.Millisecond
	startupMaxWait = 1200 * time.Millisecond
	t.Cleanup(func() {
		startupQuietSettle = oldQuiet
		startupMaxWait = oldMax
	})

	motdDoneAt := make(chan time.Time, 1)
	cmdRecvAt := make(chan time.Time, 1)
	cmdRecvText := make(chan string, 1)

	srv := startCustomExecSSH(t, hostKey, nil)
	srv.onShell = func(ch ssh.Channel) {
		go func() {
			time.Sleep(50 * time.Millisecond)
			_, _ = io.WriteString(ch, "Welcome MOTD line 1\r\n")
			time.Sleep(80 * time.Millisecond)
			_, _ = io.WriteString(ch, "Welcome MOTD line 2\r\nuser@host:~$ ")
			motdDoneAt <- time.Now()
		}()
		buf := make([]byte, 256)
		n, err := ch.Read(buf)
		if err == nil && n > 0 {
			cmdRecvAt <- time.Now()
			cmdRecvText <- string(buf[:n])
		}
	}

	port := srv.listener.Addr().(*net.TCPAddr).Port
	s, err := Connect(context.Background(), Config{
		Host: "127.0.0.1", Port: port, User: "test", Password: "unit-password", Auth: "password",
		StartupCommand: "cd /srv/app",
	}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	motdT := receive(t, motdDoneAt)
	cmdT := receive(t, cmdRecvAt)
	gotCmd := receive(t, cmdRecvText)

	if gotCmd != "cd /srv/app\n" {
		t.Fatalf("unexpected startup command: %q", gotCmd)
	}
	waitAfterMotd := cmdT.Sub(motdT)
	if waitAfterMotd < 90*time.Millisecond {
		t.Fatalf("StartupCommand fired too early (before quiet settle after MOTD): delta=%v", waitAfterMotd)
	}
	if waitAfterMotd > 800*time.Millisecond {
		t.Fatalf("StartupCommand waited for max cap instead of settling after MOTD: delta=%v", waitAfterMotd)
	}
}

// --- Requirement 4: SFTP Reliability, Mode Preservation, Virtual/Growing Download, Concurrency, CopyRemote ---

func TestSFTPResetOnEOFAndOverwritePreservesModeAndDeleteContext(t *testing.T) {
	// 1. Overwrite upload preserves existing target POSIX mode (0600 / 0755).
	s := newInMemSFTPSession(t, 0)
	if err := s.WriteText("/secret.env", "OLD=1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Chmod("/secret.env", 0o600); err != nil {
		t.Fatal(err)
	}
	localSrc := filepath.Join(t.TempDir(), "new.env")
	if err := os.WriteFile(localSrc, []byte("NEW=2"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := s.UploadFile(context.Background(), localSrc, "/secret.env", true, nil); err != nil {
		t.Fatalf("UploadFile(overwrite=true) failed: %v", err)
	}
	info, err := s.files.Lstat("/secret.env")
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("overwrite upload clobbered mode: got %04o, err=%v; want 0600", info.Mode().Perm(), err)
	}

	// 2. Reject top-level symlink in ChmodRecursive(depth==0).
	if err := s.files.Symlink("/secret.env", "/secret.link"); err != nil {
		t.Fatal(err)
	}
	if err := s.ChmodRecursive(context.Background(), "/secret.link", 0o777, true); err == nil {
		t.Fatal("expected ChmodRecursive to reject top-level symlink")
	}

	// 3. DeleteContext respects cancellation.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.DeleteContext(canceledCtx, "/secret.env"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from DeleteContext, got %v", err)
	}

	// 4. Application errors preserve s.files. Disconnect errors clear it.
	orig := s.files
	for _, normalErr := range []error{os.ErrNotExist, os.ErrPermission, &sftp.StatusError{Code: uint32(sftp.ErrSSHFxFailure)}} {
		s.resetFileClientOnErr(orig, normalErr)
		if s.files != orig {
			t.Fatalf("application error %v must preserve s.files", normalErr)
		}
	}
	for _, brokenErr := range []error{
		sftp.ErrSSHFxConnectionLost,
		&sftp.StatusError{Code: uint32(sftp.ErrSSHFxConnectionLost)},
		io.EOF,
		io.ErrUnexpectedEOF,
		io.ErrClosedPipe,
		net.ErrClosed,
		&net.OpError{Op: "write", Net: "tcp", Err: net.ErrClosed},
		&net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.ECONNRESET)},
	} {
		s2 := newInMemSFTPSession(t, 0)
		s2.resetFileClientOnErr(s2.files, brokenErr)
		if s2.files != nil {
			t.Fatalf("expected s.files to be reset on %v", brokenErr)
		}
	}

	// 5. Real broken SFTP pipe triggers resetFileClientOnErr on ops (Mkdir/ReadText/DeleteContext).
	serverSide, clientSide := net.Pipe()
	server := sftp.NewRequestServer(serverSide, sftp.InMemHandler())
	go server.Serve()
	c, err := sftp.NewClientPipe(clientSide, clientSide)
	if err != nil {
		t.Fatal(err)
	}
	sBroken := &Session{files: c}
	_ = serverSide.Close()
	_ = server.Close()
	if err := sBroken.Mkdir("/will-fail"); err == nil {
		t.Fatal("expected Mkdir to fail on closed SFTP pipe")
	}
	if sBroken.files != nil {
		t.Fatal("expected broken SFTP pipe error to clear s.files via resetFileClientOnErr")
	}
}

// zeroSizeVirtualHandlers simulates `/proc/*` virtual files (Stat reports Size()==0 while ReadAt streams real content)
// and growing live logs (Stat reports smaller size than actual readable content).
type virtualSizeHandlers struct {
	base         sftp.Handlers
	reportedSize map[string]int64
}

type fakeSizeFileInfo struct {
	os.FileInfo
	size int64
}

func (f fakeSizeFileInfo) Size() int64 { return f.size }

func (h *virtualSizeHandlers) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	lister, err := h.base.FileList.Filelist(r)
	if err != nil {
		return nil, err
	}
	if sz, ok := h.reportedSize[path.Clean(r.Filepath)]; ok && (r.Method == "Stat" || r.Method == "Lstat") {
		buf := make([]os.FileInfo, 1)
		n, _ := lister.ListAt(buf, 0)
		if n == 1 {
			return trackedLister{items: []os.FileInfo{fakeSizeFileInfo{FileInfo: buf[0], size: sz}}}, nil
		}
	}
	return lister, nil
}

func (h *virtualSizeHandlers) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	return h.Filelist(r)
}

func TestDownloadFileVirtualProcAndGrowingLog(t *testing.T) {
	serverSide, clientSide := net.Pipe()
	base := sftp.InMemHandler()
	vh := &virtualSizeHandlers{
		base: base,
		reportedSize: map[string]int64{
			"/proc_meminfo": 0, // Virtual file reporting Size()==0
			"/live.log":     5, // Live log reporting 5 bytes while actually 18 bytes
			"/shrunk.log":   50,
		},
	}
	server := sftp.NewRequestServer(serverSide, sftp.Handlers{
		FileGet:  base.FileGet,
		FilePut:  base.FilePut,
		FileCmd:  base.FileCmd,
		FileList: vh,
	})
	go server.Serve()
	t.Cleanup(func() { clientSide.Close(); server.Close() })
	c, err := sftp.NewClientPipe(clientSide, clientSide, sftp.UseFstat(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	s := &Session{files: c}

	for name, content := range map[string]string{
		"/proc_meminfo": "MemTotal: 16384000 kB\nMemFree: 8192000 kB\n",
		"/live.log":     "line1\nline2\nline3\n",
		"/shrunk.log":   "too-short",
	} {
		f, err := c.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(f, content)
		_ = f.Close()
	}

	dir := t.TempDir()
	// 1. Virtual /proc file (Size()==0) must stream all bytes cleanly!
	procOut := filepath.Join(dir, "meminfo")
	if err := s.DownloadFile(context.Background(), "/proc_meminfo", procOut, true, nil); err != nil {
		t.Fatalf("DownloadFile(/proc_meminfo) failed: %v", err)
	}
	gotProc, _ := os.ReadFile(procOut)
	if !strings.Contains(string(gotProc), "MemTotal: 16384000 kB") {
		t.Fatalf("virtual file contents mismatch: %q", string(gotProc))
	}

	// 2. Live growing log (n > info.Size()) must succeed cleanly!
	logOut := filepath.Join(dir, "live.log")
	if err := s.DownloadFile(context.Background(), "/live.log", logOut, true, nil); err != nil {
		t.Fatalf("DownloadFile(growing /live.log) failed: %v", err)
	}
	gotLog, _ := os.ReadFile(logOut)
	if string(gotLog) != "line1\nline2\nline3\n" {
		t.Fatalf("growing log contents mismatch: %q", string(gotLog))
	}

	// 3. Unexpected truncation (info.Size() > 0 && n < info.Size()) must still fail!
	if err := s.DownloadFile(context.Background(), "/shrunk.log", filepath.Join(dir, "shrunk.log"), true, nil); err == nil {
		t.Fatal("expected error on truncated download (n < info.Size())")
	}
}

type changingEditorParent struct {
	sftp.FileLister
	checks atomic.Int32
}

func (l *changingEditorParent) RealPath(p string) (string, error) {
	p = path.Clean(p)
	if p == "/config" && l.checks.Add(1) > 1 {
		return "/other", nil
	}
	return p, nil
}

func TestWriteTextRechecksParentBeforePublish(t *testing.T) {
	serverSide, clientSide := net.Pipe()
	handlers := sftp.InMemHandler()
	handlers.FileList = &changingEditorParent{FileLister: handlers.FileList}
	server := sftp.NewRequestServer(serverSide, handlers)
	go server.Serve()
	t.Cleanup(func() { _ = server.Close() })
	c, err := sftp.NewClientPipe(clientSide, clientSide)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Mkdir("/config"); err != nil {
		t.Fatal(err)
	}
	f, err := c.Create("/config/settings")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, "original"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	s := &Session{files: c}
	if err := s.WriteText("/config/settings", "new content"); err == nil {
		t.Fatal("write published after parent resolution changed")
	}
	if content, err := s.ReadText("/config/settings"); err != nil || content != "original" {
		t.Fatalf("existing content changed to %q: %v", content, err)
	}
	if entries, err := c.ReadDir("/config"); err != nil || len(entries) != 1 || entries[0].Name() != "settings" {
		t.Fatalf("write left staged content: %v, %v", entries, err)
	}
}

func TestUploadDirDownloadDirConcurrentWorkersAndFastCopyRemote(t *testing.T) {
	// Verify bounded concurrent directory transfers achieve concurrency >= 2 across multiple files.
	serverSide, clientSide := net.Pipe()
	base := sftp.InMemHandler()
	probe := &transferProbe{FileReader: base.FileGet, FileWriter: base.FilePut, delay: 15 * time.Millisecond}
	server := sftp.NewRequestServer(serverSide, sftp.Handlers{
		FileGet:  probe,
		FilePut:  probe,
		FileCmd:  base.FileCmd,
		FileList: base.FileList,
	})
	go server.Serve()
	t.Cleanup(func() { clientSide.Close(); server.Close() })
	c, err := sftp.NewClientPipe(clientSide, clientSide, sftp.UseFstat(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	s := &Session{files: c}

	srcDir := filepath.Join(t.TempDir(), "batch")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if err := os.WriteFile(filepath.Join(srcDir, fmt.Sprintf("f%02d.txt", i)), []byte(fmt.Sprintf("payload-%02d", i)), 0644); err != nil {
			t.Fatal(err)
		}
	}

	probe.maximum.Store(0)
	nUp, err := s.UploadDir(context.Background(), srcDir, "/concurrent", true, nil)
	if err != nil || nUp != 8 {
		t.Fatalf("concurrent UploadDir failed: n=%d err=%v", nUp, err)
	}
	if probe.maximum.Load() < 2 {
		t.Fatalf("expected concurrent UploadDir workers (>=2 in-flight), got max=%d", probe.maximum.Load())
	}

	probe.maximum.Store(0)
	dstDir := filepath.Join(t.TempDir(), "dl-batch")
	nDown, err := s.DownloadDir(context.Background(), "/concurrent", dstDir, true, nil)
	if err != nil || nDown != 8 {
		t.Fatalf("concurrent DownloadDir failed: n=%d err=%v", nDown, err)
	}
	if probe.maximum.Load() < 2 {
		t.Fatalf("expected concurrent DownloadDir workers (>=2 in-flight), got max=%d", probe.maximum.Load())
	}

	// Test fast CopyRemote POSIX cp path over SSH exec!
	t.Setenv("LOCALAPPDATA", t.TempDir())
	hostKey, _ := signer(t)
	sftpHandlers := sftp.InMemHandler()
	var cpExecs atomic.Int32
	var stageSymlink atomic.Bool

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sc := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if meta.User() == "test" && string(pass) == "unit-password" {
				return nil, nil
			}
			return nil, errors.New("bad auth")
		},
	}
	sc.AddHostKey(hostKey)
	go func() {
		for {
			sock, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer sock.Close()
				conn, chans, reqs, err := ssh.NewServerConn(sock, sc)
				if err != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, chReqs, err := nc.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer ch.Close()
						for req := range chReqs {
							switch req.Type {
							case "subsystem":
								req.Reply(true, nil)
								srv := sftp.NewRequestServer(ch, sftpHandlers)
								_ = srv.Serve()
								_ = srv.Close()
								return
							case "exec":
								var p struct{ Command string }
								_ = ssh.Unmarshal(req.Payload, &p)
								req.Reply(true, nil)
								if p.Command == "sh -s" {
									emulateSubshellSh(ch, func(cmd string, _ bool, _ *string, _ map[string]string) (string, string, int, bool) {
										if staged, ok := strings.CutPrefix(cmd, "cp -P -p -- '/src.txt' '/.shell-copy-tmp-"); ok {
											cpExecs.Add(1)
											tmp := "/.shell-copy-tmp-" + strings.TrimSuffix(staged, "'")
											if stageSymlink.Load() {
												if err := sftpHandlers.FileCmd.Filecmd(&sftp.Request{Method: "Remove", Filepath: tmp}); err != nil {
													return "", err.Error(), 1, false
												}
												if err := sftpHandlers.FileCmd.Filecmd(&sftp.Request{Method: "Symlink", Filepath: "/src.txt", Target: tmp}); err != nil {
													return "", err.Error(), 1, false
												}
												return "", "", 0, false
											}
											w, err := sftpHandlers.FilePut.Filewrite(&sftp.Request{Method: "Put", Filepath: tmp, Flags: 2 /* SSH_FXF_WRITE */})
											if err != nil {
												return "", err.Error(), 1, false
											}
											if _, err := w.WriteAt([]byte("fast-copied"), 0); err != nil {
												return "", err.Error(), 1, false
											}
											return "", "", 0, false
										}
										return "", "cp failed", 1, false
									})
								}
								return
							default:
								req.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() { l.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sess, err := ConnectHeadless(ctx, Config{
		Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, User: "test", Password: "unit-password", Auth: "password",
	}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	sess.WarmExecWorker()

	if err := sess.WriteText("/src.txt", "fast-copied"); err != nil {
		t.Fatal(err)
	}
	if err := sess.CopyRemote(ctx, "/src.txt", "/fast-dst.txt"); err != nil {
		t.Fatalf("fast CopyRemote failed: %v", err)
	}
	if cpExecs.Load() != 1 {
		t.Fatal("expected CopyRemote to stage one POSIX copy")
	}
	got, err := sess.ReadText("/fast-dst.txt")
	if err != nil || got != "fast-copied" {
		t.Fatalf("fast copied contents = %q, err=%v", got, err)
	}
	c, err = sess.fileClient()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.WriteText("/referent.txt", "unchanged"); err != nil {
		t.Fatal(err)
	}
	if err := c.Symlink("/referent.txt", "/link.txt"); err != nil {
		t.Fatal(err)
	}
	if err := sess.CopyRemote(ctx, "/src.txt", "/link.txt"); err == nil || cpExecs.Load() != 1 {
		t.Fatalf("copy to existing symlink: execs=%d err=%v", cpExecs.Load(), err)
	}
	if got, err := sess.ReadText("/referent.txt"); err != nil || got != "unchanged" {
		t.Fatalf("copy changed symlink referent: %q err=%v", got, err)
	}
	stageSymlink.Store(true)
	if err := sess.CopyRemote(ctx, "/src.txt", "/rejected.txt"); err == nil || cpExecs.Load() != 2 {
		t.Fatalf("copy accepted staged symlink: execs=%d err=%v", cpExecs.Load(), err)
	}
	if _, err := c.Lstat("/rejected.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged symlink was published: %v", err)
	}
	entries, err := c.ReadDir("/")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".shell-copy-tmp-") {
			t.Fatalf("left staged copy %q", entry.Name())
		}
	}
}

// --- Requirement 5: Tunnels, Proxy, Agent Forwarding & Telemetry Tests ---

func TestTunnelRestartSamePortBindPortZeroAndDeterministicList(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	hostKey, _ := signer(t)
	userKey, _ := signer(t)
	srv := startForwardingSSH(t, hostKey, userKey.PublicKey())

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := ConnectHeadless(ctx, Config{
		Host: "127.0.0.1", Port: srv.listener.Addr().(*net.TCPAddr).Port,
		User: "test", Password: "unit-password", Auth: "password",
	}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 1. BindPort == 0 returns actual ephemeral port!
	stZ, err := s.StartTunnel(TunnelSpec{
		ID: "tun-z", Name: "Zeta", Mode: "local", BindHost: "127.0.0.1", BindPort: 0, TargetHost: "127.0.0.1", TargetPort: 80,
	})
	if err != nil || stZ.BindPort <= 0 {
		t.Fatalf("StartTunnel(BindPort=0) failed: %+v, err=%v", stZ, err)
	}

	// 2. Restarting same spec.ID on the EXACT same BindPort must stop existing BEFORE binding (no EADDRINUSE)!
	stZ2, err := s.StartTunnel(TunnelSpec{
		ID: "tun-z", Name: "Zeta Restarted", Mode: "local", BindHost: "127.0.0.1", BindPort: stZ.BindPort, TargetHost: "127.0.0.1", TargetPort: 8080,
	})
	if err != nil || stZ2.BindPort != stZ.BindPort || stZ2.TargetPort != 8080 {
		t.Fatalf("restarting same tunnel ID on same BindPort failed: %+v, err=%v", stZ2, err)
	}

	// 3. Deterministic ListTunnels() ordering by ID.
	if _, err := s.StartTunnel(TunnelSpec{
		ID: "tun-a", Name: "Alpha", Mode: "dynamic", BindHost: "127.0.0.1", BindPort: 0,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartTunnel(TunnelSpec{
		ID: "tun-m", Name: "Mid", Mode: "dynamic", BindHost: "127.0.0.1", BindPort: 0,
	}); err != nil {
		t.Fatal(err)
	}
	list := s.ListTunnels()
	if len(list) != 3 || list[0].ID != "tun-a" || list[1].ID != "tun-m" || list[2].ID != "tun-z" {
		t.Fatalf("ListTunnels not deterministically sorted by ID: %+v", list)
	}

	// 4. Starting a tunnel on a closed session fails with net.ErrClosed.
	s.Close()
	if _, err := s.StartTunnel(TunnelSpec{
		ID: "tun-after-close", Mode: "dynamic", BindHost: "127.0.0.1", BindPort: 0,
	}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected net.ErrClosed on closed session, got %v", err)
	}
}

func TestHTTPProxyConnectCancelRace(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 512)
		_, _ = conn.Read(buf)
		// Cancel right before writing 200 OK to trigger the cancel race path.
		cancel()
		time.Sleep(25 * time.Millisecond)
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	conn, err := dialTCPWithProxy(ctx, "example.com:22", ProxyConfig{
		Type: "http", Host: "127.0.0.1", Port: port,
	})
	if err == nil {
		conn.Close()
		t.Fatal("expected error when ctx canceled during HTTP CONNECT handshake")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestForwardWindowsAgentPipeSurvivesAgentRestartAndWarnOnMissing(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	hostKey, _ := signer(t)
	_, agentPriv := signer(t)
	agentPub := func() ssh.PublicKey {
		s, err := ssh.NewSignerFromKey(agentPriv)
		if err != nil {
			t.Fatal(err)
		}
		return s.PublicKey()
	}()

	var id [12]byte
	_, _ = io.ReadFull(bytes.NewReader([]byte("0123456789abcdef")), id[:])
	pipePath := `\\.\pipe\shell-fwd-restart-` + hex.EncodeToString(id[:]) + fmt.Sprintf("-%d", time.Now().UnixNano())
	t.Setenv("SSH_AUTH_SOCK", pipePath)

	startPipeAgent := func() func() {
		kr := agent.NewKeyring()
		if err := kr.Add(agent.AddedKey{PrivateKey: agentPriv}); err != nil {
			t.Fatal(err)
		}
		ln, err := winio.ListenPipe(pipePath, nil)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					_ = agent.ServeAgent(kr, c)
				}()
			}
		}()
		return func() { _ = ln.Close() }
	}

	// Start agent instance #1.
	stopAgent1 := startPipeAgent()

	// Custom SSH server that opens `auth-agent@openssh.com` channel back to client on demand.
	serverConnCh := make(chan *ssh.ServerConn, 1)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	sc := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if meta.User() == "test" && string(pass) == "unit-password" {
				return nil, nil
			}
			return nil, errors.New("bad auth")
		},
	}
	sc.AddHostKey(hostKey)
	go func() {
		for {
			sock, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer sock.Close()
				sConn, chans, reqs, err := ssh.NewServerConn(sock, sc)
				if err != nil {
					return
				}
				select {
				case serverConnCh <- sConn:
				default:
				}
				defer sConn.Close()
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, chReqs, err := nc.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer ch.Close()
						for req := range chReqs {
							switch req.Type {
							case "auth-agent-req@openssh.com", "pty-req", "env", "shell":
								req.Reply(true, nil)
								if req.Type == "shell" {
									_, _ = io.Copy(ch, ch)
									return
								}
							default:
								req.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sess, err := Connect(ctx, Config{
		Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port,
		User: "test", Password: "unit-password", Auth: "password",
		ForwardAgent: true,
	}, Callbacks{Verify: func(_, _, _ string) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	sConn := receive(t, serverConnCh)

	listKeysViaForward := func() []*agent.Key {
		ch, reqs, err := sConn.OpenChannel("auth-agent@openssh.com", nil)
		if err != nil {
			t.Fatalf("OpenChannel(auth-agent@openssh.com) failed: %v", err)
		}
		defer ch.Close()
		go ssh.DiscardRequests(reqs)
		keys, err := agent.NewClient(ch).List()
		if err != nil {
			t.Fatalf("forwarded agent List() failed: %v", err)
		}
		return keys
	}

	keys1 := listKeysViaForward()
	if len(keys1) != 1 || !bytes.Equal(keys1[0].Blob, agentPub.Marshal()) {
		t.Fatalf("first forwarded agent List mismatch: %+v", keys1)
	}

	// Restart the Windows named pipe agent completely!
	stopAgent1()
	time.Sleep(40 * time.Millisecond)
	stopAgent2 := startPipeAgent()
	defer stopAgent2()

	// Per-channel fresh pipe dialing MUST survive agent restart!
	keys2 := listKeysViaForward()
	if len(keys2) != 1 || !bytes.Equal(keys2[0].Blob, agentPub.Marshal()) {
		t.Fatalf("forwarded agent failed after ssh-agent restart: %+v", keys2)
	}

	// Missing agent pipe emits a "warn" status via cb.Status instead of silently dropping the error.
	t.Setenv("SSH_AUTH_SOCK", `\\.\pipe\shell-definitely-missing-agent-pipe`)
	var warned atomic.Bool
	sess2, err := Connect(ctx, Config{
		Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port,
		User: "test", Password: "unit-password", Auth: "password",
		ForwardAgent: true,
	}, Callbacks{
		Verify: func(_, _, _ string) bool { return true },
		Status: func(stage, msg string) {
			if stage == "warn" && strings.Contains(msg, "Agent") {
				warned.Store(true)
			}
		},
	})
	if err != nil {
		t.Fatalf("Connect with unavailable agent pipe should still succeed with warn status: %v", err)
	}
	sess2.Close()
	if !warned.Load() {
		t.Fatal("expected warn status callback when ForwardAgent setup fails")
	}
}

func TestTelemetryScriptHardeningAndBSDCPUFallback(t *testing.T) {
	// Verify merged awk + sub(/:/," ") + Darwin/FreeBSD fallback in both scripts.
	for name, script := range map[string]string{
		"full": telemetryFullScript,
		"fast": telemetryFastScript,
	} {
		if !strings.Contains(script, `sub(/:/,\" \")`) {
			t.Fatalf("%s telemetry script missing /proc/net/dev sub(/:/,\" \") fix", name)
		}
		if !strings.Contains(script, `FILENAME==\"/proc/meminfo\"`) || !strings.Contains(script, `FILENAME==\"/proc/net/dev\"`) {
			t.Fatalf("%s telemetry script must merge /proc/meminfo and /proc/net/dev into a single awk", name)
		}
		if !strings.Contains(script, "sysctl -n kern.boottime") || !strings.Contains(script, "vm_stat") {
			t.Fatalf("%s telemetry script missing Darwin/FreeBSD fallback", name)
		}
	}

	// Verify Darwin direct CPU percentage fallback `A:` parses cleanly.
	darwinSample := strings.Join([]string{
		"H:mac-studio",
		"K:Darwin 23.6.0",
		"O:macOS 14.6.1",
		"C:12",
		"U:43200",
		"L:1.85 1.40 1.25",
		"A:18.67",
		"M:65536 24576",
		"D:1000000000 350000000 35%",
		"N:9876543210 1234567890",
	}, "\n")
	st := parseTelemetry(darwinSample)
	if st.Hostname != "mac-studio" || st.OS != "macOS 14.6.1" || st.CPUCores != 12 {
		t.Fatalf("unexpected Darwin metadata: %+v", st)
	}
	if st.CPUPercent != 18.7 || st.MemTotalMB != 65536 || st.MemUsedMB != 24576 || st.NetRxBytes != 9876543210 {
		t.Fatalf("unexpected Darwin metrics: %+v", st)
	}
}
