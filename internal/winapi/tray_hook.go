//go:build windows && amd64

package winapi

import (
	"sync"
	"syscall"
	"unsafe"
)

const (
	wmNCDestroy      = 0x0082
	wmMButtonUp      = 0x0208
	wmMyGoAppTray    = 0x8000 + 3 // mygo internal/windows/win32.go: wmAppTray = wmApp + 3
	traySubclassID   = 0x564D4D43 // "VMMC"
	myGoAppClassName = "MyGoApp"
)

var (
	modComctl32              = syscall.NewLazyDLL("comctl32.dll")
	procSetWindowSubclass    = modComctl32.NewProc("SetWindowSubclass")
	procRemoveWindowSubclass = modComctl32.NewProc("RemoveWindowSubclass")
	procDefSubclassProc      = modComctl32.NewProc("DefSubclassProc")

	procEnumThreadWindows = modUser32.NewProc("EnumThreadWindows")
)

var (
	trayHookMu       sync.Mutex
	trayHookOnce     sync.Once
	trayHookCbPtr    uintptr
	trayHookHandlers = make(map[uintptr]func())
)

func traySubclassProc(hwnd, msg, wParam, lParam, uIdSubclass, dwRefData uintptr) uintptr {
	if msg == wmNCDestroy {
		trayHookMu.Lock()
		delete(trayHookHandlers, hwnd)
		trayHookMu.Unlock()
		procRemoveWindowSubclass.Call(hwnd, trayHookCbPtr, uIdSubclass)
	} else if msg == wmMyGoAppTray && uint32(lParam&0xFFFF) == wmMButtonUp {
		trayHookMu.Lock()
		fn := trayHookHandlers[hwnd]
		trayHookMu.Unlock()
		if fn != nil {
			fn()
		}
	}
	r, _, _ := procDefSubclassProc.Call(hwnd, msg, wParam, lParam)
	return r
}

func findCurrentThreadWindowByClass(targetClass string) uintptr {
	tid, _, _ := procGetCurrentThreadId.Call()
	if tid == 0 {
		return 0
	}
	var found uintptr
	enumCb := syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var buf [64]uint16
		n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 && syscall.UTF16ToString(buf[:n]) == targetClass {
			found = hwnd
			return 0 // stop enumeration
		}
		return 1
	})
	procEnumThreadWindows.Call(tid, enumCb, 0)
	return found
}

// InstallTrayMiddleClickHook attaches a comctl32 window subclass to the current UI thread's
// MyGo hidden application window ("MyGoApp") so WM_MBUTTONUP notifications from Shell_NotifyIconW
// trigger onMiddleClick. Must be called on the UI thread (e.g. inside mygo.App.WhenReady).
func InstallTrayMiddleClickHook(onMiddleClick func()) (uninstall func(), ok bool) {
	hwnd := findCurrentThreadWindowByClass(myGoAppClassName)
	if hwnd == 0 {
		return func() {}, false
	}
	return InstallWindowTrayMiddleClickHook(hwnd, onMiddleClick)
}

// InstallWindowTrayMiddleClickHook attaches the WM_MBUTTONUP tray message subclass to a specific
// window owned by the calling thread. Returned uninstall is idempotent and must be called on the
// owning UI thread (or automatically detached on WM_NCDESTROY).
func InstallWindowTrayMiddleClickHook(hwnd uintptr, onMiddleClick func()) (uninstall func(), ok bool) {
	if hwnd == 0 || onMiddleClick == nil {
		return func() {}, false
	}
	if err := procSetWindowSubclass.Find(); err != nil {
		return func() {}, false
	}
	if err := procDefSubclassProc.Find(); err != nil {
		return func() {}, false
	}
	trayHookOnce.Do(func() {
		trayHookCbPtr = syscall.NewCallback(traySubclassProc)
	})

	trayHookMu.Lock()
	trayHookHandlers[hwnd] = onMiddleClick
	trayHookMu.Unlock()

	r, _, _ := procSetWindowSubclass.Call(hwnd, trayHookCbPtr, traySubclassID, 0)
	if r == 0 {
		trayHookMu.Lock()
		delete(trayHookHandlers, hwnd)
		trayHookMu.Unlock()
		return func() {}, false
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			trayHookMu.Lock()
			_, active := trayHookHandlers[hwnd]
			delete(trayHookHandlers, hwnd)
			trayHookMu.Unlock()
			if active {
				procRemoveWindowSubclass.Call(hwnd, trayHookCbPtr, traySubclassID)
			}
		})
	}, true
}
