//go:build windows && amd64

package winapi

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

func TestWorkingSetQuotaHardCapAndRestore(t *testing.T) {
	hSelf, _, _ := procGetCurrentProcess.Call()
	if hSelf == 0 {
		t.Fatal("GetCurrentProcess returned 0")
	}
	origMin, origMax, origFlags, err := GetProcessWorkingSetQuota(hSelf)
	if err != nil {
		t.Fatalf("GetProcessWorkingSetQuota failed: %v", err)
	}
	defer func() {
		_ = RestoreProcessWorkingSetQuota(hSelf, origMin, origMax, origFlags)
	}()

	const targetMax = uintptr(256) << 20 // 256 MB hard working set cap on self
	if err := HardCapProcessWorkingSet(hSelf, targetMax); err != nil {
		t.Fatalf("HardCapProcessWorkingSet failed: %v", err)
	}
	_, newMax, newFlags, err := GetProcessWorkingSetQuota(hSelf)
	if err != nil {
		t.Fatalf("GetProcessWorkingSetQuota after cap failed: %v", err)
	}
	if newMax != targetMax {
		t.Fatalf("newMax = %d, want %d", newMax, targetMax)
	}
	if newFlags&QuotaLimitsHardWSMaxEnable == 0 {
		t.Fatalf("expected QUOTA_LIMITS_HARDWS_MAX_ENABLE set, flags=0x%X", newFlags)
	}

	if err := RestoreProcessWorkingSetQuota(hSelf, origMin, origMax, origFlags); err != nil {
		t.Fatalf("RestoreProcessWorkingSetQuota failed: %v", err)
	}
	_, _, restoredFlags, err := GetProcessWorkingSetQuota(hSelf)
	if err != nil {
		t.Fatalf("GetProcessWorkingSetQuota after restore failed: %v", err)
	}
	if origFlags&QuotaLimitsHardWSMaxEnable == 0 && restoredFlags&QuotaLimitsHardWSMaxEnable != 0 {
		t.Fatalf("expected HARDWS_MAX_ENABLE cleared on restore, flags=0x%X", restoredFlags)
	}
}

func TestVerifyProcessCreateTimeRejectsZeroAndNegative(t *testing.T) {
	hSelf, _, _ := procGetCurrentProcess.Call()
	if hSelf == 0 {
		t.Fatal("GetCurrentProcess returned 0")
	}

	if VerifyProcessCreateTime(0, 12345) {
		t.Fatal("VerifyProcessCreateTime(0, 12345) = true, want false")
	}
	if VerifyProcessCreateTime(hSelf, 0) {
		t.Fatal("VerifyProcessCreateTime(hSelf, 0) = true, want false")
	}
	if VerifyProcessCreateTime(hSelf, -1) {
		t.Fatal("VerifyProcessCreateTime(hSelf, -1) = true, want false")
	}

	pid := uint32(os.Getpid())
	if h, err := OpenVerifiedProcess(pid, 0); err == nil || h != 0 {
		CloseHandle(h)
		t.Fatalf("OpenVerifiedProcess(self, 0) unexpectedly succeeded: h=0x%X err=%v", h, err)
	}
	if h, err := OpenVerifiedQuotaProcess(pid, 0); err == nil || h != 0 {
		CloseHandle(h)
		t.Fatalf("OpenVerifiedQuotaProcess(self, 0) unexpectedly succeeded: h=0x%X err=%v", h, err)
	}

	var creation, exit, kernel, user int64
	r1, _, err := procGetProcessTimes.Call(
		hSelf,
		uintptr(unsafe.Pointer(&creation)),
		uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r1 == 0 || creation <= 0 {
		t.Fatalf("GetProcessTimes failed: r1=%d creation=%d err=%v", r1, creation, err)
	}
	if !VerifyProcessCreateTime(hSelf, creation) {
		t.Fatalf("VerifyProcessCreateTime(hSelf, %d) = false, want true", creation)
	}
	if VerifyProcessCreateTime(hSelf, creation+1) {
		t.Fatalf("VerifyProcessCreateTime(hSelf, %d) = true, want false", creation+1)
	}
}

func TestJobObjectSilentBreakawayFlag(t *testing.T) {
	hJob, err := CreateAnonymousJobObject()
	if err != nil || hJob == 0 {
		t.Fatalf("CreateAnonymousJobObject failed: %v", err)
	}
	defer CloseHandle(hJob)

	procQueryInformationJobObject := modKernel32.NewProc("QueryInformationJobObject")
	if err := procQueryInformationJobObject.Find(); err != nil {
		t.Fatalf("QueryInformationJobObject unavailable: %v", err)
	}

	const capBytes = uintptr(64) << 20
	if err := SetJobProcessMemoryLimit(hJob, capBytes); err != nil {
		t.Fatalf("SetJobProcessMemoryLimit(%d) failed: %v", capBytes, err)
	}

	var info JobObjectExtendedLimitInformation
	var retLen uint32
	r1, _, callErr := procQueryInformationJobObject.Call(
		hJob,
		uintptr(JobObjectExtendedLimitInfoClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r1 == 0 {
		t.Fatalf("QueryInformationJobObject failed: %v", callErr)
	}
	wantFlags := JobObjectLimitProcessMemory | JobObjectLimitSilentBreakawayOK
	if info.BasicLimitInformation.LimitFlags&wantFlags != wantFlags {
		t.Fatalf("LimitFlags = 0x%X, want bits 0x%X set", info.BasicLimitInformation.LimitFlags, wantFlags)
	}
	if info.ProcessMemoryLimit != capBytes {
		t.Fatalf("ProcessMemoryLimit = %d, want %d", info.ProcessMemoryLimit, capBytes)
	}

	if err := SetJobProcessMemoryLimit(hJob, 0); err != nil {
		t.Fatalf("SetJobProcessMemoryLimit(0) failed: %v", err)
	}
	info = JobObjectExtendedLimitInformation{}
	r1, _, callErr = procQueryInformationJobObject.Call(
		hJob,
		uintptr(JobObjectExtendedLimitInfoClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r1 == 0 {
		t.Fatalf("QueryInformationJobObject after clear failed: %v", callErr)
	}
	if info.BasicLimitInformation.LimitFlags != 0 || info.ProcessMemoryLimit != 0 {
		t.Fatalf("after clear got flags=0x%X limit=%d, want 0/0", info.BasicLimitInformation.LimitFlags, info.ProcessMemoryLimit)
	}
}

func TestEnableRequiredPrivilegesChecksQuota(t *testing.T) {
	errProfSentinel := errors.New("prof denied")
	errQuotaSentinel := errors.New("quota denied")
	errDebugSentinel := errors.New("debug denied")

	// Required privileges succeed even when SeDebugPrivilege fails.
	err := enableRequiredPrivilegesWith(func(priv uint32, _ bool) error {
		if priv == SeDebugPrivilege {
			return errDebugSentinel
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected nil when Profile+Quota succeed, got %v", err)
	}

	// SeIncreaseQuotaPrivilege failure must not be ignored when SeProfileSingleProcessPrivilege succeeds.
	err = enableRequiredPrivilegesWith(func(priv uint32, _ bool) error {
		if priv == SeIncreaseQuotaPrivilege {
			return errQuotaSentinel
		}
		return nil
	})
	if !errors.Is(err, errQuotaSentinel) {
		t.Fatalf("expected errQuotaSentinel wrapped when only quota fails, got %v", err)
	}

	// SeProfileSingleProcessPrivilege failure only.
	err = enableRequiredPrivilegesWith(func(priv uint32, _ bool) error {
		if priv == SeProfileSingleProcessPrivilege {
			return errProfSentinel
		}
		return nil
	})
	if !errors.Is(err, errProfSentinel) {
		t.Fatalf("expected errProfSentinel wrapped when only prof fails, got %v", err)
	}

	// Both required privileges fail.
	err = enableRequiredPrivilegesWith(func(priv uint32, _ bool) error {
		switch priv {
		case SeProfileSingleProcessPrivilege:
			return errProfSentinel
		case SeIncreaseQuotaPrivilege:
			return errQuotaSentinel
		default:
			return nil
		}
	})
	if !errors.Is(err, errProfSentinel) || !errors.Is(err, errQuotaSentinel) {
		t.Fatalf("expected both errors wrapped, got %v", err)
	}
}

func TestAudioCacheGenerationOrdering(t *testing.T) {
	origQuery := queryAudioPIDs
	defer func() {
		queryAudioPIDs = origQuery
		audioCacheMu.Lock()
		audioCacheAt = time.Time{}
		audioCacheValue = nil
		audioCacheSeq = 0
		audioCacheMu.Unlock()
		audioRefreshing.Store(false)
	}()

	audioCacheMu.Lock()
	audioCacheAt = time.Time{}
	audioCacheValue = nil
	audioCacheSeq = 0
	audioCacheMu.Unlock()
	audioRefreshing.Store(false)

	asyncEntered := make(chan struct{})
	allowAsyncFinish := make(chan struct{})
	var asyncMode atomic.Bool
	asyncMode.Store(true)

	queryAudioPIDs = func() map[uint32]struct{} {
		if asyncMode.Swap(false) {
			close(asyncEntered)
			<-allowAsyncFinish
			return map[uint32]struct{}{101: {}}
		}
		return map[uint32]struct{}{202: {}}
	}

	WarmupAudioCacheAsync()
	select {
	case <-asyncEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("WarmupAudioCacheAsync did not start in time")
	}

	// Synchronous scan runs while async warmup is still blocked.
	syncRes := QueryActiveAudioPIDsFast(2*time.Second, 6*time.Second)
	if _, ok := syncRes[202]; !ok || len(syncRes) != 1 {
		t.Fatalf("sync QueryActiveAudioPIDsFast = %v, want {202}", syncRes)
	}

	// Unblock stale async warmup and wait until it finishes.
	close(allowAsyncFinish)
	deadline := time.Now().Add(2 * time.Second)
	for audioRefreshing.Load() {
		if time.Now().After(deadline) {
			t.Fatal("audioRefreshing did not reset in time")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Cache must retain newer synchronous result {202}, NOT stale async {101}.
	cached := QueryActiveAudioPIDsFast(2*time.Second, 6*time.Second)
	if _, ok := cached[202]; !ok || len(cached) != 1 {
		t.Fatalf("cached after stale async completion = %v, want {202}", cached)
	}
}

func TestTrayHookCallbackReuseAndRegistrationID(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	procCreateWindowExW := modUser32.NewProc("CreateWindowExW")
	procDestroyWindow := modUser32.NewProc("DestroyWindow")
	procSendMessageW := modUser32.NewProc("SendMessageW")

	cls, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(cls)),
		0,
		0,
		0, 0, 0, 0,
		0, // top-level hidden window so EnumThreadWindows visits it
		0, 0, 0,
	)
	if hwnd == 0 {
		t.Fatalf("CreateWindowExW failed: %v", err)
	}
	defer procDestroyWindow.Call(hwnd)

	var clsBuf [64]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
	if n == 0 {
		t.Fatal("GetClassNameW failed on test window")
	}
	actualClass := syscall.UTF16ToString(clsBuf[:n])

	// Verify findCurrentThreadWindowByClass reuses a single callback across >2000 calls (Go's callback limit).
	var firstCb uintptr
	for i := 0; i < 2500; i++ {
		found := findCurrentThreadWindowByClass(actualClass)
		if found == 0 {
			t.Fatalf("iteration %d: findCurrentThreadWindowByClass(%q) returned 0", i, actualClass)
		}
		if i == 0 {
			firstCb = trayEnumCbPtr
			if firstCb == 0 {
				t.Fatal("trayEnumCbPtr = 0 after first call")
			}
		} else if trayEnumCbPtr != firstCb {
			t.Fatalf("iteration %d: trayEnumCbPtr changed from 0x%X to 0x%X", i, firstCb, trayEnumCbPtr)
		}
	}

	// Verify RemoveWindowSubclass export is resolvable.
	if err := procRemoveWindowSubclass.Find(); err != nil {
		t.Fatalf("procRemoveWindowSubclass.Find() failed: %v", err)
	}

	// Verify monotonic registration ID prevents stale uninstall from removing a newer hook.
	hits1 := 0
	hits2 := 0
	uninstall1, ok1 := InstallWindowTrayMiddleClickHook(hwnd, func() { hits1++ })
	if !ok1 {
		t.Fatal("first InstallWindowTrayMiddleClickHook returned ok=false")
	}
	uninstall2, ok2 := InstallWindowTrayMiddleClickHook(hwnd, func() { hits2++ })
	if !ok2 {
		t.Fatal("second InstallWindowTrayMiddleClickHook returned ok=false")
	}

	// Stale uninstall1 must not remove hook 2.
	uninstall1()
	procSendMessageW.Call(hwnd, wmMyGoAppTray, 1, wmMButtonUp)
	if hits1 != 0 || hits2 != 1 {
		t.Fatalf("after stale uninstall1: hits1=%d hits2=%d, want 0/1", hits1, hits2)
	}

	// Active uninstall2 removes hook 2 cleanly.
	uninstall2()
	procSendMessageW.Call(hwnd, wmMyGoAppTray, 1, wmMButtonUp)
	if hits1 != 0 || hits2 != 1 {
		t.Fatalf("after active uninstall2: hits1=%d hits2=%d, want 0/1", hits1, hits2)
	}
}

func TestPowerNotificationsLockFreeAndErrorClear(t *testing.T) {
	defer func() {
		powerSubscriber.mu.Lock()
		powerSubscriber.handles = nil
		powerSubscriber.handler.Store(nil)
		powerSubscriber.mu.Unlock()
	}()

	// 1. Failing all registrations must clear handler.
	err := subscribePowerNotificationsWith(func(GUID, uint32) {}, func(*GUID) (uintptr, bool) {
		return 0, false
	})
	if err == nil {
		t.Fatal("expected error when all registrations fail")
	}
	if powerSubscriber.handler.Load() != nil {
		t.Fatal("expected handler cleared when all registrations fail")
	}

	// 2. AB-BA deadlock regression: unregister blocks while calling powerNotifyRoutine concurrently.
	var nextHandle uintptr = 100
	var calls atomic.Int32
	err = subscribePowerNotificationsWith(func(_ GUID, v uint32) {
		calls.Add(int32(v))
	}, func(*GUID) (uintptr, bool) {
		nextHandle++
		return nextHandle, true
	})
	if err != nil {
		t.Fatalf("mock subscribe failed: %v", err)
	}

	payload := struct {
		hdr powerBroadcastSettingHeader
		val uint32
	}{
		hdr: powerBroadcastSettingHeader{PowerSetting: GuidACDCPowerSource, DataLength: 4},
		val: 1,
	}
	if unsafe.Offsetof(payload.val) != unsafe.Sizeof(powerBroadcastSettingHeader{}) {
		t.Fatalf("unexpected payload offset: %d vs %d", unsafe.Offsetof(payload.val), unsafe.Sizeof(powerBroadcastSettingHeader{}))
	}

	powerNotifyRoutine(0, pbtPowerSettingChange, uintptr(unsafe.Pointer(&payload)))
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		unsubscribePowerNotificationsWith(func(_ uintptr) {
			// Simulate OS PowerSettingUnregisterNotification waiting for an in-flight powerNotifyRoutine
			// on another thread while Unsubscribe is active.
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				powerNotifyRoutine(0, pbtPowerSettingChange, uintptr(unsafe.Pointer(&payload)))
			}()
			wg.Wait()
		})
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("UnsubscribePowerNotifications deadlocked with concurrent powerNotifyRoutine")
	}
	if powerSubscriber.handler.Load() != nil {
		t.Fatal("expected handler cleared after unsubscribe")
	}

	// 3. Real OS Subscribe/Unsubscribe smoke test.
	if err := SubscribePowerNotifications(func(GUID, uint32) {}); err != nil {
		t.Fatalf("real SubscribePowerNotifications failed: %v", err)
	}
	UnsubscribePowerNotifications()
	if powerSubscriber.handler.Load() != nil {
		t.Fatal("expected handler cleared after real UnsubscribePowerNotifications")
	}
}

func TestSetPowerModeDoesNotFallbackOnPerSourceError(t *testing.T) {
	fallbackCalled := false
	errPerSource := setPowerModeWith(
		true,
		func(GUID) uintptr { return 0x57 },
		"PowerSetUserConfiguredDCPowerMode",
		func(GUID) error {
			fallbackCalled = true
			return nil
		},
		GuidOverlayBestPowerEfficiency,
	)
	if errPerSource == nil {
		t.Fatal("expected error when per-source API fails")
	}
	if fallbackCalled {
		t.Fatal("fallback overlay mutator must NOT be called when per-source API exists and fails")
	}

	fallbackCalled = false
	errFallback := setPowerModeWith(
		false,
		func(GUID) uintptr { return 0x57 },
		"PowerSetUserConfiguredDCPowerMode",
		func(GUID) error {
			fallbackCalled = true
			return nil
		},
		GuidOverlayBestPowerEfficiency,
	)
	if errFallback != nil || !fallbackCalled {
		t.Fatalf("expected fallback called cleanly when per-source API absent, err=%v called=%v", errFallback, fallbackCalled)
	}
}

func TestEnsureConsoleLogic(t *testing.T) {
	// 1. Already has console window -> returns true without attach/alloc.
	allocCalled := false
	rebindCalled := false
	ok := ensureConsoleWith(
		func() bool { return true },
		func() bool { t.Fatal("attachParent should not run when console window exists"); return false },
		func() bool { allocCalled = true; return true },
		func() (syscall.Handle, syscall.Handle, syscall.Handle) { return 0, 0, 0 },
		func(syscall.Handle, syscall.Handle, syscall.Handle) { rebindCalled = true },
	)
	if !ok || allocCalled || rebindCalled {
		t.Fatalf("existing console branch: ok=%v alloc=%v rebind=%v", ok, allocCalled, rebindCalled)
	}

	// 2. AttachParentConsole succeeds -> returns true without AllocConsole.
	allocCalled = false
	ok = ensureConsoleWith(
		func() bool { return false },
		func() bool { return true },
		func() bool { allocCalled = true; return true },
		func() (syscall.Handle, syscall.Handle, syscall.Handle) { return 0, 0, 0 },
		func(syscall.Handle, syscall.Handle, syscall.Handle) {},
	)
	if !ok || allocCalled {
		t.Fatalf("attach parent branch: ok=%v alloc=%v", ok, allocCalled)
	}

	// 3. AttachParentConsole fails, valid pipe exists -> returns false without AllocConsole.
	allocCalled = false
	ok = ensureConsoleWith(
		func() bool { return false },
		func() bool { return false },
		func() bool { allocCalled = true; return true },
		func() (syscall.Handle, syscall.Handle, syscall.Handle) { return 123, 0, syscall.InvalidHandle },
		func(syscall.Handle, syscall.Handle, syscall.Handle) { rebindCalled = true },
	)
	if ok || allocCalled || rebindCalled {
		t.Fatalf("piped stdio branch: ok=%v alloc=%v rebind=%v", ok, allocCalled, rebindCalled)
	}

	// 4. AttachParentConsole fails, all stdio handles invalid -> AllocConsole + rebind.
	allocCalled = false
	rebindCalled = false
	ok = ensureConsoleWith(
		func() bool { return false },
		func() bool { return false },
		func() bool { allocCalled = true; return true },
		func() (syscall.Handle, syscall.Handle, syscall.Handle) { return 0, syscall.InvalidHandle, 0 },
		func(outH, errH, inH syscall.Handle) {
			rebindCalled = true
			if outH != 0 || errH != syscall.InvalidHandle || inH != 0 {
				t.Fatalf("unexpected handles passed to rebind: %v %v %v", outH, errH, inH)
			}
		},
	)
	if !ok || !allocCalled || !rebindCalled {
		t.Fatalf("alloc console branch: ok=%v alloc=%v rebind=%v", ok, allocCalled, rebindCalled)
	}

	// 5. AllocConsole fails -> returns false without rebind.
	rebindCalled = false
	ok = ensureConsoleWith(
		func() bool { return false },
		func() bool { return false },
		func() bool { return false },
		func() (syscall.Handle, syscall.Handle, syscall.Handle) { return 0, 0, 0 },
		func(syscall.Handle, syscall.Handle, syscall.Handle) { rebindCalled = true },
	)
	if ok || rebindCalled {
		t.Fatalf("alloc fail branch: ok=%v rebind=%v", ok, rebindCalled)
	}
}

func TestTryAcquireInstanceMutexAndReleaseHandle(t *testing.T) {
	if h, err := TryAcquireInstanceMutex(""); err == nil || h != 0 {
		ReleaseHandle(h)
		t.Fatalf("empty mutex name unexpectedly succeeded: h=0x%X err=%v", h, err)
	}

	mutexName := fmt.Sprintf("Local\\Soide_WinapiTest_%d_%d", os.Getpid(), time.Now().UnixNano())
	h1, err := TryAcquireInstanceMutex(mutexName)
	if err != nil || h1 == 0 {
		t.Fatalf("first TryAcquireInstanceMutex failed: h=0x%X err=%v", h1, err)
	}
	defer ReleaseHandle(h1)

	h2, err2 := TryAcquireInstanceMutex(mutexName)
	if err2 == nil || h2 != 0 || !errors.Is(err2, syscall.ERROR_ALREADY_EXISTS) {
		ReleaseHandle(h2)
		t.Fatalf("duplicate TryAcquireInstanceMutex = (0x%X, %v), want (0, ERROR_ALREADY_EXISTS)", h2, err2)
	}

	// Verify repeated duplicate attempts do not leak mutex handles.
	procGetProcessHandleCount := modKernel32.NewProc("GetProcessHandleCount")
	hSelf, _, _ := procGetCurrentProcess.Call()
	var beforeHandles, afterHandles uint32
	if procGetProcessHandleCount.Find() == nil && hSelf != 0 {
		procGetProcessHandleCount.Call(hSelf, uintptr(unsafe.Pointer(&beforeHandles)))
		for i := 0; i < 200; i++ {
			hDup, errDup := TryAcquireInstanceMutex(mutexName)
			if errDup == nil || hDup != 0 {
				ReleaseHandle(hDup)
				t.Fatalf("iteration %d: expected duplicate failure, got h=0x%X err=%v", i, hDup, errDup)
			}
		}
		procGetProcessHandleCount.Call(hSelf, uintptr(unsafe.Pointer(&afterHandles)))
		if afterHandles > beforeHandles+16 {
			t.Fatalf("handle leak detected on duplicate mutex acquisition: before=%d after=%d", beforeHandles, afterHandles)
		}
	}

	ReleaseHandle(h1)
	ReleaseHandle(0)
	ReleaseHandle(invalidHandleValue)

	h3, err3 := TryAcquireInstanceMutex(mutexName)
	if err3 != nil || h3 == 0 {
		t.Fatalf("re-acquire after ReleaseHandle failed: h=0x%X err=%v", h3, err3)
	}
	ReleaseHandle(h3)
}

func TestAutostartTaskXMLUserSIDScoping(t *testing.T) {
	sid := currentUserSID()
	if !strings.HasPrefix(sid, "S-1-") {
		t.Fatalf("currentUserSID() = %q, want prefix S-1-", sid)
	}

	type parsedTask struct {
		Triggers struct {
			LogonTrigger struct {
				Enabled string `xml:"Enabled"`
				Delay   string `xml:"Delay"`
				UserId  string `xml:"UserId"`
			} `xml:"LogonTrigger"`
		} `xml:"Triggers"`
		Principals struct {
			Principal struct {
				ID        string `xml:"id,attr"`
				UserId    string `xml:"UserId"`
				LogonType string `xml:"LogonType"`
				RunLevel  string `xml:"RunLevel"`
			} `xml:"Principal"`
		} `xml:"Principals"`
		Actions struct {
			Exec struct {
				Command          string `xml:"Command"`
				WorkingDirectory string `xml:"WorkingDirectory"`
			} `xml:"Exec"`
		} `xml:"Actions"`
	}

	decodeTaskXML := func(raw string) parsedTask {
		t.Helper()
		dec := xml.NewDecoder(strings.NewReader(raw))
		dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) {
			return input, nil
		}
		var out parsedTask
		if err := dec.Decode(&out); err != nil {
			t.Fatalf("failed to parse task XML: %v\n%s", err, raw)
		}
		return out
	}

	xmlWithSID := buildTaskXML(`C:\App & Test\soide.exe`, `C:\App & Test`, sid)
	parsed := decodeTaskXML(xmlWithSID)
	if parsed.Triggers.LogonTrigger.UserId != sid {
		t.Fatalf("LogonTrigger.UserId = %q, want %q", parsed.Triggers.LogonTrigger.UserId, sid)
	}
	if parsed.Principals.Principal.UserId != sid {
		t.Fatalf("Principal.UserId = %q, want %q", parsed.Principals.Principal.UserId, sid)
	}
	if parsed.Actions.Exec.Command != `"C:\App & Test\soide.exe"` || parsed.Actions.Exec.WorkingDirectory != `C:\App & Test` {
		t.Fatalf("unexpected Exec command/workdir: %+v", parsed.Actions.Exec)
	}

	// Verify XSD element ordering inside LogonTrigger and Principal.
	ltStart := strings.Index(xmlWithSID, "<LogonTrigger>")
	ltEnd := strings.Index(xmlWithSID, "</LogonTrigger>")
	ltBody := xmlWithSID[ltStart:ltEnd]
	if !(strings.Index(ltBody, "<Delay>") < strings.Index(ltBody, "<UserId>")) {
		t.Fatalf("LogonTrigger must place <Delay> before <UserId>:\n%s", ltBody)
	}

	prStart := strings.Index(xmlWithSID, `<Principal id="Author">`)
	prEnd := strings.Index(xmlWithSID, "</Principal>")
	prBody := xmlWithSID[prStart:prEnd]
	if !(strings.Index(prBody, "<UserId>") < strings.Index(prBody, "<LogonType>")) {
		t.Fatalf("Principal must place <UserId> before <LogonType>:\n%s", prBody)
	}

	// Empty userID fallback must omit <UserId> while staying valid XML.
	xmlNoSID := buildTaskXML(`C:\Soide\soide.exe`, `C:\Soide`, "")
	if strings.Contains(xmlNoSID, "<UserId>") {
		t.Fatalf("empty userID must omit <UserId>:\n%s", xmlNoSID)
	}
	_ = decodeTaskXML(xmlNoSID)
}

func TestOpenURLRejectsUnsafeSchemes(t *testing.T) {
	for _, bad := range []string{
		"",
		"cmd.exe",
		"file:///C:/Windows/win.ini",
		"javascript:alert(1)",
		"ftp://example.com",
		"https://example.com/foo bar",
		`https://example.com/"quoted"`,
	} {
		if err := OpenURL(bad); err == nil {
			t.Errorf("OpenURL(%q) succeeded, expected scheme error", bad)
		}
	}
}

func TestShellOpenFallbacksAndQuoting(t *testing.T) {
	if got := quoteWinPathArg(`C:\`); got != `C:\` {
		t.Fatalf("quoteWinPathArg(C:\\) = %q, want C:\\", got)
	}
	cjkDir := `C:\Users\demo\Desktop\一个工具箱+\软件们\系统工具\Soide`
	if got := quoteWinPathArg(cjkDir); got != `"`+cjkDir+`"` {
		t.Fatalf("quoteWinPathArg(cjkDir) = %q", got)
	}

	// Desktop shell preferred first when available (preserves HKCU file manager / AppX editor / non-elevated browser).
	var desktopCalls, directCalls [][2]string
	err := openFolderWith(
		cjkDir,
		func(file, params string) error {
			desktopCalls = append(desktopCalls, [2]string{file, params})
			return nil
		},
		func(file, params string) error {
			directCalls = append(directCalls, [2]string{file, params})
			return nil
		},
	)
	if err != nil {
		t.Fatalf("openFolderWith desktop shell failed: %v", err)
	}
	if len(desktopCalls) != 1 || desktopCalls[0][0] != cjkDir || len(directCalls) != 0 {
		t.Fatalf("expected single desktop shell call without direct fallback, got desktop=%+v direct=%+v", desktopCalls, directCalls)
	}

	// Folder open fallback: when desktop shell is unavailable and direct ShellExecuteW hits elevated HKCU error, falls back to explorer.exe.
	var calls [][2]string
	err = openFolderWith(cjkDir, func(string, string) error { return errors.New("desktop shell unavailable") }, func(file, params string) error {
		calls = append(calls, [2]string{file, params})
		if len(calls) == 1 {
			return errors.New("ShellExecuteW(open) failed (code=5): Class not registered")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("openFolderWith fallback failed: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 direct exec calls (direct + explorer fallback), got %d: %+v", len(calls), calls)
	}
	if !strings.HasSuffix(strings.ToLower(calls[1][0]), "explorer.exe") || calls[1][1] != `"`+cjkDir+`"` {
		t.Fatalf("unexpected explorer fallback call: %+v", calls[1])
	}

	// File open (.log): falls back to notepad.exe when desktop shell & direct ShellExecuteW fail,
	// and further falls back to explorer /select if notepad also fails.
	calls = nil
	logFile := cjkDir + `\soide.log`
	err = openFileWith(logFile, func(string, string) error { return errors.New("desktop shell unavailable") }, func(file, params string) error {
		calls = append(calls, [2]string{file, params})
		if len(calls) == 1 {
			return errors.New("ShellExecuteW(open) failed (code=5): Class not registered")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("openFileWith notepad fallback failed: %v", err)
	}
	if len(calls) != 2 || !strings.HasSuffix(strings.ToLower(calls[1][0]), "notepad.exe") || calls[1][1] != `"`+logFile+`"` {
		t.Fatalf("unexpected notepad fallback calls: %+v", calls)
	}

	calls = nil
	err = openFileWith(logFile, func(string, string) error { return errors.New("desktop shell unavailable") }, func(file, params string) error {
		calls = append(calls, [2]string{file, params})
		if len(calls) <= 2 {
			return errors.New("failed")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("openFileWith explorer /select fallback failed: %v", err)
	}
	if len(calls) != 3 || !strings.HasSuffix(strings.ToLower(calls[2][0]), "explorer.exe") || calls[2][1] != `/select,"`+logFile+`"` {
		t.Fatalf("unexpected explorer /select fallback calls: %+v", calls)
	}

	// URL open: falls back to explorer.exe delegation when desktop shell & direct ShellExecuteW fail.
	calls = nil
	url := "https://github.com/KHWLGH/Soide"
	err = openURLWith(url, func(string, string) error { return errors.New("desktop shell unavailable") }, func(file, params string) error {
		calls = append(calls, [2]string{file, params})
		if len(calls) == 1 {
			return errors.New("ShellExecuteW(open) failed (code=5): Class not registered")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("openURLWith explorer fallback failed: %v", err)
	}
	if len(calls) != 2 || !strings.HasSuffix(strings.ToLower(calls[1][0]), "explorer.exe") || calls[1][1] != `"`+url+`"` {
		t.Fatalf("unexpected URL explorer fallback calls: %+v", calls)
	}
}

func TestAcquireDesktopShellDispatch2Live(t *testing.T) {
	// Skip cleanly in headless CI sessions without an interactive desktop Explorer shell.
	if hwnd, _, _ := modUser32.NewProc("GetShellWindow").Call(); hwnd == 0 {
		t.Skip("no interactive desktop shell window")
	}
	// Live COM chain verification against desktop explorer.exe without launching any window.
	err := runInCOMSTA(func() error {
		pSD2, err := acquireDesktopShellDispatch2()
		if err != nil {
			return err
		}
		comRelease(pSD2)
		return nil
	})
	if err != nil {
		t.Fatalf("acquireDesktopShellDispatch2() failed on live desktop: %v", err)
	}
}

func TestAdvapi32PrivilegeLookupAndValidation(t *testing.T) {
	cases := []struct {
		id   uint32
		want string
	}{
		{SeIncreaseQuotaPrivilege, "SeIncreaseQuotaPrivilege"},
		{SeProfileSingleProcessPrivilege, "SeProfileSingleProcessPrivilege"},
		{SeDebugPrivilege, "SeDebugPrivilege"},
	}
	for _, tc := range cases {
		name, err := privilegeName(tc.id)
		if err != nil || name != tc.want {
			t.Fatalf("privilegeName(%d) = (%q, %v), want (%q, nil)", tc.id, name, err, tc.want)
		}
		luid, err := lookupPrivilegeLUID(name)
		if err != nil {
			t.Fatalf("lookupPrivilegeLUID(%s) failed: %v", name, err)
		}
		if luid.LowPart == 0 && luid.HighPart == 0 {
			t.Fatalf("lookupPrivilegeLUID(%s) returned zero LUID", name)
		}
	}

	if _, err := privilegeName(99999); err == nil {
		t.Fatal("expected error for unsupported privilege id")
	}
	if err := adjustPrivilege(99999, true); err == nil {
		t.Fatal("expected adjustPrivilege error for unsupported privilege id")
	}

	// Verify AdjustTokenPrivileges checks ERROR_NOT_ALL_ASSIGNED properly on standard tokens
	// and succeeds cleanly when elevated.
	err := adjustPrivilege(SeProfileSingleProcessPrivilege, true)
	if err != nil && !errors.Is(err, errorNotAllAssigned) {
		t.Fatalf("adjustPrivilege(SeProfileSingleProcessPrivilege) unexpected error: %v", err)
	}
}

func TestProcessIOPriorityLiveRoundTrip(t *testing.T) {
	hSelf, _, _ := procGetCurrentProcess.Call()
	if hSelf == 0 {
		t.Fatal("GetCurrentProcess returned 0")
	}
	orig, err := GetProcessIOPriority(hSelf)
	if err != nil {
		t.Fatalf("GetProcessIOPriority failed: %v", err)
	}
	defer func() {
		_ = SetProcessIOPriority(hSelf, orig)
	}()

	if err := SetProcessIOPriority(hSelf, IoPriorityLow); err != nil {
		t.Fatalf("SetProcessIOPriority(IoPriorityLow) failed: %v", err)
	}
	got, err := GetProcessIOPriority(hSelf)
	if err != nil || got != IoPriorityLow {
		t.Fatalf("after Set(Low), GetProcessIOPriority = (%d, %v), want (%d, nil)", got, err, IoPriorityLow)
	}

	if err := SetProcessIOPriority(hSelf, orig); err != nil {
		t.Fatalf("SetProcessIOPriority(restore=%d) failed: %v", orig, err)
	}
	restored, err := GetProcessIOPriority(hSelf)
	if err != nil || restored != orig {
		t.Fatalf("after restore, GetProcessIOPriority = (%d, %v), want (%d, nil)", restored, err, orig)
	}
}

func TestSoftTrimProcessWorkingSetRestoresQuotaAndPreservesHardCap(t *testing.T) {
	hSelf, _, _ := procGetCurrentProcess.Call()
	origMin, origMax, origFlags, err := GetProcessWorkingSetQuota(hSelf)
	if err != nil {
		t.Fatalf("GetProcessWorkingSetQuota failed: %v", err)
	}
	defer func() {
		_ = RestoreProcessWorkingSetQuota(hSelf, origMin, origMax, origFlags)
	}()

	// 1. SoftTrim on uncapped process must immediately restore quota (never leave HARDWS_MAX_ENABLE armed).
	if err := SoftTrimProcessWorkingSet(hSelf, 128<<20); err != nil {
		t.Fatalf("SoftTrimProcessWorkingSet failed: %v", err)
	}
	_, _, afterFlags, err := GetProcessWorkingSetQuota(hSelf)
	if err != nil {
		t.Fatalf("GetProcessWorkingSetQuota after soft trim failed: %v", err)
	}
	if origFlags&QuotaLimitsHardWSMaxEnable == 0 && afterFlags&QuotaLimitsHardWSMaxEnable != 0 {
		t.Fatalf("SoftTrimProcessWorkingSet leaked HARDWS_MAX_ENABLE: flags=0x%X", afterFlags)
	}

	// 2. SoftTrim on an already hard-capped process must preserve its hard cap limit.
	const capBytes = uintptr(256) << 20
	if err := HardCapProcessWorkingSet(hSelf, capBytes); err != nil {
		t.Fatalf("HardCapProcessWorkingSet failed: %v", err)
	}
	if err := SoftTrimProcessWorkingSet(hSelf, 64<<20); err != nil {
		t.Fatalf("SoftTrimProcessWorkingSet on hard-capped process failed: %v", err)
	}
	_, curMax, curFlags, err := GetProcessWorkingSetQuota(hSelf)
	if err != nil {
		t.Fatalf("GetProcessWorkingSetQuota after capped soft trim failed: %v", err)
	}
	if curMax != capBytes || curFlags&QuotaLimitsHardWSMaxEnable == 0 {
		t.Fatalf("SoftTrimProcessWorkingSet clobbered existing hard cap: max=%d flags=0x%X", curMax, curFlags)
	}
}

func TestTimerResolutionQueryAndSetRelease(t *testing.T) {
	minRes, maxRes, curRes, err := QueryTimerResolution()
	if err != nil {
		t.Fatalf("QueryTimerResolution failed: %v", err)
	}
	if minRes == 0 || maxRes == 0 || curRes == 0 {
		t.Fatalf("unexpected zero timer resolution values: min=%d max=%d cur=%d", minRes, maxRes, curRes)
	}
	actual, err := SetTimerResolution(10000, true)
	if err != nil {
		t.Fatalf("SetTimerResolution(10000, true) failed: %v", err)
	}
	if actual == 0 {
		t.Fatal("SetTimerResolution returned 0 actual resolution")
	}
	if _, err := SetTimerResolution(10000, false); err != nil {
		t.Fatalf("SetTimerResolution(10000, false) release failed: %v", err)
	}
}

func TestQueryProcessWorkingSetBytesAndTaskbarClassClassifier(t *testing.T) {
	hSelf, _, _ := procGetCurrentProcess.Call()
	ws, err := QueryProcessWorkingSetBytes(hSelf)
	if err != nil {
		t.Fatalf("QueryProcessWorkingSetBytes(self) failed: %v", err)
	}
	if ws < 1024*1024 {
		t.Fatalf("unexpectedly tiny working set for test process: %d bytes", ws)
	}

	for _, cls := range []string{
		"Shell_TrayWnd",
		"Shell_SecondaryTrayWnd",
		"NotifyIconOverflowWindow",
		"TopLevelWindowForOverflowXamlIsland",
		"MyGoApp",
	} {
		if !IsTaskbarOrTrayClassName(cls) {
			t.Fatalf("IsTaskbarOrTrayClassName(%q) = false, want true", cls)
		}
	}
	for _, cls := range []string{"", "Chrome_WidgetWin_1", "Progman", "WorkerW", "CabinetWClass"} {
		if IsTaskbarOrTrayClassName(cls) {
			t.Fatalf("IsTaskbarOrTrayClassName(%q) = true, want false", cls)
		}
	}
}
