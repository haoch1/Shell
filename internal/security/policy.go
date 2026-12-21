package security

import (
	"path"
	"regexp"
	"strings"
)

type PermissionMode string

const (
	ModeReadOnly PermissionMode = "readonly"
	ModeSmart    PermissionMode = "smart"
	ModeAskAll   PermissionMode = "ask_all"
	ModeTrusted  PermissionMode = "trusted"
	ModeFullAuto PermissionMode = "full_auto"
)

type Decision string

const (
	DecisionAllow Decision = "allow"
	DecisionAsk   Decision = "ask"
	DecisionDeny  Decision = "deny"
)

type PolicyConfig struct {
	Mode          PermissionMode `json:"mode"`
	AllowPatterns []string       `json:"allowPatterns,omitempty"`
	DenyPatterns  []string       `json:"denyPatterns,omitempty"`
	DeniedPaths   []string       `json:"deniedPaths,omitempty"`
}

func DefaultPolicyConfig() PolicyConfig {
	return PolicyConfig{
		Mode: ModeTrusted,
		DeniedPaths: []string{
			"/etc/shadow", "/etc/gshadow", "/etc/sudoers",
			"*/.ssh/id_*", "*/.ssh/*_key", "/proc/*/environ",
			"*/.aws/credentials", "*/.kube/config",
		},
	}
}

type CommandSegment struct {
	Raw              string   `json:"raw"`
	Program          string   `json:"program"`
	Args             []string `json:"args"`
	Wrapped          bool     `json:"wrapped"`
	malformedHeredoc bool
	HasRedir         bool   `json:"hasRedir"`
	Risk             string `json:"risk"`
	Reason           string `json:"reason,omitempty"`
}

type Evaluation struct {
	Decision Decision         `json:"decision"`
	Risk     string           `json:"risk"`
	Reason   string           `json:"reason"`
	Segments []CommandSegment `json:"segments,omitempty"`
}

var (
	hardDangerPatternStrings = []string{
		`(?i)\brm\b(?:[ \t]+-[a-z-]+)*[ \t]+-[a-z]*[rf][a-z]*(?:[ \t]+-[a-z-]+)*(?:[ \t]+--)?(?:[ \t]+[^\s;&|"']+)*[ \t]+['"]?(?:/(?:\s|$|[;&|"'])|/\*(?:\s|$|[;&|"'])|~(?:/\*?)?(?:\s|$|[;&|"'])|\$HOME(?:/\*?)?(?:\s|$|[;&|"'])|/(?:etc|usr|var|boot|home|root|bin|sbin|lib(?:64)?)(?:/\*?)?(?:\s|$|[;&|"']))`,
		`(?i)\b(?:mkfs(?:\.[a-z0-9]+)?|wipefs|fdisk|parted|shred)\b`,
		`(?i)\bdd\s+[^\n]*\bof=/dev/`,
		`(?i)>\s*/dev/(?:sd[a-z]|nvme|vd[a-z]|hd[a-z])`,
		`:\(\)\s*\{`,
		`(?i)\bchmod\s+-R\s+777\s+/`,
		`(?i)(?:^|[;&|(\n"'` + "`" + `]\s*)(?:(?:sudo|doas)\s+(?:-[a-z]+\s+)*)?(?:/(?:usr/)?s?bin/)?(?:shutdown|reboot|poweroff|halt|init\s+[06])(?:\s|$|[;&|)"'` + "`" + `])`,
		`(?i)\bip6?tables\s+-F\b|\bufw\s+disable\b`,
		`(?i)\bdrop\s+(?:database|table|schema)\b|\btruncate\s+table\b|\bflushall\b`,
		`(?i)(?:^|[;&|(\n"'` + "`" + `]\s*)(?:(?:sudo|doas)\s+(?:-[a-z]+\s+)*)?(?:/(?:usr/)?s?bin/)?(?:passwd|userdel|visudo)\b`,
		`(?i)>>?\s*['"]?/etc/(?:sudoers(?:\.d/\S*)?|shadow|ssh/sshd_config)\b`,
		`(?i)\btee\b(?:\s+-[a-z]+)*\s+['"]?/etc/(?:sudoers(?:\.d/\S*)?|shadow|ssh/sshd_config)\b`,
		`(?i)\bsed\s+[^\n]*(?:-i|--in-place)[^\n;|&]*['"]?/etc/(?:sudoers(?:\.d/\S*)?|shadow|ssh/sshd_config)\b`,
		`(?i)\b(?:cp|mv|install)[ \t]+[^\n;|&]*['"]?/etc/(?:sudoers(?:\.d/\S*)?|shadow|ssh/sshd_config)\b['"]?[ \t]*(?:$|\r?\n|[;&|"'])`,
		`(?i)\brm\b[^\n;|&]*['"]?/etc/(?:sudoers(?:\.d/\S*)?|shadow|ssh/sshd_config)\b`,
		`(?i)\b(?:curl|wget)\b[^|\n]*\|\s*(?:sudo\s+)?(?:ba|z|da|a)?sh\b`,
		`(?i)\bbase64\s+(?:-d|--decode)[^|\n]*\|\s*(?:sudo\s+)?(?:ba|z|da|a)?sh\b`,
	}

	readOnlyPrograms = map[string]bool{
		"ls": true, "ll": true, "la": true, "dir": true, "pwd": true, "whoami": true, "id": true,
		"uname": true, "hostname": true, "uptime": true, "date": true, "cal": true,
		"cat": true, "head": true, "tail": true, "less": true, "more": true, "nl": true, "tac": true, "stat": true, "file": true, "wc": true,
		"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "ack": true,
		"cut": true, "sort": true, "uniq": true, "tr": true, "column": true, "jq": true, "yq": true,
		"df": true, "du": true, "free": true, "lsblk": true, "lscpu": true, "lsmem": true, "lspci": true, "lsusb": true, "nproc": true,
		"ps": true, "pgrep": true, "pstree": true, "top": true, "vmstat": true, "iostat": true, "mpstat": true, "sar": true,
		"ss": true, "netstat": true, "lsof": true, "ping": true, "traceroute": true, "dig": true, "nslookup": true, "host": true, "whois": true,
		"which": true, "whereis": true, "type": true, "echo": true, "printf": true, "true": true, "false": true,
		"md5sum": true, "sha1sum": true, "sha256sum": true, "cksum": true, "diff": true, "cmp": true,
		"dmesg": true, "last": true, "who": true, "w": true, "journalctl": true, "readlink": true, "realpath": true, "basename": true, "dirname": true,
	}

	readOnlySubcommands = map[string]map[string]bool{
		"git":       {"status": true, "log": true, "diff": true, "branch": true, "tag": true, "show": true, "rev-parse": true, "remote": true},
		"docker":    {"ps": true, "images": true, "logs": true, "inspect": true, "stats": true, "info": true, "version": true, "top": true, "port": true, "network": true, "volume": true},
		"podman":    {"ps": true, "images": true, "logs": true, "inspect": true, "stats": true, "info": true, "version": true},
		"systemctl": {"status": true, "is-active": true, "is-enabled": true, "list-units": true, "list-unit-files": true, "list-timers": true, "show": true, "cat": true},
		"kubectl":   {"get": true, "describe": true, "logs": true, "top": true, "explain": true, "version": true, "cluster-info": true},
		"nginx":     {"-t": true, "-T": true, "-v": true, "-V": true},
		"ip":        {"addr": true, "a": true, "route": true, "r": true, "link": true, "l": true, "neigh": true},
		"ufw":       {"status": true},
		"crontab":   {"-l": true},
		"find":      {},
	}

	shellWrappers = map[string]bool{
		"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true, "eval": true, "exec": true,
		"python": true, "python3": true, "perl": true, "ruby": true, "node": true, "php": true,
	}

	anyHardDangerRe *regexp.Regexp
)

func init() {
	anyHardDangerRe = regexp.MustCompile("(?:" + strings.Join(hardDangerPatternStrings, ")|(?:") + ")")
}

type quoteState struct {
	inSingle, inDouble, escaped bool
}

func (q *quoteState) unquoted() bool { return !q.inSingle && !q.inDouble }

// step updates quote/escape state for r and reports whether r was consumed as a quote/escape meta-char.
func (q *quoteState) step(r rune) (meta bool, wasEscaped bool) {
	if q.escaped {
		q.escaped = false
		return false, true
	}
	if r == '\\' && !q.inSingle {
		q.escaped = true
		return true, false
	}
	if r == '\'' && !q.inDouble {
		q.inSingle = !q.inSingle
		return true, false
	}
	if r == '"' && !q.inSingle {
		q.inDouble = !q.inDouble
		return true, false
	}
	return false, false
}

type heredocSpec struct {
	delim     string
	stripTabs bool
	quoted    bool
}

func extractHeredocSpecs(line string) ([]heredocSpec, bool) {
	if !strings.Contains(line, "<<") {
		return nil, true
	}
	var specs []heredocSpec
	var qs quoteState
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if meta, esc := qs.step(ch); meta || esc || !qs.unquoted() {
			continue
		}
		if ch == '#' && (i == 0 || runes[i-1] == ' ' || runes[i-1] == '\t') {
			break
		}
		if ch == '<' && i+1 < len(runes) && runes[i+1] == '<' {
			if i+2 < len(runes) && runes[i+2] == '<' {
				i += 2
				continue
			}
			j := i + 2
			stripTabs := false
			if j < len(runes) && runes[j] == '-' {
				stripTabs = true
				j++
			}
			for j < len(runes) && (runes[j] == ' ' || runes[j] == '\t') {
				j++
			}
			var d strings.Builder
			quoted := false
			var qChar rune
			for j < len(runes) {
				r := runes[j]
				if qChar != 0 {
					if r == qChar {
						qChar = 0
						j++
						continue
					}
					if qChar == '"' && r == '\\' && j+1 < len(runes) && strings.ContainsRune("\"\\$`", runes[j+1]) {
						j++
						r = runes[j]
					}
					d.WriteRune(r)
					j++
					continue
				}
				if r == '\\' {
					if j+1 == len(runes) {
						return specs, false
					}
					quoted = true
					d.WriteRune(runes[j+1])
					j += 2
					continue
				}
				if r == '$' && j+1 < len(runes) && (runes[j+1] == '\'' || runes[j+1] == '"' || runes[j+1] == '(') {
					return specs, false
				}
				if r == '\'' || r == '"' {
					quoted, qChar = true, r
					j++
					continue
				}
				if strings.ContainsRune(" \t\n;&|><()", r) {
					break
				}
				d.WriteRune(r)
				j++
			}
			if qChar != 0 || (d.Len() == 0 && !quoted) {
				return specs, false
			}
			specs = append(specs, heredocSpec{delim: d.String(), stripTabs: stripTabs, quoted: quoted})
			i = j - 1
		}
	}
	return specs, true
}

func readHeredocLine(runes []rune, pos int, quoted bool) (string, int, bool) {
	var line strings.Builder
	continued := false
	for pos < len(runes) {
		ch := runes[pos]
		pos++
		if ch == '\n' {
			return line.String(), pos, true
		}
		if !quoted && ch == '\\' && pos < len(runes) {
			next := runes[pos]
			if next == '\n' {
				pos++
				continued = true
				continue
			}
			if strings.ContainsRune("\\$`", next) {
				line.WriteRune(ch)
				ch = next
				pos++
			}
		}
		line.WriteRune(ch)
		continued = false
	}
	return line.String(), pos, !continued
}

func extractHeredocSubstitutions(body string) []string {
	var subs []string
	br := []rune(body)
	for i := 0; i < len(br); i++ {
		if br[i] == '\\' {
			i++
			continue
		}
		if br[i] == '$' && i+1 < len(br) && br[i+1] == '(' {
			depth, j := 1, i+2
			var qs quoteState
			for j < len(br) && depth > 0 {
				if meta, esc := qs.step(br[j]); !meta && !esc && qs.unquoted() {
					if br[j] == '(' {
						depth++
					} else if br[j] == ')' {
						depth--
					}
				}
				j++
			}
			if depth == 0 {
				if inner := strings.TrimSpace(string(br[i+2 : j-1])); inner != "" {
					subs = append(subs, inner)
				}
				i = j - 1
			}
		} else if br[i] == '`' {
			j := i + 1
			for j < len(br) {
				if br[j] == '\\' && j+1 < len(br) {
					j += 2
					continue
				}
				if br[j] == '`' {
					break
				}
				j++
			}
			if j < len(br) {
				if inner := strings.TrimSpace(string(br[i+1 : j])); inner != "" {
					subs = append(subs, inner)
				}
				i = j
			}
		}
	}
	return subs
}

func SplitShellSegments(command string) []CommandSegment {
	return splitShellSegments(command, true, "")
}

func splitShellSegments(command string, fullDanger bool, trimmedSource string) []CommandSegment {
	command = strings.ReplaceAll(strings.ReplaceAll(command, "\r\n", "\n"), "\r", "\n")

	var (
		rawChunks, subshells []string
		cur, curLine         strings.Builder
		malformedHeredoc     bool
		qs                   quoteState
	)
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			rawChunks = append(rawChunks, s)
		}
		cur.Reset()
	}

	runes := []rune(command)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		if !qs.escaped && !qs.inSingle && ch == '\\' && i+1 < len(runes) && runes[i+1] == '\n' {
			i++
			continue
		}
		if meta, esc := qs.step(ch); meta || esc {
			cur.WriteRune(ch)
			curLine.WriteRune(ch)
			continue
		}
		if !qs.inSingle && ch == '$' && i+1 < len(runes) && runes[i+1] == '(' {
			depth, j := 1, i+2
			for j < len(runes) && depth > 0 {
				if runes[j] == '(' {
					depth++
				} else if runes[j] == ')' {
					depth--
				}
				j++
			}
			if inner := strings.TrimSpace(string(runes[i+2 : j-1])); inner != "" {
				subshells = append(subshells, inner)
			}
			segStr := string(runes[i:j])
			cur.WriteString(segStr)
			curLine.WriteString(segStr)
			i = j - 1
			continue
		}
		if !qs.inSingle && ch == '`' {
			j := i + 1
			for j < len(runes) && runes[j] != '`' {
				j++
			}
			if j < len(runes) {
				if inner := strings.TrimSpace(string(runes[i+1 : j])); inner != "" {
					subshells = append(subshells, inner)
				}
				segStr := string(runes[i : j+1])
				cur.WriteString(segStr)
				curLine.WriteString(segStr)
				i = j
				continue
			}
		}

		if qs.unquoted() {
			if ch == '\n' {
				heredocs, delimited := extractHeredocSpecs(curLine.String())
				malformedHeredoc = malformedHeredoc || !delimited
				curLine.Reset()
				flush()
				if len(heredocs) > 0 {
					pos := i + 1
					for _, hd := range heredocs {
						var body strings.Builder
						closed := false
						for pos < len(runes) {
							lineStr, next, complete := readHeredocLine(runes, pos, hd.quoted)
							pos = next
							check := lineStr
							if hd.stripTabs {
								check = strings.TrimLeft(check, "\t")
							}
							if complete && check == hd.delim {
								closed = true
								break
							}
							if !hd.quoted {
								body.WriteString(lineStr)
								body.WriteByte('\n')
							}
						}
						malformedHeredoc = malformedHeredoc || !closed
						if !hd.quoted && body.Len() > 0 {
							subshells = append(subshells, extractHeredocSubstitutions(body.String())...)
						}
					}
					i = pos - 1
				}
				continue
			}
			if (ch == '&' && i+1 < len(runes) && runes[i+1] == '&') || (ch == '|' && i+1 < len(runes) && runes[i+1] == '|') {
				flush()
				curLine.WriteRune(ch)
				curLine.WriteRune(runes[i+1])
				i++
				continue
			}
			if ch == ';' || ch == '|' || ch == '&' {
				flush()
				curLine.WriteRune(ch)
				continue
			}
		}
		cur.WriteRune(ch)
		curLine.WriteRune(ch)
	}
	if specs, valid := extractHeredocSpecs(curLine.String()); len(specs) > 0 || !valid {
		malformedHeredoc = true
	}
	flush()

	segments := make([]CommandSegment, 0, len(rawChunks)+len(subshells))
	for _, chunk := range rawChunks {
		segments = append(segments, analyzeAtomicSegment(chunk, fullDanger || trimmedSource == "" || chunk != trimmedSource))
	}
	for _, sub := range subshells {
		segments = append(segments, splitShellSegments(sub, true, "")...)
	}
	if malformedHeredoc {
		segments = append(segments, CommandSegment{Risk: "caution", Wrapped: true, malformedHeredoc: true, Reason: "无法确定 heredoc 的结束位置"})
	}
	return segments
}

func analyzeAtomicSegment(raw string, checkHardDanger bool) CommandSegment {
	tokens := tokenizeSimple(raw)
	seg := CommandSegment{Raw: raw, Risk: "caution"}
	if len(tokens) == 0 {
		seg.Risk = "safe"
		return seg
	}

	cleaned := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "2>/dev/null" || tok == "2>&1" || tok == ">/dev/null" || tok == "1>/dev/null" {
			continue
		}
		if strings.HasPrefix(tok, ">") || strings.HasPrefix(tok, "1>") || strings.HasPrefix(tok, "2>") || strings.HasPrefix(tok, "&>") {
			if strings.HasSuffix(tok, "/dev/null") || strings.HasSuffix(tok, "&1") {
				continue
			}
			if (tok == ">" || tok == ">>" || tok == "2>" || tok == "1>") && i+1 < len(tokens) && tokens[i+1] == "/dev/null" {
				i++
				continue
			}
			seg.HasRedir = true
		}
		cleaned = append(cleaned, tok)
	}

	idx := 0
	for idx < len(cleaned) {
		tok := cleaned[idx]
		if strings.Contains(tok, "=") && !strings.HasPrefix(tok, "-") && !strings.HasPrefix(tok, "/") {
			idx++
			continue
		}
		switch base := path.Base(tok); base {
		case "sudo", "doas", "env", "nohup", "nice", "command", "time":
			if base == "sudo" || base == "doas" {
				seg.Wrapped = true
			}
			idx++
			for idx < len(cleaned) && strings.HasPrefix(cleaned[idx], "-") {
				if (cleaned[idx] == "-u" || cleaned[idx] == "-g" || cleaned[idx] == "-n") && idx+1 < len(cleaned) {
					idx += 2
				} else {
					idx++
				}
			}
			continue
		}
		break
	}
	if idx >= len(cleaned) {
		seg.Reason = "包含环境赋值或提权前缀"
		return seg
	}

	seg.Program, seg.Args = path.Base(cleaned[idx]), cleaned[idx+1:]
	if checkHardDanger && anyHardDangerRe.MatchString(raw) {
		seg.Risk, seg.Reason = "danger", "匹配高危破坏性操作模式"
		return seg
	}
	if shellWrappers[seg.Program] {
		seg.Reason = "调用脚本或子 Shell 解释器"
		if seg.Wrapped {
			seg.Reason = "提权执行脚本或子 Shell"
		}
		return seg
	}
	if seg.HasRedir {
		seg.Reason = "包含文件重定向写入"
		return seg
	}
	switch seg.Program {
	case "find":
		for _, a := range seg.Args {
			switch a {
			case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fls", "-fprint":
				seg.Reason = "find 包含修改或执行参数 " + a
				return seg
			}
		}
		seg.Risk = "safe"
		return seg
	case "sed":
		for _, a := range seg.Args {
			if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" {
				seg.Reason = "sed 原地修改文件"
				return seg
			}
		}
		seg.Risk = "safe"
		return seg
	case "awk", "gawk":
		lower := strings.ToLower(raw)
		if strings.Contains(lower, "system(") || strings.Contains(lower, "getline") {
			seg.Reason = "awk 包含外部命令调用"
			return seg
		}
		seg.Risk = "safe"
		return seg
	}
	if readOnlyPrograms[seg.Program] {
		if seg.Wrapped {
			seg.Reason = "使用 sudo 提权执行"
			return seg
		}
		seg.Risk = "safe"
		return seg
	}
	if subs, ok := readOnlySubcommands[seg.Program]; ok && len(seg.Args) > 0 && subs[seg.Args[0]] && !seg.Wrapped {
		if (seg.Program == "docker" || seg.Program == "podman") && (seg.Args[0] == "network" || seg.Args[0] == "volume") {
			if len(seg.Args) >= 2 && (seg.Args[1] == "ls" || seg.Args[1] == "inspect") {
				seg.Risk = "safe"
			} else {
				seg.Reason = "可能修改容器网络或存储卷"
			}
			return seg
		}
		seg.Risk = "safe"
		return seg
	}
	switch seg.Program {
	case "dd", "mkfs", "fdisk", "parted", "reboot", "shutdown", "poweroff", "halt", "passwd", "userdel", "visudo":
		seg.Risk, seg.Reason = "danger", "潜在破坏性或高危系统命令："+seg.Program
	default:
		if seg.Wrapped {
			seg.Reason = "提权执行修改操作：" + seg.Program
		} else {
			seg.Reason = "非只读或未分类命令：" + seg.Program
		}
	}
	return seg
}

func tokenizeSimple(s string) []string {
	var out []string
	var cur strings.Builder
	var qs quoteState
	for _, r := range s {
		if meta, esc := qs.step(r); meta {
			continue
		} else if !esc && qs.unquoted() && (r == ' ' || r == '\t') {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func MatchGlob(pattern, target string) bool {
	return matchGlobLower(pattern, strings.ToLower(strings.TrimSpace(target)))
}

func matchGlobLower(pattern, targetLower string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	if p == "" {
		return false
	}
	if !strings.ContainsAny(p, "*?") {
		return targetLower == p || strings.HasPrefix(targetLower, p+" ") || strings.HasPrefix(targetLower, p+"/")
	}
	return wildcardMatch(p, targetLower)
}

func riskRank(risk string) int {
	switch risk {
	case "danger":
		return 2
	case "caution":
		return 1
	default:
		return 0
	}
}

func wildcardMatch(pat, str string) bool {
	p, s, starIdx, matchIdx := 0, 0, -1, 0
	for s < len(str) {
		if p < len(pat) && (pat[p] == '?' || pat[p] == str[s]) {
			p++
			s++
		} else if p < len(pat) && pat[p] == '*' {
			starIdx, matchIdx = p, s
			p++
		} else if starIdx != -1 {
			p = starIdx + 1
			matchIdx++
			s = matchIdx
		} else {
			return false
		}
	}
	for p < len(pat) && pat[p] == '*' {
		p++
	}
	return p == len(pat)
}

func effectiveMode(globalMode PermissionMode, hostAccess string) (PermissionMode, bool) {
	switch strings.ToLower(strings.TrimSpace(hostAccess)) {
	case "deny":
		return ModeReadOnly, false
	case "readonly":
		return ModeReadOnly, true
	default:
		if globalMode == "" {
			return ModeTrusted, true
		}
		return globalMode, true
	}
}

func EvaluateCommand(command string, cfg PolicyConfig, hostAccess string) Evaluation {
	mode, allowedHost := effectiveMode(cfg.Mode, hostAccess)
	if !allowedHost {
		return Evaluation{Decision: DecisionDeny, Risk: "danger", Reason: "该主机已禁止 Agent 访问"}
	}
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return Evaluation{Decision: DecisionDeny, Risk: "safe", Reason: "命令为空"}
	}

	fullDanger := anyHardDangerRe.MatchString(trimmed)
	segments := splitShellSegments(command, fullDanger, trimmed)
	highestRisk, reason, incompleteHeredoc := "safe", "只读查询命令", false
	for _, seg := range segments {
		incompleteHeredoc = incompleteHeredoc || seg.malformedHeredoc
		if riskRank(seg.Risk) > riskRank(highestRisk) {
			highestRisk = seg.Risk
			if seg.Reason != "" {
				reason = seg.Reason
			}
		}
	}
	if fullDanger {
		highestRisk, reason = "danger", "检测到高危组合或远程脚本管道执行"
	}
	if mode == ModeFullAuto && !incompleteHeredoc {
		return Evaluation{Decision: DecisionAllow, Risk: highestRisk, Reason: "完全托管模式自动放行", Segments: segments}
	}

	trimmedLower := strings.ToLower(trimmed)
	for _, pat := range cfg.DenyPatterns {
		if matchGlobLower(pat, trimmedLower) {
			return Evaluation{Decision: DecisionDeny, Risk: "danger", Reason: "命中禁止规则：" + pat, Segments: segments}
		}
		for _, seg := range segments {
			if MatchGlob(pat, seg.Raw) {
				return Evaluation{Decision: DecisionDeny, Risk: "danger", Reason: "子命令命中禁止规则：" + pat, Segments: segments}
			}
		}
	}
	if incompleteHeredoc && mode != ModeReadOnly {
		return Evaluation{Decision: DecisionAsk, Risk: highestRisk, Reason: "无法确定 heredoc 的结束位置", Segments: segments}
	}

	userAllowed := false
	if highestRisk != "danger" {
		for _, pat := range cfg.AllowPatterns {
			if matchGlobLower(pat, trimmedLower) {
				userAllowed = true
				break
			}
		}
	}
	switch mode {
	case ModeReadOnly:
		if highestRisk == "safe" {
			return Evaluation{Decision: DecisionAllow, Risk: "safe", Reason: "只读模式自动放行", Segments: segments}
		}
		return Evaluation{Decision: DecisionDeny, Risk: highestRisk, Reason: "只读模式拒绝修改或高危命令（" + reason + "）", Segments: segments}
	case ModeAskAll:
		return Evaluation{Decision: DecisionAsk, Risk: highestRisk, Reason: "严格审批模式需人工确认（" + reason + "）", Segments: segments}
	case ModeTrusted:
		if highestRisk == "danger" {
			return Evaluation{Decision: DecisionAsk, Risk: "danger", Reason: "高危操作在信任模式下仍需人工确认（" + reason + "）", Segments: segments}
		}
		return Evaluation{Decision: DecisionAllow, Risk: highestRisk, Reason: "信任模式自动放行", Segments: segments}
	default:
		if highestRisk == "safe" || userAllowed {
			return Evaluation{Decision: DecisionAllow, Risk: highestRisk, Reason: "只读或白名单规则自动放行", Segments: segments}
		}
		return Evaluation{Decision: DecisionAsk, Risk: highestRisk, Reason: reason, Segments: segments}
	}
}

func EvaluatePath(remotePath string, write bool, cfg PolicyConfig, hostAccess string) Evaluation {
	mode, allowedHost := effectiveMode(cfg.Mode, hostAccess)
	if !allowedHost {
		return Evaluation{Decision: DecisionDeny, Risk: "danger", Reason: "该主机已禁止 Agent 访问"}
	}
	if mode == ModeFullAuto {
		if write {
			return Evaluation{Decision: DecisionAllow, Risk: "caution", Reason: "完全托管模式允许写入远端文件"}
		}
		return Evaluation{Decision: DecisionAllow, Risk: "safe", Reason: "完全托管模式允许读取远端文件"}
	}
	cleaned := path.Clean(strings.TrimSpace(remotePath))
	rooted := "/" + strings.TrimPrefix(cleaned, "/")
	cleanedLower, rootedLower, baseLower := strings.ToLower(cleaned), strings.ToLower(rooted), strings.ToLower(path.Base(cleaned))
	for _, pat := range cfg.DeniedPaths {
		if matchGlobLower(pat, cleanedLower) || matchGlobLower(pat, rootedLower) || matchGlobLower(pat, baseLower) {
			return Evaluation{Decision: DecisionDeny, Risk: "danger", Reason: "命中敏感路径保护规则：" + pat}
		}
	}
	if !write {
		if mode == ModeAskAll {
			return Evaluation{Decision: DecisionAsk, Risk: "safe", Reason: "严格审批模式读取远端文件"}
		}
		return Evaluation{Decision: DecisionAllow, Risk: "safe", Reason: "只读文件读取自动放行"}
	}
	switch mode {
	case ModeReadOnly:
		return Evaluation{Decision: DecisionDeny, Risk: "caution", Reason: "只读模式禁止写入远端文件"}
	case ModeTrusted:
		return Evaluation{Decision: DecisionAllow, Risk: "caution", Reason: "信任模式允许写入远端文件"}
	default:
		return Evaluation{Decision: DecisionAsk, Risk: "caution", Reason: "写入远端文件需人工确认"}
	}
}

func EvaluateMutatingTool(actionDesc string, cfg PolicyConfig, hostAccess string) Evaluation {
	mode, allowedHost := effectiveMode(cfg.Mode, hostAccess)
	if !allowedHost {
		return Evaluation{Decision: DecisionDeny, Risk: "danger", Reason: "该主机已禁止 Agent 访问"}
	}
	switch mode {
	case ModeReadOnly:
		return Evaluation{Decision: DecisionDeny, Risk: "caution", Reason: "只读模式禁止：" + actionDesc}
	case ModeFullAuto:
		return Evaluation{Decision: DecisionAllow, Risk: "caution", Reason: "完全托管模式放行：" + actionDesc}
	case ModeTrusted:
		return Evaluation{Decision: DecisionAllow, Risk: "caution", Reason: "信任模式放行：" + actionDesc}
	default:
		return Evaluation{Decision: DecisionAsk, Risk: "caution", Reason: actionDesc + " 需人工确认"}
	}
}
