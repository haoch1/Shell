package local

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// SSHConfigHost represents a parsed host stanza from ~/.ssh/config.
type SSHConfigHost struct {
	Alias        string       `json:"alias"`
	HostName     string       `json:"hostName"`
	User         string       `json:"user"`
	Port         int          `json:"port"`
	IdentityFile string       `json:"identityFile"`
	PasswordAuth bool         `json:"passwordAuth,omitempty"`
	ProxyJump    string       `json:"proxyJump"`
	ForwardAgent bool         `json:"forwardAgent"`
	KeepAliveSec int          `json:"keepAliveSec"`
	Tunnels      []TunnelRule `json:"tunnels,omitempty"`
	AlreadySaved bool         `json:"alreadySaved"`
}

const maxSSHIncludeDepth = 5

func expandHome(p string) string {
	p = strings.Trim(strings.TrimSpace(p), `"'`)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return filepath.Clean(p)
}

// sshConfigArgs follows OpenSSH's quoting and comment rules for directive arguments.
func sshConfigArgs(s string) ([]string, bool) {
	var args []string
	for i := 0; i < len(s); {
		if s[i] == ' ' || s[i] == '\t' {
			i++
			continue
		}
		if s[i] == '#' {
			break
		}
		var token strings.Builder
		var quote byte
	tokenLoop:
		for i < len(s) {
			c := s[i]
			i++
			switch {
			case c == '\\' && i < len(s) && (strings.ContainsRune(`\'"`, rune(s[i])) || quote == 0 && s[i] == ' '):
				token.WriteByte(s[i])
				i++
			case quote == 0 && (c == ' ' || c == '\t'):
				break tokenLoop
			case quote == 0 && (c == '"' || c == '\''):
				quote = c
			case quote != 0 && c == quote:
				quote = 0
			default:
				token.WriteByte(c)
			}
		}
		if quote != 0 {
			return nil, false
		}
		args = append(args, token.String())
	}
	return args, true
}

func parseSSHHostPort(spec string) (string, int, bool) {
	host, portStr, err := net.SplitHostPort(spec)
	if err != nil {
		if !strings.HasPrefix(spec, "/") && strings.Count(spec, "/") == 1 {
			host, portStr, _ = strings.Cut(spec, "/")
		} else {
			return "", 0, false
		}
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p < 1 || p > 65535 {
		return "", 0, false
	}
	return strings.TrimSpace(host), p, true
}

func parseSSHBindSpec(spec string) (string, int, bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", 0, false
	}
	if p, err := strconv.Atoi(spec); err == nil {
		if p >= 1 && p <= 65535 {
			return "127.0.0.1", p, true
		}
		return "", 0, false
	}
	host, p, ok := parseSSHHostPort(spec)
	if !ok {
		return "", 0, false
	}
	if host == "" || host == "*" {
		host = "0.0.0.0"
	}
	return host, p, true
}

func parseSSHTargetSpec(spec string) (string, int, bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", 0, false
	}
	host, p, ok := parseSSHHostPort(spec)
	if !ok || host == "" {
		return "", 0, false
	}
	return host, p, true
}

func parseSSHForward(directive string, args []string) (TunnelRule, bool) {
	switch directive {
	case "localforward":
		if len(args) != 2 {
			return TunnelRule{}, false
		}
		bindHost, bindPort, ok := parseSSHBindSpec(args[0])
		if !ok {
			return TunnelRule{}, false
		}
		targetHost, targetPort, ok := parseSSHTargetSpec(args[1])
		if !ok {
			return TunnelRule{}, false
		}
		return TunnelRule{
			Name:       fmt.Sprintf("L :%d -> %s:%d", bindPort, targetHost, targetPort),
			Mode:       "local",
			BindHost:   bindHost,
			BindPort:   bindPort,
			TargetHost: targetHost,
			TargetPort: targetPort,
		}, true
	case "remoteforward":
		if len(args) != 2 {
			return TunnelRule{}, false
		}
		bindHost, bindPort, ok := parseSSHBindSpec(args[0])
		if !ok {
			return TunnelRule{}, false
		}
		targetHost, targetPort, ok := parseSSHTargetSpec(args[1])
		if !ok {
			return TunnelRule{}, false
		}
		return TunnelRule{
			Name:       fmt.Sprintf("R :%d -> %s:%d", bindPort, targetHost, targetPort),
			Mode:       "remote",
			BindHost:   bindHost,
			BindPort:   bindPort,
			TargetHost: targetHost,
			TargetPort: targetPort,
		}, true
	case "dynamicforward":
		if len(args) != 1 {
			return TunnelRule{}, false
		}
		bindHost, bindPort, ok := parseSSHBindSpec(args[0])
		if !ok {
			return TunnelRule{}, false
		}
		return TunnelRule{
			Name:     fmt.Sprintf("SOCKS5 :%d", bindPort),
			Mode:     "dynamic",
			BindHost: bindHost,
			BindPort: bindPort,
		}, true
	default:
		return TunnelRule{}, false
	}
}

func matchSSHWildcard(pat, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(pat) && (pat[pi] == '?' || pat[pi] == s[si]) {
			pi++
			si++
		} else if pi < len(pat) && pat[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

func matchSSHPatternList(patterns []string, alias string) bool {
	matched := false
	for _, pat := range patterns {
		if strings.HasPrefix(pat, "!") {
			if matchSSHWildcard(pat[1:], alias) {
				return false
			}
			continue
		}
		if matchSSHWildcard(pat, alias) {
			matched = true
		}
	}
	return matched
}

func isConcretePattern(pat string) bool {
	return pat != "" && !strings.ContainsAny(pat, "*?!")
}

func resolveSSHIncludeGlobs(baseFile, rawPattern string) []string {
	pat := strings.TrimSpace(rawPattern)
	if pat == "" {
		return nil
	}
	if pat == "~" || strings.HasPrefix(pat, "~/") || strings.HasPrefix(pat, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			pat = filepath.Join(home, pat[1:])
		}
	}
	if filepath.IsAbs(pat) {
		matches, _ := filepath.Glob(pat)
		sort.Strings(matches)
		return matches
	}
	baseDir := filepath.Dir(baseFile)
	matches, _ := filepath.Glob(filepath.Join(baseDir, pat))
	if len(matches) == 0 {
		if home, err := os.UserHomeDir(); err == nil {
			sshDir := filepath.Join(home, ".ssh")
			if !strings.EqualFold(filepath.Clean(baseDir), filepath.Clean(sshDir)) {
				matches, _ = filepath.Glob(filepath.Join(sshDir, pat))
			}
		}
	}
	sort.Strings(matches)
	return matches
}

// ParseSSHConfig parses an OpenSSH client config file (including Include globs and port forwards) into concrete host entries.
func ParseSSHConfig(configPath string) ([]SSHConfigHost, error) {
	if _, err := os.Stat(configPath); err != nil {
		if os.IsNotExist(err) {
			return []SSHConfigHost{}, nil
		}
		return nil, err
	}
	return parseSSHConfig(nil, configPath)
}

func parseSSHConfig(initial io.Reader, configPath string) ([]SSHConfigHost, error) {
	type directive struct {
		conditions [][]string
		key        string
		value      string
		tunnel     TunnelRule
	}
	var directives []directive
	var aliases []string
	seen := make(map[string]bool)
	activeFiles := make(map[string]bool)

	matches := func(conditions [][]string, alias string) bool {
		for _, patterns := range conditions {
			if !matchSSHPatternList(patterns, alias) {
				return false
			}
		}
		return true
	}

	var parseReader func(r io.Reader, absPath string, depth int, inherited [][]string) error
	var parseFile func(filePath string, depth int, inherited [][]string) error

	parseReader = func(r io.Reader, absPath string, depth int, inherited [][]string) error {
		current := inherited
		skippingMatch := false

		scanner := bufio.NewScanner(r)
		firstLine := true
		for scanner.Scan() {
			line := scanner.Text()
			if firstLine {
				line = strings.TrimPrefix(line, "\uFEFF")
				firstLine = false
			}
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			var key, val string
			if eqIdx := strings.IndexAny(line, " \t="); eqIdx > 0 {
				key = strings.ToLower(strings.TrimSpace(line[:eqIdx]))
				val = strings.TrimSpace(strings.TrimLeft(line[eqIdx:], " \t="))
			} else {
				continue
			}
			args, valid := sshConfigArgs(val)
			if key == "" || !valid || len(args) == 0 {
				continue
			}
			if key == "host" {
				skippingMatch = false
				current = append(inherited[:len(inherited):len(inherited)], args)
				for _, pat := range args {
					aliasKey := strings.ToLower(pat)
					if isConcretePattern(pat) && !seen[aliasKey] && matches(current, pat) {
						seen[aliasKey] = true
						aliases = append(aliases, pat)
					}
				}
				continue
			}
			if key == "match" {
				// Ignore all directives inside Match blocks until the next Host stanza.
				skippingMatch = true
				current = nil
				continue
			}
			if skippingMatch {
				continue
			}
			if key == "include" {
				if depth < maxSSHIncludeDepth && absPath != "" {
					for _, pat := range args {
						for _, matchedPath := range resolveSSHIncludeGlobs(absPath, pat) {
							info, statErr := os.Stat(matchedPath)
							if statErr != nil || info.IsDir() {
								continue
							}
							_ = parseFile(matchedPath, depth+1, current)
						}
					}
				}
				continue
			}
			if key == "localforward" || key == "remoteforward" || key == "dynamicforward" {
				if rule, ok := parseSSHForward(key, args); ok {
					directives = append(directives, directive{conditions: current, tunnel: rule})
				}
				continue
			}
			directives = append(directives, directive{conditions: current, key: key, value: strings.Join(args, " ")})
		}
		if err := scanner.Err(); err != nil && depth == 0 {
			return err
		}
		return nil
	}

	parseFile = func(filePath string, depth int, inherited [][]string) error {
		absPath, err := filepath.Abs(filePath)
		if err != nil {
			absPath = filepath.Clean(filePath)
		}
		activeKey := strings.ToLower(absPath)
		if activeFiles[activeKey] {
			return nil
		}
		f, err := os.Open(absPath)
		if err != nil {
			if depth > 0 {
				return nil
			}
			return err
		}
		defer f.Close()

		activeFiles[activeKey] = true
		defer delete(activeFiles, activeKey)
		return parseReader(f, absPath, depth, inherited)
	}

	if initial != nil {
		if err := parseReader(initial, "", 0, nil); err != nil {
			return nil, err
		}
	} else if err := parseFile(configPath, 0, nil); err != nil {
		return nil, err
	}

	defaultUser := os.Getenv("USERNAME")
	if defaultUser == "" {
		defaultUser = "root"
	}

	type tunnelKey struct {
		mode       string
		bindHost   string
		bindPort   int
		targetHost string
		targetPort int
	}

	var out []SSHConfigHost
	for _, pat := range aliases {
		props := make(map[string]string)
		var tunnels []TunnelRule
		seenTunnels := make(map[tunnelKey]bool)
		for _, d := range directives {
			if !matches(d.conditions, pat) {
				continue
			}
			if d.key != "" {
				if _, exists := props[d.key]; !exists {
					props[d.key] = d.value
				}
				continue
			}
			r := d.tunnel
			tk := tunnelKey{r.Mode, r.BindHost, r.BindPort, r.TargetHost, r.TargetPort}
			if len(tunnels) < 64 && !seenTunnels[tk] {
				seenTunnels[tk] = true
				tunnels = append(tunnels, r)
			}
		}
		get := func(key string) string { return props[key] }
		hostName := strings.ReplaceAll(get("hostname"), "%%", "%")
		if hostName == "" {
			hostName = pat
		}
		user := get("user")
		if user == "" {
			user = defaultUser
		}
		port := 22
		if ps := get("port"); ps != "" {
			if p, err := strconv.Atoi(ps); err == nil && p >= 1 && p <= 65535 {
				port = p
			}
		}
		ident := expandHome(strings.ReplaceAll(get("identityfile"), "%%", "%"))
		preferred := strings.ToLower(get("preferredauthentications"))
		passwordAuth := preferred != ""
		for _, method := range strings.Split(preferred, ",") {
			if method != "password" && method != "keyboard-interactive" {
				passwordAuth = false
			}
		}
		fwd := strings.EqualFold(get("forwardagent"), "yes")
		ka := 30
		if kas := get("serveraliveinterval"); kas != "" {
			if n, err := strconv.Atoi(kas); err == nil && n >= 0 && n <= 3600 {
				ka = n
			}
		}
		out = append(out, SSHConfigHost{
			Alias:        pat,
			HostName:     hostName,
			User:         user,
			Port:         port,
			IdentityFile: ident,
			PasswordAuth: passwordAuth,
			ProxyJump:    strings.TrimSpace(get("proxyjump")),
			ForwardAgent: fwd,
			KeepAliveSec: ka,
			Tunnels:      tunnels,
		})
	}
	return out, nil
}

// DiscoverSSHConfig reads %USERPROFILE%\.ssh\config and flags hosts already present in Shell profiles.
func DiscoverSSHConfig() ([]SSHConfigHost, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	entries, err := ParseSSHConfig(filepath.Join(home, ".ssh", "config"))
	if err != nil {
		return nil, err
	}
	existing, err := Profiles()
	if err != nil {
		return entries, nil
	}
	byKey := make(map[string]bool, len(existing))
	for _, p := range existing {
		byKey[strings.ToLower(p.User+"@"+p.Host+":"+strconv.Itoa(p.Port))] = true
	}
	for i := range entries {
		k := strings.ToLower(entries[i].User + "@" + entries[i].HostName + ":" + strconv.Itoa(entries[i].Port))
		entries[i].AlreadySaved = byKey[k]
	}
	return entries, nil
}

// ImportSSHConfigEntries imports selected OpenSSH config entries into Shell profiles via ImportParsedHosts.
func ImportSSHConfigEntries(entries []SSHConfigHost, group string) ([]Profile, error) {
	if group == "" {
		group = "SSH Config"
	}
	if len(entries) == 0 {
		return []Profile{}, nil
	}
	imported := sshConfigHostsToImported(entries)
	for i, e := range entries {
		imported[i].Tags = []string{"ssh-config"}
		if e.IdentityFile != "" {
			if _, err := os.Stat(e.IdentityFile); err != nil {
				imported[i].KeyPath = ""
				if e.PasswordAuth {
					imported[i].Auth = "password"
				} else {
					imported[i].Auth = "agent"
				}
			}
		}
	}
	return ImportParsedHosts(imported, group)
}
