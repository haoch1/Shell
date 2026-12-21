package remote

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// ProxyConfig configures an optional outbound SOCKS5, HTTP CONNECT, Windows system proxy, or direct dial for SSH.
type ProxyConfig struct {
	Type     string // "", "none", "direct", "system", "socks5", "http"
	Host     string
	Port     int
	User     string
	Password string
}

func dialTCPWithProxy(ctx context.Context, targetAddr string, p ProxyConfig) (net.Conn, error) {
	mode := strings.ToLower(strings.TrimSpace(p.Type))
	if mode == "system" {
		if resolved, useProxy := ResolveSystemProxy(targetAddr); useProxy {
			p, mode = resolved, strings.ToLower(strings.TrimSpace(resolved.Type))
		} else {
			mode = "direct"
		}
	}
	dialer := &net.Dialer{Timeout: 12 * time.Second, KeepAlive: 30 * time.Second, FallbackDelay: 150 * time.Millisecond}
	if mode == "" || mode == "none" || mode == "direct" {
		conn, err := dialer.DialContext(ctx, "tcp", targetAddr)
		if err == nil {
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetNoDelay(true)
			}
		}
		return conn, err
	}
	if strings.TrimSpace(p.Host) == "" || p.Port < 1 || p.Port > 65535 {
		return nil, errors.New("代理配置无效：请填写代理主机和有效端口")
	}
	proxyAddr := net.JoinHostPort(strings.TrimSpace(p.Host), strconv.Itoa(p.Port))
	if mode != "socks5" && mode != "http" {
		return nil, fmt.Errorf("不支持的代理协议：%s（支持 socks5 或 http）", p.Type)
	}

	conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 代理 %s 失败：%w", strings.ToUpper(mode), proxyAddr, err)
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}

	var tunnel net.Conn
	if mode == "socks5" {
		err = socks5Handshake(conn, targetAddr, p.User, p.Password)
		tunnel = conn
	} else {
		tunnel, err = httpConnectHandshake(conn, targetAddr, p.User, p.Password)
	}
	if err != nil {
		stop()
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if !stop() || ctx.Err() != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, context.Canceled
	}
	_ = conn.SetDeadline(time.Time{})
	return tunnel, nil
}

// socks5Handshake performs RFC 1928/1929 SOCKS5 CONNECT negotiation over conn.
func socks5Handshake(conn net.Conn, targetAddr, user, pass string) error {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return fmt.Errorf("无效的目标地址：%w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("无效的目标端口")
	}
	hasAuth := user != "" || pass != ""
	if hasAuth && (len(user) > 255 || len(pass) > 255) {
		return errors.New("SOCKS5 认证用户名或密码过长")
	}

	greet := []byte{0x05, 0x01, 0x00}
	if hasAuth {
		greet = []byte{0x05, 0x02, 0x00, 0x02}
	}
	if _, err := conn.Write(greet); err != nil {
		return fmt.Errorf("SOCKS5 握手发送失败：%w", err)
	}
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:2]); err != nil {
		return fmt.Errorf("读取 SOCKS5 握手响应失败：%w", err)
	}
	if hdr[0] != 0x05 {
		return fmt.Errorf("不支持的 SOCKS 版本：%d", hdr[0])
	}
	switch hdr[1] {
	case 0x00:
	case 0x02:
		if !hasAuth {
			return errors.New("SOCKS5 代理需要用户名和密码认证")
		}
		buf := make([]byte, 0, 3+len(user)+len(pass))
		buf = append(buf, 0x01, byte(len(user)))
		buf = append(buf, user...)
		buf = append(buf, byte(len(pass)))
		buf = append(buf, pass...)
		if _, err := conn.Write(buf); err != nil {
			return fmt.Errorf("发送 SOCKS5 认证失败：%w", err)
		}
		if _, err := io.ReadFull(conn, hdr[:2]); err != nil {
			return fmt.Errorf("读取 SOCKS5 认证响应失败：%w", err)
		}
		if hdr[1] != 0x00 {
			return errors.New("SOCKS5 代理认证被拒绝")
		}
	default:
		return fmt.Errorf("SOCKS5 代理不支持可用的认证方式（0x%02x）", hdr[1])
	}

	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00)
	if ip, ipErr := netip.ParseAddr(host); ipErr == nil {
		ip = ip.Unmap()
		if ip.Is4() {
			a := ip.As4()
			req = append(req, 0x01)
			req = append(req, a[:]...)
		} else {
			a := ip.As16()
			req = append(req, 0x04)
			req = append(req, a[:]...)
		}
	} else {
		if len(host) > 255 {
			return errors.New("目标域名过长")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("发送 SOCKS5 CONNECT 请求失败：%w", err)
	}
	if _, err := io.ReadFull(conn, hdr[:4]); err != nil {
		return fmt.Errorf("读取 SOCKS5 响应失败：%w", err)
	}
	if hdr[0] != 0x05 {
		return fmt.Errorf("无效的 SOCKS5 响应版本：%d", hdr[0])
	}
	if hdr[1] != 0x00 {
		return fmt.Errorf("SOCKS5 代理连接目标失败（错误码 0x%02x）", hdr[1])
	}
	var discardLen int
	switch hdr[3] {
	case 0x01:
		discardLen = 4 + 2
	case 0x04:
		discardLen = 16 + 2
	case 0x03:
		var n [1]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return err
		}
		discardLen = int(n[0]) + 2
	default:
		return fmt.Errorf("无效的 SOCKS5 地址类型：0x%02x", hdr[3])
	}
	var discard [258]byte
	_, err = io.ReadFull(conn, discard[:discardLen])
	return err
}

func httpConnectHandshake(conn net.Conn, targetAddr, user, pass string) (net.Conn, error) {
	reqLine := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Connection: Keep-Alive\r\n", targetAddr, targetAddr)
	if user != "" || pass != "" {
		reqLine += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)) + "\r\n"
	}
	reqLine += "\r\n"
	if _, err := conn.Write([]byte(reqLine)); err != nil {
		return nil, fmt.Errorf("发送 HTTP CONNECT 请求失败：%w", err)
	}
	return readConnectResponse(conn)
}

type bufferedTunnel struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedTunnel) Read(p []byte) (int, error) {
	if c.reader == nil {
		return c.Conn.Read(p)
	}
	n, err := c.reader.Read(p)
	if c.reader.Buffered() == 0 {
		c.reader = nil
	}
	return n, err
}

func readConnectResponse(conn net.Conn) (net.Conn, error) {
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return nil, fmt.Errorf("读取 HTTP 代理响应失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP 代理拒绝连接：%s", resp.Status)
	}
	if reader.Buffered() > 0 {
		return &bufferedTunnel{Conn: conn, reader: reader}, nil
	}
	return conn, nil
}
