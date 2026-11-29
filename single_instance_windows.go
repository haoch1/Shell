package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/haoch1/Shell/internal/local"
	"golang.org/x/sys/windows"
)

type singleInstanceLock struct {
	mutex    windows.Handle
	listener net.Listener
	pipeName string

	mu              sync.Mutex
	onActivate      func()
	pendingActivate bool
	lastActivateAt  time.Time

	closeOnce sync.Once
	done      chan struct{}
}

func defaultSingleInstanceScope() string {
	dir, err := local.DataDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return "default"
	}
	return dir
}

func singleInstanceNames(scope string) (mutexName, pipeName string) {
	norm := strings.ToLower(filepath.Clean(strings.TrimSpace(scope)))
	if norm == "" || norm == "." {
		norm = "default"
	}
	sum := sha256.Sum256([]byte(norm))
	id := hex.EncodeToString(sum[:8])
	return `Local\Shell-SingleInstance-` + id, `\\.\pipe\Shell-SingleInstance-` + id
}

func singleInstancePipeSDDL() string {
	tok := windows.GetCurrentProcessToken()
	user, err := tok.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return ""
	}
	sid := user.User.Sid.String()
	// Deny network logon clients; allow full access only to the current Windows user SID.
	return "O:" + sid + "D:P(D;;GA;;;NU)(A;;GA;;;" + sid + ")"
}

func createSingleInstanceMutex(mutexName string) (windows.Handle, bool, error) {
	ptr, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return 0, false, err
	}
	h, err := windows.CreateMutex(nil, false, ptr)
	if err == nil {
		return h, true, nil
	}
	// Windows still returns an open handle when ERROR_ALREADY_EXISTS is reported.
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return 0, false, nil
	}
	return 0, false, err
}

// acquireSingleInstance enforces one running GUI instance per DataDir scope using a Win32 named mutex
// paired with a same-user named pipe to focus/restore the primary window on duplicate launches.
func acquireSingleInstance(scope string, activate bool, waitIfExiting bool) (*singleInstanceLock, bool, error) {
	mutexName, pipeName := singleInstanceNames(scope)

	h, acquired, err := createSingleInstanceMutex(mutexName)
	if !acquired && err == nil && waitIfExiting {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
			h, acquired, err = createSingleInstanceMutex(mutexName)
			if acquired || err != nil {
				break
			}
		}
	}
	if err != nil {
		return nil, true, err
	}
	if !acquired {
		if activate {
			if nErr := notifySingleInstance(pipeName, true, 1500*time.Millisecond); nErr != nil {
				// If the previous instance was shutting down and closed its pipe mid-flight,
				// try acquiring the mutex once more before giving up.
				if h2, acq2, err2 := createSingleInstanceMutex(mutexName); acq2 && err2 == nil {
					h = h2
					acquired = true
				}
			}
		} else {
			_ = notifySingleInstance(pipeName, false, 400*time.Millisecond)
		}
		if !acquired {
			return nil, false, nil
		}
	}

	ln, listenErr := winio.ListenPipe(pipeName, &winio.PipeConfig{
		SecurityDescriptor: singleInstancePipeSDDL(),
		InputBufferSize:    4096,
		OutputBufferSize:   4096,
	})
	lock := &singleInstanceLock{
		mutex:    h,
		listener: ln,
		pipeName: pipeName,
		done:     make(chan struct{}),
	}
	if listenErr == nil && ln != nil {
		go lock.serve()
	} else {
		close(lock.done)
	}
	return lock, true, nil
}

func (l *singleInstanceLock) SetHandler(fn func()) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.onActivate = fn
	pending := l.pendingActivate && fn != nil
	if pending {
		l.pendingActivate = false
		l.lastActivateAt = time.Now()
	}
	l.mu.Unlock()

	if pending {
		go fn()
	}
}

func (l *singleInstanceLock) triggerActivate() {
	if l == nil {
		return
	}
	now := time.Now()
	l.mu.Lock()
	if l.onActivate == nil {
		l.pendingActivate = true
		l.mu.Unlock()
		return
	}
	if now.Sub(l.lastActivateAt) < 180*time.Millisecond {
		l.mu.Unlock()
		return
	}
	l.lastActivateAt = now
	fn := l.onActivate
	l.mu.Unlock()

	go fn()
}

func (l *singleInstanceLock) serve() {
	defer close(l.done)
	for {
		conn, err := l.listener.Accept()
		if err != nil {
			return
		}
		go l.handleConn(conn)
	}
}

func (l *singleInstanceLock) handleConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))

	_, _ = fmt.Fprintf(conn, "pid %d\n", os.Getpid())
	reader := bufio.NewReaderSize(conn, 256)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return
	}
	if strings.TrimSpace(line) == "activate" {
		l.triggerActivate()
	}
	_, _ = io.WriteString(conn, "ok\n")
}

func (l *singleInstanceLock) Close() {
	if l == nil {
		return
	}
	l.closeOnce.Do(func() {
		if l.listener != nil {
			_ = l.listener.Close()
		}
		if l.done != nil {
			<-l.done
		}
		if l.mutex != 0 {
			_ = windows.CloseHandle(l.mutex)
			l.mutex = 0
		}
	})
}

func notifySingleInstance(pipeName string, activate bool, timeout time.Duration) error {
	if activate {
		_, _, _ = procAllowSetForegroundWindow.Call(asfwAny)
	}
	if timeout <= 0 {
		timeout = time.Second
	}
	deadline := time.Now().Add(timeout)

	var conn net.Conn
	var lastErr error
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			if lastErr != nil {
				return lastErr
			}
			return errors.New("连接已有实例超时")
		}
		attemptTimeout := 250 * time.Millisecond
		if remain < attemptTimeout {
			attemptTimeout = remain
		}
		dialCtx, cancel := context.WithTimeout(context.Background(), attemptTimeout)
		c, err := winio.DialPipeContext(dialCtx, pipeName)
		cancel()
		if err == nil {
			conn = c
			break
		}
		lastErr = err
		if !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(40 * time.Millisecond)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(time.Second))
	reader := bufio.NewReaderSize(conn, 256)
	greeting, err := reader.ReadString('\n')
	if err == nil {
		trimmed := strings.TrimSpace(greeting)
		if strings.HasPrefix(trimmed, "pid ") {
			if pid, pErr := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(trimmed, "pid ")), 10, 32); pErr == nil && pid > 0 && activate {
				_, _, _ = procAllowSetForegroundWindow.Call(uintptr(pid))
			}
		}
	}

	cmd := "noop\n"
	if activate {
		cmd = "activate\n"
	}
	if _, err := io.WriteString(conn, cmd); err != nil {
		return err
	}
	_, _ = reader.ReadString('\n')
	return nil
}
