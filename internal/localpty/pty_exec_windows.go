//go:build windows

package localpty

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/haoch1/Shell/internal/termbuf"
)

// ErrPTYBusy indicates the local interactive ConPTY is running another foreground command
// or inside a fullscreen TUI and must not have commands injected.
var ErrPTYBusy = errors.New("本机终端当前正在运行其他任务或处于全屏模式")

// PTYExecResult captures output from executing a command inside the live ConPTY terminal.
type PTYExecResult = termbuf.PTYExecResult

const localPromptTailWindow = 4 << 10

func cleanConPTYText(raw []byte) string           { return termbuf.CleanPTYText(raw, true) }
func looksLikeLocalPromptLine(l, p string) bool   { return termbuf.LooksLikePromptLine(l, p, true) }

func (s *Session) isClosed() bool {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	return closed
}

// IsPromptIdle reports whether the local ConPTY appears idle at a shell prompt.
func (s *Session) IsPromptIdle() bool {
	if s == nil || s.isClosed() {
		return false
	}
	s.writeMu.Lock()
	hasIn := s.inWrite != 0
	s.writeMu.Unlock()
	if !hasIn {
		return false
	}
	raw, inAlt := s.ring.TailAndAltScreen(localPromptTailWindow)
	if inAlt || len(raw) == 0 {
		return false
	}
	return looksLikeLocalPromptLine(termbuf.ExtractLastNonEmptyLine(cleanConPTYText(raw)), "")
}

func (s *Session) lastPromptLine() string {
	raw := s.ring.Tail(localPromptTailWindow)
	if len(raw) == 0 {
		return ""
	}
	return termbuf.ExtractLastNonEmptyLine(cleanConPTYText(raw))
}

// ExecInPTY runs a command inside the live ConPTY terminal so the user watches real-time
// output directly in the local terminal tab and can interact with prompts or Ctrl+C.
func (s *Session) ExecInPTY(ctx context.Context, command string, maxBytes int64, onChunk func(preview string)) (PTYExecResult, error) {
	if s == nil {
		return PTYExecResult{}, errors.New("本地终端会话未连接")
	}
	s.ptyExecMu.Lock()
	defer s.ptyExecMu.Unlock()

	return termbuf.RunInPTY(ctx, termbuf.PTYExecConfig{
		Command:       command,
		MaxBytes:      maxBytes,
		ConPTY:        true,
		SettleDelay:   400 * time.Millisecond,
		BusyErr:       ErrPTYBusy,
		ClosedErr:     errors.New("本地终端会话已关闭"),
		DoneCh:        s.done,
		IsClosed:      s.isClosed,
		IsPromptIdle:  s.IsPromptIdle,
		IsInAltScreen: s.isInAltScreen,
		LastPrompt:    s.lastPromptLine,
		Subscribe:     s.SubscribeOutput,
		OnChunk:       onChunk,
		SendCommand: func(cmd string) error {
			return s.Write([]byte(strings.ReplaceAll(cmd, "\n", "\r\n") + "\r"))
		},
	})
}
