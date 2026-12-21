package remote

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// SystemProxyInfo describes the currently active Windows system proxy or environment proxy.
type SystemProxyInfo struct {
	Enabled  bool   `json:"enabled"`
	Protocol string `json:"protocol,omitempty"` // "socks5" or "http"
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"-"`
	Bypass   string `json:"bypass,omitempty"`
	Source   string `json:"source,omitempty"`  // "windows", "env", or ""
	Summary  string `json:"summary,omitempty"` // e.g. "http://127.0.0.1:7897"
}

func DetectSystemProxy() SystemProxyInfo {
	if info, ok := readWindowsRegistryProxy(); ok {
		return info
	}
	if info, ok := readEnvProxy(); ok {
		return info
	}
	return SystemProxyInfo{}
}

func (s *SystemProxyInfo) withSummary(source, bypass string) {
	s.Enabled, s.Source, s.Bypass = true, source, strings.TrimSpace(bypass)
	s.Summary = fmt.Sprintf("%s://%s", s.Protocol, net.JoinHostPort(s.Host, strconv.Itoa(s.Port)))
}

func readWindowsRegistryProxy() (SystemProxyInfo, bool) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return SystemProxyInfo{}, false
	}
	defer k.Close()
	if enabled, _, err := k.GetIntegerValue("ProxyEnable"); err != nil || enabled == 0 {
		return SystemProxyInfo{}, false
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil || strings.TrimSpace(server) == "" {
		return SystemProxyInfo{}, false
	}
	info, ok := parseWindowsProxyServer(server)
	if !ok {
		return SystemProxyInfo{}, false
	}
	bypass, _, _ := k.GetStringValue("ProxyOverride")
	info.withSummary("windows", bypass)
	return info, true
}

func parseWindowsProxyServer(raw string) (SystemProxyInfo, bool) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return SystemProxyInfo{}, false
	}
	if !strings.Contains(raw, "=") {
		return parseSingleProxyEndpoint(raw, "http")
	}
	entries := map[string]string{}
	for _, part := range strings.Split(raw, ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
			entries[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	for _, key := range []string{"socks", "socks5", "socks4", "https", "http"} {
		if val := entries[key]; val != "" {
			defProto := "http"
			if strings.HasPrefix(key, "socks") {
				defProto = "socks5"
			}
			if info, ok := parseSingleProxyEndpoint(val, defProto); ok {
				return info, true
			}
		}
	}
	return SystemProxyInfo{}, false
}

func parseSingleProxyEndpoint(raw, defaultProto string) (SystemProxyInfo, bool) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return SystemProxyInfo{}, false
	}
	if !strings.Contains(raw, "://") {
		raw = defaultProto + "://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return SystemProxyInfo{}, false
	}
	var proto string
	switch scheme := strings.ToLower(u.Scheme); {
	case strings.HasPrefix(scheme, "socks"):
		proto = "socks5"
	case scheme == "http" || scheme == "https":
		proto = "http"
	default:
		return SystemProxyInfo{}, false
	}
	port := 8080
	if proto == "socks5" {
		port = 1080
	}
	if pStr := u.Port(); pStr != "" {
		p, err := strconv.Atoi(pStr)
		if err != nil || p < 1 || p > 65535 {
			return SystemProxyInfo{}, false
		}
		port = p
	}
	var user, pass string
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	return SystemProxyInfo{Enabled: true, Protocol: proto, Host: u.Hostname(), Port: port, User: user, Password: pass}, true
}

func readEnvProxy() (SystemProxyInfo, bool) {
	for _, key := range []string{"ALL_PROXY", "all_proxy", "HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		val := strings.TrimSpace(os.Getenv(key))
		if val == "" {
			continue
		}
		defProto := "http"
		if strings.HasPrefix(strings.ToLower(val), "socks") {
			defProto = "socks5"
		}
		if info, ok := parseSingleProxyEndpoint(val, defProto); ok {
			bypass := os.Getenv("NO_PROXY")
			if strings.TrimSpace(bypass) == "" {
				bypass = os.Getenv("no_proxy")
			}
			info.withSummary("env", bypass)
			return info, true
		}
	}
	return SystemProxyInfo{}, false
}

func ResolveSystemProxy(targetAddr string) (ProxyConfig, bool) {
	info := DetectSystemProxy()
	if !info.Enabled {
		return ProxyConfig{}, false
	}
	host := targetAddr
	if h, _, err := net.SplitHostPort(targetAddr); err == nil {
		host = h
	}
	if shouldBypassProxy(host, info.Bypass) {
		return ProxyConfig{}, false
	}
	return ProxyConfig{Type: info.Protocol, Host: info.Host, Port: info.Port, User: info.User, Password: info.Password}, true
}

func (s SystemProxyInfo) ShouldBypass(host string) bool { return shouldBypassProxy(host, s.Bypass) }

func shouldBypassProxy(host, bypassList string) bool {
	host = strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if host == "" || host == "localhost" {
		return true
	}
	ip, ipErr := netip.ParseAddr(host)
	isIP := ipErr == nil
	if isIP && ip.IsLoopback() {
		return true
	}
	if strings.TrimSpace(bypassList) == "" {
		return false
	}
	for _, rawRule := range strings.FieldsFunc(bypassList, func(r rune) bool { return r == ';' || r == ',' || r == ' ' }) {
		rule := strings.ToLower(strings.TrimSpace(rawRule))
		switch {
		case rule == "":
		case rule == "*":
			return true
		case rule == "<local>":
			if !strings.Contains(host, ".") && !isIP {
				return true
			}
		case isIP && strings.Contains(rule, "/"):
			if pfx, err := netip.ParsePrefix(rule); err == nil && pfx.Contains(ip) {
				return true
			}
		case strings.Contains(rule, "*"):
			if matchWildcardSimple(rule, host) {
				return true
			}
		case strings.HasPrefix(rule, "."):
			if strings.HasSuffix(host, rule) || host == rule[1:] {
				return true
			}
		case host == rule || strings.HasSuffix(host, "."+rule):
			return true
		}
	}
	return false
}

func matchWildcardSimple(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	rest := s[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(rest, parts[i])
		if idx < 0 {
			return false
		}
		rest = rest[idx+len(parts[i]):]
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}
