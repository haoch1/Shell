package remote

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// TunnelSpec defines a Local (-L), Remote (-R), or Dynamic SOCKS5 (-D) port forward.
type TunnelSpec struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Mode       string `json:"mode"` // "local", "remote", "dynamic"
	BindHost   string `json:"bindHost"`
	BindPort   int    `json:"bindPort"`
	TargetHost string `json:"targetHost,omitempty"`
	TargetPort int    `json:"targetPort,omitempty"`
}

// TunnelStatus reports live metrics for an active port forward.
type TunnelStatus struct {
	TunnelSpec
	Active      bool   `json:"active"`
	Connections int64  `json:"connections"`
	BytesIn     int64  `json:"bytesIn"`
	BytesOut    int64  `json:"bytesOut"`
	Error       string `json:"error,omitempty"`
}

type activeTunnel struct {
	spec     TunnelSpec
	listener net.Listener
	ctx      context.Context
	cancel   context.CancelFunc
	active   atomic.Bool
	conns    atomic.Int64
	bytesIn  atomic.Int64
	bytesOut atomic.Int64
	lastErr  atomic.Value
	connsMu  sync.Mutex
	closed   bool
	openSet  map[net.Conn]struct{}
}

func (t *activeTunnel) status() TunnelStatus {
	errStr, _ := t.lastErr.Load().(string)
	return TunnelStatus{
		TunnelSpec: t.spec, Active: t.active.Load(), Connections: t.conns.Load(),
		BytesIn: t.bytesIn.Load(), BytesOut: t.bytesOut.Load(), Error: errStr,
	}
}

func (t *activeTunnel) track(c net.Conn) bool {
	t.connsMu.Lock()
	if t.closed {
		t.connsMu.Unlock()
		_ = c.Close()
		return false
	}
	t.openSet[c] = struct{}{}
	t.connsMu.Unlock()
	return true
}

func (t *activeTunnel) untrack(c net.Conn) {
	t.connsMu.Lock()
	delete(t.openSet, c)
	t.connsMu.Unlock()
}

func (t *activeTunnel) close() {
	t.active.Store(false)
	if t.cancel != nil {
		t.cancel()
	}
	if t.listener != nil {
		_ = t.listener.Close()
	}
	t.connsMu.Lock()
	t.closed = true
	for c := range t.openSet {
		_ = c.Close()
	}
	clear(t.openSet)
	t.connsMu.Unlock()
}

func (s *Session) StartTunnel(spec TunnelSpec) (TunnelStatus, error) {
	if s.closed.Load() {
		return TunnelStatus{}, net.ErrClosed
	}
	spec.Mode = strings.ToLower(strings.TrimSpace(spec.Mode))
	if spec.BindHost == "" {
		spec.BindHost = "127.0.0.1"
	}
	if spec.ID == "" {
		return TunnelStatus{}, errors.New("转发规则缺少 ID")
	}
	if spec.BindPort < 0 || spec.BindPort > 65535 {
		return TunnelStatus{}, errors.New("监听端口必须在 0 到 65535 之间")
	}
	switch spec.Mode {
	case "local", "remote":
		if spec.TargetHost == "" {
			spec.TargetHost = "127.0.0.1"
		}
		if spec.TargetPort < 1 || spec.TargetPort > 65535 {
			return TunnelStatus{}, errors.New("目标端口必须在 1 到 65535 之间")
		}
	case "dynamic":
	default:
		return TunnelStatus{}, errors.New("不支持的端口转发模式")
	}

	s.tunnelMu.Lock()
	if s.closed.Load() {
		s.tunnelMu.Unlock()
		return TunnelStatus{}, net.ErrClosed
	}
	prev := s.tunnels[spec.ID]
	delete(s.tunnels, spec.ID)
	s.tunnelMu.Unlock()
	if prev != nil {
		prev.close()
	}

	bindAddr := net.JoinHostPort(spec.BindHost, strconv.Itoa(spec.BindPort))
	var (
		ln  net.Listener
		err error
	)
	if spec.Mode == "remote" {
		if ln, err = s.client.Listen("tcp", bindAddr); err != nil {
			return TunnelStatus{}, fmt.Errorf("远端监听 %s 失败：%w", bindAddr, err)
		}
	} else {
		if ln, err = net.Listen("tcp", bindAddr); err != nil {
			label := "监听本地"
			if spec.Mode == "dynamic" {
				label = "启动 SOCKS5 监听"
			}
			return TunnelStatus{}, fmt.Errorf("%s %s 失败：%w", label, bindAddr, err)
		}
	}
	if spec.BindPort == 0 && ln.Addr() != nil {
		if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
			spec.BindPort = tcpAddr.Port
		} else if _, portStr, splitErr := net.SplitHostPort(ln.Addr().String()); splitErr == nil {
			if p, convErr := strconv.Atoi(portStr); convErr == nil && p > 0 {
				spec.BindPort = p
			}
		}
	}

	tCtx, tCancel := context.WithCancel(nonNilCtx(s.sessionCtx))
	at := &activeTunnel{spec: spec, listener: ln, ctx: tCtx, cancel: tCancel, openSet: make(map[net.Conn]struct{})}
	at.active.Store(true)

	s.tunnelMu.Lock()
	if s.closed.Load() {
		s.tunnelMu.Unlock()
		at.close()
		return TunnelStatus{}, net.ErrClosed
	}
	if s.tunnels == nil {
		s.tunnels = make(map[string]*activeTunnel)
	}
	raced := s.tunnels[spec.ID]
	s.tunnels[spec.ID] = at
	s.tunnelMu.Unlock()
	if raced != nil {
		raced.close()
	}

	go s.serveTunnel(at)
	return at.status(), nil
}

func (t *activeTunnel) dialAndPipe(inConn net.Conn, timeout time.Duration, dial func(context.Context) (net.Conn, error)) {
	dialCtx, cancel := context.WithTimeout(t.ctx, timeout)
	outConn, err := dial(dialCtx)
	cancel()
	if err != nil {
		if t.ctx.Err() == nil {
			t.lastErr.Store(err.Error())
		}
		return
	}
	if tcp, ok := outConn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	t.pipe(inConn, outConn)
}

func (s *Session) serveTunnel(t *activeTunnel) {
	defer t.active.Store(false)
	targetAddr := ""
	if t.spec.Mode == "local" || t.spec.Mode == "remote" {
		targetAddr = net.JoinHostPort(t.spec.TargetHost, strconv.Itoa(t.spec.TargetPort))
	}
	for {
		inConn, err := t.listener.Accept()
		if err != nil {
			if t.active.Load() && !s.closed.Load() {
				t.lastErr.Store(err.Error())
			}
			return
		}
		if tcp, ok := inConn.(*net.TCPConn); ok {
			_ = tcp.SetNoDelay(true)
		}
		if !t.track(inConn) {
			return
		}
		t.conns.Add(1)
		go func(c net.Conn) {
			defer func() { t.untrack(c); _ = c.Close(); t.conns.Add(-1) }()
			switch t.spec.Mode {
			case "local":
				t.dialAndPipe(c, 15*time.Second, func(ctx context.Context) (net.Conn, error) {
					return s.client.DialContext(ctx, "tcp", targetAddr)
				})
			case "remote":
				t.dialAndPipe(c, 10*time.Second, func(ctx context.Context) (net.Conn, error) {
					return (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", targetAddr)
				})
			case "dynamic":
				s.handleSOCKS5(t, c)
			}
		}(inConn)
	}
}

type countingWriter struct {
	w       io.Writer
	counter *atomic.Int64
}

func (cw countingWriter) Write(p []byte) (int, error) {
	n, err := cw.w.Write(p)
	if n > 0 {
		cw.counter.Add(int64(n))
	}
	return n, err
}

func (t *activeTunnel) pipe(a, b net.Conn) {
	if !t.track(b) {
		return
	}
	defer func() { t.untrack(b); _ = b.Close() }()
	var wg sync.WaitGroup
	pump := func(dst, src net.Conn, counter *atomic.Int64) {
		defer wg.Done()
		_, _ = copyWithPool(countingWriter{w: dst, counter: counter}, src)
		if tc, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		}
	}
	wg.Add(2)
	go pump(b, a, &t.bytesOut)
	go pump(a, b, &t.bytesIn)
	wg.Wait()
}

func socks5Reply(c net.Conn, code byte) error {
	_, err := c.Write([]byte{0x05, code, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	return err
}

func (s *Session) handleSOCKS5(t *activeTunnel, c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	var buf [260]byte
	if _, err := io.ReadFull(c, buf[:2]); err != nil || buf[0] != 0x05 {
		return
	}
	methods := buf[:int(buf[1])]
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	if bytes.IndexByte(methods, 0x00) < 0 {
		_, _ = c.Write([]byte{0x05, 0xFF})
		return
	}
	if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
		return
	}
	if _, err := io.ReadFull(c, buf[:4]); err != nil || buf[0] != 0x05 || buf[1] != 0x01 {
		_ = socks5Reply(c, 0x07)
		return
	}
	var host string
	switch buf[3] {
	case 0x01:
		if _, err := io.ReadFull(c, buf[:4]); err != nil {
			return
		}
		host = net.IP(buf[:4]).String()
	case 0x03:
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			return
		}
		dom := buf[:int(buf[0])]
		if _, err := io.ReadFull(c, dom); err != nil {
			return
		}
		host = string(dom)
	case 0x04:
		if _, err := io.ReadFull(c, buf[:16]); err != nil {
			return
		}
		host = net.IP(buf[:16]).String()
	default:
		_ = socks5Reply(c, 0x08)
		return
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(buf[:2]))
	if host == "" || port == 0 {
		_ = socks5Reply(c, 0x04)
		return
	}
	dialCtx, cancel := context.WithTimeout(t.ctx, 15*time.Second)
	outConn, err := s.client.DialContext(dialCtx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	cancel()
	if err != nil {
		if t.ctx.Err() == nil {
			_ = socks5Reply(c, 0x05)
		}
		return
	}
	if t.ctx.Err() != nil || socks5Reply(c, 0x00) != nil {
		_ = outConn.Close()
		return
	}
	_ = c.SetDeadline(time.Time{})
	t.pipe(c, outConn)
}

func (s *Session) StopTunnel(id string) {
	s.tunnelMu.Lock()
	t := s.tunnels[id]
	delete(s.tunnels, id)
	s.tunnelMu.Unlock()
	if t != nil {
		t.close()
	}
}

func (s *Session) ListTunnels() []TunnelStatus {
	s.tunnelMu.Lock()
	defer s.tunnelMu.Unlock()
	out := make([]TunnelStatus, 0, len(s.tunnels))
	for _, t := range s.tunnels {
		out = append(out, t.status())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *Session) CloseAllTunnels() {
	s.tunnelMu.Lock()
	all := make([]*activeTunnel, 0, len(s.tunnels))
	for _, t := range s.tunnels {
		all = append(all, t)
	}
	clear(s.tunnels)
	s.tunnelMu.Unlock()
	for _, t := range all {
		t.close()
	}
}
