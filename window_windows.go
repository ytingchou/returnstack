//go:build windows

package main

// Win32 foreground-window capture/restore (v0.3). When the user presses
// ⚡ 被打斷了 inside ReturnStack, the foreground window is ReturnStack
// itself, so a lightweight poller remembers the last non-ReturnStack
// foreground window; capture returns that. Restore tries the recorded
// hwnd first, then falls back to matching title/process among visible
// windows, and reports failure honestly instead of pretending.

import (
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procIsWindow                 = user32.NewProc("IsWindow")
	procIsWindowVisibleW         = user32.NewProc("IsWindowVisible")
	procIsIconic                 = user32.NewProc("IsIconic")
	procEnumWindows              = user32.NewProc("EnumWindows")
	procAttachThreadInput        = user32.NewProc("AttachThreadInput")
	procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	procGetCurrentThreadId       = kernel32.NewProc("GetCurrentThreadId")
	procGetCurrentProcessId      = kernel32.NewProc("GetCurrentProcessId")
	procOpenProcess              = kernel32.NewProc("OpenProcess")
	procCloseHandle              = kernel32.NewProc("CloseHandle")
	procQueryFullProcessImage    = kernel32.NewProc("QueryFullProcessImageNameW")
)

const (
	swRestore           = 9
	processQueryLimited = 0x1000
)

var (
	lastExternalMu sync.Mutex
	lastExternal   windowInfo
	pollerOnce     sync.Once
	enumCb         uintptr // keep callback alive
)

func ownPID() uint32 {
	pid, _, _ := procGetCurrentProcessId.Call()
	return uint32(pid)
}

func getWindowTitleText(hwnd uintptr) string {
	buf := make([]uint16, 512)
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func windowPID(hwnd uintptr) uint32 {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func processName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, _, _ := procOpenProcess.Call(processQueryLimited, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer procCloseHandle.Call(h)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	r, _, _ := procQueryFullProcessImage.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return ""
	}
	return filepath.Base(syscall.UTF16ToString(buf[:size]))
}

func describeWindow(hwnd uintptr) (windowInfo, bool) {
	if hwnd == 0 {
		return windowInfo{}, false
	}
	pid := windowPID(hwnd)
	if pid == ownPID() {
		return windowInfo{}, false
	}
	title := strings.TrimSpace(getWindowTitleText(hwnd))
	proc := processName(pid)
	if title == "" && proc == "" {
		return windowInfo{}, false
	}
	return windowInfo{
		HWND: hwnd, Title: title, Process: proc,
		CapturedAt: time.Now().UnixMilli(), Found: true,
	}, true
}

// startForegroundPoller remembers the last foreground window that is not
// ReturnStack itself, checked once a second (cheap: two syscalls).
func startForegroundPoller() {
	pollerOnce.Do(func() {
		go func() {
			for {
				hwnd, _, _ := procGetForegroundWindow.Call()
				if info, ok := describeWindow(hwnd); ok {
					lastExternalMu.Lock()
					lastExternal = info
					lastExternalMu.Unlock()
				}
				time.Sleep(time.Second)
			}
		}()
	})
}

// captureForegroundWindow is the rsCaptureWindow bridge: current foreground
// if it is another app, otherwise the last external window seen.
func captureForegroundWindow() (string, error) {
	startForegroundPoller()
	hwnd, _, _ := procGetForegroundWindow.Call()
	if info, ok := describeWindow(hwnd); ok {
		return info.marshal()
	}
	lastExternalMu.Lock()
	info := lastExternal
	lastExternalMu.Unlock()
	if info.Found {
		info.CapturedAt = time.Now().UnixMilli()
		return info.marshal()
	}
	return windowInfo{Found: false}.marshal()
}

func tryForeground(hwnd uintptr) bool {
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	}
	procShowWindow.Call(hwnd, swShow)
	if r, _, _ := procSetForegroundWindow.Call(hwnd); r != 0 {
		return true
	}
	// Windows foreground lock: attach to the current foreground thread's
	// input queue, which grants SetForegroundWindow permission.
	fg, _, _ := procGetForegroundWindow.Call()
	if fg != 0 && fg != hwnd {
		fgThread, _, _ := procGetWindowThreadProcessId.Call(fg, 0)
		myThread, _, _ := procGetCurrentThreadId.Call()
		if fgThread != 0 && fgThread != myThread {
			procAttachThreadInput.Call(myThread, fgThread, 1)
			procBringWindowToTop.Call(hwnd)
			r, _, _ := procSetForegroundWindow.Call(hwnd)
			procAttachThreadInput.Call(myThread, fgThread, 0)
			if r != 0 {
				return true
			}
		}
	}
	// Last resort: minimize+restore sometimes breaks the lock. Only do it
	// when the window is not already minimized, and verify afterwards.
	procShowWindow.Call(hwnd, 6) // SW_MINIMIZE
	procShowWindow.Call(hwnd, swRestore)
	procSetForegroundWindow.Call(hwnd)
	now, _, _ := procGetForegroundWindow.Call()
	return now == hwnd
}

// restoreWindow is the rsRestoreWindow bridge. Input: windowInfo JSON.
func restoreWindow(jsonStr string) (string, error) {
	want, err := parseWindowInfo(jsonStr)
	if err != nil || !want.Found {
		return marshalRestore(windowRestoreResult{OK: false, Reason: "沒有記錄到原視窗"})
	}
	// 1) Recorded hwnd still alive and still the same app?
	if want.HWND != 0 {
		if alive, _, _ := procIsWindow.Call(want.HWND); alive != 0 {
			if pid := windowPID(want.HWND); pid != ownPID() &&
				(want.Process == "" || strings.EqualFold(processName(pid), want.Process)) {
				if tryForeground(want.HWND) {
					return marshalRestore(windowRestoreResult{
						OK: true, MatchedTitle: getWindowTitleText(want.HWND), Process: want.Process})
				}
				return marshalRestore(windowRestoreResult{
					OK: false, Process: want.Process,
					Reason: "Windows 擋下了切換前景，請手動切換到「" + windowLabel(want) + "」"})
			}
		}
	}
	// 2) hwnd gone: find the best title/process match among visible windows.
	var bestHWND uintptr
	bestScore := 0
	var bestTitle string
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		if vis, _, _ := procIsWindowVisibleW.Call(hwnd); vis == 0 {
			return 1
		}
		pid := windowPID(hwnd)
		if pid == ownPID() {
			return 1
		}
		title := strings.TrimSpace(getWindowTitleText(hwnd))
		if title == "" {
			return 1
		}
		score := scoreWindowMatch(want, title, processName(pid))
		if score > bestScore {
			bestScore, bestHWND, bestTitle = score, hwnd, title
		}
		return 1
	})
	enumCb = cb
	procEnumWindows.Call(cb, 0)
	// Require at least same process + some title affinity, or an exact
	// title match, so we never yank the user to a random window.
	if bestHWND == 0 || bestScore < 60 {
		return marshalRestore(windowRestoreResult{
			OK: false, Process: want.Process,
			Reason: "找不到原來的視窗（可能已關閉），請手動切換到「" + windowLabel(want) + "」"})
	}
	if tryForeground(bestHWND) {
		return marshalRestore(windowRestoreResult{OK: true, MatchedTitle: bestTitle, Process: want.Process})
	}
	return marshalRestore(windowRestoreResult{
		OK: false, Process: want.Process,
		Reason: "找到「" + bestTitle + "」但 Windows 擋下了切換前景，請手動切換"})
}

func marshalRestore(r windowRestoreResult) (string, error) {
	return r.marshal()
}
