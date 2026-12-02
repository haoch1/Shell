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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// JumpDialFunc acquires an authenticated *ssh.Client for a ProxyJump hop.
// If owned is true, the caller owns the client and closes it when the child session closes.
// If owned is false, the client is borrowed (from a live session or jump pool) and must NOT be closed;
// release (if non-nil) is invoked once when the child session finishes using the hop.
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

// ErrKeepAliveTimeout indicates the SSH transport failed consecutive keepalive probes.
var ErrKeepAliveTimeout = errors.New("SSH 心跳超时，连接已断开")

var (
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
	// OnReady fires immediately after SSH authentication (before interactive PTY setup finishes)
	// so callers can run multiplexed Exec/SFTP/Tunnels or reuse the transport without waiting for PTY.
	OnReady func(*Session)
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

const ringBufferLimit = 64 << 10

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
	ringMu           sync.Mutex
	ringBuf          []byte
	ringPos          int
	ringFull         bool
	inAltScreen      bool
	bracketedPaste   bool
	subMu            sync.Mutex
	subs             map[uint64]chan []byte
	nextSubID        uint64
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
			cp := append([]byte(nil), b...)
			w.output(cp)
		}
		w.mu.Unlock()
	}
	return len(b), nil
}

func (s *Session) appendRing(b []byte) {
	if len(b) == 0 {
		return
	}
	s.ringMu.Lock()
	if s.ringBuf == nil {
		s.ringBuf = make([]byte, ringBufferLimit)
	}
	if len(b) >= ringBufferLimit {
		copy(s.ringBuf, b[len(b)-ringBufferLimit:])
		s.ringPos = 0
		s.ringFull = true
		s.updateTerminalModesLocked(len(b))
		s.ringMu.Unlock()
		s.broadcastOutput(b)
		return
	}
	n := copy(s.ringBuf[s.ringPos:], b)
	if n < len(b) {
		copy(s.ringBuf, b[n:])
		s.ringPos = len(b) - n
		s.ringFull = true
		s.updateTerminalModesLocked(len(b))
		s.ringMu.Unlock()
		s.broadcastOutput(b)
		return
	}
	s.ringPos += n
	if s.ringPos == ringBufferLimit {
		s.ringPos = 0
		s.ringFull = true
	}
	s.updateTerminalModesLocked(len(b))
	s.ringMu.Unlock()
	s.broadcastOutput(b)
}

func (s *Session) broadcastOutput(b []byte) {
	if len(b) == 0 {
		return
	}
	s.subMu.Lock()
	if len(s.subs) == 0 {
		s.subMu.Unlock()
		return
	}
	for _, ch := range s.subs {
		cp := append([]byte(nil), b...)
		select {
		case ch <- cp:
		default:
		}
	}
	s.subMu.Unlock()
}

// SubscribeOutput registers a non-blocking subscriber for live raw PTY output bytes.
func (s *Session) SubscribeOutput() (<-chan []byte, func()) {
	ch := make(chan []byte, 256)
	s.subMu.Lock()
	if s.subs == nil {
		s.subs = make(map[uint64]chan []byte)
	}
	s.nextSubID++
	id := s.nextSubID
	s.subs[id] = ch
	s.subMu.Unlock()
	cancel := func() {
		s.subMu.Lock()
		delete(s.subs, id)
		s.subMu.Unlock()
	}
	return ch, cancel
}

var (
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)
	altScreenRe      = regexp.MustCompile(`\x1b\[\?(?:[0-9;]*;)?(?:1049|1047|47)(?:;[0-9;]*)?([hl])`)
	bracketedPasteRe = regexp.MustCompile(`\x1b\[\?(?:[0-9;]*;)?2004(?:;[0-9;]*)?([hl])`)
)

func (s *Session) ringTailLocked(window int) []byte {
	total := s.ringPos
	if s.ringFull {
		total = ringBufferLimit
	}
	if total == 0 || window <= 0 {
		return nil
	}
	if window > total {
		window = total
	}
	out := make([]byte, window)
	start := s.ringPos - window
	if start >= 0 {
		copy(out, s.ringBuf[start:s.ringPos])
	} else {
		n := copy(out, s.ringBuf[ringBufferLimit+start:])
		copy(out[n:], s.ringBuf[:s.ringPos])
	}
	return out
}

func (s *Session) updateTerminalModesLocked(added int) {
	tail := s.ringTailLocked(added + 32)
	if len(tail) == 0 || bytes.IndexByte(tail, 0x1b) < 0 {
		return
	}
	if matches := altScreenRe.FindAllSubmatch(tail, -1); len(matches) > 0 {
		last := matches[len(matches)-1][1]
		s.inAltScreen = len(last) == 1 && last[0] == 'h'
	}
	if matches := bracketedPasteRe.FindAllSubmatch(tail, -1); len(matches) > 0 {
		last := matches[len(matches)-1][1]
		s.bracketedPaste = len(last) == 1 && last[0] == 'h'
	}
}

func (s *Session) isInAltScreen() bool {
	s.ringMu.Lock()
	defer s.ringMu.Unlock()
	return s.inAltScreen
}

func (s *Session) isBracketedPaste() bool {
	s.ringMu.Lock()
	defer s.ringMu.Unlock()
	return s.bracketedPaste
}

func (s *Session) hasRingOutput() bool {
	s.ringMu.Lock()
	has := s.ringFull || s.ringPos > 0
	s.ringMu.Unlock()
	return has
}

func (s *Session) snapshotRingLocked() []byte {
	if s.ringFull {
		rawBytes := make([]byte, ringBufferLimit)
		n := copy(rawBytes, s.ringBuf[s.ringPos:])
		copy(rawBytes[n:], s.ringBuf[:s.ringPos])
		return rawBytes
	}
	if s.ringPos > 0 {
		rawBytes := make([]byte, s.ringPos)
		copy(rawBytes, s.ringBuf[:s.ringPos])
		return rawBytes
	}
	return nil
}

// RecentOutput returns the last `maxLines` lines of cleaned terminal output from the session ring buffer.
func (s *Session) RecentOutput(maxLines int) string {
	if maxLines <= 0 || maxLines > 500 {
		maxLines = 120
	}
	s.ringMu.Lock()
	rawBytes := s.snapshotRingLocked()
	s.ringMu.Unlock()

	for len(rawBytes) > 0 && !utf8.RuneStart(rawBytes[0]) {
		rawBytes = rawBytes[1:]
	}
	clean := ansiEscapeRe.ReplaceAllString(string(rawBytes), "")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "")
	lines := strings.Split(clean, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (s *Session) lastPromptLine() string {
	s.ringMu.Lock()
	rawBytes := s.snapshotRingLocked()
	s.ringMu.Unlock()
	if len(rawBytes) == 0 {
		return ""
	}
	return extractLastNonEmptyLine(cleanPTYText(rawBytes))
}

// IsPromptIdle reports whether the interactive PTY appears to be sitting idle at a shell prompt
// (not closed, has a live PTY stdin, not inside an alternate-screen fullscreen TUI, and the last
// non-empty cleaned line ends like a shell prompt rather than a continuation or password prompt).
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

	s.ringMu.Lock()
	inAlt := s.inAltScreen
	rawBytes := s.snapshotRingLocked()
	s.ringMu.Unlock()
	if inAlt || len(rawBytes) == 0 {
		return false
	}

	lastLine := extractLastNonEmptyLine(cleanPTYText(rawBytes))
	return looksLikeInteractivePromptLine(lastLine, "")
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
		auth = "password"
		if cfg.KeyPath != "" {
			auth = "key"
		}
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

		// Support password-only servers (without keyboard-interactive PAM) when the user left password blank.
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
				promptedPass = answers[0]
				hasPromptedPass = true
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
			// Auto-satisfy single non-echo PAM password prompt once when the user already supplied a password.
			if cfg.Password != "" && len(questions) == 1 && !echo[0] && !autoUsed.Load() {
				qLower := strings.ToLower(questions[0])
				isPassPrompt := strings.Contains(qLower, "pass") || strings.Contains(questions[0], "密码") || strings.Contains(questions[0], "口令")
				isOTP := strings.Contains(qLower, "code") || strings.Contains(qLower, "otp") || strings.Contains(qLower, "token") || strings.Contains(questions[0], "验证")
				if isPassPrompt && !isOTP {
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

func expandKeyPath(path string) string {
	path = strings.TrimSpace(path)
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return home + path[1:]
		}
	}
	return path
}

func readKey(path, passphrase string) (ssh.Signer, error) {
	return readKeyInteractive(context.Background(), "", "", path, passphrase, nil)
}

func readKeyInteractive(ctx context.Context, host, user, path, passphrase string, ask ssh.KeyboardInteractiveChallenge) (ssh.Signer, error) {
	expanded := expandKeyPath(path)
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
	// Strip UTF-8 BOM if the PEM file was edited on Windows.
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
	// OpenSSH certificate auto-discovery: if `<keyPath>-cert.pub` exists alongside the key, present the cert.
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

// preferredSSHConfig prioritizes fast hardware-accelerated AEAD ciphers, modern KEX, and EtM MACs
// while retaining full fallback compatibility with older CentOS/OpenWRT/network devices.
func preferredSSHConfig() ssh.Config {
	return ssh.Config{
		Ciphers: []string{
			ssh.CipherAES128GCM,
			ssh.CipherChaCha20Poly1305,
			ssh.CipherAES256GCM,
			ssh.CipherAES128CTR,
			ssh.CipherAES192CTR,
			ssh.CipherAES256CTR,
		},
		KeyExchanges: []string{
			ssh.KeyExchangeMLKEM768X25519,
			ssh.KeyExchangeCurve25519,
			"curve25519-sha256@libssh.org",
			ssh.KeyExchangeECDHP256,
			ssh.KeyExchangeECDHP384,
			ssh.KeyExchangeECDHP521,
			ssh.KeyExchangeDH14SHA256,
			ssh.KeyExchangeDH16SHA512,
			ssh.KeyExchangeDHGEXSHA256,
			ssh.InsecureKeyExchangeDH14SHA1,
		},
		MACs: []string{
			ssh.HMACSHA256ETM,
			ssh.HMACSHA512ETM,
			ssh.HMACSHA256,
			ssh.HMACSHA512,
			ssh.HMACSHA1,
		},
	}
}

var preferredHostKeyAlgos = []string{
	ssh.CertAlgoED25519v01,
	ssh.KeyAlgoED25519,
	ssh.CertAlgoECDSA256v01,
	ssh.KeyAlgoECDSA256,
	ssh.CertAlgoECDSA384v01,
	ssh.KeyAlgoECDSA384,
	ssh.CertAlgoECDSA521v01,
	ssh.KeyAlgoECDSA521,
	ssh.CertAlgoRSASHA512v01,
	ssh.KeyAlgoRSASHA512,
	ssh.CertAlgoRSASHA256v01,
	ssh.KeyAlgoRSASHA256,
	ssh.CertAlgoRSAv01,
	ssh.KeyAlgoRSA,
}

const (
	// RFC 4254 / OpenSSH IUTF8 mode (opcode 42): ensures Backspace erases full UTF-8/CJK codepoints.
	ttyModeIUTF8 = 42
)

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
	g := &handshakeGuard{
		raw:    raw,
		budget: budget,
	}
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

const maxJumpDepth = 5

// A forwarded SSH channel has no deadlines and Close only sends a message to
// the jump host. Give the inner SSH transport a stream it can close locally.
type jumpStream struct {
	net.Conn
	raw       net.Conn
	closeOnce sync.Once
}

func newJumpStream(raw net.Conn) *jumpStream {
	local, relay := net.Pipe()
	stream := &jumpStream{Conn: local, raw: raw}
	pump := func(dst io.Writer, src io.Reader) {
		_, _ = io.Copy(dst, src)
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

	cleanupAll := func() {
		for _, st := range stops {
			if st != nil {
				st()
			}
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

	var borrowedJump bool
	var borrowedRelease func()

	if parent == nil && cfg.ParentClient != nil {
		parent = cfg.ParentClient
		borrowedJump = true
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
				borrowedJump = true
				borrowedRelease = rel
				if rel != nil {
					releaseJumps = append(releaseJumps, rel)
				}
			}
		} else {
			jClient, deeperOwned, deeperRel, jumpStops, jErr := dialSSHClient(lifeCtx, dialCtx, *cfg.Jump, jumpCB, nil, depth+1)
			if jErr != nil {
				return nil, nil, nil, nil, fmt.Errorf("连接跳板机 %s 失败：%w", cfg.Jump.Host, jErr)
			}
			ownedJumps = append(deeperOwned, jClient)
			releaseJumps = append(releaseJumps, deeperRel...)
			stops = append(stops, jumpStops...)
			parent = jClient
		}
	}

	// Pause/clear raw socket handshake deadlines while blocked inside interactive user prompts.
	var guardPtr atomic.Pointer[handshakeGuard]
	enterPrompt := func() {
		if g := guardPtr.Load(); g != nil {
			g.enterInteractive()
		}
	}
	leavePrompt := func() {
		if g := guardPtr.Load(); g != nil {
			g.leaveInteractive()
		}
	}

	var wrappedChallenge ssh.KeyboardInteractiveChallenge
	if baseAsk := cb.challengeForHost(cfg.Host); baseAsk != nil {
		wrappedChallenge = func(name, instruction string, questions []string, echos []bool) ([]string, error) {
			enterPrompt()
			defer leavePrompt()
			return baseAsk(name, instruction, questions, echos)
		}
	}
	var wrappedVerify func(address, algorithm, fingerprint string) bool
	if cb.Verify != nil {
		wrappedVerify = func(addr, alg, fp string) bool {
			enterPrompt()
			defer leavePrompt()
			return cb.Verify(addr, alg, fp)
		}
	}
	var wrappedVerifyChanged func(address, algorithm, newFingerprint, oldFingerprint string) bool
	if cb.VerifyChanged != nil {
		wrappedVerifyChanged = func(addr, alg, newFP, oldFP string) bool {
			enterPrompt()
			defer leavePrompt()
			return cb.VerifyChanged(addr, alg, newFP, oldFP)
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
		// If a borrowed jump transport died silently (e.g. NAT timeout while idle), evict and retry once.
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
			canRetryPool := cfg.OnJumpDead != nil && cfg.OnJumpDead(*cfg.Jump, parent)
			if canRetryPool && cfg.DialJump != nil {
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
					ownedJumps = append(deeperOwned, jClient)
					releaseJumps = append(releaseJumps, deeperRel...)
					stops = append(stops, jumpStops...)
					parent = jClient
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
	// Handshake timeouts are enforced via raw.SetDeadline + handshakeGuard (ssh.NewClientConn ignores ClientConfig.Timeout).
	transport, channels, requests, err := ssh.NewClientConn(raw, address, &ssh.ClientConfig{
		Config:            preferredSSHConfig(),
		ClientVersion:     "SSH-2.0-Shell_1.6",
		User:              user,
		Auth:              methods,
		HostKeyCallback:   callback,
		HostKeyAlgorithms: preferredHostKeyAlgos,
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
	stopLife := context.AfterFunc(lifeCtx, func() { raw.Close() })
	stops = append(stops, stopLife)
	return ssh.NewClient(transport, channels, requests), ownedJumps, releaseJumps, stops, nil
}

// TestConnection dials the target, performs the SSH handshake and authentication, measures a clean
// non-interactive keepalive RTT in milliseconds, and closes all transports before returning.
func TestConnection(ctx context.Context, cfg Config, cb Callbacks) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	client, ownedJumps, releaseJumps, stops, err := dialSSHClient(ctx, ctx, unpooledConfig(cfg, 0), cb, nil, 0)
	if err != nil {
		return 0, err
	}
	defer func() {
		for _, st := range stops {
			if st != nil {
				st()
			}
		}
		client.Close()
		for i := len(ownedJumps) - 1; i >= 0; i-- {
			ownedJumps[i].Close()
		}
		for i := len(releaseJumps) - 1; i >= 0; i-- {
			if releaseJumps[i] != nil {
				releaseJumps[i]()
			}
		}
	}()

	probeCtx, probeCancel := context.WithTimeout(ctx, 5*time.Second)
	defer probeCancel()
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, _, pErr := client.SendRequest("keepalive@openssh.com", true, nil)
		done <- pErr
	}()
	select {
	case <-probeCtx.Done():
		return 0, probeCtx.Err()
	case pErr := <-done:
		if pErr != nil {
			return 0, pErr
		}
	}
	ms := time.Since(start).Milliseconds()
	if ms < 1 {
		ms = 1
	}
	return ms, nil
}

func unpooledConfig(cfg Config, depth int) Config {
	cfg.ParentClient = nil
	cfg.DialJump = nil
	cfg.OnJumpDead = nil
	// The dialer rejects deeper chains, including cycles.
	if cfg.Jump != nil && depth < maxJumpDepth {
		jump := unpooledConfig(*cfg.Jump, depth+1)
		cfg.Jump = &jump
	}
	return cfg
}

// The SSH library has no context-aware channel open or setup requests. Closing the
// transport unblocks both, including opens for which no channel exists yet.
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

// DialClient establishes a standalone authenticated *ssh.Client (with ProxyJump, proxy,
// known_hosts verification, fast crypto, and background keepalive) for jump-host transport pooling.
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
			for _, st := range stops {
				if st != nil {
					st()
				}
			}
			client.Close()
			for i := len(ownedJumps) - 1; i >= 0; i-- {
				ownedJumps[i].Close()
			}
			for i := len(releaseJumps) - 1; i >= 0; i-- {
				if releaseJumps[i] != nil {
					releaseJumps[i]()
				}
			}
		})
	}

	keepSec := cfg.KeepAliveSec
	if keepSec <= 0 {
		keepSec = 30
	}
	go runClientKeepAlive(keepCtx, client, time.Duration(keepSec)*time.Second, &closed, func(error) { closeFn() }, nil)
	return client, closeFn, nil
}

// Connect establishes an SSH session (optionally via ProxyJump or SOCKS5/HTTP proxy) and keeps ctx associated until close.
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

	keepCtx, stopKeep := context.WithCancel(ctx)
	s := &Session{
		client:       client,
		jumpClients:  ownedJumps,
		releaseJumps: releaseJumps,
		ptyReady:     make(chan struct{}),
		stops:        stops,
		sessionCtx:   keepCtx,
		stopKeep:     stopKeep,
		closedCh:     make(chan struct{}),
		tunnels:      make(map[string]*activeTunnel),
	}

	// Pre-warm the persistent `sh -s` exec worker concurrently with interactive PTY setup.
	s.startWarmExecWorkerAsync()

	// Expose the authenticated session immediately so MCP/Exec/Jump callers don't wait for PTY RTTs.
	if cb.OnReady != nil {
		cb.OnReady(s)
	}

	cb.emitStatus("shell", "正在打开交互式终端...")
	setupCtx, cancelSetup := context.WithTimeout(ctx, sshHandshakeTimeout)
	defer cancelSetup()
	finishSetup, err := sshChannelSetup(setupCtx, client)
	if err != nil {
		s.closeWithReason(err)
		return nil, err
	}
	pty, err := client.NewSession()
	if err != nil {
		err = finishSetup(err)
		s.closeWithReason(err)
		return nil, fmt.Errorf("建立终端通道失败：%w", err)
	}

	var agentCleanup func()
	if cfg.ForwardAgent {
		if cleanup, err := setupAgentForwarding(keepCtx, client, pty); err == nil {
			agentCleanup = cleanup
		} else {
			cb.emitStatus("warn", fmt.Sprintf("SSH Agent 转发未启用：%v", err))
		}
	}

	out := &outputWriter{
		output:  cb.Output,
		capture: s.appendRing,
	}
	pty.Stdout, pty.Stderr = out, out
	input, err := pty.StdinPipe()
	if err != nil {
		err = finishSetup(err)
		s.closeWithReason(err)
		if agentCleanup != nil {
			agentCleanup()
		}
		pty.Close()
		return nil, err
	}

	if err := pty.RequestPty("xterm-256color", cfg.Rows, cfg.Cols, ssh.TerminalModes{
		ssh.ECHO:          1,
		ttyModeIUTF8:      1,
		ssh.TTY_OP_ISPEED: 115200,
		ssh.TTY_OP_OSPEED: 115200,
	}); err != nil {
		err = finishSetup(err)
		s.closeWithReason(err)
		if agentCleanup != nil {
			agentCleanup()
		}
		pty.Close()
		return nil, fmt.Errorf("远端拒绝分配交互终端：%w", err)
	}
	_ = pty.Setenv("COLORTERM", "truecolor")

	startupCmd := strings.TrimSpace(cfg.StartupCommand)
	var startupCh <-chan []byte
	var startupUnsub func()
	if startupCmd != "" {
		startupCh, startupUnsub = s.SubscribeOutput()
	}

	if err := finishSetup(pty.Shell()); err != nil {
		s.closeWithReason(err)
		if startupUnsub != nil {
			startupUnsub()
		}
		if agentCleanup != nil {
			agentCleanup()
		}
		pty.Close()
		return nil, fmt.Errorf("启动远端 shell 失败：%w", err)
	}

	s.ptyMu.Lock()
	if s.closed.Load() {
		s.ptyMu.Unlock()
		if startupUnsub != nil {
			startupUnsub()
		}
		if agentCleanup != nil {
			agentCleanup()
		}
		pty.Close()
		s.markPTYReady()
		return nil, context.Canceled
	}
	s.pty = pty
	s.agentCleanup = agentCleanup
	s.write.Lock()
	s.input = input
	s.write.Unlock()
	s.ptyMu.Unlock()
	s.markPTYReady()

	if startupCmd != "" {
		go s.runStartupCommand(keepCtx, startupCmd, startupCh, startupUnsub)
	}

	if cfg.KeepAliveSec > 0 {
		go s.keepAliveLoop(keepCtx, time.Duration(cfg.KeepAliveSec)*time.Second, cb.Latency)
	}

	go func() {
		err := pty.Wait()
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

func (s *Session) runStartupCommand(ctx context.Context, cmd string, ch <-chan []byte, unsub func()) {
	defer func() {
		if unsub != nil {
			unsub()
		}
	}()
	maxWait := startupMaxWait
	if maxWait <= 0 {
		maxWait = 1800 * time.Millisecond
	}
	quietWait := startupQuietSettle
	if quietWait <= 0 {
		quietWait = 250 * time.Millisecond
	}

	maxTimer := time.NewTimer(maxWait)
	defer maxTimer.Stop()

	var quietTimer *time.Timer
	var quietC <-chan time.Time
	stopQuiet := func() {
		if quietTimer != nil {
			if !quietTimer.Stop() {
				select {
				case <-quietTimer.C:
				default:
				}
			}
			quietTimer = nil
			quietC = nil
		}
	}
	defer stopQuiet()

	armQuiet := func() {
		stopQuiet()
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

func runKeepAliveLoop(
	ctx context.Context,
	interval, probeTimeout time.Duration,
	closed *atomic.Bool,
	sendProbe func() error,
	onDead func(error),
	onLatency func(int64),
) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var probeTimer *time.Timer
	var probeTimerC <-chan time.Time
	stopProbeTimer := func() {
		if probeTimer != nil {
			if !probeTimer.Stop() {
				select {
				case <-probeTimer.C:
				default:
				}
			}
			probeTimer = nil
			probeTimerC = nil
		}
	}
	defer stopProbeTimer()

	resetProbeTimer := func(d time.Duration) {
		stopProbeTimer()
		probeTimer = time.NewTimer(d)
		probeTimerC = probeTimer.C
	}

	var probeCh chan error
	var probeStart time.Time
	missed := 0

	for {
		select {
		case <-ctx.Done():
			return
		case err := <-probeCh:
			stopProbeTimer()
			probeCh = nil
			if closed.Load() {
				return
			}
			if err != nil {
				if isFatalTransportErr(err) {
					onDead(err)
					return
				}
				missed++
				if missed >= 3 {
					onDead(err)
					return
				}
			} else {
				missed = 0
				ms := time.Since(probeStart).Milliseconds()
				if ms < 1 {
					ms = 1
				}
				if onLatency != nil {
					onLatency(ms)
				}
			}
		case <-probeTimerC:
			probeTimerC = nil
			if closed.Load() {
				return
			}
			missed++
			if missed >= 2 {
				onDead(ErrKeepAliveTimeout)
				return
			}
		case <-ticker.C:
			if closed.Load() {
				return
			}
			// Maintain at most ONE in-flight SendRequest across ticks to prevent globalSentMu/goroutine pileup.
			if probeCh != nil {
				if probeTimerC == nil {
					missed++
					if missed >= 2 {
						onDead(ErrKeepAliveTimeout)
						return
					}
				}
				continue
			}
			probeStart = time.Now()
			ch := make(chan error, 1)
			probeCh = ch
			go func() {
				ch <- sendProbe()
			}()
			resetProbeTimer(probeTimeout)
		}
	}
}

// Client returns the underlying live *ssh.Client for jump-host transport reuse, or nil if closed.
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
	return strings.Contains(msg, "use of closed network connection") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "forcibly closed") ||
		strings.Contains(msg, "wsarecv") ||
		strings.Contains(msg, "wsasend")
}

// Probe performs an immediate SSH keepalive RTT check and closes the session if transport is dead.
func (s *Session) Probe(ctx context.Context) (int64, error) {
	if s == nil || s.closed.Load() || s.client == nil {
		return 0, net.ErrClosed
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, _, err := s.client.SendRequest("keepalive@openssh.com", true, nil)
		done <- err
	}()
	select {
	case <-probeCtx.Done():
		return 0, probeCtx.Err()
	case err := <-done:
		if err != nil {
			if isFatalTransportErr(err) {
				s.closeWithReason(err)
			}
			return 0, err
		}
		ms := time.Since(start).Milliseconds()
		if ms < 1 {
			ms = 1
		}
		s.latencyMs.Store(ms)
		return ms, nil
	}
}

// IsClosed reports whether the session has been closed.
func (s *Session) IsClosed() bool {
	return s == nil || s.closed.Load()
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

func (s *Session) startWarmExecWorkerAsync() {
	if s == nil || s.client == nil || s.closed.Load() || s.noPersistentExec.Load() {
		return
	}
	s.warmMu.Lock()
	if s.warmStarted {
		s.warmMu.Unlock()
		return
	}
	s.warmStarted = true
	done := make(chan struct{})
	s.warmDone = done
	s.warmMu.Unlock()
	go s.runWarmExecWorker(done)
}

// WarmExecWorker pre-opens the persistent multiplexed `sh -s` exec channel so the first
// Exec / ExecDetailed call completes in 1 RTT. If warming is already running, it waits for it.
func (s *Session) WarmExecWorker() {
	if s == nil || s.client == nil || s.closed.Load() || s.noPersistentExec.Load() {
		return
	}
	s.warmMu.Lock()
	if s.warmStarted {
		done := s.warmDone
		s.warmMu.Unlock()
		if done != nil {
			<-done
		}
		return
	}
	s.warmStarted = true
	done := make(chan struct{})
	s.warmDone = done
	s.warmMu.Unlock()
	s.runWarmExecWorker(done)
}

func (s *Session) runWarmExecWorker(done chan struct{}) {
	defer close(done)
	if s.closed.Load() || s.noPersistentExec.Load() {
		return
	}
	if !s.execWorkerMu.TryLock() {
		return
	}
	defer s.execWorkerMu.Unlock()
	if s.closed.Load() || s.noPersistentExec.Load() || (s.execWorker != nil && !s.execWorker.isClosed()) {
		return
	}
	warmCtx := s.sessionCtx
	if warmCtx == nil {
		warmCtx = context.Background()
	}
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

func (s *Session) LatencyMs() int64 {
	return s.latencyMs.Load()
}

// Exec runs a short non-interactive command over a separate multiplexed channel on the same SSH connection.
func (s *Session) Exec(ctx context.Context, command string, maxBytes int64) (string, error) {
	res, err := s.ExecDetailed(ctx, command, maxBytes)
	if err == nil && res.ExitCode != 0 {
		return res.Stdout, &ExitStatusError{Code: res.ExitCode, Stderr: res.Stderr}
	}
	return res.Stdout, err
}

// ExecDetailed runs a non-interactive command and returns separated stdout, stderr, exit code, and timing.
// It uses a persistent multiplexed `sh -s` worker channel for 1-RTT execution when idle,
// coordinates cleanly with any in-flight WarmExecWorker(), and falls back seamlessly to a
// fresh SSH channel for concurrent calls or non-POSIX remotes.
func (s *Session) ExecDetailed(ctx context.Context, command string, maxBytes int64) (ExecResult, error) {
	if s.closed.Load() {
		return ExecResult{ExitCode: -1}, net.ErrClosed
	}
	if !s.noPersistentExec.Load() {
		s.waitWarmInFlight(ctx)
		if err := ctx.Err(); err != nil {
			return ExecResult{ExitCode: -1}, err
		}
		if s.closed.Load() {
			return ExecResult{ExitCode: -1}, net.ErrClosed
		}
	}
	if !s.noPersistentExec.Load() && s.execWorkerMu.TryLock() {
		defer s.execWorkerMu.Unlock()
		if s.execWorker == nil || s.execWorker.isClosed() {
			w, err := startExecWorker(ctx, s.client)
			if err != nil {
				if !s.closed.Load() && ctx.Err() == nil {
					s.noPersistentExec.Store(true)
				}
				if ctx.Err() != nil {
					return ExecResult{ExitCode: -1}, ctx.Err()
				}
				return s.execOneShot(ctx, command, maxBytes)
			}
			s.execWorker = w
		}
		res, dispatched, err := s.execWorker.run(ctx, command, maxBytes)
		if err == nil {
			return res, nil
		}
		// Always tear down a broken worker so the next call spawns a fresh one,
		// but NEVER re-execute via execOneShot once the command was written to stdin.
		s.execWorker.close()
		s.execWorker = nil
		if !dispatched && ctx.Err() == nil && !s.closed.Load() {
			return s.execOneShot(ctx, command, maxBytes)
		}
		return res, err
	}
	return s.execOneShot(ctx, command, maxBytes)
}

// InstallPublicKey appends an OpenSSH public key line to ~/.ssh/authorized_keys safely without duplicates.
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

func validSize(cols, rows int) bool {
	return cols > 0 && rows > 0 && cols <= 10000 && rows <= 10000
}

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
	// Closing the transport also releases remote forwards and unblocks any
	// pending global request before reverse tunnel listeners try to close.
	if s.client != nil {
		s.client.Close()
	}
	if s.execWorkerMu.TryLock() {
		if s.execWorker != nil {
			s.execWorker.close()
			s.execWorker = nil
		}
		s.execWorkerMu.Unlock()
	}
	s.CloseAllTunnels()
	for _, st := range s.stops {
		if st != nil {
			st()
		}
	}
	s.ptyMu.Lock()
	agentCleanup := s.agentCleanup
	s.agentCleanup = nil
	pty := s.pty
	s.pty = nil
	s.ptyMu.Unlock()
	if agentCleanup != nil {
		agentCleanup()
	}
	if pty != nil {
		pty.Close()
	}
	for i := len(s.jumpClients) - 1; i >= 0; i-- {
		s.jumpClients[i].Close()
	}
	for i := len(s.releaseJumps) - 1; i >= 0; i-- {
		if s.releaseJumps[i] != nil {
			s.releaseJumps[i]()
		}
	}
	s.fileMu.Lock()
	if s.files != nil {
		s.files.Close()
	}
	s.fileMu.Unlock()
}
