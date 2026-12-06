//go:build windows && amd64

package winapi

import (
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestReadOnlyOSQueriesSmoke(t *testing.T) {
	ms, err := QueryGlobalMemoryStatus()
	if err != nil || ms.TotalPhys == 0 {
		t.Fatalf("QueryGlobalMemoryStatus failed: ms=%+v err=%v", ms, err)
	}

	ps := QuerySystemPower()
	if ps.BatteryPercent < -1 || ps.BatteryPercent > 100 {
		t.Fatalf("unexpected battery percent: %+v", ps)
	}

	// Audio COM query must complete cleanly without panicking (may be empty if silent).
	_ = QueryActiveAudioPIDsCached(500 * time.Millisecond)

	// Fullscreen & display refresh rate read-only queries must complete cleanly.
	_ = IsForegroundFullscreenApp()
	_ = GetCurrentRefreshRateHz()
	if drives := FixedDriveLetters(); len(drives) == 0 {
		t.Log("FixedDriveLetters returned empty (unexpected on standard Windows host)")
	}
	if _, err := QuerySystemFileCache(); err != nil {
		t.Logf("QuerySystemFileCache non-fatal without elevation: %v", err)
	}

	// Active power scheme & processor DC settings read-only smoke test
	if _, _, err := ReadProcessorDCSetting(GuidProcessorThrottleMax); err != nil {
		t.Logf("ReadProcessorDCSetting(ThrottleMax) non-fatal on this system: %v", err)
	}
	if _, err := GetACPowerMode(); err != nil {
		t.Logf("GetACPowerMode non-fatal: %v", err)
	}
	if _, err := GetDCPowerMode(); err != nil {
		t.Logf("GetDCPowerMode non-fatal: %v", err)
	}
	t.Logf("HasPerSourcePowerModeAPI=%v", HasPerSourcePowerModeAPI())
}

func TestManualResetEventInstantWake(t *testing.T) {
	hStop, err := CreateManualResetEvent()
	if err != nil || hStop == 0 {
		t.Fatalf("CreateManualResetEvent failed: %v", err)
	}
	defer CloseHandle(hStop)

	hOther, err := CreateManualResetEvent()
	if err != nil || hOther == 0 {
		t.Fatalf("CreateManualResetEvent #2 failed: %v", err)
	}
	defer CloseHandle(hOther)

	SignalEvent(hStop)
	start := time.Now()
	res := WaitForTwoHandles(hStop, hOther, 5000)
	if res != WaitObject0 {
		t.Fatalf("WaitForTwoHandles = 0x%X, want WaitObject0", res)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("expected instant wakeup, took %v", time.Since(start))
	}
}

func TestTrayMiddleClickHookSubclass(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	procCreateWindowExW := modUser32.NewProc("CreateWindowExW")
	procDestroyWindow := modUser32.NewProc("DestroyWindow")
	procSendMessageW := modUser32.NewProc("SendMessageW")

	cls, _ := syscall.UTF16PtrFromString("STATIC")
	hwndMessage := ^uintptr(2) // HWND_MESSAGE = (HWND)-3
	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(cls)),
		0,
		0,
		0, 0, 0, 0,
		hwndMessage,
		0, 0, 0,
	)
	if hwnd == 0 {
		t.Fatalf("CreateWindowExW(HWND_MESSAGE) failed: %v", err)
	}
	defer procDestroyWindow.Call(hwnd)

	hits := 0
	uninstall, ok := InstallWindowTrayMiddleClickHook(hwnd, func() {
		hits++
	})
	if !ok {
		t.Fatal("InstallWindowTrayMiddleClickHook returned ok=false")
	}

	// Non-middle-click tray events must be ignored.
	procSendMessageW.Call(hwnd, wmMyGoAppTray, 1, 0x0202) // WM_LBUTTONUP
	procSendMessageW.Call(hwnd, wmMyGoAppTray, 1, 0x0205) // WM_RBUTTONUP
	if hits != 0 {
		t.Fatalf("hits after non-middle events = %d, want 0", hits)
	}

	// Middle-click release must trigger the callback.
	procSendMessageW.Call(hwnd, wmMyGoAppTray, 1, wmMButtonUp)
	if hits != 1 {
		t.Fatalf("hits after WM_MBUTTONUP = %d, want 1", hits)
	}

	// After uninstall, middle-click events must no longer trigger.
	uninstall()
	uninstall() // idempotent
	procSendMessageW.Call(hwnd, wmMyGoAppTray, 1, wmMButtonUp)
	if hits != 1 {
		t.Fatalf("hits after uninstall = %d, want 1", hits)
	}
}
