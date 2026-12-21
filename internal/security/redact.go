// Package security implements secret/PII redaction, structural shell command risk analysis &
// tiered permission governance, and local JSONL audit logging for AI Agent and MCP invocations.
package security

import (
	"math"
	"regexp"
	"strings"
	"sync"
	"unicode"
)

type RedactionConfig struct {
	Enabled        bool     `json:"enabled"`
	MaskSecrets    bool     `json:"maskSecrets"`
	MaskPII        bool     `json:"maskPII"`
	MaskIPs        bool     `json:"maskIPs"`
	CustomPatterns []string `json:"customPatterns,omitempty"`
	Allowlist      []string `json:"allowlist,omitempty"`
}

func DefaultRedactionConfig() RedactionConfig {
	return RedactionConfig{Enabled: true, MaskSecrets: true, MaskPII: true, MaskIPs: false}
}

type RedactResult struct {
	Text  string         `json:"text"`
	Count int            `json:"count"`
	Hits  map[string]int `json:"hits"`
}

type secretRule struct {
	tag string
	re  *regexp.Regexp
}

var (
	pemPrivateKeyRe = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	tokenRules      = []secretRule{
		{tag: "AWS_KEY", re: regexp.MustCompile(`\b(?:AKIA|ASIA|AIDA|AROA|AIPA|ANPA|ANVA)[0-9A-Z]{16}\b`)},
		{tag: "GITHUB_TOKEN", re: regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{30,255}\b|\bgithub_pat_[A-Za-z0-9_]{22,255}\b`)},
		{tag: "GITLAB_TOKEN", re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,64}\b`)},
		{tag: "SLACK_TOKEN", re: regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z\-]{10,256}\b`)},
		{tag: "OPENAI_KEY", re: regexp.MustCompile(`\bsk-(?:proj-|svcacct-|ant-api\d+-)?[A-Za-z0-9_\-]{20,200}\b`)},
		{tag: "STRIPE_KEY", re: regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{20,99}\b`)},
		{tag: "GCP_API_KEY", re: regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{35}\b`)},
		{tag: "ALIYUN_KEY", re: regexp.MustCompile(`\bLTAI[0-9A-Za-z]{12,24}\b`)},
		{tag: "TENCENT_KEY", re: regexp.MustCompile(`\bAKID[0-9A-Za-z]{28,40}\b`)},
		{tag: "HF_TOKEN", re: regexp.MustCompile(`\bhf_[A-Za-z0-9]{24,64}\b`)},
		{tag: "JWT", re: regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\b`)},
	}
	anyTokenRe *regexp.Regexp

	authHeaderRe = regexp.MustCompile(`(?im)^([ \t]*(?:Authorization|Proxy-Authorization|X-Api-Key|X-Auth-Token|Cookie|Set-Cookie)[ \t]*:[ \t]*(?:Bearer[ \t]+|Basic[ \t]+|Token[ \t]+)?)([^\r\n]{6,})`)
	dsnSecretRe  = regexp.MustCompile(`(?i)\b((?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|redis|rediss|amqp|amqps|mssql|ftp|sftp|http|https)://[^:\s/@]+:)([^@\s/'"]{3,})(@)`)
	kvSecretRe   = regexp.MustCompile(`(?i)((?:^|[\s,;{"'])(?:[A-Z0-9_.-]*(?:PASSWORD|PASSWD|PWD|SECRET|API_?KEY|ACCESS_?KEY|AUTH_?TOKEN|PRIVATE_?KEY|CLIENT_?SECRET|TOKEN|DB_PASS|MYSQL_PWD|PGPASSWORD|REDIS_PASS)[A-Z0-9_.-]*)\s*["']?\s*(?:=|:)\s*["']?)([^\s,"'}{;\]\r\n]{4,})`)
	cliPassRe    = regexp.MustCompile(`(?i)((?:^|\s)(?:--password|--passwd|--token|--api-key|--secret|-p)(?:=|\s+))(['"]?)([^\s'"\r\n]{4,})(['"]?)`)

	emailRe      = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]{1,64}@[A-Za-z0-9.\-]{1,253}\.[A-Za-z]{2,16}\b`)
	cnMobileRe   = regexp.MustCompile(`(?:^|[^0-9A-Za-z])(1[3-9]\d{9})(?:[^0-9A-Za-z]|$)`)
	cnIDCardRe   = regexp.MustCompile(`(?:^|[^0-9A-Za-z])([1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx])(?:[^0-9A-Za-z]|$)`)
	cardNumberRe = regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`)
	ipv4Re       = regexp.MustCompile(`\b((?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\b`)

	regexCacheMu sync.RWMutex
	regexCache   = make(map[string]*regexp.Regexp)
)

const maxCompiledRegexCache = 256

func init() {
	parts := make([]string, len(tokenRules))
	for i, rule := range tokenRules {
		parts[i] = "(?:" + rule.re.String() + ")"
	}
	anyTokenRe = regexp.MustCompile(strings.Join(parts, "|"))
}

func hasASCIIDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func replaceSubmatchIndex(s string, re *regexp.Regexp, fn func(s string, loc []int) (string, bool)) string {
	locs := re.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	built, last := false, 0
	for _, loc := range locs {
		repl, ok := fn(s, loc)
		if !ok {
			continue
		}
		if !built {
			b.Grow(len(s) + 32)
			built = true
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(repl)
		last = loc[1]
	}
	if !built {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func compileCachedRegex(pattern string) (*regexp.Regexp, bool) {
	regexCacheMu.RLock()
	re, ok := regexCache[pattern]
	regexCacheMu.RUnlock()
	if ok {
		return re, re != nil
	}
	compiled, err := regexp.Compile(pattern)
	regexCacheMu.Lock()
	if len(regexCache) >= maxCompiledRegexCache {
		clear(regexCache)
	}
	if err != nil {
		regexCache[pattern] = nil
		regexCacheMu.Unlock()
		return nil, false
	}
	regexCache[pattern] = compiled
	regexCacheMu.Unlock()
	return compiled, true
}

func Redact(input string, cfg RedactionConfig) RedactResult {
	res := RedactResult{Text: input, Hits: map[string]int{}}
	if !cfg.Enabled || input == "" {
		return res
	}
	var allowRes []*regexp.Regexp
	for _, raw := range cfg.Allowlist {
		if raw = strings.TrimSpace(raw); raw != "" {
			if r, ok := compileCachedRegex(raw); ok {
				allowRes = append(allowRes, r)
			}
		}
	}
	isAllowed := func(s string) bool {
		if strings.HasPrefix(s, "[REDACTED:") {
			return true
		}
		for _, r := range allowRes {
			if r.MatchString(s) {
				return true
			}
		}
		return false
	}
	out := input
	record := func(tag string) { res.Count++; res.Hits[tag]++ }
	maskFull := func(re *regexp.Regexp, tag, repl string, accept func(string) bool) {
		out = re.ReplaceAllStringFunc(out, func(m string) string {
			if m == "" || isAllowed(m) || (accept != nil && !accept(m)) {
				return m
			}
			record(tag)
			return repl
		})
	}
	maskSub := func(re *regexp.Regexp, minLoc, group int, tag, repl string, accept func(s, val string, loc []int) bool, format func(s string, loc []int) string) {
		out = replaceSubmatchIndex(out, re, func(s string, loc []int) (string, bool) {
			if len(loc) < minLoc || loc[group] < 0 {
				return "", false
			}
			val := s[loc[group]:loc[group+1]]
			if isAllowed(val) || (accept != nil && !accept(s, val, loc)) {
				return "", false
			}
			record(tag)
			if format != nil {
				return format(s, loc), true
			}
			return s[loc[0]:loc[group]] + repl + s[loc[group+1]:loc[1]], true
		})
	}

	if cfg.MaskSecrets {
		if strings.Contains(out, "PRIVATE KEY-----") {
			maskFull(pemPrivateKeyRe, "PRIVATE_KEY", "[REDACTED:PRIVATE_KEY]", nil)
		}
		if anyTokenRe.MatchString(out) {
			for _, rule := range tokenRules {
				maskFull(rule.re, rule.tag, "[REDACTED:"+rule.tag+"]", nil)
			}
		}
		if strings.Contains(out, "://") {
			maskSub(dsnSecretRe, 8, 4, "DSN_CREDENTIAL", "[REDACTED:CREDENTIAL]", nil,
				func(s string, loc []int) string { return s[loc[2]:loc[3]] + "[REDACTED:CREDENTIAL]" + s[loc[6]:loc[7]] })
		}
		if strings.IndexByte(out, ':') >= 0 {
			maskSub(authHeaderRe, 6, 4, "AUTH_HEADER", "[REDACTED:AUTH]", nil,
				func(s string, loc []int) string { return s[loc[2]:loc[3]] + "[REDACTED:AUTH]" })
		}
		if strings.IndexAny(out, "=:") >= 0 {
			maskSub(kvSecretRe, 6, 4, "SECRET_VALUE", "[REDACTED:SECRET]",
				func(_, val string, _ []int) bool {
					return !isPlaceholderValue(val) && !(isTrivialLiteral(val) && shannonEntropy(val) < 2.2)
				},
				func(s string, loc []int) string { return s[loc[2]:loc[3]] + "[REDACTED:SECRET]" })
		}
		if strings.IndexByte(out, '-') >= 0 {
			maskSub(cliPassRe, 10, 6, "CLI_SECRET", "[REDACTED:SECRET]",
				func(s, val string, loc []int) bool {
					return !isPlaceholderValue(val) && !(strings.HasSuffix(strings.TrimSpace(s[loc[2]:loc[3]]), "-p") && isDigitsOnly(val))
				},
				func(s string, loc []int) string { return s[loc[2]:loc[3]] + s[loc[4]:loc[5]] + "[REDACTED:SECRET]" + s[loc[8]:loc[9]] })
		}
	}

	if cfg.MaskPII {
		if strings.IndexByte(out, '@') >= 0 {
			maskFull(emailRe, "EMAIL", "[REDACTED:EMAIL]", nil)
		}
		if hasASCIIDigit(out) {
			maskSub(cnIDCardRe, 4, 2, "ID_CARD", "[REDACTED:ID_CARD]", func(_, id string, _ []int) bool { return validChineseID(id) }, nil)
			maskSub(cnMobileRe, 4, 2, "PHONE", "[REDACTED:PHONE]", nil, nil)
			maskFull(cardNumberRe, "CARD_NUMBER", "[REDACTED:CARD]", func(m string) bool {
				digits := stripNonDigits(m)
				return len(digits) >= 13 && len(digits) <= 19 && validLuhn(digits)
			})
		}
	}

	if cfg.MaskIPs && strings.IndexByte(out, '.') >= 0 && hasASCIIDigit(out) {
		maskFull(ipv4Re, "IP_ADDR", "[REDACTED:IP]", func(m string) bool { return m != "127.0.0.1" && m != "0.0.0.0" })
	}

	for _, raw := range cfg.CustomPatterns {
		if raw = strings.TrimSpace(raw); raw != "" {
			if re, ok := compileCachedRegex(raw); ok {
				maskFull(re, "CUSTOM", "[REDACTED:CUSTOM]", nil)
			}
		}
	}
	res.Text = out
	return res
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var ascii [128]int
	nonASCII := false
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			nonASCII = true
			break
		}
		ascii[s[i]]++
	}
	var h float64
	if !nonASCII {
		n := float64(len(s))
		for _, c := range ascii {
			if c > 0 {
				p := float64(c) / n
				h -= p * math.Log2(p)
			}
		}
		return h
	}
	freq := make(map[rune]float64, len(s))
	n := 0.0
	for _, r := range s {
		freq[r]++
		n++
	}
	for _, c := range freq {
		p := c / n
		h -= p * math.Log2(p)
	}
	return h
}

func isPlaceholderValue(v string) bool {
	lower := strings.ToLower(strings.Trim(v, `"'`))
	switch lower {
	case "", "null", "none", "nil", "true", "false", "yes", "no", "undefined", "changeme", "placeholder", "example", "xxx", "****":
		return true
	}
	return (strings.HasPrefix(lower, "<") && strings.HasSuffix(lower, ">")) ||
		strings.HasPrefix(lower, "${") || strings.HasPrefix(lower, "{{") || strings.HasPrefix(lower, "$")
}

func isTrivialLiteral(v string) bool {
	for _, r := range v {
		if !unicode.IsDigit(r) && r != '.' && r != '-' {
			return false
		}
	}
	return true
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func stripNonDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func validLuhn(digits string) bool {
	sum, alt := 0, false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if alt {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		alt = !alt
	}
	return sum%10 == 0
}

func validChineseID(id string) bool {
	if len(id) != 18 {
		return false
	}
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	sum := 0
	for i := range 17 {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
		sum += int(id[i]-'0') * weights[i]
	}
	return byte(unicode.ToUpper(rune(id[17]))) == "10X98765432"[sum%11]
}
