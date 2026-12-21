// Package remote owns the SSH transport shared by a terminal, SFTP file browser, port tunnels, and server telemetry.
package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/haoch1/Shell/internal/termbuf"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

var copyBufPool = sync.Pool{New: func() any { b := make([]byte, 32<<10); return &b }}

func copyWithPool(dst io.Writer, src io.Reader) (int64, error) {
	bp := copyBufPool.Get().(*[]byte)
	defer copyBufPool.Put(bp)
	return io.CopyBuffer(dst, src, *bp)
}

func stopTimer(t **time.Timer, c *<-chan time.Time) {
	if *t != nil {
		if !(*t).Stop() {
			select {
			case <-(*t).C:
			default:
			}
		}
		*t, *c = nil, nil
	}
}

func closeSSHResources(client *ssh.Client, ownedJumps []*ssh.Client, releaseJumps []func(), stops []func() bool) {
	for _, st := range stops {
		if st != nil {
			st()
		}
	}
	if client != nil {
		client.Close()
	}
	for i := len(ownedJumps) - 1; i >= 0; i-- {
		ownedJumps[i].Close()
	}
	for i := len(releaseJumps) - 1; i >= 0; i-- {
		if releaseJumps[i] != nil {
			releaseJumps[i]()
		}
	}
}

// JumpDialFunc acquires an authenticated *ssh.Client for a ProxyJump hop.
type JumpDialFunc func(ctx context.Context, jumpCfg Config, cb Callbacks) (client *ssh.Client, owned bool, release func(), err error)

type Config struct {
	Host, User, Password, KeyPath, Passphrase, Auth string
	Port, Cols, Rows                                int
	KeepAliveSec                                    int
	ForwardAgent                                    bool
	StartupCommand                                  string
	Proxy                                           ProxyConfig
	Jump                                            *Config
	ProfileID                                       string
	ParentClient                                    *ssh.Client
	DialJump                                        JumpDialFunc
	OnJumpDead                                      func(jumpCfg Config, dead *ssh.Client) bool
}

var (
	ErrKeepAliveTimeout = errors.New("SSH 心跳超时，连接已断开")
	sshHandshakeTimeout = 45 * time.Second
	startupQuietSettle  = 250 * time.Millisecond
	startupMaxWait      = 1800 * time.Millisecond
)

type Callbacks struct {
	Verify            func(address, algorithm, fingerprint string) bool
	VerifyChanged     func(address, algorithm, newFingerprint, oldFingerprint string) bool
	Challenge         func(user, instruction string, questions []string, echo []bool) ([]string, error)
	ChallengeWithHost func(host, user, instruction string, questions []string, echos []bool) ([]string, error)
	Output            func([]byte)
	End               func(error)
	Latency           func(ms int64)
	Status            func(stage, message string)
	OnReady           func(*Session)
}

func (cb Callbacks) challengeForHost(host string) ssh.KeyboardInteractiveChallenge {
	if cb.ChallengeWithHost != nil {
		h := strings.TrimSpace(host)
		return func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			return cb.ChallengeWithHost(h, user, instruction, questions, echos)
		}
	}
	return cb.Challenge
}

func (cb Callbacks) emitStatus(stage, message string) {
	if cb.Status != nil {
		cb.Status(stage, message)
	}
}

// ExecResult contains structured output from a multiplexed SSH exec command.
type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exitCode"`
	DurationMs int64  `json:"durationMs"`
}

const (
	ringBufferLimit  = 64 << 10
	promptTailWindow = 4 << 10
	ttyModeIUTF8     = 42
	maxJumpDepth     = 5
)

type Session struct {
	client           *ssh.Client
	jumpClients      []*ssh.Client
	releaseJumps     []func()
	ptyMu            sync.Mutex
	pty              *ssh.Session
	ptyReady         chan struct{}
	ptyReadyOnce     sync.Once
	input            io.WriteCloser
	stops            []func() bool
	sessionCtx       context.Context
	stopKeep         context.CancelFunc
	agentCleanup     func()
	closeMu          sync.Mutex
	closed           atomic.Bool
	userClosed       atomic.Bool
	closeReason      atomic.Pointer[error]
	closedCh         chan struct{}
	closedOnce       sync.Once
	write            sync.Mutex
	fileMu           sync.Mutex
	files            *sftp.Client
	tunnelMu         sync.Mutex
	tunnels          map[string]*activeTunnel
	latencyMs        atomic.Int64
	ring             termbuf.Ring
	ptyExecMu        sync.Mutex
	statsMu          sync.Mutex
	prevCPU          [7]float64
	hasPrevCPU       bool
	staticHost       string
	staticOS         string
	staticKernel     string
	staticCores      int
	execWorkerMu     sync.Mutex
	execWorker       *sshExecWorker
	noPersistentExec atomic.Bool
	warmMu           sync.Mutex
	warmStarted      bool
	warmDone         chan struct{}
}

func newSession(ctx context.Context, client *ssh.Client, ownedJumps []*ssh.Client, releaseJumps []func(), stops []func() bool, withPTY bool) *Session {
	keepCtx, stopKeep := context.WithCancel(ctx)
	s := &Session{
		client: client, jumpClients: ownedJumps, releaseJumps: releaseJumps,
		stops: stops, sessionCtx: keepCtx, stopKeep: stopKeep,
		closedCh: make(chan struct{}), tunnels: make(map[string]*activeTunnel),
	}
	if withPTY {
		s.ptyReady = make(chan struct{})
	}
	return s
}

func (s *Session) watchExit(ctx context.Context, waitFn func() error, onEnd func(error)) {
	err := waitFn()
	s.closeWithReason(err)
	if onEnd != nil {
		if s.userClosed.Load() {
			err = nil
		} else if reason := s.closeReason.Load(); reason != nil && *reason != nil {
			err = *reason
		} else if ctx.Err() != nil {
			err = ctx.Err()
		}
		onEnd(err)
	}
}

type outputWriter struct {
	mu      sync.Mutex
	output  func([]byte)
	capture func([]byte)
}

func (w *outputWriter) Write(b []byte) (int, error) {
	if len(b) > 0 {
		w.mu.Lock()
		if w.capture != nil {
			w.capture(b)
		}
		if w.output != nil {
			w.output(termbuf.CopyChunk(b))
		}
		w.mu.Unlock()
	}
	return len(b), nil
}

func (s *Session) appendRing(b []byte)                     { s.ring.Append(b) }
func (s *Session) SubscribeOutput() (<-chan []byte, func()) { return s.ring.Subscribe() }
func (s *Session) isInAltScreen() bool                     { return s.ring.InAltScreen() }
func (s *Session) isBracketedPaste() bool                  { return s.ring.BracketedPaste() }
func (s *Session) hasRingOutput() bool                     { return s.ring.HasOutput() }
func (s *Session) RecentOutput(maxLines int) string        { return s.ring.RecentOutput(maxLines) }
func (s *Session) LatencyMs() int64                        { return s.latencyMs.Load() }
func (s *Session) IsClosed() bool                          { return s == nil || s.closed.Load() }

func (s *Session) lastPromptLine() string {
	rawBytes := s.ring.Tail(promptTailWindow)
	if len(rawBytes) == 0 {
		return ""
	}
	return extractLastNonEmptyLine(cleanPTYText(rawBytes))
}

func (s *Session) IsPromptIdle() bool {
	if s == nil || s.closed.Load() {
		return false
	}
	s.write.Lock()
	hasInput := s.input != nil
	s.write.Unlock()
	if !hasInput {
		return false
	}
	rawBytes, inAlt := s.ring.TailAndAltScreen(promptTailWindow)
	if inAlt || len(rawBytes) == 0 {
		return false
	}
	return looksLikeInteractivePromptLine(extractLastNonEmptyLine(cleanPTYText(rawBytes)), "")
}

func hostAddress(host string, port int) (string, error) {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") && strings.Contains(host, ":") {
		host = host[1 : len(host)-1]
	}
	if port == 0 {
		port = 22
	}
	if port < 1 || port > 65535 {
		return "", errors.New("SSH 端口必须在 1 到 65535 之间")
	}
	nameChar := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.'
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		for _, r := range ip.Zone() {
			if !nameChar(r) {
				return "", errors.New("无效的 IPv6 接口名")
			}
		}
		host = ip.String()
	} else {
		if host == "" || len(host) > 253 {
			return "", errors.New("请输入有效的主机名或 IP 地址")
		}
		for _, r := range host {
			if !nameChar(r) {
				return "", errors.New("请输入主机名或 IP 地址，端口应填入独立字段")
			}
		}
		host = strings.ToLower(host)
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func authMode(cfg Config) string {
	auth := strings.ToLower(strings.TrimSpace(cfg.Auth))
	if auth == "" {
		if cfg.KeyPath != "" {
			return "key"
		}
		return "password"
	}
	return auth
}

func authMethod(ctx context.Context, cfg Config, ask ssh.KeyboardInteractiveChallenge) (ssh.AuthMethod, func(), error) {
	switch authMode(cfg) {
	case "password":
		return ssh.Password(cfg.Password), func() {}, nil
	case "key", "privatekey", "private-key":
		signer, err := readKeyInteractive(ctx, cfg.Host, cfg.User, cfg.KeyPath, cfg.Passphrase, ask)
		if err != nil {
			return nil, nil, err
		}
		return ssh.PublicKeys(signer), func() {}, nil
	case "agent":
		return agentMethod(ctx)
	default:
		return nil, nil, errors.New("不支持的 SSH 认证方式")
	}
}

func loginMethods(ctx context.Context, cfg Config, ask ssh.KeyboardInteractiveChallenge) ([]ssh.AuthMethod, func(), error) {
	var methods []ssh.AuthMethod
	release := func() {}
	mode := authMode(cfg)
	if ask == nil || cfg.Password != "" || mode != "password" {
		method, closeAuth, err := authMethod(ctx, cfg, ask)
		if err != nil {
			return nil, nil, err
		}
		methods, release = append(methods, method), closeAuth
	}
	if ask != nil {
		var promptMu sync.Mutex
		var promptedPass string
		var hasPromptedPass bool
		var autoUsed atomic.Bool

		if mode == "password" && cfg.Password == "" {
			methods = append(methods, ssh.PasswordCallback(func() (string, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				promptMu.Lock()
				if hasPromptedPass {
					p := promptedPass
					promptMu.Unlock()
					return p, nil
				}
				promptMu.Unlock()
				answers, err := askWithContext(ctx, ask, cfg.User, "服务器需要密码认证", []string{"SSH 密码"}, []bool{false})
				if err != nil {
					return "", err
				}
				promptMu.Lock()
				promptedPass, hasPromptedPass = answers[0], true
				promptMu.Unlock()
				return answers[0], nil
			}))
		}
		methods = append(methods, ssh.KeyboardInteractive(func(name, text string, questions []string, echo []bool) ([]string, error) {
			if len(questions) != len(echo) || len(questions) > 64 {
				return nil, errors.New("服务器返回了无效的交互认证问题")
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if cfg.Password != "" && len(questions) == 1 && !echo[0] && !autoUsed.Load() {
				qLower := strings.ToLower(questions[0])
				isPass := strings.Contains(qLower, "pass") || strings.Contains(questions[0], "密码") || strings.Contains(questions[0], "口令")
				isOTP := strings.Contains(qLower, "code") || strings.Contains(qLower, "otp") || strings.Contains(qLower, "token") || strings.Contains(questions[0], "验证")
				if isPass && !isOTP {
					autoUsed.Store(true)
					return []string{cfg.Password}, nil
				}
			}
			return askWithContext(ctx, ask, name, text, questions, echo)
		}))
	}
	return methods, release, nil
}

func askWithContext(ctx context.Context, ask ssh.KeyboardInteractiveChallenge, name, text string, questions []string, echo []bool) ([]string, error) {
	type reply struct {
		answers []string
		err     error
	}
	choice := make(chan reply, 1)
	go func() {
		answers, err := ask(name, text, questions, echo)
		choice <- reply{answers, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case answer := <-choice:
		if answer.err != nil {
			return nil, answer.err
		}
		if len(answer.answers) != len(questions) {
			return nil, errors.New("交互认证答复数量与问题不符")
		}
		return answer.answers, nil
	}
}

func expandKeyPath(p string) string {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home + p[1:]
		}
	}
	return p
}

func readKeyInteractive(ctx context.Context, host, user, keyPath, passphrase string, ask ssh.KeyboardInteractiveChallenge) (ssh.Signer, error) {
	expanded := expandKeyPath(keyPath)
	file, err := os.Open(expanded)
	if err != nil {
		return nil, fmt.Errorf("打开 SSH 私钥失败：%w", err)
	}
	defer file.Close()
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	defer clear(data)
	if len(data) > limit {
		return nil, errors.New("SSH 私钥超过 4 MiB")
	}
	keyBytes := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	signer, err := ssh.ParsePrivateKey(keyBytes)
	var locked *ssh.PassphraseMissingError
	if errors.As(err, &locked) {
		if passphrase == "" && ask != nil {
			answers, askErr := askWithContext(ctx, ask, user, fmt.Sprintf("私钥 %s 已加密，请输入解锁口令", expanded), []string{"私钥口令"}, []bool{false})
			if askErr != nil {
				return nil, askErr
			}
			passphrase = answers[0]
		}
		if passphrase == "" {
			return nil, errors.New("此私钥需要口令")
		}
		secret := []byte(passphrase)
		signer, err = ssh.ParsePrivateKeyWithPassphrase(keyBytes, secret)
		clear(secret)
	}
	if err != nil {
		return nil, fmt.Errorf("读取 SSH 私钥失败，请检查格式和口令：%w", err)
	}
	if certRaw, cErr := os.ReadFile(expanded + "-cert.pub"); cErr == nil && len(certRaw) > 0 && len(certRaw) <= 1<<20 {
		if pub, _, _, _, pErr := ssh.ParseAuthorizedKey(certRaw); pErr == nil {
			if cert, ok := pub.(*ssh.Certificate); ok {
				if certSigner, csErr := ssh.NewCertSigner(cert, signer); csErr == nil {
					return certSigner, nil
				}
			}
		}
	}
	return signer, nil
}

func preferredSSHConfig() ssh.Config {
	return ssh.Config{
		Ciphers: []string{
			ssh.CipherAES128GCM, ssh.CipherChaCha20Poly1305, ssh.CipherAES256GCM,
			ssh.CipherAES128CTR, ssh.CipherAES192CTR, ssh.CipherAES256CTR,
		},
		KeyExchanges: []string{
			ssh.KeyExchangeMLKEM768X25519, ssh.KeyExchangeCurve25519, "curve25519-sha256@libssh.org",
			ssh.KeyExchangeECDHP256, ssh.KeyExchangeECDHP384, ssh.KeyExchangeECDHP521,
			ssh.KeyExchangeDH14SHA256, ssh.KeyExchangeDH16SHA512, ssh.KeyExchangeDHGEXSHA256,
			ssh.InsecureKeyExchangeDH14SHA1,
		},
		MACs: []string{ssh.HMACSHA256ETM, ssh.HMACSHA512ETM, ssh.HMACSHA256, ssh.HMACSHA512, ssh.HMACSHA1},
	}
}

var preferredHostKeyAlgos = []string{
	ssh.CertAlgoED25519v01, ssh.KeyAlgoED25519,
	ssh.CertAlgoECDSA256v01, ssh.KeyAlgoECDSA256,
	ssh.CertAlgoECDSA384v01, ssh.KeyAlgoECDSA384,
	ssh.CertAlgoECDSA521v01, ssh.KeyAlgoECDSA521,
	ssh.CertAlgoRSASHA512v01, ssh.KeyAlgoRSASHA512,
	ssh.CertAlgoRSASHA256v01, ssh.KeyAlgoRSASHA256,
	ssh.CertAlgoRSAv01, ssh.KeyAlgoRSA,
}

func isOpenChannelError(err error) bool {
	var openErr *ssh.OpenChannelError
	return errors.As(err, &openErr)
}

type handshakeGuard struct {
	mu       sync.Mutex
	raw      net.Conn
	timer    *time.Timer
	budget   time.Duration
	depth    int
	timedOut atomic.Bool
	stopped  bool
}

func newHandshakeGuard(raw net.Conn, budget time.Duration) *handshakeGuard {
	if budget <= 0 {
		budget = sshHandshakeTimeout
	}
	g := &handshakeGuard{raw: raw, budget: budget}
	_ = raw.SetDeadline(time.Now().Add(budget))
	g.timer = time.AfterFunc(budget, func() {
		g.mu.Lock()
		if g.stopped || g.depth > 0 {
			g.mu.Unlock()
			return
		}
		g.timedOut.Store(true)
		conn := g.raw
		g.mu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
	})
	return g
}

func (g *handshakeGuard) enterInteractive() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return
	}
	g.depth++
	if g.depth == 1 {
		if g.timer != nil {
			g.timer.Stop()
		}
		if g.raw != nil {
			_ = g.raw.SetDeadline(time.Time{})
		}
	}
}

func (g *handshakeGuard) leaveInteractive() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.depth <= 0 {
		return
	}
	g.depth--
	if g.depth == 0 && !g.stopped {
		if g.raw != nil {
			_ = g.raw.SetDeadline(time.Now().Add(g.budget))
		}
		if g.timer != nil {
			g.timer.Reset(g.budget)
		}
	}
}

func (g *handshakeGuard) stop() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.stopped = true
	if g.timer != nil {
		g.timer.Stop()
	}
	g.mu.Unlock()
}

type jumpStream struct {
	net.Conn
	raw       net.Conn
	closeOnce sync.Once
}

func newJumpStream(raw net.Conn) *jumpStream {
	local, relay := net.Pipe()
	stream := &jumpStream{Conn: local, raw: raw}
	pump := func(dst io.Writer, src io.Reader) {
		_, _ = copyWithPool(dst, src)
		_ = relay.Close()
		_ = stream.Close()
	}
	go pump(relay, raw)
	go pump(raw, relay)
	return stream
}

func (c *jumpStream) LocalAddr() net.Addr  { return c.raw.LocalAddr() }
func (c *jumpStream) RemoteAddr() net.Addr { return c.raw.RemoteAddr() }
func (c *jumpStream) Close() error {
	err := c.Conn.Close()
	c.closeOnce.Do(func() { go c.raw.Close() })
	return err
}

func dialSSHClient(lifeCtx, dialCtx context.Context, cfg Config, cb Callbacks, parent *ssh.Client, depth int) (client *ssh.Client, ownedJumps []*ssh.Client, releaseJumps []func(), stops []func() bool, err error) {
	if depth > maxJumpDepth {
		return nil, nil, nil, nil, errors.New("跳板机链路过深（最多 5 级）")
	}
	address, err := hostAddress(cfg.Host, cfg.Port)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	user := strings.TrimSpace(cfg.User)
	if user == "" || strings.ContainsFunc(user, unicode.IsControl) {
		return nil, nil, nil, nil, errors.New("请填写有效的 SSH 用户名")
	}

	cleanupAll := func() { closeSSHResources(nil, ownedJumps, releaseJumps, stops) }
	var borrowedJump bool
	var borrowedRelease func()

	if parent == nil && cfg.ParentClient != nil {
		parent, borrowedJump = cfg.ParentClient, true
	} else if parent == nil && cfg.Jump != nil {
		cb.emitStatus("jump", "正在通过跳板机建立隧道...")
		jumpCB := cb
		jumpCB.Status = nil
		if cfg.DialJump != nil {
			jClient, owned, rel, jErr := cfg.DialJump(dialCtx, *cfg.Jump, jumpCB)
			if jErr != nil {
				return nil, nil, nil, nil, fmt.Errorf("连接跳板机 %s 失败：%w", cfg.Jump.Host, jErr)
			}
			parent = jClient
			if owned {
				ownedJumps = append(ownedJumps, jClient)
			} else {
				borrowedJump, borrowedRelease = true, rel
				if rel != nil {
					releaseJumps = append(releaseJumps, rel)
				}
			}
		} else {
			jClient, deeperOwned, deeperRel, jumpStops, jErr := dialSSHClient(lifeCtx, dialCtx, *cfg.Jump, jumpCB, nil, depth+1)
			if jErr != nil {
				return nil, nil, nil, nil, fmt.Errorf("连接跳板机 %s 失败：%w", cfg.Jump.Host, jErr)
			}
			ownedJumps, releaseJumps, stops, parent = append(deeperOwned, jClient), append(releaseJumps, deeperRel...), append(stops, jumpStops...), jClient
		}
	}

	var guardPtr atomic.Pointer[handshakeGuard]
	withPrompt := func(fn func()) {
		if g := guardPtr.Load(); g != nil {
			g.enterInteractive()
			defer g.leaveInteractive()
		}
		fn()
	}
	var wrappedChallenge ssh.KeyboardInteractiveChallenge
	if baseAsk := cb.challengeForHost(cfg.Host); baseAsk != nil {
		wrappedChallenge = func(name, instruction string, questions []string, echos []bool) (ans []string, err error) {
			withPrompt(func() { ans, err = baseAsk(name, instruction, questions, echos) })
			return
		}
	}
	var wrappedVerify func(address, algorithm, fingerprint string) bool
	if cb.Verify != nil {
		wrappedVerify = func(addr, alg, fp string) (ok bool) {
			withPrompt(func() { ok = cb.Verify(addr, alg, fp) })
			return
		}
	}
	var wrappedVerifyChanged func(address, algorithm, newFingerprint, oldFingerprint string) bool
	if cb.VerifyChanged != nil {
		wrappedVerifyChanged = func(addr, alg, newFP, oldFP string) (ok bool) {
			withPrompt(func() { ok = cb.VerifyChanged(addr, alg, newFP, oldFP) })
			return
		}
	}

	methods, release, err := loginMethods(dialCtx, cfg, wrappedChallenge)
	if err != nil {
		cleanupAll()
		return nil, nil, nil, nil, err
	}
	defer release()
	callback, err := hostVerifier(dialCtx, wrappedVerify, wrappedVerifyChanged)
	if err != nil {
		cleanupAll()
		return nil, nil, nil, nil, err
	}

	dialStepCtx, dialStepCancel := context.WithTimeout(dialCtx, sshHandshakeTimeout)
	defer dialStepCancel()

	var raw net.Conn
	if parent != nil {
		cb.emitStatus("dial", "正在经跳板机连接目标主机...")
		raw, err = parent.DialContext(dialStepCtx, "tcp", address)
		if err != nil && borrowedJump && cfg.Jump != nil && dialStepCtx.Err() == nil && !isOpenChannelError(err) {
			if borrowedRelease != nil {
				borrowedRelease()
				if len(releaseJumps) > 0 {
					releaseJumps = releaseJumps[:len(releaseJumps)-1]
				}
				borrowedRelease = nil
			}
			jumpCB := cb
			jumpCB.Status = nil
			if cfg.OnJumpDead != nil && cfg.OnJumpDead(*cfg.Jump, parent) && cfg.DialJump != nil {
				if jClient, owned, rel, jErr := cfg.DialJump(dialCtx, *cfg.Jump, jumpCB); jErr == nil {
					parent = jClient
					if owned {
						ownedJumps = append(ownedJumps, jClient)
					} else if rel != nil {
						releaseJumps = append(releaseJumps, rel)
					}
					raw, err = parent.DialContext(dialStepCtx, "tcp", address)
				}
			} else if cfg.ParentClient == nil {
				jumpCopy := *cfg.Jump
				jumpCopy.ParentClient = nil
				if jClient, deeperOwned, deeperRel, jumpStops, jErr := dialSSHClient(lifeCtx, dialCtx, jumpCopy, jumpCB, nil, depth+1); jErr == nil {
					ownedJumps, releaseJumps, stops, parent = append(deeperOwned, jClient), append(releaseJumps, deeperRel...), append(stops, jumpStops...), jClient
					raw, err = parent.DialContext(dialStepCtx, "tcp", address)
				}
			}
		}
		if err != nil {
			cleanupAll()
			if dialStepCtx.Err() != nil {
				return nil, nil, nil, nil, fmt.Errorf("通过跳板机连接 %s 超时：%w", address, dialStepCtx.Err())
			}
			return nil, nil, nil, nil, fmt.Errorf("通过跳板机连接 %s 失败：%w", address, err)
		}
		raw = newJumpStream(raw)
	} else {
		cb.emitStatus("dial", fmt.Sprintf("正在连接 %s...", address))
		raw, err = dialTCPWithProxy(dialStepCtx, address, cfg.Proxy)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("连接 %s 失败：%w", address, err)
		}
	}

	stopDial := context.AfterFunc(dialCtx, func() { raw.Close() })
	budget := sshHandshakeTimeout
	if dl, ok := dialCtx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < budget {
			budget = rem
		}
	}
	guard := newHandshakeGuard(raw, budget)
	guardPtr.Store(guard)

	cb.emitStatus("auth", "正在校验主机指纹与身份认证...")
	transport, channels, requests, err := ssh.NewClientConn(raw, address, &ssh.ClientConfig{
		Config: preferredSSHConfig(), ClientVersion: "SSH-2.0-Shell_1.6",
		User: user, Auth: methods, HostKeyCallback: callback, HostKeyAlgorithms: preferredHostKeyAlgos,
	})
	guard.stop()
	guardPtr.Store(nil)
	if !stopDial() {
		if err == nil {
			transport.Close()
		} else {
			raw.Close()
		}
		cleanupAll()
		if dialCtx.Err() != nil {
			return nil, nil, nil, nil, fmt.Errorf("SSH 握手失败：%w", dialCtx.Err())
		}
		return nil, nil, nil, nil, fmt.Errorf("SSH 握手失败：%w", err)
	}
	if err != nil {
		raw.Close()
		cleanupAll()
		if guard.timedOut.Load() {
			return nil, nil, nil, nil, fmt.Errorf("SSH 握手超时：%w", context.DeadlineExceeded)
		}
		return nil, nil, nil, nil, fmt.Errorf("SSH 握手失败：%w", err)
	}
	_ = raw.SetDeadline(time.Time{})
	stops = append(stops, context.AfterFunc(lifeCtx, func() { raw.Close() }))
	return ssh.NewClient(transport, channels, requests), ownedJumps, releaseJumps, stops, nil
}

func probeSSHClient(ctx context.Context, client *ssh.Client) (int64, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
		done <- err
	}()
	select {
	case <-probeCtx.Done():
		return 0, probeCtx.Err()
	case err := <-done:
		if err != nil {
			return 0, err
		}
		return max(int64(1), time.Since(start).Milliseconds()), nil
	}
}

func TestConnection(ctx context.Context, cfg Config, cb Callbacks) (int64, error) {
	ctx = nonNilCtx(ctx)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	client, ownedJumps, releaseJumps, stops, err := dialSSHClient(ctx, ctx, unpooledConfig(cfg, 0), cb, nil, 0)
	if err != nil {
		return 0, err
	}
	defer closeSSHResources(client, ownedJumps, releaseJumps, stops)
	return probeSSHClient(ctx, client)
}

func unpooledConfig(cfg Config, depth int) Config {
	cfg.ParentClient, cfg.DialJump, cfg.OnJumpDead = nil, nil, nil
	if cfg.Jump != nil && depth < maxJumpDepth {
		jump := unpooledConfig(*cfg.Jump, depth+1)
		cfg.Jump = &jump
	}
	return cfg
}

func sshChannelSetup(ctx context.Context, client *ssh.Client) (func(error) error, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	return func(err error) error {
		stop()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}, nil
}

func DialClient(lifeCtx, dialCtx context.Context, cfg Config, cb Callbacks) (*ssh.Client, func(), error) {
	if err := lifeCtx.Err(); err != nil {
		return nil, nil, err
	}
	if err := dialCtx.Err(); err != nil {
		return nil, nil, err
	}
	client, ownedJumps, releaseJumps, stops, err := dialSSHClient(lifeCtx, dialCtx, cfg, cb, nil, 0)
	if err != nil {
		return nil, nil, err
	}
	keepCtx, stopKeep := context.WithCancel(lifeCtx)
	var closed atomic.Bool
	var closeOnce sync.Once
	closeFn := func() {
		closeOnce.Do(func() {
			closed.Store(true)
			stopKeep()
			closeSSHResources(client, ownedJumps, releaseJumps, stops)
		})
	}
	keepSec := cfg.KeepAliveSec
	if keepSec <= 0 {
		keepSec = 30
	}
	go runClientKeepAlive(keepCtx, client, time.Duration(keepSec)*time.Second, &closed, func(error) { closeFn() }, nil)
	return client, closeFn, nil
}

func Connect(ctx context.Context, cfg Config, cb Callbacks) (*Session, error) {
	if cfg.Cols == 0 {
		cfg.Cols = 80
	}
	if cfg.Rows == 0 {
		cfg.Rows = 24
	}
	if !validSize(cfg.Cols, cfg.Rows) {
		return nil, errors.New("终端尺寸无效")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, ownedJumps, releaseJumps, stops, err := dialSSHClient(ctx, ctx, cfg, cb, nil, 0)
	if err != nil {
		return nil, err
	}

	s := newSession(ctx, client, ownedJumps, releaseJumps, stops, true)
	s.warmExecWorker(true)
	if cb.OnReady != nil {
		cb.OnReady(s)
	}

	cb.emitStatus("shell", "正在打开交互式终端...")
	setupCtx, cancelSetup := context.WithTimeout(ctx, sshHandshakeTimeout)
	defer cancelSetup()

	var (
		pty          *ssh.Session
		agentCleanup func()
		startupUnsub func()
		committed    bool
		setupErr     error
	)
	defer func() {
		if committed {
			return
		}
		if setupErr != nil {
			s.closeWithReason(setupErr)
		}
		if startupUnsub != nil {
			startupUnsub()
		}
		if agentCleanup != nil {
			agentCleanup()
		}
		if pty != nil {
			pty.Close()
		}
		s.markPTYReady()
	}()

	finishSetup, err := sshChannelSetup(setupCtx, client)
	if err != nil {
		setupErr = err
		return nil, err
	}
	if pty, err = client.NewSession(); err != nil {
		setupErr = finishSetup(err)
		return nil, fmt.Errorf("建立终端通道失败：%w", setupErr)
	}
	if cfg.ForwardAgent {
		if cleanup, aErr := setupAgentForwarding(s.sessionCtx, client, pty); aErr == nil {
			agentCleanup = cleanup
		} else {
			cb.emitStatus("warn", fmt.Sprintf("SSH Agent 转发未启用：%v", aErr))
		}
	}

	out := &outputWriter{output: cb.Output, capture: s.appendRing}
	pty.Stdout, pty.Stderr = out, out
	input, err := pty.StdinPipe()
	if err != nil {
		setupErr = finishSetup(err)
		return nil, setupErr
	}
	if err := pty.RequestPty("xterm-256color", cfg.Rows, cfg.Cols, ssh.TerminalModes{
		ssh.ECHO: 1, ttyModeIUTF8: 1, ssh.TTY_OP_ISPEED: 115200, ssh.TTY_OP_OSPEED: 115200,
	}); err != nil {
		setupErr = finishSetup(err)
		return nil, fmt.Errorf("远端拒绝分配交互终端：%w", setupErr)
	}
	_ = pty.Setenv("COLORTERM", "truecolor")

	startupCmd := strings.TrimSpace(cfg.StartupCommand)
	var startupCh <-chan []byte
	if startupCmd != "" {
		startupCh, startupUnsub = s.SubscribeOutput()
	}
	if err := finishSetup(pty.Shell()); err != nil {
		setupErr = err
		return nil, fmt.Errorf("启动远端 shell 失败：%w", err)
	}

	s.ptyMu.Lock()
	if s.closed.Load() {
		s.ptyMu.Unlock()
		return nil, context.Canceled
	}
	s.pty, s.agentCleanup = pty, agentCleanup
	s.write.Lock()
	s.input = input
	s.write.Unlock()
	s.ptyMu.Unlock()
	committed = true
	s.markPTYReady()

	if startupCmd != "" {
		go s.runStartupCommand(s.sessionCtx, startupCmd, startupCh, startupUnsub)
	}
	if cfg.KeepAliveSec > 0 {
		go s.keepAliveLoop(s.sessionCtx, time.Duration(cfg.KeepAliveSec)*time.Second, cb.Latency)
	}
	go s.watchExit(ctx, pty.Wait, cb.End)
	return s, nil
}

func (s *Session) runStartupCommand(ctx context.Context, cmd string, ch <-chan []byte, unsub func()) {
	defer func() {
		if unsub != nil {
			unsub()
		}
	}()
	maxWait, quietWait := startupMaxWait, startupQuietSettle
	if maxWait <= 0 {
		maxWait = 1800 * time.Millisecond
	}
	if quietWait <= 0 {
		quietWait = 250 * time.Millisecond
	}
	maxTimer := time.NewTimer(maxWait)
	defer maxTimer.Stop()

	var quietTimer *time.Timer
	var quietC <-chan time.Time
	defer func() { stopTimer(&quietTimer, &quietC) }()
	armQuiet := func() {
		stopTimer(&quietTimer, &quietC)
		quietTimer = time.NewTimer(quietWait)
		quietC = quietTimer.C
	}
	if s.hasRingOutput() {
		armQuiet()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closedCh:
			return
		case chunk := <-ch:
			if len(chunk) > 0 {
				armQuiet()
			}
		case <-quietC:
			if !s.closed.Load() {
				_ = s.Write([]byte(cmd + "\n"))
			}
			return
		case <-maxTimer.C:
			if !s.closed.Load() {
				_ = s.Write([]byte(cmd + "\n"))
			}
			return
		}
	}
}

func (s *Session) keepAliveLoop(ctx context.Context, interval time.Duration, onLatency func(int64)) {
	runClientKeepAlive(ctx, s.client, interval, &s.closed, s.closeWithReason, func(ms int64) {
		s.latencyMs.Store(ms)
		if onLatency != nil {
			onLatency(ms)
		}
	})
}

func runClientKeepAlive(ctx context.Context, client *ssh.Client, interval time.Duration, closed *atomic.Bool, onDead func(error), onLatency func(int64)) {
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	runKeepAliveLoop(ctx, interval, 10*time.Second, closed, func() error {
		_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
		return err
	}, onDead, onLatency)
}

func runKeepAliveLoop(ctx context.Context, interval, probeTimeout time.Duration, closed *atomic.Bool, sendProbe func() error, onDead func(error), onLatency func(int64)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var probeTimer *time.Timer
	var probeTimerC <-chan time.Time
	defer func() { stopTimer(&probeTimer, &probeTimerC) }()

	var probeCh chan error
	var probeStart time.Time
	missed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case err := <-probeCh:
			stopTimer(&probeTimer, &probeTimerC)
			probeCh = nil
			if closed.Load() {
				return
			}
			if err != nil {
				if isFatalTransportErr(err) || func() bool { missed++; return missed >= 3 }() {
					onDead(err)
					return
				}
			} else {
				missed = 0
				if onLatency != nil {
					onLatency(max(int64(1), time.Since(probeStart).Milliseconds()))
				}
			}
		case <-probeTimerC:
			probeTimerC = nil
			if closed.Load() {
				return
			}
			if missed++; missed >= 2 {
				onDead(ErrKeepAliveTimeout)
				return
			}
		case <-ticker.C:
			if closed.Load() {
				return
			}
			if probeCh != nil {
				if probeTimerC == nil {
					if missed++; missed >= 2 {
						onDead(ErrKeepAliveTimeout)
						return
					}
				}
				continue
			}
			probeStart = time.Now()
			ch := make(chan error, 1)
			probeCh = ch
			go func() { ch <- sendProbe() }()
			stopTimer(&probeTimer, &probeTimerC)
			probeTimer = time.NewTimer(probeTimeout)
			probeTimerC = probeTimer.C
		}
	}
}

func (s *Session) Client() *ssh.Client {
	if s == nil || s.closed.Load() {
		return nil
	}
	return s.client
}

func isFatalTransportErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, pat := range []string{"use of closed network connection", "connection reset", "broken pipe", "forcibly closed", "wsarecv", "wsasend"} {
		if strings.Contains(msg, pat) {
			return true
		}
	}
	return false
}

func (s *Session) Probe(ctx context.Context) (int64, error) {
	if s == nil || s.closed.Load() || s.client == nil {
		return 0, net.ErrClosed
	}
	ms, err := probeSSHClient(ctx, s.client)
	if err != nil {
		if isFatalTransportErr(err) {
			s.closeWithReason(err)
		}
		return 0, err
	}
	s.latencyMs.Store(ms)
	return ms, nil
}

func (s *Session) markPTYReady() {
	if s.ptyReady != nil {
		s.ptyReadyOnce.Do(func() { close(s.ptyReady) })
	}
}

func (s *Session) waitPTY() error {
	if s.ptyReady != nil {
		<-s.ptyReady
	}
	if s.closed.Load() {
		return net.ErrClosed
	}
	return nil
}

func (s *Session) warmExecWorker(async bool) {
	if s == nil || s.client == nil || s.closed.Load() || s.noPersistentExec.Load() {
		return
	}
	s.warmMu.Lock()
	if s.warmStarted {
		done := s.warmDone
		s.warmMu.Unlock()
		if !async && done != nil {
			<-done
		}
		return
	}
	s.warmStarted = true
	done := make(chan struct{})
	s.warmDone = done
	s.warmMu.Unlock()
	if async {
		go s.runWarmExecWorker(done)
	} else {
		s.runWarmExecWorker(done)
	}
}

func (s *Session) WarmExecWorker() { s.warmExecWorker(false) }

func (s *Session) runWarmExecWorker(done chan struct{}) {
	defer close(done)
	if s.closed.Load() || s.noPersistentExec.Load() || !s.execWorkerMu.TryLock() {
		return
	}
	defer s.execWorkerMu.Unlock()
	if s.closed.Load() || s.noPersistentExec.Load() || (s.execWorker != nil && !s.execWorker.isClosed()) {
		return
	}
	warmCtx := nonNilCtx(s.sessionCtx)
	w, err := startExecWorker(warmCtx, s.client)
	if err != nil {
		if !s.closed.Load() && warmCtx.Err() == nil {
			s.noPersistentExec.Store(true)
		}
		return
	}
	if s.closed.Load() {
		w.close()
		return
	}
	s.execWorker = w
}

func (s *Session) waitWarmInFlight(ctx context.Context) {
	s.warmMu.Lock()
	done := s.warmDone
	s.warmMu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (s *Session) Exec(ctx context.Context, command string, maxBytes int64) (string, error) {
	res, err := s.ExecDetailed(ctx, command, maxBytes)
	if err == nil && res.ExitCode != 0 {
		return res.Stdout, &ExitStatusError{Code: res.ExitCode, Stderr: res.Stderr}
	}
	return res.Stdout, err
}

func (s *Session) execWithWorker(setupCtx, runCtx context.Context, workerCmd, oneShotCmd string, maxBytes int64, closedErr error) (ExecResult, error) {
	if s.closed.Load() {
		return ExecResult{ExitCode: -1}, closedErr
	}
	if !s.noPersistentExec.Load() {
		s.waitWarmInFlight(runCtx)
		if err := runCtx.Err(); err != nil {
			return ExecResult{ExitCode: -1}, err
		}
		if s.closed.Load() {
			return ExecResult{ExitCode: -1}, closedErr
		}
	}
	if !s.noPersistentExec.Load() && s.execWorkerMu.TryLock() {
		defer s.execWorkerMu.Unlock()
		if s.execWorker == nil || s.execWorker.isClosed() {
			w, err := startExecWorker(setupCtx, s.client)
			if err != nil {
				if !s.closed.Load() && setupCtx.Err() == nil {
					s.noPersistentExec.Store(true)
				}
				if runCtx.Err() != nil {
					return ExecResult{ExitCode: -1}, runCtx.Err()
				}
				return s.execOneShotWithSetupCtx(setupCtx, runCtx, oneShotCmd, maxBytes)
			}
			if s.closed.Load() {
				w.close()
				return ExecResult{ExitCode: -1}, closedErr
			}
			s.execWorker = w
		}
		res, dispatched, err := s.execWorker.run(runCtx, workerCmd, maxBytes)
		if err == nil {
			return res, nil
		}
		s.execWorker.close()
		s.execWorker = nil
		if !dispatched && runCtx.Err() == nil && !s.closed.Load() {
			return s.execOneShotWithSetupCtx(setupCtx, runCtx, oneShotCmd, maxBytes)
		}
		return res, err
	}
	return s.execOneShotWithSetupCtx(setupCtx, runCtx, oneShotCmd, maxBytes)
}

func (s *Session) ExecDetailed(ctx context.Context, command string, maxBytes int64) (ExecResult, error) {
	return s.execWithWorker(ctx, ctx, command, command, maxBytes, net.ErrClosed)
}

func (s *Session) InstallPublicKey(ctx context.Context, pubKey string) error {
	pubKey = strings.TrimSpace(pubKey)
	if pubKey == "" || strings.ContainsAny(pubKey, "\r\n'") {
		return errors.New("公钥格式无效")
	}
	if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubKey)); err != nil {
		return fmt.Errorf("公钥解析失败：%w", err)
	}
	cmd := fmt.Sprintf(
		`mkdir -p ~/.ssh && chmod 700 ~/.ssh && touch ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys && (grep -qxF '%s' ~/.ssh/authorized_keys || printf '%%s\n' '%s' >> ~/.ssh/authorized_keys)`,
		pubKey, pubKey,
	)
	execCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := s.Exec(execCtx, cmd, 8192)
	return err
}

func validSize(cols, rows int) bool { return cols > 0 && rows > 0 && cols <= 10000 && rows <= 10000 }

func (s *Session) Write(b []byte) error {
	if err := s.waitPTY(); err != nil {
		return err
	}
	s.write.Lock()
	defer s.write.Unlock()
	if s.closed.Load() || s.input == nil {
		return net.ErrClosed
	}
	n, err := s.input.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func (s *Session) Resize(cols, rows int) error {
	if !validSize(cols, rows) {
		return errors.New("终端尺寸无效")
	}
	if err := s.waitPTY(); err != nil {
		return err
	}
	s.ptyMu.Lock()
	pty := s.pty
	s.ptyMu.Unlock()
	if s.closed.Load() || pty == nil {
		return net.ErrClosed
	}
	return pty.WindowChange(rows, cols)
}

func (s *Session) Close() {
	if s == nil {
		return
	}
	s.closeMu.Lock()
	if s.closed.Load() {
		s.closeMu.Unlock()
		return
	}
	s.userClosed.Store(true)
	s.closed.Store(true)
	s.closeMu.Unlock()
	s.closeInternal()
}

func (s *Session) closeWithReason(err error) {
	if s == nil {
		return
	}
	s.closeMu.Lock()
	if err != nil && !s.userClosed.Load() {
		e := err
		s.closeReason.CompareAndSwap(nil, &e)
	}
	if s.closed.Load() {
		s.closeMu.Unlock()
		return
	}
	s.closed.Store(true)
	s.closeMu.Unlock()
	s.closeInternal()
}

func (s *Session) closeInternal() {
	if s.closedCh != nil {
		s.closedOnce.Do(func() { close(s.closedCh) })
	}
	s.markPTYReady()
	if s.stopKeep != nil {
		s.stopKeep()
	}
	if s.client != nil {
		s.client.Close()
	}
	closeWorker := func() {
		if s.execWorker != nil {
			s.execWorker.close()
			s.execWorker = nil
		}
	}
	if s.execWorkerMu.TryLock() {
		closeWorker()
		s.execWorkerMu.Unlock()
	} else {
		go func() { s.execWorkerMu.Lock(); closeWorker(); s.execWorkerMu.Unlock() }()
	}
	s.CloseAllTunnels()
	s.ptyMu.Lock()
	agentCleanup, pty := s.agentCleanup, s.pty
	s.agentCleanup, s.pty = nil, nil
	s.ptyMu.Unlock()
	if agentCleanup != nil {
		agentCleanup()
	}
	if pty != nil {
		pty.Close()
	}
	closeSSHResources(nil, s.jumpClients, s.releaseJumps, s.stops)
	s.fileMu.Lock()
	if s.files != nil {
		s.files.Close()
	}
	s.fileMu.Unlock()
}
