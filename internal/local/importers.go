package local

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"
)

// ImportedHost represents a normalized SSH host candidate parsed from any supported client config file.
type ImportedHost struct {
	Name         string       `json:"name"`
	Host         string       `json:"host"`
	Port         int          `json:"port"`
	User         string       `json:"user"`
	Auth         string       `json:"auth"` // "password", "key", "agent"
	Password     string       `json:"password,omitempty"`
	KeyPath      string       `json:"keyPath,omitempty"`
	Passphrase   string       `json:"passphrase,omitempty"`
	Group        string       `json:"group,omitempty"`
	Tags         []string     `json:"tags,omitempty"`
	ProxyType    string       `json:"proxyType,omitempty"`
	ProxyHost    string       `json:"proxyHost,omitempty"`
	ProxyPort    int          `json:"proxyPort,omitempty"`
	ProxyUser    string       `json:"proxyUser,omitempty"`
	ProxyJump    string       `json:"proxyJump,omitempty"`
	ForwardAgent bool         `json:"forwardAgent,omitempty"`
	KeepAliveSec int          `json:"keepAliveSec,omitempty"`
	Tunnels      []TunnelRule `json:"tunnels,omitempty"`
	Notes        string       `json:"notes,omitempty"`
	SourceFormat string       `json:"sourceFormat"`
	AlreadySaved bool         `json:"alreadySaved"`
}

// ImportPreviewResult reports the detected source tool format and all discovered hosts.
type ImportPreviewResult struct {
	DetectedFormat string         `json:"detectedFormat"`
	Hosts          []ImportedHost `json:"hosts"`
	Warnings       []string       `json:"warnings,omitempty"`
}

const maxImportFileBytes = 16 << 20

func parsePort(s string, def int) int {
	if p, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && p >= 1 && p <= 65535 {
		return p
	}
	return def
}

func parseHexPort(s string, def int) int {
	if p, err := strconv.ParseInt(strings.TrimSpace(s), 16, 32); err == nil && p >= 1 && p <= 65535 {
		return int(p)
	}
	return def
}

func joinFormats(formats map[string]bool) string {
	if len(formats) == 0 {
		return ""
	}
	names := make([]string, 0, len(formats))
	for k := range formats {
		names = append(names, k)
	}
	return strings.Join(names, " + ")
}

func finalizeImportedHost(h ImportedHost, fallbackName string) ImportedHost {
	if h.Name == "" {
		h.Name = fallbackName
	}
	if h.Name == "" {
		h.Name = h.Host
	}
	if h.User == "" {
		h.User = "root"
	}
	if h.Port < 1 || h.Port > 65535 {
		h.Port = 22
	}
	if h.Auth == "" {
		if h.KeyPath != "" {
			h.Auth = "key"
		} else {
			h.Auth = "password"
		}
	}
	return h
}

func splitUserHostPort(spec, defaultUser string, defaultPort int) (user, host string, port int) {
	user, port = defaultUser, defaultPort
	rest := strings.TrimSpace(spec)
	if u, h, hasAt := strings.Cut(rest, "@"); hasAt && h != "" {
		user = strings.TrimSpace(u)
		rest = strings.TrimSpace(h)
	}
	host = rest
	if strings.HasPrefix(rest, "[") {
		if closeIdx := strings.IndexByte(rest, ']'); closeIdx > 1 {
			host = rest[1:closeIdx]
			if tail := rest[closeIdx+1:]; strings.HasPrefix(tail, ":") {
				port = parsePort(tail[1:], port)
			}
		}
	} else if strings.Count(rest, ":") == 1 {
		if h, pStr, ok := strings.Cut(rest, ":"); ok {
			if p := parsePort(pStr, 0); p > 0 {
				host, port = h, p
			}
		}
	}
	return user, host, port
}

func hostSavedKey(user, host string, port int) string {
	return strings.ToLower(user + "@" + host + ":" + strconv.Itoa(port))
}

func existingHostKeySet() map[string]bool {
	existing, err := Profiles()
	if err != nil {
		return nil
	}
	byKey := make(map[string]bool, len(existing))
	for _, p := range existing {
		byKey[hostSavedKey(p.User, p.Host, p.Port)] = true
	}
	return byKey
}

// ParseImportFiles auto-detects and parses one or more exported config files from mainstream SSH clients:
// OpenSSH config, Xshell (.xsh / .zip / .xts), MobaXterm (.mxtsessions), FinalShell (.json),
// Termius (.csv / .json), Tabby (.yaml / .yml), Electerm (.json), SecureCRT (.xml / .ini),
// PuTTY / KiTTY (.reg), WindTerm (.sessions), Shell backup (.json), and generic CSV/JSON/text.
func ParseImportFiles(paths []string) (ImportPreviewResult, error) {
	if len(paths) == 0 {
		return ImportPreviewResult{}, errors.New("未选择要导入的配置文件")
	}
	var result ImportPreviewResult
	formats := make(map[string]bool)

	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		ext := strings.ToLower(filepath.Ext(p))
		var (
			sub ImportPreviewResult
			err error
		)
		if ext == ".zip" || ext == ".xts" {
			sub, err = parseZipArchive(p)
		} else {
			var raw []byte
			if raw, err = readLimited(p, maxImportFileBytes); err == nil {
				sub, err = parseImportBytesWithPath(p, raw)
			}
		}
		if err != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s: %v", filepath.Base(p), err))
			continue
		}
		if sub.DetectedFormat != "" {
			formats[sub.DetectedFormat] = true
		}
		result.Hosts = append(result.Hosts, sub.Hosts...)
		result.Warnings = append(result.Warnings, sub.Warnings...)
	}

	result.DetectedFormat = joinFormats(formats)
	if len(result.Hosts) == 0 && len(result.Warnings) > 0 {
		return result, errors.New(strings.Join(result.Warnings, "；"))
	}
	flagExistingHosts(result.Hosts)
	return result, nil
}

// ParseImportBytes auto-detects the SSH client format from file name + payload bytes and parses hosts.
func ParseImportBytes(filename string, raw []byte) (ImportPreviewResult, error) {
	return parseImportBytesWithPath(filename, raw)
}

func parseImportBytesWithPath(filePath string, raw []byte) (ImportPreviewResult, error) {
	filename := filepath.Base(filePath)
	text := decodeTextAuto(raw)
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ImportPreviewResult{}, errors.New("文件内容为空")
	}
	ext := strings.ToLower(filepath.Ext(filename))
	lowerName := strings.ToLower(filename)

	// 1. PuTTY / KiTTY .reg
	if ext == ".reg" || strings.HasPrefix(trimmed, "Windows Registry Editor") || strings.Contains(trimmed, `SimonTatham\PuTTY\Sessions`) {
		return ImportPreviewResult{DetectedFormat: "PuTTY / KiTTY (.reg)", Hosts: parsePuttyReg(text)}, nil
	}
	// 2. Xshell .xsh
	if ext == ".xsh" || (strings.Contains(text, "[CONNECTION]") && strings.Contains(text, "[SessionInfo]")) {
		return ImportPreviewResult{DetectedFormat: "Xshell (.xsh)", Hosts: parseXshellXSH(filename, text, "")}, nil
	}
	// 3. MobaXterm .mxtsessions
	if ext == ".mxtsessions" || (strings.Contains(text, "[Bookmarks]") && strings.Contains(text, "#109#")) {
		return ImportPreviewResult{DetectedFormat: "MobaXterm (.mxtsessions)", Hosts: parseMobaXterm(text)}, nil
	}
	// 4. SecureCRT XML
	if ext == ".xml" || strings.HasPrefix(trimmed, "<?xml") || strings.HasPrefix(trimmed, "<VanDyke") {
		if hosts := parseSecureCRTXML(text); len(hosts) > 0 {
			return ImportPreviewResult{DetectedFormat: "SecureCRT (.xml)", Hosts: hosts}, nil
		}
	}
	// 5. SecureCRT single .ini session
	if ext == ".ini" && (strings.Contains(text, `S:"Hostname"=`) || strings.Contains(text, `D:"[SSH2] Port"=`)) {
		return ImportPreviewResult{DetectedFormat: "SecureCRT (.ini)", Hosts: parseSecureCRTINI(filename, text, "")}, nil
	}
	// 6. JSON formats (Electerm, WindTerm, FinalShell, Termius JSON, Shell native, generic JSON array)
	if ext == ".json" || ext == ".sessions" || strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		if fmtName, hosts, ok := parseJSONFormats(trimmed); ok {
			return ImportPreviewResult{DetectedFormat: fmtName, Hosts: hosts}, nil
		}
	}
	// 7. Tabby YAML config (.yaml / .yml)
	if ext == ".yaml" || ext == ".yml" || (strings.Contains(text, "profiles:") && strings.Contains(text, "type: ssh")) {
		if hosts := parseTabbyYAML(text); len(hosts) > 0 {
			return ImportPreviewResult{DetectedFormat: "Tabby (.yaml)", Hosts: hosts}, nil
		}
	}
	// 8. Netcatty / Termius / Royal TS / Generic CSV
	if ext == ".csv" || ext == ".tsv" || looksLikeCSV(trimmed) {
		if fmtName, hosts, matched := parseCSVDetailed(trimmed); matched {
			if len(hosts) == 0 {
				return ImportPreviewResult{
					DetectedFormat: fmtName,
					Warnings:       []string{fmt.Sprintf("已识别为 %s，但文件中没有主机记录（仅包含表头）", fmtName)},
				}, nil
			}
			return ImportPreviewResult{DetectedFormat: fmtName, Hosts: hosts}, nil
		}
	}
	// 9. OpenSSH config
	if lowerName == "config" || ext == ".ssh" || ext == ".conf" || containsOpenSSHDirectives(text) {
		var hosts []ImportedHost
		if filepath.IsAbs(filePath) {
			if entries, err := ParseSSHConfig(filePath); err == nil && len(entries) > 0 {
				hosts = SSHConfigHostsToImported(entries)
			}
		}
		if len(hosts) == 0 {
			hosts = parseOpenSSHConfigText(text)
		}
		if len(hosts) > 0 {
			return ImportPreviewResult{DetectedFormat: "OpenSSH Config", Hosts: hosts}, nil
		}
	}
	// 10. Plain text list (`user@host:port` / `ssh -p 2222 user@host` per line)
	if hosts := parsePlainHostLines(text); len(hosts) > 0 {
		return ImportPreviewResult{DetectedFormat: "纯文本主机列表", Hosts: hosts}, nil
	}
	return ImportPreviewResult{}, errors.New("未能识别该文件格式或文件中未包含有效的 SSH 主机配置")
}

// ImportParsedHosts saves selected ImportedHost entries into Shell profiles in a single batched store transaction.
func ImportParsedHosts(entries []ImportedHost, overrideGroup string) ([]Profile, error) {
	overrideGroup = strings.TrimSpace(overrideGroup)
	if len(entries) == 0 {
		return []Profile{}, nil
	}
	var created []Profile
	err := withStore(func(dir string) error {
		list, err := readProfiles(dir)
		if err != nil {
			return err
		}
		type savedEntry struct {
			entry   ImportedHost
			listIdx int
		}
		pairs := make([]savedEntry, 0, len(entries))
		lookup := make(map[string]string, (len(list)+len(entries))*3)
		byID := make(map[string]int, len(list)+len(entries))

		registerLookup := func(p Profile) {
			for _, raw := range []string{
				p.Name, p.Host,
				fmt.Sprintf("%s:%d", p.Host, p.Port),
				fmt.Sprintf("%s@%s", p.User, p.Host),
				fmt.Sprintf("%s@%s:%d", p.User, p.Host, p.Port),
			} {
				if k := strings.ToLower(strings.TrimSpace(raw)); k != "" {
					if _, exists := lookup[k]; !exists {
						lookup[k] = p.ID
					}
				}
			}
		}
		for idx, ep := range list {
			byID[ep.ID] = idx
			registerLookup(ep)
		}

		var vault map[string]credential
		vaultLoaded, vaultDirty, profilesDirty := false, false, false
		stageSecret := func(saved Profile, sec string) error {
			if sec == "" || len(sec) > 8192 || (saved.Auth != "password" && saved.Auth != "key") {
				return nil
			}
			if !vaultLoaded {
				v, err := readCredentialVault(dir)
				if err != nil {
					return err
				}
				vault, vaultLoaded = v, true
			}
			vault[saved.ID] = credential{For: identityKey(saved), Secret: sec}
			vaultDirty = true
			return nil
		}

		for _, e := range entries {
			grp := strings.TrimSpace(e.Group)
			if overrideGroup != "" {
				grp = overrideGroup
			}
			auth := strings.ToLower(strings.TrimSpace(e.Auth))
			keyPath := strings.TrimSpace(e.KeyPath)
			if keyPath != "" {
				keyPath = expandHome(keyPath)
				if _, err := os.Stat(keyPath); err == nil {
					auth = "key"
				} else if auth == "key" {
					auth, keyPath = "password", ""
				}
			}
			if auth != "password" && auth != "key" && auth != "agent" {
				auth = "password"
			}
			port := e.Port
			if port < 1 || port > 65535 {
				port = 22
			}
			user := strings.TrimSpace(e.User)
			if user == "" {
				user = "root"
			}
			var tunnels []TunnelRule
			if len(e.Tunnels) > 0 {
				tunnels = append([]TunnelRule(nil), e.Tunnels...)
			}
			saved, err := normalize(Profile{
				Name: strings.TrimSpace(e.Name), Group: grp, Tags: e.Tags, Host: strings.TrimSpace(e.Host),
				Port: port, User: user, Auth: auth, KeyPath: keyPath,
				ProxyType: strings.TrimSpace(e.ProxyType), ProxyHost: strings.TrimSpace(e.ProxyHost),
				ProxyPort: e.ProxyPort, ProxyUser: strings.TrimSpace(e.ProxyUser),
				ForwardAgent: e.ForwardAgent, KeepAliveSec: e.KeepAliveSec,
				Notes: strings.TrimSpace(e.Notes), Tunnels: tunnels,
			})
			if err != nil {
				continue
			}
			id, err := newID()
			if err != nil {
				return err
			}
			saved.ID = id
			listIdx := len(list)
			list = append(list, saved)
			byID[saved.ID] = listIdx
			profilesDirty = true

			sec := ""
			if auth == "password" {
				sec = e.Password
			} else if auth == "key" {
				sec = e.Passphrase
			}
			if err := stageSecret(saved, sec); err != nil {
				return err
			}
			if saved.Name != "" {
				lookup[strings.ToLower(saved.Name)] = saved.ID
			}
			registerLookup(saved)
			pairs = append(pairs, savedEntry{entry: e, listIdx: listIdx})
		}

		resolveOrCreateJump := func(spec, defaultUser string) string {
			spec = strings.TrimSpace(spec)
			if spec == "" {
				return ""
			}
			if id, ok := lookup[strings.ToLower(spec)]; ok {
				return id
			}
			jUser, jHost, jPort := splitUserHostPort(spec, defaultUser, 22)
			for _, k := range []string{strings.ToLower(jHost), strings.ToLower(fmt.Sprintf("%s:%d", jHost, jPort))} {
				if id, ok := lookup[k]; ok {
					return id
				}
			}
			if !strings.ContainsAny(jHost, ".:") {
				return ""
			}
			if _, err := cleanHost(jHost); err != nil {
				return ""
			}
			if jUser == "" {
				jUser = "root"
			}
			jp, err := normalize(Profile{Name: jHost, Group: "跳板机", Host: jHost, Port: jPort, User: jUser, Auth: "password"})
			if err != nil {
				return ""
			}
			id, err := newID()
			if err != nil {
				return ""
			}
			jp.ID = id
			listIdx := len(list)
			list = append(list, jp)
			byID[jp.ID] = listIdx
			profilesDirty = true
			registerLookup(jp)
			pairs = append(pairs, savedEntry{listIdx: listIdx})
			return jp.ID
		}

		for i := range pairs {
			rawJump := strings.TrimSpace(pairs[i].entry.ProxyJump)
			if rawJump == "" {
				continue
			}
			selfID, selfUser := list[pairs[i].listIdx].ID, list[pairs[i].listIdx].User
			var prevID string
			for _, hop := range strings.FieldsFunc(rawJump, func(r rune) bool { return r == ',' || r == ';' }) {
				jid := resolveOrCreateJump(hop, selfUser)
				if jid == "" || jid == selfID {
					continue
				}
				if prevID != "" && prevID != jid {
					if hopIdx, ok := byID[jid]; ok && list[hopIdx].JumpHostID == "" {
						list[hopIdx].JumpHostID = prevID
						profilesDirty = true
					}
				}
				prevID = jid
			}
			if prevID != "" && prevID != selfID {
				list[pairs[i].listIdx].JumpHostID = prevID
				profilesDirty = true
			}
		}

		var replacements []storeReplacement
		if profilesDirty {
			data, err := marshalProfiles(list)
			if err != nil {
				return err
			}
			replacements = append(replacements, storeReplacement{configPath(dir, "profiles.json"), data})
		}
		if vaultDirty {
			data, err := marshalProtected(credentialVault{Items: vault})
			if err != nil {
				return err
			}
			replacements = append(replacements, storeReplacement{credentialsVaultPath(dir), data})
		}
		if err := commitStoreReplacements(replacements); err != nil {
			return err
		}
		created = make([]Profile, 0, len(pairs))
		for _, pr := range pairs {
			created = append(created, list[pr.listIdx])
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if created == nil {
		created = []Profile{}
	}
	return created, nil
}

func flagExistingHosts(hosts []ImportedHost) {
	byKey := existingHostKeySet()
	if len(byKey) == 0 {
		return
	}
	for i := range hosts {
		hosts[i].AlreadySaved = byKey[hostSavedKey(hosts[i].User, hosts[i].Host, hosts[i].Port)]
	}
}

func decodeTextAuto(raw []byte) string {
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return decodeUTF16(raw[2:], false)
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeUTF16(raw[2:], true)
	}
	return string(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
}

func decodeUTF16(b []byte, bigEndian bool) string {
	u16 := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u16 = append(u16, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u16 = append(u16, uint16(b[i])|uint16(b[i+1])<<8)
		}
	}
	return string(utf16.Decode(u16))
}

// --- 1. ZIP / Xshell .xts Archive Parser ---
func parseZipArchive(zipPath string) (ImportPreviewResult, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return ImportPreviewResult{}, fmt.Errorf("无法打开压缩包：%w", err)
	}
	defer r.Close()

	var out ImportPreviewResult
	formats := map[string]bool{}
	for _, f := range r.File {
		if f.FileInfo().IsDir() || f.UncompressedSize64 > 4<<20 {
			continue
		}
		ext := strings.ToLower(filepath.Ext(f.Name))
		switch ext {
		case ".xsh", ".ini", ".json", ".xml", ".csv", ".mxtsessions", ".reg", ".yaml", ".yml":
		default:
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(rc, 4<<20))
		rc.Close()
		if err != nil {
			continue
		}
		folder := path.Dir(filepath.ToSlash(f.Name))
		if folder == "." || folder == "/" {
			folder = ""
		}
		folder = strings.Trim(strings.TrimPrefix(folder, "Sessions/"), "/")

		addHosts := func(label string, hosts []ImportedHost) {
			if len(hosts) == 0 {
				return
			}
			for i := range hosts {
				if hosts[i].Group == "" && folder != "" {
					hosts[i].Group = folder
				}
			}
			if label != "" {
				formats[label] = true
			}
			out.Hosts = append(out.Hosts, hosts...)
		}
		if ext == ".xsh" {
			addHosts("Xshell 导出包", parseXshellXSH(filepath.Base(f.Name), decodeTextAuto(data), folder))
			continue
		}
		if ext == ".ini" {
			if decoded := decodeTextAuto(data); strings.Contains(decoded, `S:"Hostname"=`) {
				addHosts("SecureCRT 导出包", parseSecureCRTINI(filepath.Base(f.Name), decoded, folder))
				continue
			}
		}
		if sub, err := ParseImportBytes(filepath.Base(f.Name), data); err == nil {
			addHosts(sub.DetectedFormat, sub.Hosts)
		}
	}
	out.DetectedFormat = joinFormats(formats)
	return out, nil
}

// --- 2. Xshell .xsh ---
func parseXshellXSH(filename, text, group string) []ImportedHost {
	section := ""
	var host, user, proto, desc, authMethod, proxyRaw string
	port := 22
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == ';' || line[0] == '#' {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToUpper(line[1 : len(line)-1])
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch section {
		case "CONNECTION":
			switch strings.ToLower(k) {
			case "host":
				host = v
			case "port":
				port = parsePort(v, port)
			case "protocol":
				proto = strings.ToUpper(v)
			case "description":
				desc = v
			}
		case "CONNECTION:AUTHENTICATION":
			switch strings.ToLower(k) {
			case "username":
				user = v
			case "method":
				authMethod = strings.ToLower(v)
			}
		case "CONNECTION:PROXY":
			if strings.EqualFold(k, "proxy") && v != "" && !strings.EqualFold(v, "none") {
				proxyRaw = v
			}
		}
	}
	if host == "" || (proto != "" && proto != "SSH") {
		return nil
	}
	auth := "password"
	if strings.Contains(authMethod, "public") || strings.Contains(authMethod, "key") {
		auth = "agent"
	}
	pType, pHost, pPort, pUser := parseProxyURL(proxyRaw)
	proxyJump := ""
	if pType == "" && proxyRaw != "" {
		proxyJump = proxyRaw
	}
	return []ImportedHost{finalizeImportedHost(ImportedHost{
		Host: host, Port: port, User: user, Auth: auth, Group: group,
		ProxyType: pType, ProxyHost: pHost, ProxyPort: pPort, ProxyUser: pUser,
		ProxyJump: proxyJump, Notes: desc, SourceFormat: "Xshell",
	}, strings.TrimSuffix(filename, filepath.Ext(filename)))}
}

// --- 3. MobaXterm .mxtsessions ---
func parseMobaXterm(text string) []ImportedHost {
	var out []ImportedHost
	currentGroup := ""
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == ';' {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			currentGroup = ""
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(k, "SubRep") {
			currentGroup = strings.ReplaceAll(strings.TrimSpace(v), `\`, `/`)
			continue
		}
		if strings.EqualFold(k, "ImgNum") || !strings.Contains(v, "#109#") {
			continue
		}
		parts := strings.Split(v, "%")
		if len(parts) < 4 || !strings.HasSuffix(parts[0], "#0") {
			continue
		}
		host := strings.TrimSpace(parts[1])
		if host == "" {
			continue
		}
		keyPath := ""
		if len(parts) > 14 && strings.TrimSpace(parts[14]) != "" && !strings.HasPrefix(parts[14], "_") {
			keyPath = strings.TrimSpace(parts[14])
		}
		proxyJump := ""
		if len(parts) > 12 {
			gwHost := strings.TrimSpace(parts[10])
			if gwHost != "" && gwHost != "-1" && gwHost != "0" && strings.ContainsAny(gwHost, ".:") {
				proxyJump = gwHost
				if gwUser := strings.TrimSpace(parts[12]); gwUser != "" && gwUser != "-1" {
					proxyJump = gwUser + "@" + gwHost
				}
				if p := parsePort(parts[11], 0); p > 0 && p != 22 {
					proxyJump += ":" + strconv.Itoa(p)
				}
			}
		}
		out = append(out, finalizeImportedHost(ImportedHost{
			Name: strings.TrimSpace(k), Host: host, Port: parsePort(parts[2], 22),
			User: strings.TrimSpace(parts[3]), KeyPath: keyPath, Group: currentGroup,
			ProxyJump: proxyJump, SourceFormat: "MobaXterm",
		}, host))
	}
	return out
}

// --- 4. PuTTY / KiTTY .reg ---
var puttyRegUnescape = strings.NewReplacer("\\\\", "\\", "\\\"", "\"")

type puttySession struct {
	active, forwardAgent                         bool
	name, host, user, proto, keyPath             string
	proxyHost, proxyUser                         string
	port, proxyMethod, proxyPort, pingMin, pingS int
}

func parsePuttyReg(text string) []ImportedHost {
	var out []ImportedHost
	cur := puttySession{port: 22}
	flush := func() {
		if cur.active && cur.host != "" && (cur.proto == "" || strings.EqualFold(cur.proto, "ssh")) {
			if u, h, hasAt := strings.Cut(cur.host, "@"); hasAt && h != "" {
				if cur.user == "" {
					cur.user = u
				}
				cur.host = h
			}
			pType := ""
			if cur.proxyHost != "" && cur.proxyPort > 0 {
				if cur.proxyMethod == 3 {
					pType = "http"
				} else if cur.proxyMethod == 2 {
					pType = "socks5"
				}
			}
			out = append(out, finalizeImportedHost(ImportedHost{
				Name: cur.name, Host: cur.host, Port: cur.port, User: cur.user, KeyPath: cur.keyPath,
				ProxyType: pType, ProxyHost: cur.proxyHost, ProxyPort: cur.proxyPort, ProxyUser: cur.proxyUser,
				KeepAliveSec: cur.pingMin*60 + cur.pingS, ForwardAgent: cur.forwardAgent, SourceFormat: "PuTTY",
			}, cur.host))
		}
		cur = puttySession{port: 22}
	}
	unq := func(s string) string {
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			return puttyRegUnescape.Replace(s[1 : len(s)-1])
		}
		return s
	}
	parseDword := func(s string) (int, bool) {
		if strings.HasPrefix(strings.ToLower(s), "dword:") {
			if p, err := strconv.ParseInt(s[6:], 16, 32); err == nil {
				return int(p), true
			}
		}
		return 0, false
	}

	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flush()
			sec := line[1 : len(line)-1]
			const marker = `\sessions\`
			if idx := strings.Index(strings.ToLower(sec), marker); idx >= 0 {
				rawName := sec[idx+len(marker):]
				if rawName != "" && !strings.EqualFold(rawName, "Default%20Settings") {
					if decoded, err := url.PathUnescape(rawName); err == nil {
						cur.name = decodePuTTYName(decoded)
					} else {
						cur.name = rawName
					}
					cur.active = true
				}
			}
			continue
		}
		if !cur.active {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.Trim(strings.TrimSpace(k), `"`)), strings.TrimSpace(v)
		switch k {
		case "hostname":
			cur.host = unq(v)
		case "username":
			cur.user = unq(v)
		case "protocol":
			cur.proto = unq(v)
		case "publickeyfile":
			cur.keyPath = unq(v)
		case "portnumber":
			if p, ok := parseDword(v); ok && p >= 1 && p <= 65535 {
				cur.port = p
			}
		case "proxymethod":
			if m, ok := parseDword(v); ok {
				cur.proxyMethod = m
			}
		case "proxyhost":
			cur.proxyHost = unq(v)
		case "proxyport":
			if p, ok := parseDword(v); ok && p >= 1 && p <= 65535 {
				cur.proxyPort = p
			}
		case "proxyusername":
			cur.proxyUser = unq(v)
		case "pinginterval":
			if n, ok := parseDword(v); ok && n <= 60 {
				cur.pingMin = n
			}
		case "pingintervalsecs":
			if n, ok := parseDword(v); ok && n < 60 {
				cur.pingS = n
			}
		case "agentfwd":
			n, _ := parseDword(v)
			cur.forwardAgent = n == 1
		}
	}
	flush()
	return out
}

// --- 5. SecureCRT XML (zero-reflection tag scanner) & INI ---
func unescapeXML(s string) string {
	if strings.IndexByte(s, '&') < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '&' {
			if semi := strings.IndexByte(s[i+1:], ';'); semi > 0 && semi <= 10 {
				ent := s[i+1 : i+1+semi]
				switch ent {
				case "amp":
					b.WriteByte('&')
				case "lt":
					b.WriteByte('<')
				case "gt":
					b.WriteByte('>')
				case "quot":
					b.WriteByte('"')
				case "apos":
					b.WriteByte('\'')
				default:
					if strings.HasPrefix(ent, "#x") || strings.HasPrefix(ent, "#X") {
						if r, err := strconv.ParseInt(ent[2:], 16, 32); err == nil {
							b.WriteRune(rune(r))
						}
					} else if strings.HasPrefix(ent, "#") {
						if r, err := strconv.ParseInt(ent[1:], 10, 32); err == nil {
							b.WriteRune(rune(r))
						}
					} else {
						b.WriteString(s[i : i+2+semi])
					}
				}
				i += semi + 2
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func xmlAttr(tagBody, attrName string) string {
	for i := 0; i < len(tagBody); {
		for i < len(tagBody) && (tagBody[i] == ' ' || tagBody[i] == '\t' || tagBody[i] == '\r' || tagBody[i] == '\n') {
			i++
		}
		start := i
		for i < len(tagBody) && tagBody[i] != '=' && tagBody[i] != ' ' && tagBody[i] != '\t' && tagBody[i] != '/' {
			i++
		}
		name := tagBody[start:i]
		for i < len(tagBody) && (tagBody[i] == ' ' || tagBody[i] == '\t') {
			i++
		}
		if i >= len(tagBody) || tagBody[i] != '=' {
			i++
			continue
		}
		i++
		for i < len(tagBody) && (tagBody[i] == ' ' || tagBody[i] == '\t') {
			i++
		}
		if i >= len(tagBody) || (tagBody[i] != '"' && tagBody[i] != '\'') {
			continue
		}
		q := tagBody[i]
		i++
		valStart := i
		for i < len(tagBody) && tagBody[i] != q {
			i++
		}
		val := tagBody[valStart:i]
		if i < len(tagBody) {
			i++
		}
		if name == attrName {
			return unescapeXML(val)
		}
	}
	return ""
}

func findXMLTagEnd(s string, start int) int {
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
		} else if c == '>' {
			return i
		}
	}
	return -1
}

func parseSecureCRTXML(text string) []ImportedHost {
	type node struct {
		name string
		vals map[string]string
	}
	var (
		out   []ImportedHost
		stack []*node
	)
	for i := 0; i < len(text); {
		lt := strings.IndexByte(text[i:], '<')
		if lt < 0 {
			break
		}
		i += lt
		if strings.HasPrefix(text[i:], "<!--") {
			if end := strings.Index(text[i+4:], "-->"); end >= 0 {
				i += 4 + end + 3
				continue
			}
			break
		}
		if strings.HasPrefix(text[i:], "<![CDATA[") {
			if end := strings.Index(text[i+9:], "]]>"); end >= 0 {
				i += 9 + end + 3
				continue
			}
			break
		}
		gt := findXMLTagEnd(text, i+1)
		if gt < 0 {
			break
		}
		rawTag := strings.TrimSpace(text[i+1 : gt])
		i = gt + 1
		if rawTag == "" || rawTag[0] == '?' || rawTag[0] == '!' {
			continue
		}
		if rawTag[0] == '/' {
			tagName := strings.TrimSpace(rawTag[1:])
			if idx := strings.LastIndexByte(tagName, ':'); idx >= 0 {
				tagName = tagName[idx+1:]
			}
			if tagName == "key" && len(stack) > 0 {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				host, proto := top.vals["Hostname"], top.vals["Protocol Name"]
				if host != "" && (proto == "" || strings.HasPrefix(strings.ToUpper(proto), "SSH")) {
					var groups []string
					for _, anc := range stack {
						if anc.name != "" && anc.name != "Sessions" && anc.name != "VanDyke" {
							groups = append(groups, anc.name)
						}
					}
					fw := top.vals["Firewall Name"]
					if strings.EqualFold(fw, "None") {
						fw = ""
					}
					out = append(out, finalizeImportedHost(ImportedHost{
						Name: top.name, Host: host, Port: parsePort(top.vals["[SSH2] Port"], 22),
						User: top.vals["Username"], Auth: "password", Group: strings.Join(groups, "/"),
						ProxyJump: fw, SourceFormat: "SecureCRT",
					}, host))
				}
			}
			continue
		}
		selfClose := strings.HasSuffix(rawTag, "/")
		if selfClose {
			rawTag = strings.TrimSpace(rawTag[:len(rawTag)-1])
		}
		sp := strings.IndexAny(rawTag, " \t\r\n")
		tagName, attrs := rawTag, ""
		if sp >= 0 {
			tagName, attrs = rawTag[:sp], rawTag[sp+1:]
		}
		if idx := strings.LastIndexByte(tagName, ':'); idx >= 0 {
			tagName = tagName[idx+1:]
		}
		nameAttr := xmlAttr(attrs, "name")
		if tagName == "key" {
			if !selfClose {
				stack = append(stack, &node{name: nameAttr, vals: map[string]string{}})
			}
		} else if len(stack) > 0 && (tagName == "string" || tagName == "dword") {
			val := ""
			if !selfClose {
				if nextLT := strings.IndexByte(text[i:], '<'); nextLT >= 0 {
					val = strings.TrimSpace(unescapeXML(text[i : i+nextLT]))
					i += nextLT
				}
			}
			stack[len(stack)-1].vals[nameAttr] = val
		}
	}
	return out
}

func parseSecureCRTINI(filename, text, group string) []ImportedHost {
	var host, user, proto string
	port := 22
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, `S:"Hostname"=`):
			host = strings.TrimSpace(strings.TrimPrefix(line, `S:"Hostname"=`))
		case strings.HasPrefix(line, `S:"Username"=`):
			user = strings.TrimSpace(strings.TrimPrefix(line, `S:"Username"=`))
		case strings.HasPrefix(line, `S:"Protocol Name"=`):
			proto = strings.TrimSpace(strings.TrimPrefix(line, `S:"Protocol Name"=`))
		case strings.HasPrefix(line, `D:"[SSH2] Port"=`):
			port = parseHexPort(strings.TrimPrefix(line, `D:"[SSH2] Port"=`), port)
		}
	}
	if host == "" || (proto != "" && !strings.HasPrefix(strings.ToUpper(proto), "SSH")) {
		return nil
	}
	return []ImportedHost{finalizeImportedHost(ImportedHost{
		Host: host, Port: port, User: user, Auth: "password", Group: group, SourceFormat: "SecureCRT",
	}, strings.TrimSuffix(filename, filepath.Ext(filename)))}
}

// --- 6. JSON Formats (Electerm, WindTerm, FinalShell, Termius JSON, Shell native, generic JSON) ---
func parseHostSlice(arr []any, source string, post func(m map[string]any, h *ImportedHost)) []ImportedHost {
	var out []ImportedHost
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if h, ok := mapToHost(m, source); ok {
			if post != nil {
				post(m, &h)
			}
			out = append(out, h)
		}
	}
	return out
}

func parseJSONFormats(text string) (string, []ImportedHost, bool) {
	var raw any
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return "", nil, false
	}

	if obj, ok := raw.(map[string]any); ok {
		if bms, ok := obj["bookmarks"].([]any); ok {
			groupMap := map[string]string{}
			if bgs, ok := obj["bookmarkGroups"].([]any); ok {
				for _, g := range bgs {
					if gm, ok := g.(map[string]any); ok {
						title := strField(gm, "title", "name")
						if ids, ok := gm["bookmarkIds"].([]any); ok && title != "" && title != "default" {
							for _, idv := range ids {
								if idStr, ok := idv.(string); ok {
									groupMap[idStr] = title
								}
							}
						}
					}
				}
			}
			if out := parseHostSlice(bms, "Electerm", func(m map[string]any, h *ImportedHost) {
				if id := strField(m, "id"); id != "" && h.Group == "" {
					h.Group = groupMap[id]
				}
			}); len(out) > 0 {
				return "Electerm (.json)", out, true
			}
		}
		if profs, ok := obj["profiles"].([]any); ok {
			if out := parseHostSlice(profs, "Shell JSON", nil); len(out) > 0 {
				return "Shell 配置 (.json)", out, true
			}
		}
		for _, key := range []string{"hosts", "sessions", "connections", "servers", "data", "items"} {
			if arr, ok := obj[key].([]any); ok {
				if out := parseHostSlice(arr, "JSON 配置", nil); len(out) > 0 {
					if key == "hosts" {
						return "Termius / JSON (.json)", out, true
					}
					return "JSON 主机配置", out, true
				}
			}
		}
		if h, ok := mapToHost(obj, "FinalShell / JSON"); ok {
			label := "JSON 主机配置"
			if _, hasFS := obj["user_name"]; hasFS {
				label = "FinalShell (.json)"
			}
			return label, []ImportedHost{h}, true
		}
	}

	if arr, ok := raw.([]any); ok {
		isWindTerm := false
		var out []ImportedHost
		for _, item := range arr {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if _, wt := m["session.target"]; wt {
				isWindTerm = true
				proto := strings.ToUpper(strField(m, "session.protocol"))
				target := strField(m, "session.target")
				if (proto != "" && proto != "SSH") || target == "" {
					continue
				}
				user := strField(m, "session.user", "session.username")
				host := target
				if u, h, hasAt := strings.Cut(target, "@"); hasAt && h != "" {
					if user == "" {
						user = u
					}
					host = h
				}
				pType, pHost, pPort, pUser := parseProxyURL(strField(m, "session.proxy"))
				out = append(out, finalizeImportedHost(ImportedHost{
					Name: strField(m, "session.label"), Host: host, Port: intField(m, 22, "session.port"),
					User: user, Auth: "password",
					Group:        strings.TrimPrefix(strings.ReplaceAll(strField(m, "session.group"), ">", "/"), "/"),
					ProxyType:    pType, ProxyHost: pHost, ProxyPort: pPort, ProxyUser: pUser,
					ProxyJump:    strField(m, "session.jumpServer", "session.proxyJump"),
					SourceFormat: "WindTerm",
				}, host))
				continue
			}
			if h, ok := mapToHost(m, "JSON"); ok {
				out = append(out, h)
			}
		}
		if len(out) > 0 {
			if isWindTerm {
				return "WindTerm (user.sessions)", out, true
			}
			return "JSON 主机配置", out, true
		}
	}
	return "", nil, false
}

func strFieldIn(a, b map[string]any, keys ...string) string {
	if v := strField(a, keys...); v != "" {
		return v
	}
	return strField(b, keys...)
}

func intFieldIn(a, b map[string]any, def int, keys ...string) int {
	if v := intField(a, 0, keys...); v > 0 {
		return v
	}
	return intField(b, def, keys...)
}

func mapToHost(m map[string]any, source string) (ImportedHost, bool) {
	t := m
	if opts, ok := m["options"].(map[string]any); ok && strField(opts, "host", "hostname") != "" {
		t = opts
	}
	host := strField(t, "host", "hostname", "hostName", "address", "ip", "server", "target")
	if host == "" {
		return ImportedHost{}, false
	}
	keyPath := strField(t, "keyPath", "privateKeyPath", "identityFile", "privateKey", "key_path")
	if keyPath == "" {
		if pkArr, ok := t["privateKeys"].([]any); ok && len(pkArr) > 0 {
			keyPath, _ = pkArr[0].(string)
		}
	}
	auth := strings.ToLower(strField(t, "auth", "authType", "authentication_type"))
	switch {
	case strings.Contains(auth, "key") || keyPath != "":
		auth = "key"
	case strings.Contains(auth, "agent"):
		auth = "agent"
	default:
		auth = "password"
	}
	proxyJump := strFieldIn(t, m, "proxyJump", "proxy_jump", "jumpHost", "jump_host", "jumpHostId", "bastion")
	if proxyJump == "" {
		if hops, ok := m["connectionHops"].([]any); ok && len(hops) > 0 {
			var hopSpecs []string
			for _, hv := range hops {
				hm, ok := hv.(map[string]any)
				if !ok {
					continue
				}
				hh := strField(hm, "host", "hostname")
				if hh == "" {
					continue
				}
				spec := hh
				if hu := strField(hm, "username", "user"); hu != "" {
					spec = hu + "@" + spec
				}
				if hp := intField(hm, 22, "port"); hp != 22 {
					spec = fmt.Sprintf("%s:%d", spec, hp)
				}
				hopSpecs = append(hopSpecs, spec)
			}
			proxyJump = strings.Join(hopSpecs, ",")
		}
	}
	pType := strings.ToLower(strFieldIn(t, m, "proxyType", "proxy_type"))
	pHost := strFieldIn(t, m, "proxyHost", "proxy_host")
	pPort := intFieldIn(t, m, 0, "proxyPort", "proxy_port")
	pUser := strFieldIn(t, m, "proxyUser", "proxy_user")
	if pType == "" {
		if rawProxy := strFieldIn(t, m, "proxy", "proxyUrl", "proxy_url"); rawProxy != "" {
			pType, pHost, pPort, pUser = parseProxyURL(rawProxy)
		} else if pm, ok := m["proxy"].(map[string]any); ok {
			pt := strings.ToLower(strField(pm, "proxyType", "type"))
			ph, pp, pu := strField(pm, "proxyIp", "host"), intField(pm, 0, "proxyPort", "port"), strField(pm, "proxyUsername", "user")
			if strings.HasPrefix(pt, "socks") {
				pType, pHost, pPort, pUser = "socks5", ph, pp, pu
			} else if pt == "http" || pt == "https" {
				pType, pHost, pPort, pUser = "http", ph, pp, pu
			}
		}
	}
	return finalizeImportedHost(ImportedHost{
		Name: strField(m, "name", "title", "label", "alias", "displayName"), Host: host,
		Port: intFieldIn(t, m, 22, "port"), User: strFieldIn(t, m, "user", "username", "userName", "user_name", "login"),
		Auth: auth, Password: strFieldIn(t, m, "password", "passwd"), KeyPath: keyPath,
		Passphrase: strField(t, "passphrase", "keyPassphrase"),
		Group:      strField(m, "group", "folder", "category", "parent_name", "groups"),
		ProxyType: pType, ProxyHost: pHost, ProxyPort: pPort, ProxyUser: pUser,
		ProxyJump: proxyJump, Notes: strField(m, "notes", "description", "comment", "remark"), SourceFormat: source,
	}, host), true
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	return ""
}

func intField(m map[string]any, def int, keys ...string) int {
	for _, k := range keys {
		switch tv := m[k].(type) {
		case float64:
			if int(tv) >= 1 && int(tv) <= 65535 {
				return int(tv)
			}
		case string:
			if p := parsePort(tv, 0); p > 0 {
				return p
			}
		}
	}
	return def
}

// --- 7. Tabby YAML Config ---
func parseTabbyYAML(text string) []ImportedHost {
	var out []ImportedHost
	inProfiles := false
	var cur *ImportedHost
	curType := ""

	flush := func() {
		if cur != nil && cur.Host != "" && (curType == "" || strings.EqualFold(curType, "ssh")) {
			out = append(out, finalizeImportedHost(*cur, cur.Host))
		}
		cur, curType = nil, ""
	}
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		raw := scanner.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed[0] == '#' {
			continue
		}
		if raw[0] != ' ' && raw[0] != '\t' {
			if strings.HasPrefix(trimmed, "profiles:") {
				inProfiles = true
			} else if inProfiles {
				flush()
				inProfiles = false
			}
			continue
		}
		if !inProfiles {
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			flush()
			cur = &ImportedHost{Port: 22, Auth: "password", SourceFormat: "Tabby"}
			trimmed = strings.TrimSpace(trimmed[2:])
		}
		if cur == nil {
			continue
		}
		k, v, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "type":
			curType = v
		case "name":
			cur.Name = v
		case "group":
			cur.Group = v
		case "host":
			cur.Host = v
		case "user":
			cur.User = v
		case "port":
			cur.Port = parsePort(v, cur.Port)
		case "privatekey":
			if v != "" {
				cur.KeyPath, cur.Auth = v, "key"
			}
		case "jumphost", "proxyjump":
			if v != "" {
				cur.ProxyJump = v
			}
		case "socksproxyhost":
			if v != "" {
				cur.ProxyType, cur.ProxyHost = "socks5", v
			}
		case "httpproxyhost":
			if v != "" {
				cur.ProxyType, cur.ProxyHost = "http", v
			}
		case "socksproxyport", "httpproxyport":
			cur.ProxyPort = parsePort(v, cur.ProxyPort)
		}
	}
	flush()
	return out
}

// --- 8. Netcatty / Termius / Royal TS / Generic CSV ---
func looksLikeCSV(text string) bool {
	first, _, _ := strings.Cut(text, "\n")
	lower := strings.ToLower(first)
	return (strings.Contains(first, ",") || strings.Contains(first, "\t")) &&
		(strings.Contains(lower, "host") || strings.Contains(lower, "address") || strings.Contains(lower, "ip") || strings.Contains(first, "主机"))
}

func parseProxyURL(raw string) (pType, pHost string, pPort int, pUser string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	switch strings.ToLower(raw) {
	case "system", "sys", "auto", "系统代理":
		return "system", "", 0, ""
	case "direct", "none", "off", "false", "直连":
		return "direct", "", 0, ""
	}
	if !strings.Contains(raw, "://") {
		raw = "socks5://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return
	}
	switch scheme := strings.ToLower(u.Scheme); {
	case strings.HasPrefix(scheme, "socks"):
		pType, pPort = "socks5", parsePort(u.Port(), 1080)
	case scheme == "http" || scheme == "https":
		pType, pPort = "http", parsePort(u.Port(), 8080)
	default:
		return
	}
	pHost = u.Hostname()
	if u.User != nil {
		pUser = u.User.Username()
	}
	return
}

func parseCSVDetailed(text string) (string, []ImportedHost, bool) {
	norm := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	r := csv.NewReader(strings.NewReader(norm))
	if firstLine, _, _ := strings.Cut(norm, "\n"); !strings.Contains(firstLine, ",") && strings.Contains(firstLine, "\t") {
		r.Comma = '\t'
	}
	r.FieldsPerRecord, r.LazyQuotes = -1, true
	rows, err := r.ReadAll()
	if err != nil || len(rows) < 1 {
		return "", nil, false
	}
	header := rows[0]
	col := func(candidates ...string) int {
		for idx, h := range header {
			hl := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF")))
			for _, c := range candidates {
				if hl == c {
					return idx
				}
			}
		}
		return -1
	}
	iHost := col("hostname/ip", "host/ip", "hostname", "host", "address", "ip", "ip address", "ip_address", "host_name", "server", "server_address", "uri", "主机", "主机地址", "地址")
	if iHost < 0 {
		return "", nil, false
	}
	iName := col("label", "name", "title", "alias", "display name", "displayname", "名称", "别名", "主机名")
	iPort := col("port", "ssh_port", "ssh port", "端口")
	iUser := col("username", "user", "user_name", "login", "account", "用户名", "账号")
	iPass := col("password", "passwd", "pwd", "密码")
	iGroup := col("groups", "group", "folder", "category", "path", "分组", "目录")
	iTags := col("tags", "tag", "标签")
	iProto := col("protocol", "type", "协议")
	iKey := col("identityfile", "keypath", "key_path", "privatekey", "private_key", "key", "私钥", "私钥路径")
	iKeyPass := col("passphrase", "keypassphrase", "key_passphrase", "私钥口令")
	iProxy := col("proxy", "proxy_url", "代理")
	iJump := col("proxyjump", "proxy_jump", "jump", "jumphost", "跳板机")
	iNotes := col("notes", "comment", "description", "remark", "备注")

	firstLower := strings.ToLower(strings.Join(header, ","))
	fmtName := "CSV 主机列表"
	if strings.Contains(firstLower, "hostname/ip") && strings.Contains(firstLower, "sshinputcompatibility") {
		fmtName = "Netcatty (.csv)"
	} else if strings.Contains(firstLower, "hostname/ip") {
		fmtName = "Netcatty / CSV (.csv)"
	} else if strings.Contains(firstLower, "label") && strings.Contains(firstLower, "hostname") {
		fmtName = "Termius / CSV (.csv)"
	}
	if len(rows) < 2 {
		return fmtName, nil, true
	}

	get := func(row []string, idx int) string {
		if idx < 0 || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}
	var out []ImportedHost
	for _, row := range rows[1:] {
		host := get(row, iHost)
		if host == "" {
			continue
		}
		if proto := strings.ToLower(get(row, iProto)); proto != "" && proto != "ssh" && proto != "ssh2" && proto != "sftp" {
			continue
		}
		var tags []string
		if rawTags := get(row, iTags); rawTags != "" {
			for _, t := range strings.FieldsFunc(rawTags, func(r rune) bool { return r == ',' || r == ';' || r == '|' }) {
				if tt := strings.TrimSpace(t); tt != "" {
					tags = append(tags, tt)
				}
			}
		}
		pType, pHost, pPort, pUser := parseProxyURL(get(row, iProxy))
		out = append(out, finalizeImportedHost(ImportedHost{
			Name: get(row, iName), Host: host, Port: parsePort(get(row, iPort), 22),
			User: get(row, iUser), Password: get(row, iPass), KeyPath: get(row, iKey),
			Passphrase: get(row, iKeyPass), Group: get(row, iGroup), Tags: tags,
			ProxyType: pType, ProxyHost: pHost, ProxyPort: pPort, ProxyUser: pUser,
			ProxyJump: get(row, iJump), Notes: get(row, iNotes), SourceFormat: fmtName,
		}, host))
	}
	return fmtName, out, true
}

// --- 9. OpenSSH Config from text ---
func containsOpenSSHDirectives(text string) bool {
	lower := strings.ToLower(text)
	return (strings.Contains(lower, "host ") || strings.Contains(lower, "host\t")) &&
		(strings.Contains(lower, "hostname") || strings.Contains(lower, "identityfile") || strings.Contains(lower, "proxyjump"))
}

// SSHConfigHostsToImported converts parsed OpenSSH config host entries into ImportedHost records.
func SSHConfigHostsToImported(entries []SSHConfigHost) []ImportedHost {
	out := make([]ImportedHost, 0, len(entries))
	for _, e := range entries {
		auth := "agent"
		if e.PasswordAuth {
			auth = "password"
		}
		if e.IdentityFile != "" {
			auth = "key"
		}
		var tunnels []TunnelRule
		if len(e.Tunnels) > 0 {
			tunnels = append([]TunnelRule(nil), e.Tunnels...)
		}
		out = append(out, ImportedHost{
			Name: e.Alias, Host: e.HostName, Port: e.Port, User: e.User, Auth: auth,
			KeyPath: e.IdentityFile, ProxyJump: e.ProxyJump, ForwardAgent: e.ForwardAgent,
			KeepAliveSec: e.KeepAliveSec, Tunnels: tunnels, SourceFormat: "OpenSSH",
			AlreadySaved: e.AlreadySaved,
		})
	}
	return out
}

func parseOpenSSHConfigText(text string) []ImportedHost {
	entries, err := parseSSHConfig(strings.NewReader(text), "")
	if err != nil {
		return nil
	}
	return SSHConfigHostsToImported(entries)
}

// --- 10. Plain text lines (`user@host:port` or `ssh -p 2222 user@host`) ---
func parsePlainHostLines(text string) []ImportedHost {
	var out []ImportedHost
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		port := 22
		fields := strings.Fields(strings.TrimPrefix(line, "ssh "))
		target := ""
		for i := 0; i < len(fields); i++ {
			if fields[i] == "-p" && i+1 < len(fields) {
				port = parsePort(fields[i+1], port)
				i++
			} else if !strings.HasPrefix(fields[i], "-") {
				target = fields[i]
			}
		}
		if target == "" {
			continue
		}
		user, hostPart, port := splitUserHostPort(target, "root", port)
		if _, err := cleanHost(hostPart); err != nil {
			continue
		}
		out = append(out, ImportedHost{
			Name: hostPart, Host: hostPart, Port: port, User: user, Auth: "password", SourceFormat: "文本列表",
		})
	}
	return out
}
