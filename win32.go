//go:build windows

package main

// Windows integration via direct Win32 syscalls (no cgo, cross-compiles
// from Linux): single instance, system tray, global hotkey, balloon
// notifications, close-to-tray, and user-level autostart.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procCreateMutexW        = kernel32.NewProc("CreateMutexW")
	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procRegisterHotKey      = user32.NewProc("RegisterHotKey")
	procShowWindow          = user32.NewProc("ShowWindow")
	procIsWindowVisible     = user32.NewProc("IsWindowVisible")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procFindWindowW         = user32.NewProc("FindWindowW")
	procLoadIconW           = user32.NewProc("LoadIconW")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32.NewProc("AppendMenuW")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetWindowLongPtrW   = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW     = user32.NewProc("CallWindowProcW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procShellNotifyIconW    = shell32.NewProc("Shell_NotifyIconW")
	procExtractIconExW      = shell32.NewProc("ExtractIconExW")
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmCommand       = 0x0111
	wmHotkey        = 0x0312
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmAppTray       = 0x8001

	swHide = 0
	swShow = 5

	modAlt      = 0x0001
	modControl  = 0x0002
	modNoRepeat = 0x4000
	vkSpace     = 0x20

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifWarning = 0x00000002

	menuToggleID = 1001
	menuQuitID   = 1002
)

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
}

type notifyIconData struct {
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
	uTimeoutVersion  uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

var (
	mainHWND    uintptr
	trayHWND    uintptr
	origWndProc uintptr
	quitting    bool
	hotkeyOK    bool
	nid         notifyIconData
	onQuit      func() // set by main: terminates the webview loop
	trayReady   = make(chan struct{})
	mainWndCb   uintptr // keep callback alive
	trayWndCb   uintptr
)

func utf16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func copyUTF16(dst []uint16, s string) {
	runes := []rune(s)
	if len(runes) > len(dst)-1 {
		runes = runes[:len(dst)-1]
	}
	for i, r := range runes {
		dst[i] = uint16(r)
	}
	dst[len(runes)] = 0
}

// checkSingleInstance returns true when another copy is already running
// (and brings its window to the front).
func checkSingleInstance() bool {
	_, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(utf16("Local\\ReturnStack_SingleInstance"))))
	if err != nil && err.(syscall.Errno) == 183 { // ERROR_ALREADY_EXISTS
		hwnd, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(utf16(windowTitle))))
		if hwnd != 0 {
			procShowWindow.Call(hwnd, swShow)
			procSetForegroundWindow.Call(hwnd)
		}
		return true
	}
	return false
}

func toggleMainWindow() {
	if mainHWND == 0 {
		return
	}
	visible, _, _ := procIsWindowVisible.Call(mainHWND)
	if visible != 0 {
		procShowWindow.Call(mainHWND, swHide)
	} else {
		procShowWindow.Call(mainHWND, swShow)
		procSetForegroundWindow.Call(mainHWND)
	}
}

func showMainWindow() {
	if mainHWND == 0 {
		return
	}
	procShowWindow.Call(mainHWND, swShow)
	procSetForegroundWindow.Call(mainHWND)
}

// subclassMainWindow intercepts WM_CLOSE so closing the window only hides
// it to the tray; the app keeps running (and reminders keep working).
func subclassMainWindow(hwnd uintptr) {
	mainHWND = hwnd
	mainWndCb = syscall.NewCallback(func(h uintptr, msg uint32, wParam, lParam uintptr) uintptr {
		if msg == wmClose && !quitting {
			procShowWindow.Call(h, swHide)
			return 0
		}
		ret, _, _ := procCallWindowProcW.Call(origWndProc, h, uintptr(msg), wParam, lParam)
		return ret
	})
	gwlpWndProc := ^uintptr(3) // -4
	orig, _, _ := procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, mainWndCb)
	origWndProc = orig
}

func trayWndProc(h uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmHotkey:
		toggleMainWindow()
		return 0
	case wmAppTray:
		switch uint32(lParam) {
		case wmLButtonDblClk, 0x0405: // double-click or balloon click
			if uint32(lParam) == 0x0405 {
				showMainWindow()
			} else {
				toggleMainWindow()
			}
		case wmRButtonUp:
			showTrayMenu(h)
		}
		return 0
	case wmCommand:
		switch uint32(wParam & 0xffff) {
		case menuToggleID:
			toggleMainWindow()
		case menuQuitID:
			quitApp()
		}
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(h, uintptr(msg), wParam, lParam)
	return ret
}

func showTrayMenu(h uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	procAppendMenuW.Call(menu, 0, menuToggleID, uintptr(unsafe.Pointer(utf16("顯示 / 隱藏回棧"))))
	procAppendMenuW.Call(menu, 0, menuQuitID, uintptr(unsafe.Pointer(utf16("結束 ReturnStack"))))
	var pt struct{ x, y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(h)
	// TPM_RIGHTBUTTON | TPM_BOTTOMALIGN
	procTrackPopupMenu.Call(menu, 0x0002|0x0020, uintptr(pt.x), uintptr(pt.y), 0, h, 0)
	procPostMessageW.Call(h, 0, 0, 0) // WM_NULL: dismiss menu cleanly
}

func quitApp() {
	quitting = true
	if trayHWND != 0 {
		nid.uFlags = 0
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	}
	if onQuit != nil {
		onQuit()
	}
}

// startTray runs the hidden message window (tray icon + global hotkey) on
// its own OS thread with its own message loop.
func startTray() {
	go func() {
		runtime.LockOSThread()
		hInst, _, _ := procGetModuleHandleW.Call(0)
		trayWndCb = syscall.NewCallback(trayWndProc)
		className := utf16("ReturnStackMsgWindow")
		wc := wndClassEx{
			cbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
			lpfnWndProc:   trayWndCb,
			hInstance:     hInst,
			lpszClassName: className,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		hwnd, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(utf16("ReturnStackMsg"))), 0,
			0, 0, 0, 0, 0, 0, hInst, 0)
		trayHWND = hwnd

		icon, _, _ := procLoadIconW.Call(0, 32512) // IDI_APPLICATION fallback
		if exePath != "" {
			var large, small uintptr
			n, _, _ := procExtractIconExW.Call(uintptr(unsafe.Pointer(utf16(exePath))), 0,
				uintptr(unsafe.Pointer(&large)), uintptr(unsafe.Pointer(&small)), 1)
			if n > 0 && small != 0 {
				icon = small
			}
		}
		nid = notifyIconData{
			cbSize:           uint32(unsafe.Sizeof(notifyIconData{})),
			hWnd:             hwnd,
			uID:              1,
			uFlags:           nifMessage | nifIcon | nifTip,
			uCallbackMessage: wmAppTray,
			hIcon:            icon,
		}
		copyUTF16(nid.szTip[:], "回棧 ReturnStack（Ctrl+Alt+Space）")
		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))

		r, _, _ := procRegisterHotKey.Call(hwnd, 1, modControl|modAlt|modNoRepeat, vkSpace)
		hotkeyOK = r != 0

		close(trayReady)

		var m winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	<-trayReady
}

// setTrayTip updates the tray icon tooltip (VSCode guard badge lives here;
// deliberately quiet — no balloon, no sound).
func setTrayTip(tip string) (string, error) {
	if trayHWND == 0 {
		return "", fmt.Errorf("tray not ready")
	}
	nid.uFlags = nifTip
	copyUTF16(nid.szTip[:], tip)
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
	nid.uFlags = nifMessage | nifIcon | nifTip
	return "ok", nil
}

// notify shows a Windows balloon/toast notification via the tray icon.
func notify(title, body string) (string, error) {
	if trayHWND == 0 {
		return "", fmt.Errorf("tray not ready")
	}
	nid.uFlags = nifInfo
	nid.dwInfoFlags = niifWarning
	copyUTF16(nid.szInfoTitle[:], title)
	copyUTF16(nid.szInfo[:], body)
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
	nid.uFlags = nifMessage | nifIcon | nifTip
	return "ok", nil
}

// --- Autostart (user-level Startup folder, no admin rights) ---

func autostartCmdPath() string {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		home, _ := os.UserHomeDir()
		appData = filepath.Join(home, "AppData", "Roaming")
	}
	return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "ReturnStack.cmd")
}

func autostartEnabled() bool {
	_, err := os.Stat(autostartCmdPath())
	return err == nil
}

func setAutostart(on bool) (string, error) {
	path := autostartCmdPath()
	if !on {
		_ = os.Remove(path)
		return "off", nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	content := fmt.Sprintf("@echo off\r\nstart \"\" \"%s\" --tray\r\n", exePath)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", err
	}
	return "on", nil
}
