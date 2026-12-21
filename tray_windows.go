package main

import (
	"os"
	goruntime "runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW         = modUser32.NewProc("RegisterClassExW")
	procUnregisterClassW         = modUser32.NewProc("UnregisterClassW")
	procCreateWindowExW          = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow            = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW           = modUser32.NewProc("DefWindowProcW")
	procGetMessageW              = modUser32.NewProc("GetMessageW")
	procTranslateMessage         = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW         = modUser32.NewProc("DispatchMessageW")
	procSendMessageW             = modUser32.NewProc("SendMessageW")
	procPostMessageW             = modUser32.NewProc("PostMessageW")
	procPostQuitMessage          = modUser32.NewProc("PostQuitMessage")
	procLoadImageW               = modUser32.NewProc("LoadImageW")
	procLoadIconW                = modUser32.NewProc("LoadIconW")
	procDestroyIcon              = modUser32.NewProc("DestroyIcon")
	procGetSystemMetrics         = modUser32.NewProc("GetSystemMetrics")
	procCreatePopupMenu          = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW              = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenuEx         = modUser32.NewProc("TrackPopupMenuEx")
	procDestroyMenu              = modUser32.NewProc("DestroyMenu")
	procGetCursorPos             = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow      = modUser32.NewProc("SetForegroundWindow")
	procGetForegroundWindow      = modUser32.NewProc("GetForegroundWindow")
	procBringWindowToTop         = modUser32.NewProc("BringWindowToTop")
	procSetActiveWindow          = modUser32.NewProc("SetActiveWindow")
	procShowWindow               = modUser32.NewProc("ShowWindow")
	procSetWindowPos             = modUser32.NewProc("SetWindowPos")
	procIsIconic                 = modUser32.NewProc("IsIconic")
	procIsWindow                 = modUser32.NewProc("IsWindow")
	procIsWindowVisible          = modUser32.NewProc("IsWindowVisible")
	procEnumWindows              = modUser32.NewProc("EnumWindows")
	procGetWindowThreadProcessId = modUser32.NewProc("GetWindowThreadProcessId")
	procGetWindowTextW           = modUser32.NewProc("GetWindowTextW")
	procGetWindow                = modUser32.NewProc("GetWindow")
	procGetWindowLongPtrW        = modUser32.NewProc("GetWindowLongPtrW")
	procAllowSetForegroundWindow = modUser32.NewProc("AllowSetForegroundWindow")
	procAttachThreadInput        = modUser32.NewProc("AttachThreadInput")
	procRegisterWindowMessageW   = modUser32.NewProc("RegisterWindowMessageW")
	procShellNotifyIconW         = modShell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW         = modKernel32.NewProc("GetModuleHandleW")
)

const (
	swShow        = 5
	swRestore     = 9
	gwOwner       = 4
	gwlStyle      = ^uintptr(15)
	gwlExStyle    = ^uintptr(19)
	wsChild       = 0x40000000
	wsExToolWin   = 0x00000080
	wsExTopMost   = 0x00000008
	hwndTopMost   = ^uintptr(0)
	hwndNoTopMost = ^uintptr(1)
	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpShowWindow = 0x0040
	asfwAny       = ^uintptr(0)

	wmNull          = 0x0000
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmContextMenu   = 0x007B
	wmSetIcon       = 0x0080
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmApp           = 0x8000
	wmTrayIcon      = wmApp + 1

	iconSmall = 0
	iconBig   = 1

	nimAdd    = 0x00000000
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	imageIcon      = 1
	lrDefaultColor = 0x00000000
	lrShared       = 0x00008000
	smCxIcon       = 11
	smCyIcon       = 12
	smCxSmIcon     = 49
	smCySmIcon     = 50
	idiApplication = 32512

	mfString    = 0x00000000
	mfSeparator = 0x00000800
	mfGrayed    = 0x00000001
	mfDisabled  = 0x00000002

	tpmLeftAlign   = 0x0000
	tpmBottomAlign = 0x0020
	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100

	trayCmdDisconnectAll = 1003
	trayCmdQuit          = 1099
)

type wndClassExW struct {
	cbSize, style                       uint32
	lpfnWndProc                         uintptr
	cbClsExtra, cbWndExtra              int32
	hInstance, hIcon, hCursor, hbrBrush uintptr
	lpszMenuName, lpszClassName         *uint16
	hIconSm                             uintptr
}

type winPoint struct{ X, Y int32 }

type winMsg struct {
	HWnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	Pt             winPoint
}

// notifyIconDataW matches the exact Win64 NOTIFYICONDATAW (V4) layout (976 bytes on amd64).
type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

type systemTray struct {
	app           *App
	hwnd          uintptr
	hIcon         uintptr
	ownsIcon      bool
	taskbarMsg    uint32
	mu            sync.Mutex
	stopped       bool
	stopOnce      sync.Once
	done          chan struct{}
	lastRestoreAt time.Time
}

func (t *systemTray) windowHandle() uintptr {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.hwnd
}

func (t *systemTray) shouldTriggerRestore() bool {
	if t == nil {
		return false
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if now.Sub(t.lastRestoreAt) < 180*time.Millisecond {
		return false
	}
	t.lastRestoreAt = now
	return true
}

var (
	activeTrayMu    sync.RWMutex
	activeTray      *systemTray
	trayWndProcOnce sync.Once
	trayWndProcPtr  uintptr
)

func getTrayWndProcCallback() uintptr {
	trayWndProcOnce.Do(func() { trayWndProcPtr = syscall.NewCallback(trayWndProc) })
	return trayWndProcPtr
}

func startSystemTray(app *App) *systemTray {
	t := &systemTray{app: app, done: make(chan struct{})}
	activeTrayMu.Lock()
	activeTray = t
	activeTrayMu.Unlock()
	go t.runLoop()
	return t
}

func (t *systemTray) Stop() {
	if t == nil {
		return
	}
	t.stopOnce.Do(func() {
		t.mu.Lock()
		t.stopped = true
		hwnd := t.hwnd
		t.mu.Unlock()
		if hwnd != 0 {
			_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
		}
		<-t.done
		activeTrayMu.Lock()
		if activeTray == t {
			activeTray = nil
		}
		activeTrayMu.Unlock()
	})
}

func (t *systemTray) runLoop() {
	defer close(t.done)
	goruntime.LockOSThread()
	defer goruntime.UnlockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	tbName, _ := windows.UTF16PtrFromString("TaskbarCreated")
	msgID, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbName)))
	t.taskbarMsg = uint32(msgID)

	className, _ := windows.UTF16PtrFromString("ShellNativeTrayWindow")
	wc := wndClassExW{
		cbSize: uint32(unsafe.Sizeof(wndClassExW{})), lpfnWndProc: getTrayWndProcCallback(),
		hInstance: hInst, lpszClassName: className,
	}
	if atom, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return
	}
	defer procUnregisterClassW.Call(uintptr(unsafe.Pointer(className)), hInst)

	winTitle, _ := windows.UTF16PtrFromString("ShellTray")
	hwnd, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(winTitle)), 0, 0, 0, 0, 0, 0, 0, hInst, 0)
	if hwnd == 0 {
		return
	}
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		_, _, _ = procDestroyWindow.Call(hwnd)
		return
	}
	t.hwnd = hwnd
	t.mu.Unlock()

	t.hIcon, t.ownsIcon = loadTrayIcon(hInst)
	defer func() {
		if t.ownsIcon && t.hIcon != 0 {
			_, _, _ = procDestroyIcon.Call(t.hIcon)
		}
	}()
	t.addIcon("Shell")
	defer t.deleteIcon()

	var m winMsg
	for {
		if ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func sysMetric(index, fallback uintptr) uintptr {
	if v, _, _ := procGetSystemMetrics.Call(index); v != 0 {
		return v
	}
	return fallback
}

func winBool(proc *windows.LazyProc, hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	r, _, _ := proc.Call(hwnd)
	return r != 0
}

func loadTrayIcon(hInst uintptr) (uintptr, bool) {
	if h, _, _ := procLoadImageW.Call(hInst, 1, imageIcon, sysMetric(smCxSmIcon, 16), sysMetric(smCySmIcon, 16), lrDefaultColor); h != 0 {
		return h, true
	}
	fallback, _, _ := procLoadIconW.Call(0, idiApplication)
	return fallback, false
}

func applyMainWindowIcons(hwnd uintptr) {
	if !isWindowValid(hwnd) {
		return
	}
	hInst, _, _ := procGetModuleHandleW.Call(0)
	if hInst == 0 {
		return
	}
	if hSm, _, _ := procLoadImageW.Call(hInst, 1, imageIcon, sysMetric(smCxSmIcon, 16), sysMetric(smCySmIcon, 16), lrDefaultColor|lrShared); hSm != 0 {
		_, _, _ = procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, hSm)
	}
	if hBig, _, _ := procLoadImageW.Call(hInst, 1, imageIcon, sysMetric(smCxIcon, 32), sysMetric(smCyIcon, 32), lrDefaultColor|lrShared); hBig != 0 {
		_, _, _ = procSendMessageW.Call(hwnd, wmSetIcon, iconBig, hBig)
	}
}

func ensureMainWindowIcons(excludeHWND uintptr) {
	for range 20 {
		if hwnd := findOwnMainWindow(excludeHWND, "Shell"); hwnd != 0 {
			applyMainWindowIcons(hwnd)
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func (t *systemTray) notifyIcon(action uintptr, tip string) {
	if t.hwnd == 0 {
		return
	}
	nid := notifyIconDataW{cbSize: uint32(unsafe.Sizeof(notifyIconDataW{})), hWnd: t.hwnd, uID: 1}
	if action == nimAdd {
		nid.uFlags, nid.uCallbackMessage, nid.hIcon = nifMessage|nifIcon|nifTip, wmTrayIcon, t.hIcon
		copyUTF16(nid.szTip[:], tip)
	}
	_, _, _ = procShellNotifyIconW.Call(action, uintptr(unsafe.Pointer(&nid)))
}

func (t *systemTray) addIcon(tip string) { t.notifyIcon(nimAdd, tip) }
func (t *systemTray) deleteIcon()        { t.notifyIcon(nimDelete, "") }

func copyUTF16(dst []uint16, s string) {
	u, err := windows.UTF16FromString(s)
	if err != nil || len(dst) == 0 {
		return
	}
	n := min(len(u), len(dst))
	if n == len(dst) && len(u) > len(dst) {
		u[n-1] = 0
	}
	copy(dst[:n], u[:n])
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	activeTrayMu.RLock()
	t := activeTray
	activeTrayMu.RUnlock()

	if t != nil && t.taskbarMsg != 0 && msg == t.taskbarMsg {
		t.addIcon("Shell")
		return 0
	}
	switch msg {
	case wmTrayIcon:
		switch uint32(lParam & 0xFFFF) {
		case wmLButtonUp, wmLButtonDblClk:
			if t != nil && t.shouldTriggerRestore() {
				_, _, _ = procAllowSetForegroundWindow.Call(asfwAny)
				go t.app.showMainWindow()
			}
		case wmRButtonUp, wmContextMenu:
			if t != nil {
				t.showContextMenu()
			}
		}
		return 0
	case wmClose:
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func appendMenuText(hMenu, flags, id uintptr, text string) {
	ptr, _ := windows.UTF16PtrFromString(text)
	_, _, _ = procAppendMenuW.Call(hMenu, flags, id, uintptr(unsafe.Pointer(ptr)))
}

func (t *systemTray) showContextMenu() {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	discFlags := uintptr(mfString)
	if t.app.activeSessionCount() == 0 {
		discFlags |= mfGrayed | mfDisabled
	}
	appendMenuText(hMenu, discFlags, trayCmdDisconnectAll, "断开全部会话")
	_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	appendMenuText(hMenu, mfString, trayCmdQuit, "退出 Shell")

	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(t.hwnd)
	cmd, _, _ := procTrackPopupMenuEx.Call(hMenu, tpmLeftAlign|tpmBottomAlign|tpmRightButton|tpmReturnCmd, uintptr(pt.X), uintptr(pt.Y), t.hwnd, 0)
	_, _, _ = procPostMessageW.Call(t.hwnd, wmNull, 0, 0)
	if cmd != 0 {
		go t.handleCommand(int(cmd))
	}
}

func (t *systemTray) handleCommand(cmd int) {
	switch cmd {
	case trayCmdDisconnectAll:
		t.app.disconnectAllSessions()
	case trayCmdQuit:
		t.app.quitApp()
	}
}

func isWindowValid(hwnd uintptr) bool   { return winBool(procIsWindow, hwnd) }
func isWindowVisible(hwnd uintptr) bool { return winBool(procIsWindowVisible, hwnd) }
func isWindowIconic(hwnd uintptr) bool  { return winBool(procIsIconic, hwnd) }

func windowText(hwnd uintptr) string {
	var buf [128]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

var (
	enumMainWinOnce sync.Once
	enumMainWinCB   uintptr
	enumMainWinMu   sync.Mutex
	enumMainWinReq  struct {
		selfPID                   uint32
		excludeHWND               uintptr
		preferredTitle            string
		exactMatch, fallbackMatch uintptr
	}
)

func getEnumMainWinCallback() uintptr {
	enumMainWinOnce.Do(func() {
		enumMainWinCB = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
			if hwnd == 0 || hwnd == enumMainWinReq.excludeHWND {
				return 1
			}
			var pid uint32
			_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
			if pid != enumMainWinReq.selfPID {
				return 1
			}
			if owner, _, _ := procGetWindow.Call(hwnd, gwOwner); owner != 0 {
				return 1
			}
			if style, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlStyle); style&wsChild != 0 {
				return 1
			}
			if exStyle, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle); exStyle&wsExToolWin != 0 {
				return 1
			}
			title := windowText(hwnd)
			if enumMainWinReq.preferredTitle != "" && title == enumMainWinReq.preferredTitle {
				enumMainWinReq.exactMatch = hwnd
				return 0
			}
			if enumMainWinReq.fallbackMatch == 0 && title != "" {
				enumMainWinReq.fallbackMatch = hwnd
			}
			return 1
		})
	})
	return enumMainWinCB
}

func findOwnMainWindow(excludeHWND uintptr, preferredTitle string) uintptr {
	cb := getEnumMainWinCallback()
	enumMainWinMu.Lock()
	defer enumMainWinMu.Unlock()
	enumMainWinReq.selfPID = uint32(os.Getpid())
	enumMainWinReq.excludeHWND = excludeHWND
	enumMainWinReq.preferredTitle = preferredTitle
	enumMainWinReq.exactMatch, enumMainWinReq.fallbackMatch = 0, 0
	_, _, _ = procEnumWindows.Call(cb, 0)
	exact, fallback := enumMainWinReq.exactMatch, enumMainWinReq.fallbackMatch
	enumMainWinReq.preferredTitle = ""
	if exact != 0 {
		return exact
	}
	return fallback
}

func raiseWindowToFront(hwnd uintptr) bool {
	if !isWindowValid(hwnd) {
		return false
	}
	if isWindowIconic(hwnd) {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	} else if !isWindowVisible(hwnd) {
		_, _, _ = procShowWindow.Call(hwnd, swShow)
	}
	_, _, _ = procAllowSetForegroundWindow.Call(asfwAny)

	fg, _, _ := procGetForegroundWindow.Call()
	curTid := uintptr(windows.GetCurrentThreadId())
	var fgTid uintptr
	if fg != 0 {
		fgTid, _, _ = procGetWindowThreadProcessId.Call(fg, 0)
	}
	targetTid, _, _ := procGetWindowThreadProcessId.Call(hwnd, 0)
	if fgTid != 0 && fgTid != curTid {
		if r, _, _ := procAttachThreadInput.Call(curTid, fgTid, 1); r != 0 {
			defer procAttachThreadInput.Call(curTid, fgTid, 0)
		}
	}
	if targetTid != 0 && targetTid != curTid && targetTid != fgTid {
		if r, _, _ := procAttachThreadInput.Call(curTid, targetTid, 1); r != 0 {
			defer procAttachThreadInput.Call(curTid, targetTid, 0)
		}
	}
	if exStyle, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle); exStyle&wsExTopMost == 0 {
		_, _, _ = procSetWindowPos.Call(hwnd, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
		_, _, _ = procSetWindowPos.Call(hwnd, hwndNoTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
	}
	_, _, _ = procBringWindowToTop.Call(hwnd)
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	_, _, _ = procSetActiveWindow.Call(hwnd)
	afterFg, _, _ := procGetForegroundWindow.Call()
	return afterFg == hwnd
}

var focusRetryActive atomic.Bool

func focusShellWindow(excludeHWND uintptr) {
	goruntime.LockOSThread()
	defer goruntime.UnlockOSThread()

	hwnd := findOwnMainWindow(excludeHWND, "Shell")
	if hwnd == 0 {
		return
	}
	if isWindowVisible(hwnd) && !isWindowIconic(hwnd) {
		if fg, _, _ := procGetForegroundWindow.Call(); fg == hwnd {
			return
		}
	} else {
		deadline := time.Now().Add(180 * time.Millisecond)
		for !isWindowVisible(hwnd) && time.Now().Before(deadline) {
			time.Sleep(15 * time.Millisecond)
		}
	}
	raiseWindowToFront(hwnd)

	if focusRetryActive.CompareAndSwap(false, true) {
		go func(target uintptr) {
			defer focusRetryActive.Store(false)
			goruntime.LockOSThread()
			defer goruntime.UnlockOSThread()
			for _, delay := range []time.Duration{70 * time.Millisecond, 110 * time.Millisecond} {
				time.Sleep(delay)
				if !isWindowValid(target) || !isWindowVisible(target) || isWindowIconic(target) {
					return
				}
				if fg, _, _ := procGetForegroundWindow.Call(); fg == target {
					return
				}
				raiseWindowToFront(target)
			}
		}(hwnd)
	}
}
