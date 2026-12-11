package main

import (
	goruntime "runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wsOverlappedWindow = 0x00CF0000
	gwHwndPrev         = 3
)

func TestFindOwnMainWindowAndRaiseToFront(t *testing.T) {
	goruntime.LockOSThread()
	defer goruntime.UnlockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, err := windows.UTF16PtrFromString("ShellTrayRaiseTestClass")
	if err != nil {
		t.Fatal(err)
	}
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   procDefWindowProcW.Addr(),
		hInstance:     hInst,
		lpszClassName: className,
	}
	atom, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		t.Fatal("RegisterClassExW failed")
	}
	defer procUnregisterClassW.Call(uintptr(unsafe.Pointer(className)), hInst)

	createWin := func(title string, style, exStyle uintptr) uintptr {
		tPtr, _ := windows.UTF16PtrFromString(title)
		h, _, _ := procCreateWindowExW.Call(
			exStyle,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(tPtr)),
			style,
			100, 100, 320, 200,
			0, 0, hInst, 0,
		)
		if h == 0 {
			t.Fatalf("CreateWindowExW(%q) failed", title)
		}
		return h
	}

	trayHelper := createWin("Shell", 0, 0)
	defer procDestroyWindow.Call(trayHelper)

	occluder := createWin("OccluderWindow", wsOverlappedWindow, 0)
	defer procDestroyWindow.Call(occluder)

	mainWin := createWin("Shell", wsOverlappedWindow, 0)
	defer procDestroyWindow.Call(mainWin)

	// Show occluder on top while mainWin stays hidden (simulating minimized-to-tray).
	_, _, _ = procShowWindow.Call(occluder, swShow)
	_, _, _ = procSetForegroundWindow.Call(occluder)

	found := findOwnMainWindow(trayHelper, "Shell")
	if found != mainWin {
		t.Fatalf("findOwnMainWindow(trayHelper) = 0x%x, want mainWin 0x%x (trayHelper=0x%x)", found, mainWin, trayHelper)
	}
	if isWindowVisible(mainWin) {
		t.Fatal("expected mainWin hidden before restore")
	}

	raiseWindowToFront(mainWin)

	if !isWindowVisible(mainWin) {
		t.Fatal("expected mainWin visible after raiseWindowToFront")
	}
	exStyle, _, _ := procGetWindowLongPtrW.Call(mainWin, gwlExStyle)
	if exStyle&wsExTopMost != 0 {
		t.Fatal("expected mainWin not to stay permanently WS_EX_TOPMOST after raiseWindowToFront")
	}

	// Verify mainWin is strictly above occluder in Z-order (walking upward from occluder hits mainWin).
	aboveOccluder := false
	for cur, _, _ := procGetWindow.Call(occluder, gwHwndPrev); cur != 0; cur, _, _ = procGetWindow.Call(cur, gwHwndPrev) {
		if cur == mainWin {
			aboveOccluder = true
			break
		}
	}
	if !aboveOccluder {
		t.Fatal("expected mainWin to be raised above occluder window in Z-order")
	}

	// Hide mainWin again and raise it from a separate OS thread (mirroring tray click -> goroutine -> Wails UI thread).
	_, _, _ = procShowWindow.Call(mainWin, 0) // SW_HIDE
	_, _, _ = procSetForegroundWindow.Call(occluder)
	done := make(chan struct{})
	go func() {
		defer close(done)
		goruntime.LockOSThread()
		defer goruntime.UnlockOSThread()
		raiseWindowToFront(mainWin)
	}()
	// Pump messages briefly on the window-owner thread while the worker thread raises mainWin.
	deadline := time.Now().Add(2 * time.Second)
	for {
		select {
		case <-done:
			goto checkedCrossThread
		default:
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for cross-thread raiseWindowToFront")
			}
			var m winMsg
			if r, _, _ := modUser32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
				_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			} else {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
checkedCrossThread:
	if !isWindowVisible(mainWin) {
		t.Fatal("expected mainWin visible after cross-thread raiseWindowToFront")
	}
	aboveCross := false
	for cur, _, _ := procGetWindow.Call(occluder, gwHwndPrev); cur != 0; cur, _, _ = procGetWindow.Call(cur, gwHwndPrev) {
		if cur == mainWin {
			aboveCross = true
			break
		}
	}
	if !aboveCross {
		t.Fatal("expected mainWin raised above occluder after cross-thread raiseWindowToFront")
	}
}

func TestTrayRestoreDebounce(t *testing.T) {
	tr := &systemTray{}
	if !tr.shouldTriggerRestore() {
		t.Fatal("first tray click should trigger restore")
	}
	if tr.shouldTriggerRestore() {
		t.Fatal("immediate duplicate click/dblclick within debounce window should be suppressed")
	}
	tr.lastRestoreAt = time.Now().Add(-250 * time.Millisecond)
	if !tr.shouldTriggerRestore() {
		t.Fatal("click after debounce window should trigger restore")
	}
}

func TestTrayCallbacksReusedWithoutLeak(t *testing.T) {
	cb1 := getEnumMainWinCallback()
	cb2 := getEnumMainWinCallback()
	if cb1 == 0 || cb1 != cb2 {
		t.Fatalf("expected stable reused EnumWindows callback pointer, got 0x%x vs 0x%x", cb1, cb2)
	}
	w1 := getTrayWndProcCallback()
	w2 := getTrayWndProcCallback()
	if w1 == 0 || w1 != w2 {
		t.Fatalf("expected stable reused trayWndProc callback pointer, got 0x%x vs 0x%x", w1, w2)
	}
	// Calling findOwnMainWindow many times must reuse the single callback slot without exhausting Go's table.
	for i := 0; i < 64; i++ {
		_ = findOwnMainWindow(0, "NonExistentWindowTitleForLeakCheck")
	}
}
