//go:build windows && amd64

package winapi

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	coInitApartmentThreaded uintptr = 0x2
	coInitDisableOle1DDE    uintptr = 0x4
	clsctxLocalServer       uintptr = 0x4

	swcDesktop       uintptr = 0x8
	swfoNeedDispatch uintptr = 0x1
	svgioBackground  uintptr = 0x0

	vtI4   uint16 = 3
	vtBSTR uint16 = 8
)

var (
	clsidShellWindows       = GUID{0x9BA05972, 0xF6A8, 0x11CF, [8]byte{0xA4, 0x42, 0x00, 0xA0, 0xC9, 0x0A, 0x8F, 0x39}}
	iidIShellWindows        = GUID{0x85CB6900, 0x4D95, 0x11CF, [8]byte{0x96, 0x0C, 0x00, 0x80, 0xC7, 0xF4, 0xEE, 0x85}}
	iidIServiceProvider     = GUID{0x6D5140C1, 0x7436, 0x11CE, [8]byte{0x80, 0x34, 0x00, 0xAA, 0x00, 0x60, 0x09, 0xFA}}
	sidSTopLevelBrowser     = GUID{0x4C96BE40, 0x915C, 0x11CF, [8]byte{0x99, 0xD3, 0x00, 0xAA, 0x00, 0x4A, 0xE8, 0x37}}
	iidIShellBrowser        = GUID{0x000214E2, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDispatch            = GUID{0x00020400, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellFolderViewDual = GUID{0xE7A1AF80, 0x4D96, 0x11CF, [8]byte{0x96, 0x0C, 0x00, 0x80, 0xC7, 0xF4, 0xEE, 0x85}}
	iidIShellDispatch2      = GUID{0xA4C6892C, 0x3BA9, 0x11D2, [8]byte{0x9D, 0xEA, 0x00, 0xC0, 0x4F, 0xB1, 0x61, 0x62}}
)

func systemExecutablePath(name string) string {
	if root := strings.TrimSpace(os.Getenv("SystemRoot")); root != "" {
		return filepath.Join(root, name)
	}
	return name
}

func system32ExecutablePath(name string) string {
	if root := strings.TrimSpace(os.Getenv("SystemRoot")); root != "" {
		return filepath.Join(root, "System32", name)
	}
	return name
}

func quoteWinPathArg(path string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(path), `"`, "")
	if clean == "" {
		return ""
	}
	// Avoid trailing \" escaping the closing quote for drive roots such as C:\.
	if strings.HasSuffix(clean, `\`) {
		return clean
	}
	return `"` + clean + `"`
}

func isPlainTextFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".log", ".txt", ".json", ".md", ".ini", ".cfg":
		return true
	default:
		return false
	}
}

// runInCOMSTA runs fn on an OS thread with COM initialized in STA mode.
// If the current thread is already initialized as MTA (RPC_E_CHANGED_MODE),
// fn is dispatched onto a dedicated short-lived STA OS thread.
func runInCOMSTA(fn func() error) error {
	runtime.LockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, coInitApartmentThreaded|coInitDisableOle1DDE)
	if uint32(hr) == uint32(rpcEChangedMode) {
		runtime.UnlockOSThread()
		errCh := make(chan error, 1)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			hr2, _, _ := procCoInitializeEx.Call(0, coInitApartmentThreaded|coInitDisableOle1DDE)
			if hr2 == sOK || hr2 == sFalse {
				defer procCoUninitialize.Call()
			}
			errCh <- fn()
		}()
		return <-errCh
	}
	defer runtime.UnlockOSThread()
	if hr == sOK || hr == sFalse {
		defer procCoUninitialize.Call()
	}
	return fn()
}

// acquireDesktopShellDispatch2 retrieves IShellDispatch2 hosted by the standard-user
// desktop explorer.exe shell (SWC_DESKTOP). Caller must call comRelease on the returned pointer.
func acquireDesktopShellDispatch2() (uintptr, error) {
	var pShellWindows uintptr
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellWindows)),
		0,
		clsctxLocalServer,
		uintptr(unsafe.Pointer(&iidIShellWindows)),
		uintptr(unsafe.Pointer(&pShellWindows)),
	)
	if int32(hr) < 0 || pShellWindows == 0 {
		return 0, fmt.Errorf("CoCreateInstance(ShellWindows) failed: 0x%X", uint32(hr))
	}
	defer comRelease(pShellWindows)

	var vLoc, vLocRoot comVariant
	var hwnd int32
	var pdispDesktop uintptr
	// IShellWindows::FindWindowSW (vtable slot 15)
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pShellWindows, 15),
		pShellWindows,
		uintptr(unsafe.Pointer(&vLoc)),
		uintptr(unsafe.Pointer(&vLocRoot)),
		swcDesktop,
		uintptr(unsafe.Pointer(&hwnd)),
		swfoNeedDispatch,
		uintptr(unsafe.Pointer(&pdispDesktop)),
	)
	if hr != sOK || pdispDesktop == 0 {
		return 0, fmt.Errorf("IShellWindows::FindWindowSW(SWC_DESKTOP) failed: 0x%X", uint32(hr))
	}
	defer comRelease(pdispDesktop)

	var pServiceProvider uintptr
	// IUnknown::QueryInterface (vtable slot 0)
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pdispDesktop, 0),
		pdispDesktop,
		uintptr(unsafe.Pointer(&iidIServiceProvider)),
		uintptr(unsafe.Pointer(&pServiceProvider)),
	)
	if int32(hr) < 0 || pServiceProvider == 0 {
		return 0, fmt.Errorf("QueryInterface(IServiceProvider) failed: 0x%X", uint32(hr))
	}
	defer comRelease(pServiceProvider)

	var pShellBrowser uintptr
	// IServiceProvider::QueryService (vtable slot 3)
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pServiceProvider, 3),
		pServiceProvider,
		uintptr(unsafe.Pointer(&sidSTopLevelBrowser)),
		uintptr(unsafe.Pointer(&iidIShellBrowser)),
		uintptr(unsafe.Pointer(&pShellBrowser)),
	)
	if int32(hr) < 0 || pShellBrowser == 0 {
		return 0, fmt.Errorf("QueryService(SID_STopLevelBrowser) failed: 0x%X", uint32(hr))
	}
	defer comRelease(pShellBrowser)

	var pShellView uintptr
	// IShellBrowser::QueryActiveShellView (vtable slot 15)
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pShellBrowser, 15),
		pShellBrowser,
		uintptr(unsafe.Pointer(&pShellView)),
	)
	if int32(hr) < 0 || pShellView == 0 {
		return 0, fmt.Errorf("QueryActiveShellView failed: 0x%X", uint32(hr))
	}
	defer comRelease(pShellView)

	var pdispBackground uintptr
	// IShellView::GetItemObject (vtable slot 15) requires IID_IDispatch for SVGIO_BACKGROUND
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pShellView, 15),
		pShellView,
		svgioBackground,
		uintptr(unsafe.Pointer(&iidIDispatch)),
		uintptr(unsafe.Pointer(&pdispBackground)),
	)
	if int32(hr) < 0 || pdispBackground == 0 {
		return 0, fmt.Errorf("IShellView::GetItemObject(SVGIO_BACKGROUND) failed: 0x%X", uint32(hr))
	}
	defer comRelease(pdispBackground)

	var pFolderViewDual uintptr
	// IUnknown::QueryInterface (vtable slot 0)
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pdispBackground, 0),
		pdispBackground,
		uintptr(unsafe.Pointer(&iidIShellFolderViewDual)),
		uintptr(unsafe.Pointer(&pFolderViewDual)),
	)
	if int32(hr) < 0 || pFolderViewDual == 0 {
		return 0, fmt.Errorf("QueryInterface(IShellFolderViewDual) failed: 0x%X", uint32(hr))
	}
	defer comRelease(pFolderViewDual)

	var pdispApp uintptr
	// IShellFolderViewDual::get_Application (vtable slot 7)
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pFolderViewDual, 7),
		pFolderViewDual,
		uintptr(unsafe.Pointer(&pdispApp)),
	)
	if int32(hr) < 0 || pdispApp == 0 {
		return 0, fmt.Errorf("IShellFolderViewDual::get_Application failed: 0x%X", uint32(hr))
	}
	defer comRelease(pdispApp)

	var pShellDispatch2 uintptr
	// IUnknown::QueryInterface (vtable slot 0)
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pdispApp, 0),
		pdispApp,
		uintptr(unsafe.Pointer(&iidIShellDispatch2)),
		uintptr(unsafe.Pointer(&pShellDispatch2)),
	)
	if int32(hr) < 0 || pShellDispatch2 == 0 {
		return 0, fmt.Errorf("QueryInterface(IShellDispatch2) failed: 0x%X", uint32(hr))
	}
	return pShellDispatch2, nil
}

// shellExecuteViaDesktopShell asks the non-elevated desktop explorer.exe shell to run
// IShellDispatch2::ShellExecute. This preserves the user's HKCU default file manager,
// MSIX/AppX editors (e.g. Windows 11 Notepad), and default browser even when Soide runs elevated.
func shellExecuteViaDesktopShell(file, params string) error {
	return runInCOMSTA(func() error {
		pShellDispatch2, err := acquireDesktopShellDispatch2()
		if err != nil {
			return err
		}
		defer comRelease(pShellDispatch2)

		fileBSTR, err := allocBSTR(file)
		if err != nil {
			return err
		}
		defer freeBSTR(fileBSTR)

		opBSTR, err := allocBSTR("open")
		if err != nil {
			return err
		}
		defer freeBSTR(opBSTR)

		var vArgs comVariant
		if params != "" {
			argsBSTR, err := allocBSTR(params)
			if err != nil {
				return err
			}
			defer freeBSTR(argsBSTR)
			vArgs = comVariant{vt: vtBSTR, data: [2]uint64{uint64(argsBSTR), 0}}
		}
		var vDir comVariant
		vOp := comVariant{vt: vtBSTR, data: [2]uint64{uint64(opBSTR), 0}}
		vShow := comVariant{vt: vtI4, data: [2]uint64{uint64(SwShowNormal), 0}}

		// IShellDispatch2::ShellExecute (vtable slot 31)
		// Signature: ShellExecute(BSTR File, VARIANT vArgs, VARIANT vDir, VARIANT vOperation, VARIANT vShow)
		hr, _, _ := syscall.SyscallN(
			vtblMethod(pShellDispatch2, 31),
			pShellDispatch2,
			fileBSTR,
			uintptr(unsafe.Pointer(&vArgs)),
			uintptr(unsafe.Pointer(&vDir)),
			uintptr(unsafe.Pointer(&vOp)),
			uintptr(unsafe.Pointer(&vShow)),
		)
		if int32(hr) < 0 {
			return fmt.Errorf("IShellDispatch2::ShellExecute failed: 0x%X", uint32(hr))
		}
		return nil
	})
}

func shellExecuteOpenRaw(file, params string) error {
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	var paramsPtr *uint16
	if params != "" {
		paramsPtr, err = syscall.UTF16PtrFromString(params)
		if err != nil {
			return err
		}
	}
	ret, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(target)),
		uintptr(unsafe.Pointer(paramsPtr)),
		0,
		SwShowNormal,
	)
	if ret <= 32 {
		return fmt.Errorf("ShellExecuteW(open) failed (code=%d): %w", ret, callErr)
	}
	return nil
}

func shellExecuteOpen(file, params string) error {
	return runInCOMSTA(func() error {
		return shellExecuteOpenRaw(file, params)
	})
}

func openFolderWith(dirPath string, desktopExecFn, directExecFn func(file, params string) error) error {
	trimmed := strings.TrimSpace(dirPath)
	if trimmed == "" {
		return fmt.Errorf("目录路径不能为空")
	}
	clean := filepath.Clean(trimmed)
	if info, statErr := os.Stat(clean); statErr == nil && !info.IsDir() {
		return openFileWith(clean, desktopExecFn, directExecFn)
	}
	if desktopExecFn != nil {
		if err := desktopExecFn(clean, ""); err == nil {
			return nil
		}
	}
	err := directExecFn(clean, "")
	if err == nil {
		return nil
	}
	if fbErr := directExecFn(systemExecutablePath("explorer.exe"), quoteWinPathArg(clean)); fbErr == nil {
		return nil
	} else {
		return fmt.Errorf("%w (explorer fallback: %v)", err, fbErr)
	}
}

func openFileWith(filePath string, desktopExecFn, directExecFn func(file, params string) error) error {
	trimmed := strings.TrimSpace(filePath)
	if trimmed == "" {
		return fmt.Errorf("文件路径不能为空")
	}
	clean := filepath.Clean(trimmed)
	if desktopExecFn != nil {
		if err := desktopExecFn(clean, ""); err == nil {
			return nil
		}
	}
	err := directExecFn(clean, "")
	if err == nil {
		return nil
	}
	if isPlainTextFile(clean) {
		if fbErr := directExecFn(system32ExecutablePath("notepad.exe"), quoteWinPathArg(clean)); fbErr == nil {
			return nil
		}
	}
	if fbErr := directExecFn(systemExecutablePath("explorer.exe"), "/select,"+quoteWinPathArg(clean)); fbErr == nil {
		return nil
	} else {
		return fmt.Errorf("%w (fallback: %v)", err, fbErr)
	}
}

func openURLWith(rawURL string, desktopExecFn, directExecFn func(file, params string) error) error {
	trimmed := strings.TrimSpace(rawURL)
	if (!strings.HasPrefix(trimmed, "https://") && !strings.HasPrefix(trimmed, "http://")) ||
		strings.ContainsAny(trimmed, " \t\r\n\"") {
		return fmt.Errorf("unsupported URL scheme: %q", rawURL)
	}
	if desktopExecFn != nil {
		if err := desktopExecFn(trimmed, ""); err == nil {
			return nil
		}
	}
	err := directExecFn(trimmed, "")
	if err == nil {
		return nil
	}
	if fbErr := directExecFn(systemExecutablePath("explorer.exe"), quoteWinPathArg(trimmed)); fbErr == nil {
		return nil
	} else {
		return fmt.Errorf("%w (explorer fallback: %v)", err, fbErr)
	}
}

// OpenFolderInExplorer opens a directory via the standard-user desktop shell (respecting
// third-party default file managers like Arke/Files even when Soide runs elevated),
// falling back to ShellExecuteW and explorer.exe if the desktop shell is unavailable.
func OpenFolderInExplorer(dirPath string) error {
	return openFolderWith(dirPath, shellExecuteViaDesktopShell, shellExecuteOpen)
}

// OpenFile opens a file via the standard-user desktop shell (respecting Windows 11 AppX/MSIX
// editors such as Store Notepad), falling back to ShellExecuteW, notepad.exe, or Explorer /select.
func OpenFile(filePath string) error {
	return openFileWith(filePath, shellExecuteViaDesktopShell, shellExecuteOpen)
}

// OpenURL opens an HTTP or HTTPS URL in the user's default browser via the standard-user
// desktop shell (avoiding launching an elevated browser), falling back to ShellExecuteW.
func OpenURL(rawURL string) error {
	return openURLWith(rawURL, shellExecuteViaDesktopShell, shellExecuteOpen)
}
