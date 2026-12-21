package termbuf

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

// PTYExecResult captures structured output from executing a command inside a live interactive PTY.
type PTYExecResult struct {
	Output       string `json:"output"`
	ExitCode     int    `json:"exitCode"`
	DurationMs   int64  `json:"durationMs"`
	Interactive  bool   `json:"interactive"`
	StillRunning bool   `json:"stillRunning,omitempty"`
}

// LimitedBuffer caps stored bytes at Limit while draining further writes so pipes never deadlock.
type LimitedBuffer struct {
	Buf       bytes.Buffer
	Limit     int64
	Truncated bool
}

func (l *LimitedBuffer) Write(p []byte) (int, error) {
	if l.Limit > 0 {
		if remain := l.Limit - int64(l.Buf.Len()); remain > 0 {
			if int64(len(p)) > remain {
				l.Buf.Write(p[:remain])
				l.Truncated = true
			} else {
				l.Buf.Write(p)
			}
		} else if len(p) > 0 {
			l.Truncated = true
		}
	}
	return len(p), nil
}

// Bytes returns the buffered bytes.
func (l *LimitedBuffer) Bytes() []byte { return l.Buf.Bytes() }

// String returns the buffered content as a string.
func (l *LimitedBuffer) String() string { return l.Buf.String() }

var (
	// CSICursorPosRe matches CSI cursor-positioning sequences (e.g. \x1b[12;1H) used by ConPTY.
	CSICursorPosRe = regexp.MustCompile(`\x1b\[\d*(?:;\d*)?[Hf]`)
	winPromptRe    = regexp.MustCompile(`^(?:\([^)]+\)\s*)?(?:PS\s+)?[A-Za-z]:\\[^>]*>\s*$`)
)

// CleanPTYText strips ANSI/VT control sequences and collapses single-line carriage-return
// overwrites. When conPTY is true, CSI cursor positioning is converted to newlines and
// redundant trailing whitespace / blank-line runs are compacted.
func CleanPTYText(raw []byte, conPTY bool) string {
	raw = TrimLeadingIncompleteUTF8(raw)
	if len(raw) == 0 {
		return ""
	}
	s := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if strings.IndexByte(s, 0x1b) >= 0 {
		if conPTY {
			s = CSICursorPosRe.ReplaceAllString(s, "\n")
		}
		s = ExpandCSICursorRight(s)
		s = CharsetDesignateRe.ReplaceAllString(s, "")
		s = StripANSI(s)
	}
	rawLines := strings.Split(s, "\n")
	outLines := make([]string, 0, len(rawLines))
	blankRun := 0
	for _, line := range rawLines {
		if idx := strings.LastIndexByte(line, '\r'); idx >= 0 {
			line = line[idx+1:]
		}
		line = StripControlExceptTab(line)
		if conPTY {
			line = strings.TrimRight(line, " \t")
			if line == "" {
				blankRun++
				if blankRun <= 1 && len(outLines) > 0 {
					outLines = append(outLines, "")
				}
				continue
			}
			blankRun = 0
		}
		outLines = append(outLines, line)
	}
	res := strings.Join(outLines, "\n")
	if conPTY {
		res = strings.TrimRight(res, "\n")
	}
	return res
}

func promptIdentityPrefix(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	if idx := strings.IndexAny(trimmed, ":~ "); idx > 0 {
		return trimmed[:idx]
	}
	return ""
}

// LooksLikePromptLine reports whether lastLine resembles an idle shell prompt rather than
// a continuation or interactive password/confirmation prompt.
func LooksLikePromptLine(lastLine, promptBefore string, winConPTY bool) bool {
	if lastLine == "" {
		return false
	}
	trimmed := strings.TrimSpace(lastLine)
	maxLen := 160
	if winConPTY {
		maxLen = 180
	}
	if len(trimmed) == 0 || len(trimmed) >= maxLen {
		return false
	}
	switch trimmed {
	case ">", ">>", "...", "dquote>", "quote>", "heredoc>", "pipe>", "bquote>", "cmdsubst>", "braceparam>":
		return false
	}
	if InteractiveAskRe.MatchString(lastLine) {
		return false
	}
	if winConPTY && winPromptRe.MatchString(trimmed) {
		return true
	}
	for _, suffix := range []string{"# ", "$ ", "% ", "❯ ", "➜ ", "» ", "λ "} {
		if strings.HasSuffix(lastLine, suffix) {
			return true
		}
	}
	if !winConPTY && strings.HasSuffix(lastLine, "> ") {
		if len(trimmed) > 1 && (strings.ContainsAny(trimmed, "@:/~\\[]()") || strings.HasPrefix(trimmed, "PS ")) {
			return true
		}
	}
	if strings.HasSuffix(trimmed, "#") || strings.HasSuffix(trimmed, "$") {
		return true
	}
	if promptBefore != "" {
		if trimmed == strings.TrimSpace(promptBefore) {
			return true
		}
		if !winConPTY {
			if prefix := promptIdentityPrefix(promptBefore); len(prefix) >= 3 && strings.HasPrefix(trimmed, prefix) {
				switch trimmed[len(trimmed)-1] {
				case '#', '$', '%', '>':
					return true
				}
			}
		}
	}
	return false
}

// StripEcho strips echoed command lines (and optionally the trailing prompt line) from cleaned PTY output.
func StripEcho(cleaned, command, lastPrompt string, stripPrompt, conPTY bool) string {
	cleaned = strings.Trim(cleaned, "\n")
	if cleaned == "" {
		return ""
	}
	lines := strings.Split(cleaned, "\n")
	if stripPrompt && len(lines) > 0 && LooksLikePromptLine(lines[len(lines)-1], lastPrompt, conPTY) {
		lines = lines[:len(lines)-1]
	}
	cmdLines := strings.Split(strings.TrimSpace(strings.ReplaceAll(command, "\r\n", "\n")), "\n")
	firstCmd := ""
	if len(cmdLines) > 0 {
		firstCmd = strings.TrimSpace(cmdLines[0])
	}
	if conPTY {
		for len(lines) > 0 && LooksLikePromptLine(lines[0], lastPrompt, true) {
			lines = lines[1:]
		}
		if len(lines) > 0 && firstCmd != "" {
			firstLine := strings.TrimSpace(lines[0])
			if firstLine == firstCmd || strings.HasSuffix(firstLine, ">"+firstCmd) || strings.HasSuffix(firstLine, "> "+firstCmd) ||
				strings.HasSuffix(firstLine, "$ "+firstCmd) || strings.HasSuffix(firstLine, "# "+firstCmd) {
				lines = lines[1:]
			} else {
				for _, sep := range []string{"> ", ">", "$ ", "# "} {
					if idx := strings.Index(firstLine, sep); idx >= 0 {
						after := strings.TrimSpace(firstLine[idx+len(sep):])
						if after != "" && strings.HasPrefix(firstCmd, after) {
							joined, drop := after, 1
							for drop < len(lines) && len(joined) < len(firstCmd) {
								joined += lines[drop]
								drop++
							}
							if strings.TrimSpace(joined) == firstCmd {
								lines = lines[drop:]
							}
							break
						}
					}
				}
			}
		}
	} else if len(lines) > 0 && firstCmd != "" {
		firstLine := strings.TrimSpace(lines[0])
		if firstLine == firstCmd || strings.HasSuffix(firstLine, firstCmd) ||
			strings.HasSuffix(firstLine, "$ "+firstCmd) || strings.HasSuffix(firstLine, "# "+firstCmd) {
			drop := 1
			for j := 1; j < len(cmdLines) && drop < len(lines); j++ {
				want := strings.TrimSpace(cmdLines[j])
				if want == "" || strings.Contains(lines[drop], want) {
					drop++
				} else {
					break
				}
			}
			lines = lines[drop:]
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

const ptyDetectTailLimit = 8 << 10

// PTYExecConfig configures a single live interactive PTY command execution.
type PTYExecConfig struct {
	Command       string
	MaxBytes      int64
	ConPTY        bool
	SettleDelay   time.Duration
	BusyErr       error
	ClosedErr     error
	DoneCh        <-chan struct{}
	IsClosed      func() bool
	IsPromptIdle  func() bool
	IsInAltScreen func() bool
	LastPrompt    func() string
	Subscribe     func() (<-chan []byte, func())
	SendCommand   func(cmd string) error
	OnChunk       func(preview string)
}

// RunInPTY injects a command into a live interactive PTY, streams output previews, and waits
// for OSC 133/633;D or an idle shell prompt without killing the PTY on timeout.
func RunInPTY(ctx context.Context, cfg PTYExecConfig) (PTYExecResult, error) {
	if cfg.IsClosed() {
		return PTYExecResult{}, cfg.ClosedErr
	}
	if !cfg.IsPromptIdle() {
		deadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return PTYExecResult{}, ctx.Err()
			case <-cfg.DoneCh:
				return PTYExecResult{}, cfg.ClosedErr
			case <-time.After(25 * time.Millisecond):
			}
			if cfg.IsClosed() {
				return PTYExecResult{}, cfg.ClosedErr
			}
			if cfg.IsPromptIdle() {
				break
			}
		}
		if cfg.IsClosed() {
			return PTYExecResult{}, cfg.ClosedErr
		}
		select {
		case <-cfg.DoneCh:
			return PTYExecResult{}, cfg.ClosedErr
		default:
		}
		if !cfg.IsPromptIdle() {
			return PTYExecResult{}, cfg.BusyErr
		}
	}

	cmd := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(cfg.Command, "\r\n", "\n"), "\r", "\n"))
	if cmd == "" {
		return PTYExecResult{}, errors.New("命令为空")
	}
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	settleDelay := cfg.SettleDelay
	if settleDelay <= 0 {
		settleDelay = 350 * time.Millisecond
	}

	promptBefore := cfg.LastPrompt()
	ch, unsub := cfg.Subscribe()
	defer unsub()

	t0 := time.Now()
	if err := cfg.SendCommand(cmd); err != nil {
		return PTYExecResult{}, err
	}

	cmdNewlines := strings.Count(cmd, "\n")
	rawAccum := LimitedBuffer{Limit: maxBytes}
	tail := NewSlidingTail(ptyDetectTailLimit)
	seenLines := 0
	sawOSC, oscExit := false, 0
	var lastPreviewAt time.Time
	var settleTimer *time.Timer
	var settleC <-chan time.Time

	stopSettle := func() {
		if settleTimer != nil {
			if !settleTimer.Stop() {
				select {
				case <-settleTimer.C:
				default:
				}
			}
			settleTimer, settleC = nil, nil
		}
	}
	defer stopSettle()

	resetSettle := func(d time.Duration) {
		stopSettle()
		settleTimer = time.NewTimer(d)
		settleC = settleTimer.C
	}

	appendChunk := func(chunk []byte, countLines bool) {
		_, _ = rawAccum.Write(chunk)
		tail.Write(chunk)
		if countLines {
			seenLines += bytes.Count(chunk, []byte{'\n'})
			if cfg.ConPTY && bytes.IndexByte(chunk, 0x1b) >= 0 {
				seenLines += len(CSICursorPosRe.FindAllIndex(chunk, -1))
			}
		}
	}

	buildOutput := func() string {
		cleaned := CleanPTYText(rawAccum.Bytes(), cfg.ConPTY)
		if rawAccum.Truncated {
			out := StripEcho(cleaned, cmd, promptBefore, false, cfg.ConPTY)
			if out != "" {
				out += "\n…(已截断过多终端输出)"
			}
			return out
		}
		return StripEcho(cleaned, cmd, promptBefore, true, cfg.ConPTY)
	}

	for {
		select {
		case chunk := <-ch:
			if len(chunk) == 0 {
				continue
			}
			appendChunk(chunk, true)
		drain:
			for {
				select {
				case more := <-ch:
					if len(more) > 0 {
						appendChunk(more, true)
					}
				default:
					break drain
				}
			}
			if done, code := DetectOSCDone(tail.Bytes()); done {
				sawOSC, oscExit = true, code
			}
			cleanedTail := CleanPTYText(tail.Bytes(), cfg.ConPTY)
			lastLine := ExtractLastNonEmptyLine(cleanedTail)
			if cfg.OnChunk != nil && time.Since(lastPreviewAt) >= 250*time.Millisecond {
				lastPreviewAt = time.Now()
				if preview := StripEcho(cleanedTail, cmd, "", true, cfg.ConPTY); preview != "" {
					cfg.OnChunk(preview)
				}
			}
			enoughLines := seenLines >= cmdNewlines+1 || strings.Count(cleanedTail, "\n") >= cmdNewlines+1
			if sawOSC {
				resetSettle(80 * time.Millisecond)
			} else if !cfg.IsInAltScreen() && enoughLines && LooksLikePromptLine(lastLine, promptBefore, cfg.ConPTY) {
				resetSettle(settleDelay)
			} else {
				stopSettle()
			}

		case <-settleC:
			cleanedTail := CleanPTYText(tail.Bytes(), cfg.ConPTY)
			lastLine := ExtractLastNonEmptyLine(cleanedTail)
			if sawOSC || (!cfg.IsInAltScreen() && LooksLikePromptLine(lastLine, promptBefore, cfg.ConPTY)) {
				exitCode := 0
				if sawOSC {
					exitCode = oscExit
				}
				return PTYExecResult{
					Output:      buildOutput(),
					ExitCode:    exitCode,
					DurationMs:  time.Since(t0).Milliseconds(),
					Interactive: true,
				}, nil
			}
			stopSettle()

		case <-cfg.DoneCh:
			for {
				select {
				case chunk := <-ch:
					if len(chunk) > 0 {
						appendChunk(chunk, false)
					}
				default:
					return PTYExecResult{
						Output:      buildOutput(),
						ExitCode:    -1,
						DurationMs:  time.Since(t0).Milliseconds(),
						Interactive: true,
					}, cfg.ClosedErr
				}
			}

		case <-ctx.Done():
			err := ctx.Err()
			res := PTYExecResult{
				Output:      buildOutput(),
				ExitCode:    -1,
				DurationMs:  time.Since(t0).Milliseconds(),
				Interactive: true,
			}
			if errors.Is(err, context.DeadlineExceeded) {
				res.StillRunning = true
				return res, nil
			}
			return res, err
		}
	}
}
