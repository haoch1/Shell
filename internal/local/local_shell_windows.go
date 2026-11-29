package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// localProcessJob binds a hidden local shell child process tree to a single Windows Job Object
// so cancelling the context kills the root shell and every child it spawned.
type localProcessJob struct {
	mu     sync.Mutex
	handle windows.Handle
}

func newLocalProcessJob() *localProcessJob {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return &localProcessJob{}
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return &localProcessJob{}
	}
	return &localProcessJob{handle: job}
}

func (j *localProcessJob) assign(pid int) {
	if j == nil || pid <= 0 {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(j.handle)
		j.handle = 0
		return
	}
	assignErr := windows.AssignProcessToJobObject(j.handle, proc)
	_ = windows.CloseHandle(proc)
	if assignErr != nil {
		_ = windows.CloseHandle(j.handle)
		j.handle = 0
	}
}

func (j *localProcessJob) terminate() bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	h := j.handle
	j.handle = 0
	j.mu.Unlock()
	if h == 0 {
		return false
	}
	_ = windows.TerminateJobObject(h, 1)
	_ = windows.CloseHandle(h)
	return true
}

func (j *localProcessJob) close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	h := j.handle
	j.handle = 0
	j.mu.Unlock()
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
}

func prepareHiddenCommand(ctx context.Context, resolved string, args ...string) (*exec.Cmd, *localProcessJob) {
	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	job := newLocalProcessJob()
	cmd.Cancel = func() error {
		killedByJob := job.terminate()
		if cmd.Process != nil {
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) && !killedByJob {
				return err
			}
		}
		return nil
	}
	return cmd, job
}

// cappedBuffer stores up to limit bytes while draining further writes so subprocess pipes never deadlock.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if remain := c.limit - c.buf.Len(); remain > 0 {
		if len(p) > remain {
			c.buf.Write(p[:remain])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func shellBaseName(cmd string) string {
	return strings.ToLower(strings.TrimSuffix(filepath.Base(cmd), filepath.Ext(cmd)))
}

func buildLocalShellExecArgs(shellCmd, shellID string, shellArgs []string, command string) (exe string, args []string, isCmd bool) {
	exe = strings.TrimSpace(shellCmd)
	idLower := strings.ToLower(strings.TrimSpace(shellID))
	base := shellBaseName(exe)

	kind := idLower
	switch {
	case kind == "pwsh" || kind == "powershell" || base == "pwsh" || base == "powershell":
		if exe == "" {
			if kind == "pwsh" {
				exe = "pwsh.exe"
			} else {
				exe = "powershell.exe"
			}
		}
		psCmd := "[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; $OutputEncoding = [System.Text.Encoding]::UTF8; " + command
		return exe, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", psCmd}, false
	case kind == "cmd" || base == "cmd":
		if exe == "" {
			exe = "cmd.exe"
		}
		return exe, []string{"/d", "/s", "/c", command}, true
	case kind == "git-bash" || kind == "bash" || base == "bash" || base == "sh":
		if exe == "" {
			exe = "bash.exe"
		}
		return exe, []string{"-lc", command}, false
	case strings.HasPrefix(kind, "wsl") || base == "wsl":
		if exe == "" {
			exe = "wsl.exe"
		}
		var out []string
		for i := 0; i < len(shellArgs); i++ {
			if shellArgs[i] == "-d" && i+1 < len(shellArgs) {
				out = append(out, "-d", shellArgs[i+1])
				break
			}
		}
		out = append(out, "--", "sh", "-lc", command)
		return exe, out, false
	default:
		if exe == "" {
			exe = "powershell.exe"
			psCmd := "[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; $OutputEncoding = [System.Text.Encoding]::UTF8; " + command
			return exe, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", psCmd}, false
		}
		return exe, []string{"-c", command}, false
	}
}

// RunLocalShellCommand executes a single non-interactive command in the specified local Windows shell
// without flashing a console window and terminates the entire process tree cleanly on cancellation.
func RunLocalShellCommand(ctx context.Context, shellCmd string, shellID string, shellArgs []string, cwd string, command string) (stdout, stderr string, exitCode int, durationMs int64, err error) {
	exe, args, isCmd := buildLocalShellExecArgs(shellCmd, shellID, shellArgs, command)
	resolved := exe
	if !filepath.IsAbs(resolved) && !strings.ContainsAny(resolved, `\/`) {
		if found, lErr := exec.LookPath(resolved); lErr == nil && found != "" {
			resolved = found
		}
	}

	cmd, job := prepareHiddenCommand(ctx, resolved, args...)
	defer job.close()
	if isCmd {
		// Preserve inner quotes and compound operators (`&&`, `|`) verbatim for cmd.exe /d /s /c "...".
		singleLine := strings.ReplaceAll(strings.ReplaceAll(command, "\r\n", " & "), "\n", " & ")
		cmd.SysProcAttr.CmdLine = windows.ComposeCommandLine([]string{resolved, "/d", "/s", "/c"}) + ` "` + singleLine + `"`
	}
	if d := strings.TrimSpace(cwd); d != "" {
		if st, sErr := os.Stat(d); sErr == nil && st.IsDir() {
			cmd.Dir = d
		}
	}
	cmd.Stdin = bytes.NewReader(nil)
	const limit = 256 << 10
	outBuf := cappedBuffer{limit: limit}
	errBuf := cappedBuffer{limit: limit}
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	start := time.Now()
	if startErr := cmd.Start(); startErr != nil {
		return "", "", -1, time.Since(start).Milliseconds(), fmt.Errorf("无法启动本机 Shell「%s」：%w", exe, startErr)
	}
	job.assign(cmd.Process.Pid)
	if ctx.Err() != nil {
		job.terminate()
	}
	waitErr := cmd.Wait()
	durationMs = time.Since(start).Milliseconds()
	stdout = ansiEscapeRe.ReplaceAllString(outBuf.buf.String(), "")
	stderr = ansiEscapeRe.ReplaceAllString(errBuf.buf.String(), "")
	if waitErr != nil {
		if ctx.Err() != nil {
			return stdout, stderr, -1, durationMs, ctx.Err()
		}
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			return stdout, stderr, exitErr.ExitCode(), durationMs, nil
		}
		return stdout, stderr, -1, durationMs, waitErr
	}
	return stdout, stderr, 0, durationMs, nil
}
