// Package termbuf provides a shared, zero-allocation-hot-path terminal output
// ring buffer, DEC private mode state machine, subscriber fan-out, chunk pool,
// and ANSI/OSC text utilities shared by remote SSH and local ConPTY sessions.
package termbuf

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	smallChunkCap = 4 << 10
	largeChunkCap = 32 << 10
)

var (
	smallChunkPool = sync.Pool{New: func() any { b := make([]byte, 0, smallChunkCap); return &b }}
	largeChunkPool = sync.Pool{New: func() any { b := make([]byte, 0, largeChunkCap); return &b }}

	// ANSIRe matches standard CSI, OSC, and 2-byte ESC terminal control sequences.
	ANSIRe = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)
	// CharsetDesignateRe matches ISO-2022 character-set designation sequences.
	CharsetDesignateRe = regexp.MustCompile(`\x1b[\(\)\*\+\-\.\/][0-9A-Za-z]`)
	// CSICursorRightRe matches CSI cursor-forward sequences (e.g. \x1b[3C).
	CSICursorRightRe = regexp.MustCompile(`\x1b\[(\d*)C`)
	// OSCDoneRe matches VS Code / shell integration OSC 133;D / 633;D completion markers.
	OSCDoneRe = regexp.MustCompile(`\x1b\](?:133|633);D(?:;(\d+))?(?:\x07|\x1b\\)`)
	// InteractiveAskRe matches interactive password/confirmation prompts that are not idle shells.
	InteractiveAskRe = regexp.MustCompile(`(?i)(?:password|passphrase|pin|otp|verification code|enter .+):\s*$|\[\s*[yn]\s*/\s*[yn]\s*\]\s*[:?]?\s*$|\(yes/no(?:[^\)]*)\)\s*[:?]?\s*$|\?\s*$`)
)

// GetChunk returns a byte slice of length n backed by a pooled buffer when n <= 32 KiB.
func GetChunk(n int) []byte {
	switch {
	case n <= 0:
		return nil
	case n <= smallChunkCap:
		p := smallChunkPool.Get().(*[]byte)
		return (*p)[:n]
	case n <= largeChunkCap:
		p := largeChunkPool.Get().(*[]byte)
		return (*p)[:n]
	default:
		return make([]byte, n)
	}
}

// CopyChunk returns a pooled copy of b.
func CopyChunk(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	cp := GetChunk(len(b))
	copy(cp, b)
	return cp
}

// PutChunk returns a slice obtained from GetChunk/CopyChunk to the pool.
// Arbitrary slices with other capacities are safely ignored.
func PutChunk(b []byte) {
	switch cap(b) {
	case smallChunkCap:
		s := b[:0]
		smallChunkPool.Put(&s)
	case largeChunkCap:
		s := b[:0]
		largeChunkPool.Put(&s)
	}
}

// DEC private mode parser states for tracking ?47/?1047/?1049 (alt screen) and ?2004 (bracketed paste).
const (
	modeIdle uint8 = iota
	modeEsc
	modeCSI
	modePriv
)

// Ring is a bounded circular terminal output buffer with a zero-allocation DEC
// private mode scanner and non-blocking live subscriber fan-out.
type Ring struct {
	limit int

	mu             sync.Mutex
	buf            []byte
	pos            int
	full           bool
	inAltScreen    bool
	bracketedPaste bool
	modeState      uint8
	curParam       int
	hasDigits      bool
	sawAlt         bool
	sawPaste       bool

	subMu     sync.Mutex
	subs      map[uint64]chan []byte
	nextSubID uint64
}

// NewRing constructs a Ring with the specified capacity in bytes.
func NewRing(limit int) *Ring {
	if limit <= 0 {
		limit = 64 << 10
	}
	return &Ring{limit: limit}
}

func (r *Ring) capLocked() int {
	if r.limit <= 0 {
		r.limit = 64 << 10
	}
	return r.limit
}

// Append writes raw PTY bytes into the ring buffer, updates terminal mode flags
// with zero heap allocations, and broadcasts copies to any active subscribers.
func (r *Ring) Append(b []byte) {
	if len(b) == 0 {
		return
	}
	r.mu.Lock()
	lim := r.capLocked()
	if r.buf == nil {
		r.buf = make([]byte, lim)
	}
	if len(b) >= lim {
		copy(r.buf, b[len(b)-lim:])
		r.pos = 0
		r.full = true
	} else {
		n := copy(r.buf[r.pos:], b)
		if n < len(b) {
			copy(r.buf, b[n:])
			r.pos = len(b) - n
			r.full = true
		} else {
			r.pos += n
			if r.pos == lim {
				r.pos = 0
				r.full = true
			}
		}
	}
	r.scanModesLocked(b)
	r.mu.Unlock()
	r.broadcast(b)
}

// scanModesLocked scans raw PTY bytes in-place for DEC private mode sequences
// (\x1b[?47/1047/1049 h|l and \x1b[?2004 h|l) across arbitrary chunk boundaries
// with zero heap allocations and a SIMD IndexByte fast path when idle.
func (r *Ring) scanModesLocked(b []byte) {
	i := 0
	n := len(b)
	for i < n {
		switch r.modeState {
		case modeIdle:
			idx := bytes.IndexByte(b[i:], 0x1b)
			if idx < 0 {
				return
			}
			i += idx + 1
			r.modeState = modeEsc
		case modeEsc:
			ch := b[i]
			i++
			switch ch {
			case '[':
				r.modeState = modeCSI
			case 0x1b:
				r.modeState = modeEsc
			default:
				r.modeState = modeIdle
			}
		case modeCSI:
			ch := b[i]
			i++
			switch ch {
			case '?':
				r.modeState = modePriv
				r.curParam = 0
				r.hasDigits = false
				r.sawAlt = false
				r.sawPaste = false
			case 0x1b:
				r.modeState = modeEsc
			default:
				r.modeState = modeIdle
			}
		case modePriv:
			ch := b[i]
			i++
			if ch >= '0' && ch <= '9' {
				r.hasDigits = true
				if r.curParam < 100000 {
					r.curParam = r.curParam*10 + int(ch-'0')
				}
				continue
			}
			switch ch {
			case ';':
				r.recordParamLocked()
			case 'h', 'l':
				r.recordParamLocked()
				on := ch == 'h'
				if r.sawAlt {
					r.inAltScreen = on
				}
				if r.sawPaste {
					r.bracketedPaste = on
				}
				r.modeState = modeIdle
			case 0x1b:
				r.modeState = modeEsc
			default:
				r.modeState = modeIdle
			}
		}
	}
}

func (r *Ring) recordParamLocked() {
	if !r.hasDigits {
		return
	}
	switch r.curParam {
	case 47, 1047, 1049:
		r.sawAlt = true
	case 2004:
		r.sawPaste = true
	}
	r.curParam = 0
	r.hasDigits = false
}

func (r *Ring) broadcast(b []byte) {
	r.subMu.Lock()
	if len(r.subs) == 0 {
		r.subMu.Unlock()
		return
	}
	for _, ch := range r.subs {
		cp := append([]byte(nil), b...)
		select {
		case ch <- cp:
		default:
		}
	}
	r.subMu.Unlock()
}

// Subscribe registers a non-blocking subscriber for live raw PTY output bytes.
func (r *Ring) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 256)
	r.subMu.Lock()
	if r.subs == nil {
		r.subs = make(map[uint64]chan []byte)
	}
	r.nextSubID++
	id := r.nextSubID
	r.subs[id] = ch
	r.subMu.Unlock()
	return ch, func() {
		r.subMu.Lock()
		delete(r.subs, id)
		r.subMu.Unlock()
	}
}

// InAltScreen reports whether the terminal currently has alternate-screen mode enabled.
func (r *Ring) InAltScreen() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inAltScreen
}

// BracketedPaste reports whether DEC mode 2004 (bracketed paste) is currently active.
func (r *Ring) BracketedPaste() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bracketedPaste
}

// HasOutput reports whether any bytes have been appended to the ring.
func (r *Ring) HasOutput() bool {
	r.mu.Lock()
	has := r.full || r.pos > 0
	r.mu.Unlock()
	return has
}

// Len returns the number of valid bytes currently stored in the ring.
func (r *Ring) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.full {
		return r.capLocked()
	}
	return r.pos
}

// Cap returns the configured byte capacity of the ring buffer.
func (r *Ring) Cap() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.capLocked()
}

func (r *Ring) tailLocked(window int) []byte {
	lim := r.capLocked()
	total := r.pos
	if r.full {
		total = lim
	}
	if total == 0 || window <= 0 {
		return nil
	}
	if window > total {
		window = total
	}
	out := make([]byte, window)
	start := r.pos - window
	if start >= 0 {
		copy(out, r.buf[start:r.pos])
	} else {
		n := copy(out, r.buf[lim+start:])
		copy(out[n:], r.buf[:r.pos])
	}
	return out
}

// Snapshot returns a chronological copy of all bytes currently in the ring.
func (r *Ring) Snapshot() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tailLocked(r.capLocked())
}

// Tail returns a chronological copy of up to the last window bytes in the ring.
func (r *Ring) Tail(window int) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tailLocked(window)
}

// TailAndAltScreen atomically returns up to the last window bytes and the current alt-screen state.
func (r *Ring) TailAndAltScreen(window int) ([]byte, bool) {
	r.mu.Lock()
	inAlt := r.inAltScreen
	if inAlt {
		r.mu.Unlock()
		return nil, true
	}
	out := r.tailLocked(window)
	r.mu.Unlock()
	return out, false
}

// RecentOutput returns the last maxLines lines of ANSI-cleaned output from the ring.
func (r *Ring) RecentOutput(maxLines int) string {
	if maxLines <= 0 || maxLines > 500 {
		maxLines = 120
	}
	return CleanRecentOutput(r.Snapshot(), maxLines)
}

// TrimLeadingIncompleteUTF8 advances raw past any leading UTF-8 continuation bytes
// left after slicing a byte ring buffer mid-rune.
func TrimLeadingIncompleteUTF8(raw []byte) []byte {
	for len(raw) > 0 && !utf8.RuneStart(raw[0]) {
		raw = raw[1:]
	}
	return raw
}

// StripANSI removes ANSI/VT escape sequences with a fast path when no ESC byte is present.
func StripANSI(s string) string {
	if strings.IndexByte(s, 0x1b) < 0 {
		return s
	}
	return ANSIRe.ReplaceAllString(s, "")
}

// CleanRecentOutput strips ANSI escapes and returns at most the last maxLines lines trimmed.
func CleanRecentOutput(raw []byte, maxLines int) string {
	raw = TrimLeadingIncompleteUTF8(raw)
	if len(raw) == 0 {
		return ""
	}
	clean := StripANSI(string(raw))
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "")
	lines := strings.Split(clean, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// ExpandCSICursorRight replaces CSI cursor-forward sequences (\x1b[NC) with spaces
// in a single pass using FindAllStringSubmatchIndex.
func ExpandCSICursorRight(s string) string {
	if !strings.Contains(s, "\x1b[") {
		return s
	}
	locs := CSICursorRightRe.FindAllStringSubmatchIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, loc := range locs {
		b.WriteString(s[last:loc[0]])
		n := 1
		if loc[2] >= 0 && loc[3] > loc[2] {
			if parsed, err := strconv.Atoi(s[loc[2]:loc[3]]); err == nil && parsed > 0 {
				n = parsed
			}
		}
		if n > 8 {
			n = 1
		}
		for i := 0; i < n; i++ {
			b.WriteByte(' ')
		}
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// StripControlExceptTab drops ASCII control characters except horizontal tab.
func StripControlExceptTab(line string) string {
	hasCtrl := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			hasCtrl = true
			break
		}
	}
	if !hasCtrl {
		return line
	}
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, line)
}

// ExtractLastNonEmptyLine scans cleaned backward to return the last line with
// non-whitespace content without allocating a split slice.
func ExtractLastNonEmptyLine(cleaned string) string {
	end := len(cleaned)
	for end > 0 {
		idx := strings.LastIndexByte(cleaned[:end], '\n')
		line := cleaned[idx+1 : end]
		if strings.TrimSpace(line) != "" {
			return line
		}
		if idx < 0 {
			break
		}
		end = idx
	}
	return ""
}

// DetectOSCDone detects the final OSC 133;D or 633;D command completion marker
// and extracts its exit code.
func DetectOSCDone(raw []byte) (bool, int) {
	if !bytes.Contains(raw, []byte("\x1b]")) {
		return false, 0
	}
	matches := OSCDoneRe.FindAllSubmatch(raw, -1)
	if len(matches) == 0 {
		return false, 0
	}
	last := matches[len(matches)-1]
	code := 0
	if len(last) > 1 && len(last[1]) > 0 {
		if n, err := strconv.Atoi(string(last[1])); err == nil {
			code = n
		}
	}
	return true, code
}

// SlidingTail retains the newest Max raw PTY bytes in O(1) memory so prompt and
// OSC detection stay active even after captured output exceeds the caller limit.
type SlidingTail struct {
	buf []byte
	max int
}

// NewSlidingTail creates a SlidingTail capped at max bytes.
func NewSlidingTail(max int) SlidingTail {
	return SlidingTail{max: max}
}

// Write appends p while keeping at most max trailing bytes.
func (t *SlidingTail) Write(p []byte) {
	if len(p) == 0 || t.max <= 0 {
		return
	}
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return
	}
	if len(t.buf)+len(p) <= t.max {
		t.buf = append(t.buf, p...)
		return
	}
	drop := len(t.buf) + len(p) - t.max
	copy(t.buf, t.buf[drop:])
	t.buf = append(t.buf[:len(t.buf)-drop], p...)
}

// Bytes returns the retained trailing bytes.
func (t *SlidingTail) Bytes() []byte {
	return t.buf
}
