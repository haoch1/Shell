//go:build windows

package localpty

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/haoch1/Shell/internal/termbuf"
	"golang.org/x/sys/windows"
)

var (
	modKernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	procCreatePseudoConsole       = modKernel32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole       = modKernel32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole        = modKernel32.NewProc("ClosePseudoConsole")
	procUpdateProcThreadAttribute = modKernel32.NewProc("UpdateProcThreadAttribute")
)

const (
	minPTYCols           = 20
	maxPTYCols           = 500
	defaultPTYCols       = 100
	minPTYRows           = 5
	maxPTYRows           = 200
	defaultPTYRows       = 30
	readBufSize          = 32 * 1024
	localRingBufferLimit = 32 * 1024
	readerDrainLimit     = 2 * time.Second
)

type Options struct {
	Command  string
	Args     []string
	Cwd      string
	Cols     int
	Rows     int
	Env      map[string]string
	OnOutput func([]byte)
	OnExit   func(exitCode int, err error)
}

type Session struct {
	mu        sync.Mutex
	hpcMu     sync.Mutex
	writeMu   sync.Mutex
	outMu     sync.Mutex
	ptyExecMu sync.Mutex

	hPC, job, process, inWrite, outRead windows.Handle
	pid                                 uint32
	closed                              bool
	ring                                *termbuf.Ring
	closeOnce, exitOnce                 sync.Once
	readerDone, done                    chan struct{}
	onOutput                            func([]byte)
	onExit                              func(exitCode int, err error)
}

func checkConPTYSupport() error {
	for _, p := range []struct {
		proc *windows.LazyProc
		msg  string
	}{
		{procCreatePseudoConsole, "当前 Windows 版本不支持 ConPTY 原生终端（需要 Windows 10 1809 及以上版本）"},
		{procResizePseudoConsole, "当前 Windows 版本不支持 ConPTY 调整窗口大小"},
		{procClosePseudoConsole, "当前 Windows 版本不支持关闭 ConPTY"},
		{procUpdateProcThreadAttribute, "当前 Windows 系统缺少 UpdateProcThreadAttribute 接口"},
	} {
		if p.proc.Find() != nil {
			return errors.New(p.msg)
		}
	}
	return nil
}

func clampPTYSize(cols, rows int) (int16, int16) {
	if cols <= 0 {
		cols = defaultPTYCols
	}
	if rows <= 0 {
		rows = defaultPTYRows
	}
	return int16(max(minPTYCols, min(maxPTYCols, cols))), int16(max(minPTYRows, min(maxPTYRows, rows)))
}

func packCoord(cols, rows int) uintptr {
	x, y := clampPTYSize(cols, rows)
	return uintptr(uint32(uint16(x)) | (uint32(uint16(y)) << 16))
}

func createPseudoConsole(cols, rows int, inRead, outWrite windows.Handle) (windows.Handle, error) {
	var hPC windows.Handle
	if r1, _, _ := procCreatePseudoConsole.Call(packCoord(cols, rows), uintptr(inRead), uintptr(outWrite), 0, uintptr(unsafe.Pointer(&hPC))); r1 != 0 {
		return 0, fmt.Errorf("创建本地伪终端失败 (HRESULT 0x%08x)", uint32(r1))
	}
	return hPC, nil
}

func resizePseudoConsole(hPC windows.Handle, cols, rows int) error {
	if r1, _, _ := procResizePseudoConsole.Call(uintptr(hPC), packCoord(cols, rows)); r1 != 0 {
		return fmt.Errorf("调整本地终端尺寸失败 (HRESULT 0x%08x)", uint32(r1))
	}
	return nil
}

func closePseudoConsole(hPC windows.Handle) {
	if hPC != 0 {
		_, _, _ = procClosePseudoConsole.Call(uintptr(hPC))
	}
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func buildEnvBlock(extra map[string]string) ([]uint16, error) {
	type envPair struct{ key, val string }
	entries := make(map[string]envPair, 64)
	setEntry := func(k, v string) {
		if k != "" {
			entries[strings.ToUpper(k)] = envPair{k, v}
		}
	}
	for _, kv := range os.Environ() {
		if kv == "" {
			continue
		}
		searchFrom := 0
		if kv[0] == '=' {
			searchFrom = 1
		}
		if relIdx := strings.IndexByte(kv[searchFrom:], '='); relIdx > 0 {
			eq := searchFrom + relIdx
			setEntry(kv[:eq], kv[eq+1:])
		}
	}
	setEntry("TERM", "xterm-256color")
	setEntry("COLORTERM", "truecolor")
	setEntry("TERM_PROGRAM", "Shell")
	setEntry("WT_SESSION", newUUIDv4())
	if _, hasLang := entries["LANG"]; !hasLang {
		setEntry("LANG", "C.UTF-8")
	}
	for k, v := range extra {
		if k = strings.TrimSpace(k); k != "" && !strings.ContainsAny(k, "=\x00") && !strings.ContainsRune(v, 0) {
			setEntry(k, v)
		}
	}
	keys := make([]string, 0, len(entries))
	for upper := range entries {
		keys = append(keys, upper)
	}
	sort.Strings(keys)

	block := make([]uint16, 0, len(keys)*32+2)
	for _, upper := range keys {
		p := entries[upper]
		line := p.key + "=" + p.val
		if !strings.ContainsRune(line, 0) {
			block = append(block, utf16.Encode([]rune(line))...)
			block = append(block, 0)
		}
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	return append(block, 0), nil
}

func resolveWorkingDir(cwd string) string {
	for _, cand := range []string{strings.TrimSpace(cwd), func() string { h, _ := os.UserHomeDir(); return h }()} {
		if cand != "" {
			if info, err := os.Stat(cand); err == nil && info.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func createKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func Start(opts Options) (*Session, error) {
	if err := checkConPTYSupport(); err != nil {
		return nil, err
	}
	cmd := strings.TrimSpace(opts.Command)
	if cmd == "" {
		return nil, errors.New("未指定本地终端可执行文件")
	}
	resolvedCmd := cmd
	if !filepath.IsAbs(resolvedCmd) && !strings.ContainsAny(resolvedCmd, `\/`) {
		if found, err := exec.LookPath(resolvedCmd); err == nil {
			resolvedCmd = found
		}
	}

	var ptyInRead, ptyInWrite, ptyOutRead, ptyOutWrite, hPC, job windows.Handle
	transferred := false
	defer func() {
		for _, h := range []windows.Handle{ptyInRead, ptyOutWrite} {
			if h != 0 {
				_ = windows.CloseHandle(h)
			}
		}
		if transferred {
			return
		}
		for _, h := range []windows.Handle{ptyInWrite, ptyOutRead, job} {
			if h != 0 {
				_ = windows.CloseHandle(h)
			}
		}
		closePseudoConsole(hPC)
	}()

	if err := windows.CreatePipe(&ptyInRead, &ptyInWrite, nil, 0); err != nil {
		return nil, fmt.Errorf("创建终端输入管道失败：%w", err)
	}
	if err := windows.CreatePipe(&ptyOutRead, &ptyOutWrite, nil, readBufSize); err != nil {
		return nil, fmt.Errorf("创建终端输出管道失败：%w", err)
	}
	var err error
	if hPC, err = createPseudoConsole(opts.Cols, opts.Rows, ptyInRead, ptyOutWrite); err != nil {
		return nil, err
	}
	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, fmt.Errorf("初始化进程属性列表失败：%w", err)
	}
	defer attrList.Delete()
	if r1, _, lastErr := procUpdateProcThreadAttribute.Call(
		uintptr(unsafe.Pointer(attrList.List())), 0, windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, uintptr(hPC), unsafe.Sizeof(hPC), 0, 0,
	); r1 == 0 {
		return nil, fmt.Errorf("绑定伪终端进程属性失败：%w", lastErr)
	}

	envBlock, err := buildEnvBlock(opts.Env)
	if err != nil {
		return nil, fmt.Errorf("构建终端环境变量失败：%w", err)
	}
	argv := append([]string{resolvedCmd}, opts.Args...)
	cmdLinePtr, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return nil, fmt.Errorf("构建启动命令行失败：%w", err)
	}
	var appNamePtr, cwdPtr *uint16
	if fileExists(resolvedCmd) {
		if appNamePtr, err = windows.UTF16PtrFromString(resolvedCmd); err != nil {
			return nil, fmt.Errorf("解析终端路径失败：%w", err)
		}
	}
	if cwd := resolveWorkingDir(opts.Cwd); cwd != "" {
		if cwdPtr, err = windows.UTF16PtrFromString(cwd); err != nil {
			return nil, fmt.Errorf("解析工作目录失败：%w", err)
		}
	}
	job, _ = createKillOnCloseJob()

	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.ProcThreadAttributeList = attrList.List()

	var pi windows.ProcessInformation
	err = windows.CreateProcess(appNamePtr, cmdLinePtr, nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_SUSPENDED,
		&envBlock[0], cwdPtr, &si.StartupInfo, &pi)
	runtime.KeepAlive(envBlock)
	if err != nil {
		return nil, fmt.Errorf("启动本地终端进程失败：%w", err)
	}

	_ = windows.CloseHandle(ptyInRead)
	_ = windows.CloseHandle(ptyOutWrite)
	ptyInRead, ptyOutWrite = 0, 0

	if job != 0 && windows.AssignProcessToJobObject(job, pi.Process) != nil {
		_ = windows.CloseHandle(job)
		job = 0
	}
	if _, resumeErr := windows.ResumeThread(pi.Thread); resumeErr != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process)
		return nil, fmt.Errorf("恢复本地终端主线程失败：%w", resumeErr)
	}
	_ = windows.CloseHandle(pi.Thread)
	transferred = true

	s := &Session{
		hPC: hPC, job: job, process: pi.Process, inWrite: ptyInWrite, outRead: ptyOutRead,
		pid: pi.ProcessId, ring: termbuf.NewRing(localRingBufferLimit),
		readerDone: make(chan struct{}), done: make(chan struct{}),
		onOutput: opts.OnOutput, onExit: opts.OnExit,
	}
	go s.readLoop()
	go s.waitLoop()
	return s, nil
}

func (s *Session) PID() int {
	if s == nil {
		return 0
	}
	return int(s.pid)
}
func (s *Session) Done() <-chan struct{}             { return s.done }
func (s *Session) isInAltScreen() bool               { return s.ring != nil && s.ring.InAltScreen() }
func (s *Session) SubscribeOutput() (<-chan []byte, func()) { return s.ring.Subscribe() }
func (s *Session) RecentOutput(lines int) string {
	if s == nil || s.ring == nil {
		return ""
	}
	return s.ring.RecentOutput(lines)
}

func takeHandle(mu *sync.Mutex, h *windows.Handle) windows.Handle {
	mu.Lock()
	v := *h
	*h = 0
	mu.Unlock()
	return v
}

func (s *Session) readLoop() {
	s.outMu.Lock()
	outRead := s.outRead
	s.outMu.Unlock()
	defer func() {
		if h := takeHandle(&s.outMu, &s.outRead); h != 0 {
			_ = windows.CloseHandle(h)
		}
		close(s.readerDone)
	}()
	if outRead == 0 {
		return
	}
	buf := make([]byte, readBufSize)
	for {
		var n uint32
		err := windows.ReadFile(outRead, buf, &n, nil)
		if n > 0 {
			s.ring.Append(buf[:n])
			if s.onOutput != nil {
				s.onOutput(termbuf.CopyChunk(buf[:n]))
			}
		}
		if err != nil || n == 0 {
			return
		}
	}
}

func (s *Session) waitLoop() {
	s.mu.Lock()
	proc := s.process
	s.mu.Unlock()

	var exitCode uint32
	var waitErr error
	if proc != 0 {
		if event, err := windows.WaitForSingleObject(proc, windows.INFINITE); err != nil {
			waitErr = err
		} else if event != windows.WAIT_OBJECT_0 {
			waitErr = fmt.Errorf("等待本地终端退出异常 (状态 0x%x)", event)
		}
		if err := windows.GetExitCodeProcess(proc, &exitCode); err != nil && waitErr == nil {
			waitErr = err
		}
	}
	s.closePseudoConsole()

	timer := time.NewTimer(readerDrainLimit)
	select {
	case <-s.readerDone:
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	case <-timer.C:
		s.outMu.Lock()
		if s.outRead != 0 {
			_ = windows.CancelIoEx(s.outRead, nil)
		}
		s.outMu.Unlock()
		select {
		case <-s.readerDone:
		case <-time.After(500 * time.Millisecond):
		}
	}

	if h := takeHandle(&s.mu, &s.job); h != 0 {
		_ = windows.CloseHandle(h)
	}
	if h := takeHandle(&s.writeMu, &s.inWrite); h != 0 {
		_ = windows.CloseHandle(h)
	}
	s.mu.Lock()
	p := s.process
	s.process, s.closed = 0, true
	s.mu.Unlock()
	if p != 0 {
		_ = windows.CloseHandle(p)
	}
	close(s.done)
	s.exitOnce.Do(func() {
		if s.onExit != nil {
			s.onExit(int(exitCode), waitErr)
		}
	})
}

func (s *Session) closePseudoConsole() {
	if h := takeHandle(&s.hpcMu, &s.hPC); h != 0 {
		closePseudoConsole(h)
	}
}

func (s *Session) Write(p []byte) error {
	if s == nil {
		return errors.New("本地终端会话未连接")
	}
	if len(p) == 0 {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.inWrite == 0 {
		return errors.New("本地终端会话已关闭")
	}
	for len(p) > 0 {
		var written uint32
		if err := windows.WriteFile(s.inWrite, p, &written, nil); err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		p = p[written:]
	}
	return nil
}

func (s *Session) Resize(cols, rows int) error {
	if s == nil {
		return errors.New("本地终端会话未连接")
	}
	s.hpcMu.Lock()
	defer s.hpcMu.Unlock()
	if s.hPC == 0 {
		return nil
	}
	return resizePseudoConsole(s.hPC, cols, rows)
}

func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		job := s.job
		s.job = 0
		if job == 0 && s.process != 0 {
			_ = windows.TerminateProcess(s.process, 1)
		}
		s.mu.Unlock()
		if job != 0 {
			_ = windows.CloseHandle(job)
		}
		s.closePseudoConsole()
		if h := takeHandle(&s.writeMu, &s.inWrite); h != 0 {
			_ = windows.CloseHandle(h)
		}
	})
	return nil
}
