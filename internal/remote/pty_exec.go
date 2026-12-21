package remote

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/haoch1/Shell/internal/termbuf"
)

// ErrPTYBusy indicates the interactive PTY is currently running another foreground command
// or inside an alternate-screen TUI (vim/htop/less) and must not have commands injected.
var ErrPTYBusy = errors.New("交互终端当前正在运行其他任务或处于全屏模式")

// PTYExecResult captures structured output from running a command inside the live interactive PTY.
type PTYExecResult = termbuf.PTYExecResult

func cleanPTYText(raw []byte) string                   { return termbuf.CleanPTYText(raw, false) }
func extractLastNonEmptyLine(cleaned string) string    { return termbuf.ExtractLastNonEmptyLine(cleaned) }
func detectOSCDone(raw []byte) (bool, int)             { return termbuf.DetectOSCDone(raw) }
func looksLikeInteractivePromptLine(l, p string) bool  { return termbuf.LooksLikePromptLine(l, p, false) }
func stripEchoAndPrompt(c, cmd, p string) string       { return termbuf.StripEcho(c, cmd, p, true, false) }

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
	return termbuf.RunInPTY(ctx, termbuf.PTYExecConfig{
		Command:       command,
		MaxBytes:      maxBytes,
		SettleDelay:   350 * time.Millisecond,
		BusyErr:       ErrPTYBusy,
		ClosedErr:     net.ErrClosed,
		DoneCh:        s.closedCh,
		IsClosed:      s.closed.Load,
		IsPromptIdle:  s.IsPromptIdle,
		IsInAltScreen: s.isInAltScreen,
		LastPrompt:    s.lastPromptLine,
		Subscribe:     s.SubscribeOutput,
		OnChunk:       onChunk,
		SendCommand: func(cmd string) error {
			if strings.Contains(cmd, "\n") && s.isBracketedPaste() {
				if err := s.Write([]byte("\x1b[200~" + cmd + "\x1b[201~")); err != nil {
					return err
				}
				time.Sleep(40 * time.Millisecond)
				return s.Write([]byte("\r"))
			}
			payload := cmd + "\r"
			if strings.Contains(cmd, "\n") {
				payload = cmd + "\n"
			}
			return s.Write([]byte(payload))
		},
	})
}
