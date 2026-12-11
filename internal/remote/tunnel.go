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
		TunnelSpec:  t.spec,
		Active:      t.active.Load(),
		Connections: t.conns.Load(),
		BytesIn:     t.bytesIn.Load(),
		BytesOut:    t.bytesOut.Load(),
		Error:       errStr,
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

// StartTunnel starts a Local, Remote, or Dynamic SOCKS5 tunnel over this SSH session.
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

	// Stop and remove any existing tunnel with the same ID BEFORE binding so restarting on the same port never hits EADDRINUSE.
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

	var ln net.Listener
	var err error
	switch spec.Mode {
	case "local":
		ln, err = net.Listen("tcp", bindAddr)
		if err != nil {
			return TunnelStatus{}, fmt.Errorf("监听本地 %s 失败：%w", bindAddr, err)
		}
	case "remote":
		ln, err = s.client.Listen("tcp", bindAddr)
		if err != nil {
			return TunnelStatus{}, fmt.Errorf("远端监听 %s 失败：%w", bindAddr, err)
		}
	case "dynamic":
		ln, err = net.Listen("tcp", bindAddr)
		if err != nil {
			return TunnelStatus{}, fmt.Errorf("启动 SOCKS5 监听 %s 失败：%w", bindAddr, err)
		}
	}

	// Populate actual bound port when BindPort == 0 (ephemeral port).
	if spec.BindPort == 0 && ln.Addr() != nil {
		if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
			spec.BindPort = tcpAddr.Port
		} else if _, portStr, splitErr := net.SplitHostPort(ln.Addr().String()); splitErr == nil {
			if p, convErr := strconv.Atoi(portStr); convErr == nil && p > 0 {
				spec.BindPort = p
			}
		}
	}

	parentCtx := s.sessionCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	tCtx, tCancel := context.WithCancel(parentCtx)
	at := &activeTunnel{
		spec:     spec,
		listener: ln,
		ctx:      tCtx,
		cancel:   tCancel,
		openSet:  make(map[net.Conn]struct{}),
	}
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
	var raced *activeTunnel
	if existing := s.tunnels[spec.ID]; existing != nil {
		raced = existing
	}
	s.tunnels[spec.ID] = at
	s.tunnelMu.Unlock()
	if raced != nil {
		raced.close()
	}

	go s.serveTunnel(at)
	return at.status(), nil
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
			defer func() {
				t.untrack(c)
				_ = c.Close()
				t.conns.Add(-1)
			}()
			switch t.spec.Mode {
			case "local":
				dialCtx, cancel := context.WithTimeout(t.ctx, 15*time.Second)
				outConn, err := s.client.DialContext(dialCtx, "tcp", targetAddr)
				cancel()
				if err != nil {
					if t.ctx.Err() == nil {
						t.lastErr.Store(err.Error())
					}
					return
				}
				t.pipe(c, outConn)
			case "remote":
				dialCtx, cancel := context.WithTimeout(t.ctx, 10*time.Second)
				dialer := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
				outConn, err := dialer.DialContext(dialCtx, "tcp", targetAddr)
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
				t.pipe(c, outConn)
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
	defer func() {
		t.untrack(b)
		_ = b.Close()
	}()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = copyWithPool(countingWriter{w: b, counter: &t.bytesOut}, a)
		if tc, ok := b.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = copyWithPool(countingWriter{w: a, counter: &t.bytesIn}, b)
		if tc, ok := a.(interface{ CloseWrite() error }); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

// handleSOCKS5 implements a minimal RFC 1928 SOCKS5 CONNECT proxy over the SSH connection.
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
	// Accept NO AUTHENTICATION REQUIRED (0x00).
	if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
		return
	}
	if _, err := io.ReadFull(c, buf[:4]); err != nil || buf[0] != 0x05 || buf[1] != 0x01 {
		_, _ = c.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	var host string
	switch buf[3] {
	case 0x01: // IPv4
		if _, err := io.ReadFull(c, buf[:4]); err != nil {
			return
		}
		host = net.IP(buf[:4]).String()
	case 0x03: // Domain
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			return
		}
		dom := buf[:int(buf[0])]
		if _, err := io.ReadFull(c, dom); err != nil {
			return
		}
		host = string(dom)
	case 0x04: // IPv6
		if _, err := io.ReadFull(c, buf[:16]); err != nil {
			return
		}
		host = net.IP(buf[:16]).String()
	default:
		_, _ = c.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	if _, err := io.ReadFull(c, buf[:2]); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(buf[:2]))
	if host == "" || port == 0 {
		_, _ = c.Write([]byte{0x05, 0x04, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	dest := net.JoinHostPort(host, strconv.Itoa(port))

	dialCtx, cancel := context.WithTimeout(t.ctx, 15*time.Second)
	outConn, err := s.client.DialContext(dialCtx, "tcp", dest)
	cancel()
	if err != nil {
		if t.ctx.Err() == nil {
			_, _ = c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		}
		return
	}
	if t.ctx.Err() != nil {
		_ = outConn.Close()
		return
	}
	if _, err := c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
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
