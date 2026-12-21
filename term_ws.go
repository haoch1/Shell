package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haoch1/Shell/internal/termbuf"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type termWSServer struct {
	app    *App
	token  string
	server *http.Server
	port   int
	mu     sync.RWMutex
	conns  map[string]*termWSConn
}

type termWSConn struct {
	sessionID    string
	raw          net.Conn
	bw           *bufio.Writer
	outCh        chan []byte
	done         chan struct{}
	closeOnce    sync.Once
	writeMu      sync.Mutex
	lastDeadline time.Time
}

func startTermWSServer(app *App) (*termWSServer, error) {
	var rawTok [24]byte
	if _, err := rand.Read(rawTok[:]); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &termWSServer{app: app, token: hex.EncodeToString(rawTok[:]), port: ln.Addr().(*net.TCPAddr).Port, conns: make(map[string]*termWSConn)}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/term", s.handleUpgrade)
	s.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.server.Serve(ln) }()
	return s, nil
}

func (s *termWSServer) Stop() {
	if s == nil {
		return
	}
	_ = s.server.Close()
	s.mu.Lock()
	for id, c := range s.conns {
		c.Close()
		delete(s.conns, id)
	}
	s.mu.Unlock()
}

func (s *termWSServer) URLForSession(sessionID string) string {
	if s == nil || s.port == 0 {
		return ""
	}
	return "ws://127.0.0.1:" + strconv.Itoa(s.port) + "/ws/term?id=" + url.QueryEscape(sessionID) + "&token=" + s.token
}

func (s *termWSServer) lookup(sessionID string) *termWSConn {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	c := s.conns[sessionID]
	s.mu.RUnlock()
	return c
}

func (s *termWSServer) SendOutput(sessionID string, data []byte) bool {
	if len(data) == 0 {
		return false
	}
	if c := s.lookup(sessionID); c != nil {
		return c.Enqueue(data)
	}
	return false
}

func (s *termWSServer) CloseSession(sessionID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	c := s.conns[sessionID]
	delete(s.conns, sessionID)
	s.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (s *termWSServer) FinishSession(sessionID string) {
	c := s.lookup(sessionID)
	if c == nil {
		return
	}
	timer := time.AfterFunc(time.Second, c.Close)
	defer timer.Stop()
	select {
	case c.outCh <- nil:
	case <-c.done:
		return
	}
	<-c.done
}

func isAllowedWSOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch u.Scheme {
	case "http", "https":
		return host == "wails.localhost" || host == "localhost" || host == "127.0.0.1" || host == "::1"
	case "wails":
		return host == "wails" || host == "localhost" || host == "wails.localhost"
	default:
		return false
	}
}

func (s *termWSServer) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	if !isAllowedWSOrigin(r.Header.Get("Origin")) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("token")), []byte(s.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sessionID := strings.TrimSpace(q.Get("id"))
	if len(sessionID) < 1 || len(sessionID) > 80 {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	wsKey := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if wsKey == "" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "upgrade required", http.StatusUpgradeRequired)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	raw, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	if tcp, ok := raw.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	_ = raw.SetDeadline(time.Time{})

	sum := sha1.Sum([]byte(wsKey + wsGUID))
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
		base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil || rw.Flush() != nil {
		raw.Close()
		return
	}

	c := &termWSConn{
		sessionID: sessionID, raw: raw, bw: bufio.NewWriterSize(raw, 64<<10),
		outCh: make(chan []byte, 512), done: make(chan struct{}),
	}
	s.mu.Lock()
	if old := s.conns[sessionID]; old != nil {
		old.Close()
	}
	s.conns[sessionID] = c
	s.mu.Unlock()

	go c.writeLoop()
	c.readLoop(rw.Reader, s)

	s.mu.Lock()
	if s.conns[sessionID] == c {
		delete(s.conns, sessionID)
	}
	s.mu.Unlock()
	c.Close()
}

func (c *termWSConn) Enqueue(data []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case <-c.done:
		return false
	case c.outCh <- data:
		return true
	}
}

func (c *termWSConn) Close() {
	c.closeOnce.Do(func() { close(c.done); _ = c.raw.Close() })
}

func (c *termWSConn) writeLoop() {
	const maxBatch = 64 << 10
	var batch []byte
	defer c.Close()
	for {
		var first []byte
		select {
		case <-c.done:
			return
		case first = <-c.outCh:
		}
		if first == nil {
			_ = c.writeFrame(0x8, nil)
			return
		}
		payload, batched, finished := first, false, false
		batch = batch[:0]
	drain:
		for len(payload) < maxBatch {
			select {
			case more := <-c.outCh:
				if more == nil {
					finished = true
					break drain
				}
				if !batched {
					batch = append(batch, first...)
					termbuf.PutChunk(first)
					batched = true
				}
				batch = append(batch, more...)
				termbuf.PutChunk(more)
				payload = batch
			default:
				break drain
			}
		}
		err := c.writeFrame(0x2, payload)
		if !batched {
			termbuf.PutChunk(first)
		} else if cap(batch) > maxBatch*2 {
			batch = nil
		}
		if err != nil {
			return
		}
		if finished {
			_ = c.writeFrame(0x8, nil)
			return
		}
	}
}

func (c *termWSConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if now := time.Now(); now.Sub(c.lastDeadline) >= 2*time.Second {
		_ = c.raw.SetWriteDeadline(now.Add(10 * time.Second))
		c.lastDeadline = now
	}
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	n, hdrLen := len(payload), 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1], hdrLen = 126, 4
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
	default:
		hdr[1], hdrLen = 127, 10
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
	}
	if _, err := c.bw.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.bw.Write(payload); err != nil {
			return err
		}
	}
	return c.bw.Flush()
}

func (c *termWSConn) readLoop(br *bufio.Reader, srv *termWSServer) {
	var msgBuf, frameBuf []byte
	flushMsg := func() {
		if len(msgBuf) > 0 {
			_ = srv.app.writeTerminalInput(c.sessionID, msgBuf)
			msgBuf = msgBuf[:0]
		}
	}
	for {
		fin, opcode, payload, err := readWSFrameInto(br, 2<<20, &frameBuf)
		if err != nil {
			return
		}
		switch opcode {
		case 0x8:
			_ = c.writeFrame(0x8, nil)
			return
		case 0x9:
			_ = c.writeFrame(0xA, payload)
		case 0x1, 0x2:
			if fin && len(msgBuf) == 0 {
				if len(payload) > 0 {
					_ = srv.app.writeTerminalInput(c.sessionID, payload)
				}
			} else {
				msgBuf = append(msgBuf[:0], payload...)
				if fin {
					flushMsg()
				}
			}
		case 0x0:
			if len(msgBuf)+len(payload) <= 2<<20 {
				msgBuf = append(msgBuf, payload...)
			}
			if fin {
				flushMsg()
			}
		}
		if cap(frameBuf) > 64<<10 {
			frameBuf = nil
		}
	}
}

func readWSFrame(r io.Reader, maxLen int) (bool, byte, []byte, error) {
	return readWSFrameInto(r, maxLen, nil)
}

func readWSFrameInto(r io.Reader, maxLen int, scratch *[]byte) (fin bool, opcode byte, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return false, 0, nil, err
	}
	fin, opcode, masked, length := (h[0]&0x80) != 0, h[0]&0x0F, (h[1]&0x80) != 0, uint64(h[1]&0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > uint64(maxLen) {
		return false, 0, nil, errors.New("frame too large")
	}
	var maskKey [4]byte
	if masked {
		if _, err = io.ReadFull(r, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}
	if length == 0 {
		return fin, opcode, nil, nil
	}
	n := int(length)
	if scratch != nil {
		if cap(*scratch) < n {
			*scratch = make([]byte, n)
		}
		payload = (*scratch)[:n]
	} else {
		payload = make([]byte, n)
	}
	if _, err = io.ReadFull(r, payload); err != nil {
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i&3]
		}
	}
	return fin, opcode, payload, nil
}
