package remote

import (
	"bytes"
	"context"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrPTYBusy indicates the interactive PTY is currently running another foreground command
// or inside an alternate-screen TUI (vim/htop/less) and must not have commands injected.
var ErrPTYBusy = errors.New("交互终端当前正在运行其他任务或处于全屏模式")

// PTYExecResult captures structured output from running a command inside the live interactive PTY.
type PTYExecResult struct {
	Output       string `json:"output"`
	ExitCode     int    `json:"exitCode"`
	DurationMs   int64  `json:"durationMs"`
	Interactive  bool   `json:"interactive"`
	StillRunning bool   `json:"stillRunning,omitempty"`
}

var (
	oscCmdDoneRe       = regexp.MustCompile(`\x1b\](?:133|633);D(?:;(\d+))?(?:\x07|\x1b\\)`)
	csiCursorRightRe   = regexp.MustCompile(`\x1b\[(\d*)C`)
	charsetDesignateRe = regexp.MustCompile(`\x1b[\(\)\*\+\-\.\/][0-9A-Za-z]`)
	interactiveAskRe   = regexp.MustCompile(`(?i)(?:password|passphrase|pin|otp|verification code|enter .+):\s*$|\[\s*[yn]\s*/\s*[yn]\s*\]\s*[:?]?\s*$|\(yes/no(?:[^\)]*)\)\s*[:?]?\s*$|\?\s*$`)
)

func cleanPTYText(raw []byte) string {
	for len(raw) > 0 && !utf8.RuneStart(raw[0]) {
		raw = raw[1:]
	}
	if len(raw) == 0 {
		return ""
	}
	s := string(raw)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	// Convert CSI cursor-forward N spaces (common in zsh/fish/readline redraws) to spaces.
	s = csiCursorRightRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := csiCursorRightRe.FindStringSubmatch(m)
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
	s = charsetDesignateRe.ReplaceAllString(s, "")
	s = ansiEscapeRe.ReplaceAllString(s, "")

	// Collapse single-line carriage-return overwrites (e.g. apt/curl progress bars & spinners).
	rawLines := strings.Split(s, "\n")
	outLines := make([]string, 0, len(rawLines))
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
		outLines = append(outLines, line)
	}
	return strings.Join(outLines, "\n")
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

func detectOSCDone(raw []byte) (bool, int) {
	matches := oscCmdDoneRe.FindAllSubmatch(raw, -1)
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

func promptIdentityPrefix(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	if idx := strings.IndexAny(trimmed, ":~ "); idx > 0 {
		return trimmed[:idx]
	}
	return ""
}

func looksLikeInteractivePromptLine(lastLine, promptBefore string) bool {
	if lastLine == "" {
		return false
	}
	trimmed := strings.TrimSpace(lastLine)
	if len(trimmed) == 0 || len(trimmed) >= 160 {
		return false
	}
	// Reject secondary/continuation shell prompts and interactive user questions/passwords.
	switch trimmed {
	case ">", ">>", "...", "dquote>", "quote>", "heredoc>", "pipe>", "bquote>", "cmdsubst>", "braceparam>":
		return false
	}
	if interactiveAskRe.MatchString(lastLine) {
		return false
	}
	for _, suffix := range []string{"# ", "$ ", "% ", "❯ ", "➜ ", "» ", "λ "} {
		if strings.HasSuffix(lastLine, suffix) {
			return true
		}
	}
	if strings.HasSuffix(lastLine, "> ") {
		if len(trimmed) > 1 && (strings.ContainsAny(trimmed, "@:/~\\[]()") || strings.HasPrefix(trimmed, "PS ")) {
			return true
		}
	}
	if strings.HasSuffix(trimmed, "#") || strings.HasSuffix(trimmed, "$") {
		return true
	}
	if promptBefore != "" {
		if strings.TrimSpace(lastLine) == strings.TrimSpace(promptBefore) {
			return true
		}
		if prefix := promptIdentityPrefix(promptBefore); len(prefix) >= 3 && strings.HasPrefix(trimmed, prefix) {
			lastChar := trimmed[len(trimmed)-1]
			if lastChar == '#' || lastChar == '$' || lastChar == '%' || lastChar == '>' {
				return true
			}
		}
	}
	return false
}

const ptyDetectTailLimit = 8 << 10

// slidingTail retains the newest `max` raw PTY bytes so prompt and OSC 133/633;D detection
// stays O(1) per chunk and never blinds itself once captured output exceeds maxBytes.
type slidingTail struct {
	buf []byte
	max int
}

func (t *slidingTail) write(p []byte) {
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

func stripEchoLines(lines []string, command string) []string {
	cmdLines := strings.Split(strings.TrimSpace(strings.ReplaceAll(command, "\r\n", "\n")), "\n")
	if len(lines) > 0 && len(cmdLines) > 0 {
		firstCmd := strings.TrimSpace(cmdLines[0])
		firstLine := strings.TrimSpace(lines[0])
		if firstCmd != "" && (firstLine == firstCmd || strings.HasSuffix(firstLine, firstCmd) ||
			strings.HasSuffix(firstLine, "$ "+firstCmd) || strings.HasSuffix(firstLine, "# "+firstCmd)) {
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
	return lines
}

func stripEchoAndPrompt(cleaned, command, lastPrompt string) string {
	cleaned = strings.Trim(cleaned, "\n")
	if cleaned == "" {
		return ""
	}
	lines := strings.Split(cleaned, "\n")

	// Trim trailing shell prompt line when detected.
	if len(lines) > 0 && looksLikeInteractivePromptLine(lines[len(lines)-1], lastPrompt) {
		lines = lines[:len(lines)-1]
	}

	lines = stripEchoLines(lines, command)
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func stripEchoOnly(cleaned, command string) string {
	cleaned = strings.Trim(cleaned, "\n")
	if cleaned == "" {
		return ""
	}
	lines := stripEchoLines(strings.Split(cleaned, "\n"), command)
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// ExecInPTY injects a command into the live interactive SSH PTY so users see real-time
// colored output directly in the terminal, share working directory/env, and can interact
// directly with sudo/Y-n prompts or Ctrl+C.
func (s *Session) ExecInPTY(ctx context.Context, command string, maxBytes int64, onChunk func(preview string)) (PTYExecResult, error) {
	if s == nil {
		return PTYExecResult{}, net.ErrClosed
	}
	s.ptyExecMu.Lock()
	defer s.ptyExecMu.Unlock()

	if s.closed.Load() {
		return PTYExecResult{}, net.ErrClosed
	}
	if err := s.waitPTY(); err != nil {
		return PTYExecResult{}, err
	}

	closedC := s.closedCh

	// Allow up to 300ms for an immediately preceding command's prompt to finish settling.
	if !s.IsPromptIdle() {
		settleDeadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(settleDeadline) {
			select {
			case <-ctx.Done():
				return PTYExecResult{}, ctx.Err()
			case <-closedC:
				return PTYExecResult{}, net.ErrClosed
			case <-time.After(25 * time.Millisecond):
			}
			if s.closed.Load() {
				return PTYExecResult{}, net.ErrClosed
			}
			if s.IsPromptIdle() {
				break
			}
		}
		if s.closed.Load() {
			return PTYExecResult{}, net.ErrClosed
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
	// Write clean command directly to interactive PTY stdin without wrapper markers.
	if strings.Contains(cmd, "\n") && s.isBracketedPaste() {
		if err := s.Write([]byte("\x1b[200~" + cmd + "\x1b[201~")); err != nil {
			return PTYExecResult{}, err
		}
		time.Sleep(40 * time.Millisecond)
		if err := s.Write([]byte("\r")); err != nil {
			return PTYExecResult{}, err
		}
	} else {
		payload := cmd + "\r"
		if strings.Contains(cmd, "\n") {
			// Without bracketed paste, send newline-terminated script so line breaks stay clean.
			payload = cmd + "\n"
		}
		if err := s.Write([]byte(payload)); err != nil {
			return PTYExecResult{}, err
		}
	}

	cmdNewlines := strings.Count(cmd, "\n")
	var rawAccum limitedBuffer
	rawAccum.limit = maxBytes
	tail := slidingTail{max: ptyDetectTailLimit}
	seenNewlines := 0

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

	buildOutput := func() string {
		cleaned := cleanPTYText(rawAccum.buf.Bytes())
		if rawAccum.truncated {
			out := stripEchoOnly(cleaned, cmd)
			if out != "" {
				out += "\n…(已截断过多终端输出)"
			}
			return out
		}
		return stripEchoAndPrompt(cleaned, cmd, promptBefore)
	}

	for {
		select {
		case chunk := <-ch:
			if len(chunk) == 0 {
				continue
			}
			_, _ = rawAccum.Write(chunk)
			tail.write(chunk)
			seenNewlines += bytes.Count(chunk, []byte{'\n'})

			if done, code := detectOSCDone(tail.buf); done {
				sawOSC = true
				oscExit = code
			}

			cleanedTail := cleanPTYText(tail.buf)
			lastLine := extractLastNonEmptyLine(cleanedTail)

			if onChunk != nil && time.Since(lastPreviewAt) >= 250*time.Millisecond {
				lastPreviewAt = time.Now()
				if preview := stripEchoAndPrompt(cleanedTail, cmd, ""); preview != "" {
					onChunk(preview)
				}
			}

			enoughLines := seenNewlines >= cmdNewlines+1 || strings.Count(cleanedTail, "\n") >= cmdNewlines+1
			if sawOSC {
				resetSettle(80 * time.Millisecond)
			} else if !s.isInAltScreen() &&
				enoughLines &&
				looksLikeInteractivePromptLine(lastLine, promptBefore) {
				resetSettle(350 * time.Millisecond)
			} else {
				stopSettle()
			}

		case <-settleC:
			cleanedTail := cleanPTYText(tail.buf)
			lastLine := extractLastNonEmptyLine(cleanedTail)
			if sawOSC || (!s.isInAltScreen() && looksLikeInteractivePromptLine(lastLine, promptBefore)) {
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

		case <-closedC:
			for {
				select {
				case chunk := <-ch:
					if len(chunk) > 0 {
						_, _ = rawAccum.Write(chunk)
						tail.write(chunk)
					}
				default:
					return PTYExecResult{
						Output:      buildOutput(),
						ExitCode:    -1,
						DurationMs:  time.Since(t0).Milliseconds(),
						Interactive: true,
					}, net.ErrClosed
				}
			}

		case <-ctx.Done():
			err := ctx.Err()
			if errors.Is(err, context.DeadlineExceeded) {
				// Never kill the user's interactive PTY on timeout; report captured output cleanly.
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
