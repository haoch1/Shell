//go:build windows

package localpty

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrPTYBusy indicates the local interactive ConPTY is running another foreground command
// or inside a fullscreen TUI and must not have commands injected.
var ErrPTYBusy = errors.New("本机终端当前正在运行其他任务或处于全屏模式")

// PTYExecResult captures output from executing a command inside the live ConPTY terminal.
type PTYExecResult struct {
	Output       string `json:"output"`
	ExitCode     int    `json:"exitCode"`
	DurationMs   int64  `json:"durationMs"`
	Interactive  bool   `json:"interactive"`
	StillRunning bool   `json:"stillRunning,omitempty"`
}

var (
	localOSCDoneRe       = regexp.MustCompile(`\x1b\](?:133|633);D(?:;(\d+))?(?:\x07|\x1b\\)`)
	localCSICursorPosRe  = regexp.MustCompile(`\x1b\[\d*(?:;\d*)?[Hf]`)
	localCSICursorRight  = regexp.MustCompile(`\x1b\[(\d*)C`)
	localCharsetDesigRe  = regexp.MustCompile(`\x1b[\(\)\*\+\-\.\/][0-9A-Za-z]`)
	localWinPromptRe     = regexp.MustCompile(`^(?:\([^)]+\)\s*)?(?:PS\s+)?[A-Za-z]:\\[^>]*>\s*$`)
	localInteractiveAsk  = regexp.MustCompile(`(?i)(?:password|passphrase|pin|otp|verification code|enter .+):\s*$|\[\s*[yn]\s*/\s*[yn]\s*\]\s*[:?]?\s*$|\(yes/no(?:[^\)]*)\)\s*[:?]?\s*$|\?\s*$`)
)

func cleanConPTYText(raw []byte) string {
	for len(raw) > 0 && !utf8.RuneStart(raw[0]) {
		raw = raw[1:]
	}
	if len(raw) == 0 {
		return ""
	}
	s := string(raw)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	// ConPTY often positions rows via CSI row;colH instead of raw LF.
	s = localCSICursorPosRe.ReplaceAllString(s, "\n")
	s = localCSICursorRight.ReplaceAllStringFunc(s, func(m string) string {
		sub := localCSICursorRight.FindStringSubmatch(m)
		n := 1
		if len(sub) > 1 && sub[1] != "" {
			if parsed, err := strconv.Atoi(sub[1]); err == nil && parsed > 0 {
				n = parsed
			}
		}
		if n > 8 {
			n = 1
		}
		return strings.Repeat(" ", n)
	})
	s = localCharsetDesigRe.ReplaceAllString(s, "")
	s = localAnsiEscapeRe.ReplaceAllString(s, "")

	rawLines := strings.Split(s, "\n")
	outLines := make([]string, 0, len(rawLines))
	blankRun := 0
	for _, line := range rawLines {
		if idx := strings.LastIndexByte(line, '\r'); idx >= 0 {
			line = line[idx+1:]
		}
		line = strings.Map(func(r rune) rune {
			if r == '\t' {
				return r
			}
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, line)
		line = strings.TrimRight(line, " \t")
		if line == "" {
			blankRun++
			if blankRun <= 1 && len(outLines) > 0 {
				outLines = append(outLines, "")
			}
			continue
		}
		blankRun = 0
		outLines = append(outLines, line)
	}
	return strings.TrimRight(strings.Join(outLines, "\n"), "\n")
}

func extractLastNonEmptyLine(cleaned string) string {
	lines := strings.Split(cleaned, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return ""
}

func detectLocalOSCDone(raw []byte) (bool, int) {
	matches := localOSCDoneRe.FindAllSubmatch(raw, -1)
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

func looksLikeLocalPromptLine(lastLine, promptBefore string) bool {
	if lastLine == "" {
		return false
	}
	trimmed := strings.TrimSpace(lastLine)
	if len(trimmed) == 0 || len(trimmed) >= 180 {
		return false
	}
	switch trimmed {
	case ">", ">>", "...", "dquote>", "quote>", "heredoc>":
		return false
	}
	if localInteractiveAsk.MatchString(lastLine) {
		return false
	}
	if localWinPromptRe.MatchString(trimmed) {
		return true
	}
	for _, suffix := range []string{"# ", "$ ", "% ", "❯ ", "➜ ", "» ", "λ "} {
		if strings.HasSuffix(lastLine, suffix) {
			return true
		}
	}
	if strings.HasSuffix(trimmed, "#") || strings.HasSuffix(trimmed, "$") {
		return true
	}
	if promptBefore != "" && trimmed == strings.TrimSpace(promptBefore) {
		return true
	}
	return false
}

const localPTYDetectTailLimit = 8 << 10

type localSlidingTail struct {
	buf []byte
	max int
}

func (t *localSlidingTail) write(p []byte) {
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

func stripLocalEchoLines(lines []string, command, lastPrompt string) []string {
	cmdLines := strings.Split(strings.TrimSpace(strings.ReplaceAll(command, "\r\n", "\n")), "\n")
	firstCmd := ""
	if len(cmdLines) > 0 {
		firstCmd = strings.TrimSpace(cmdLines[0])
	}
	// ConPTY may emit a prompt-redraw line right before the echoed command line; strip matching leading prompt/echo lines.
	for len(lines) > 0 && looksLikeLocalPromptLine(lines[0], lastPrompt) {
		lines = lines[1:]
	}
	if len(lines) > 0 && firstCmd != "" {
		firstLine := strings.TrimSpace(lines[0])
		if firstLine == firstCmd || strings.HasSuffix(firstLine, ">"+firstCmd) || strings.HasSuffix(firstLine, "> "+firstCmd) ||
			strings.HasSuffix(firstLine, "$ "+firstCmd) || strings.HasSuffix(firstLine, "# "+firstCmd) {
			lines = lines[1:]
		} else {
			// Handle soft-wrapped command echo in ConPTY when prompt+command exceeds terminal width.
			for _, sep := range []string{"> ", ">", "$ ", "# "} {
				if idx := strings.Index(firstLine, sep); idx >= 0 {
					after := strings.TrimSpace(firstLine[idx+len(sep):])
					if after != "" && strings.HasPrefix(firstCmd, after) {
						joined := after
						drop := 1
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
	return lines
}

func stripLocalEchoAndPrompt(cleaned, command, lastPrompt string) string {
	cleaned = strings.Trim(cleaned, "\n")
	if cleaned == "" {
		return ""
	}
	lines := strings.Split(cleaned, "\n")
	if len(lines) > 0 && looksLikeLocalPromptLine(lines[len(lines)-1], lastPrompt) {
		lines = lines[:len(lines)-1]
	}
	lines = stripLocalEchoLines(lines, command, lastPrompt)
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func stripLocalEchoOnly(cleaned, command, promptBefore string) string {
	cleaned = strings.Trim(cleaned, "\n")
	if cleaned == "" {
		return ""
	}
	lines := stripLocalEchoLines(strings.Split(cleaned, "\n"), command, promptBefore)
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// IsPromptIdle reports whether the local ConPTY appears idle at a shell prompt.
func (s *Session) IsPromptIdle() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return false
	}
	s.writeMu.Lock()
	hasIn := s.inWrite != 0
	s.writeMu.Unlock()
	if !hasIn {
		return false
	}

	s.ringMu.Lock()
	inAlt := s.inAltScreen
	raw := s.snapshotRingLocked()
	s.ringMu.Unlock()
	if inAlt || len(raw) == 0 {
		return false
	}

	lastLine := extractLastNonEmptyLine(cleanConPTYText(raw))
	return looksLikeLocalPromptLine(lastLine, "")
}

func (s *Session) lastPromptLine() string {
	s.ringMu.Lock()
	raw := s.snapshotRingLocked()
	s.ringMu.Unlock()
	if len(raw) == 0 {
		return ""
	}
	return extractLastNonEmptyLine(cleanConPTYText(raw))
}

// ExecInPTY runs a command inside the live ConPTY terminal so the user watches real-time
// output directly in the local terminal tab and can interact with prompts or Ctrl+C.
func (s *Session) ExecInPTY(ctx context.Context, command string, maxBytes int64, onChunk func(preview string)) (PTYExecResult, error) {
	if s == nil {
		return PTYExecResult{}, errors.New("本地终端会话未连接")
	}
	s.ptyExecMu.Lock()
	defer s.ptyExecMu.Unlock()

	s.mu.Lock()
	isClosed := s.closed
	s.mu.Unlock()
	if isClosed {
		return PTYExecResult{}, errors.New("本地终端会话已关闭")
	}

	if !s.IsPromptIdle() {
		settleDeadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(settleDeadline) {
			select {
			case <-ctx.Done():
				return PTYExecResult{}, ctx.Err()
			case <-s.done:
				return PTYExecResult{}, errors.New("本地终端会话已关闭")
			case <-time.After(25 * time.Millisecond):
			}
			if s.IsPromptIdle() {
				break
			}
		}
		select {
		case <-s.done:
			return PTYExecResult{}, errors.New("本地终端会话已关闭")
		default:
		}
		if !s.IsPromptIdle() {
			return PTYExecResult{}, ErrPTYBusy
		}
	}

	cmd := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(command, "\r\n", "\n"), "\r", "\n"))
	if cmd == "" {
		return PTYExecResult{}, errors.New("命令为空")
	}
	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}

	promptBefore := s.lastPromptLine()
	ch, unsub := s.SubscribeOutput()
	defer unsub()

	t0 := time.Now()
	payload := strings.ReplaceAll(cmd, "\n", "\r\n") + "\r"
	if err := s.Write([]byte(payload)); err != nil {
		return PTYExecResult{}, err
	}

	cmdNewlines := strings.Count(cmd, "\n")
	var rawBuf []byte
	truncated := false
	tail := localSlidingTail{max: localPTYDetectTailLimit}
	seenLines := 0
	sawOSC := false
	oscExit := 0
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
			settleTimer = nil
			settleC = nil
		}
	}
	defer stopSettle()

	resetSettle := func(d time.Duration) {
		stopSettle()
		settleTimer = time.NewTimer(d)
		settleC = settleTimer.C
	}

	appendRaw := func(chunk []byte) {
		remain := int(maxBytes) - len(rawBuf)
		if remain > 0 {
			if len(chunk) > remain {
				rawBuf = append(rawBuf, chunk[:remain]...)
				truncated = true
			} else {
				rawBuf = append(rawBuf, chunk...)
			}
		} else {
			truncated = true
		}
		tail.write(chunk)
	}

	buildOutput := func() string {
		cleaned := cleanConPTYText(rawBuf)
		if truncated {
			out := stripLocalEchoOnly(cleaned, cmd, promptBefore)
			if out != "" {
				out += "\n…(已截断过多终端输出)"
			}
			return out
		}
		return stripLocalEchoAndPrompt(cleaned, cmd, promptBefore)
	}

	for {
		select {
		case chunk := <-ch:
			if len(chunk) == 0 {
				continue
			}
			appendRaw(chunk)
			seenLines += bytes.Count(chunk, []byte{'\n'}) + len(localCSICursorPosRe.FindAllIndex(chunk, -1))

			if done, code := detectLocalOSCDone(tail.buf); done {
				sawOSC = true
				oscExit = code
			}

			cleanedTail := cleanConPTYText(tail.buf)
			lastLine := extractLastNonEmptyLine(cleanedTail)

			if onChunk != nil && time.Since(lastPreviewAt) >= 250*time.Millisecond {
				lastPreviewAt = time.Now()
				if preview := stripLocalEchoAndPrompt(cleanedTail, cmd, ""); preview != "" {
					onChunk(preview)
				}
			}

			enoughLines := seenLines >= cmdNewlines+1 || strings.Count(cleanedTail, "\n") >= cmdNewlines+1
			if sawOSC {
				resetSettle(80 * time.Millisecond)
			} else if !s.isInAltScreen() &&
				enoughLines &&
				looksLikeLocalPromptLine(lastLine, promptBefore) {
				resetSettle(400 * time.Millisecond)
			} else {
				stopSettle()
			}

		case <-settleC:
			cleanedTail := cleanConPTYText(tail.buf)
			lastLine := extractLastNonEmptyLine(cleanedTail)
			if sawOSC || (!s.isInAltScreen() && looksLikeLocalPromptLine(lastLine, promptBefore)) {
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

		case <-s.done:
			for {
				select {
				case chunk := <-ch:
					if len(chunk) > 0 {
						appendRaw(chunk)
					}
				default:
					return PTYExecResult{
						Output:      buildOutput(),
						ExitCode:    -1,
						DurationMs:  time.Since(t0).Milliseconds(),
						Interactive: true,
					}, errors.New("本地终端会话已关闭")
				}
			}

		case <-ctx.Done():
			err := ctx.Err()
			if errors.Is(err, context.DeadlineExceeded) {
				return PTYExecResult{
					Output:       buildOutput(),
					ExitCode:     -1,
					DurationMs:   time.Since(t0).Milliseconds(),
					Interactive:  true,
					StillRunning: true,
				}, nil
			}
			return PTYExecResult{
				Output:      buildOutput(),
				ExitCode:    -1,
				DurationMs:  time.Since(t0).Milliseconds(),
				Interactive: true,
			}, err
		}
	}
}
