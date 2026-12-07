//go:build windows && amd64

package winapi

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	modOle32 = syscall.NewLazyDLL("ole32.dll")

	procCoInitializeEx   = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance = modOle32.NewProc("CoCreateInstance")
)

var (
	clsidMMDeviceEnumerator = GUID{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = GUID{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioSessionMgr2    = GUID{0x77AA99A0, 0x1BD6, 0x484F, [8]byte{0x8B, 0xC7, 0x2C, 0x65, 0x4C, 0x9A, 0x9B, 0x6F}}
	iidIAudioSessionCtrl2   = GUID{0xBFB7FF88, 0x7239, 0x4FC9, [8]byte{0x8F, 0xA2, 0x07, 0xC9, 0x50, 0xBE, 0x9C, 0x6D}}
	iidIAudioMeterInfo      = GUID{0xC02216F6, 0x8C67, 0x4B5B, [8]byte{0x9D, 0x00, 0xD0, 0x08, 0xE7, 0x3E, 0x00, 0x64}}
)

const (
	coInitMultithreaded uintptr = 0x0
	sOK                 uintptr = 0x00000000
	sFalse              uintptr = 0x00000001
	rpcEChangedMode     uintptr = 0x80010106
	clsctxAll           uintptr = 0x17
	eRender             uintptr = 0
	eCapture            uintptr = 1
	deviceStateActive   uintptr = 0x1
	audioSessionActive  uint32  = 1

	audiblePeakFloor   float32       = 0.00015
	audioSilenceHold   time.Duration = 12 * time.Second
	audioCacheMinFresh time.Duration = 900 * time.Millisecond
)

var (
	recentAudibleMu sync.Mutex
	recentAudibleAt = make(map[uint32]time.Time, 16)

	audioCacheMu    sync.Mutex
	audioCacheAt    time.Time
	audioCacheValue map[uint32]struct{}
	audioCacheSeq   uint64
	audioScanSeq    atomic.Uint64
	audioRefreshing atomic.Bool
	queryAudioPIDs  = QueryActiveAudioPIDs
)

func vtblMethod(obj uintptr, index uintptr) uintptr {
	vtbl := *(*uintptr)(nativePtr(obj))
	return *(*uintptr)(unsafe.Add(nativePtr(vtbl), index*unsafe.Sizeof(uintptr(0))))
}

func comRelease(obj uintptr) {
	if obj != 0 {
		_, _, _ = syscall.SyscallN(vtblMethod(obj, 2), obj)
	}
}

func copyPIDSet(src map[uint32]struct{}) map[uint32]struct{} {
	cp := make(map[uint32]struct{}, len(src))
	for k := range src {
		cp[k] = struct{}{}
	}
	return cp
}

func commitAudioCache(seq uint64, fresh map[uint32]struct{}, copyMap bool) {
	audioCacheMu.Lock()
	if seq > audioCacheSeq {
		audioCacheSeq = seq
		audioCacheAt = time.Now()
		if copyMap {
			audioCacheValue = copyPIDSet(fresh)
		} else {
			audioCacheValue = fresh
		}
	}
	audioCacheMu.Unlock()
}

// WarmupAudioCacheAsync primes the CoreAudio session cache in a background goroutine
// so the first fast-path memory reap never blocks on COM initialization.
func WarmupAudioCacheAsync() {
	if !audioRefreshing.CompareAndSwap(false, true) {
		return
	}
	seq := audioScanSeq.Add(1)
	go func() {
		defer audioRefreshing.Store(false)
		fresh := queryAudioPIDs()
		commitAudioCache(seq, fresh, false)
	}()
}

// QueryActiveAudioPIDsFast returns a copy of active audio PIDs with stale-while-revalidate semantics:
//   - age < staleAfter: immediate cache hit (~0.001 ms).
//   - staleAfter <= age < maxAge: returns cached PIDs immediately AND triggers async refresh.
//   - cold or >= maxAge: performs synchronous scan and updates cache.
func QueryActiveAudioPIDsFast(staleAfter, maxAge time.Duration) map[uint32]struct{} {
	if staleAfter <= 0 {
		staleAfter = 2 * time.Second
	}
	if maxAge < staleAfter {
		maxAge = staleAfter * 3
	}

	audioCacheMu.Lock()
	if audioCacheValue != nil {
		age := time.Since(audioCacheAt)
		if age < maxAge {
			cp := copyPIDSet(audioCacheValue)
			audioCacheMu.Unlock()
			if age >= staleAfter {
				WarmupAudioCacheAsync()
			}
			return cp
		}
	}
	audioCacheMu.Unlock()

	seq := audioScanSeq.Add(1)
	fresh := queryAudioPIDs()
	commitAudioCache(seq, fresh, true)
	return fresh
}

// QueryActiveAudioPIDsCached returns a copy of active audio PIDs, reusing a fresh scan within maxAge.
func QueryActiveAudioPIDsCached(maxAge time.Duration) map[uint32]struct{} {
	if maxAge <= 0 {
		maxAge = audioCacheMinFresh
	}
	return QueryActiveAudioPIDsFast(maxAge, maxAge)
}

// QueryActiveAudioPIDs enumerates ALL active CoreAudio render and capture endpoints:
//   - Capture (microphone/recording) active sessions are always exempted (protects meetings/OBS even during silence).
//   - Render (playback) sessions cross-check IAudioMeterInformation::GetPeakValue with a 12s inter-track silence hold
//     so paused browser/Electron tabs holding silent zombie streams no longer evade reclamation.
func QueryActiveAudioPIDs() map[uint32]struct{} {
	result := make(map[uint32]struct{}, 8)

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, coInitMultithreaded)
	needUninit := hr == sOK || hr == sFalse
	if !needUninit && uint32(hr) != uint32(rpcEChangedMode) {
		return result
	}
	if needUninit {
		defer procCoUninitialize.Call()
	}

	var pEnum uintptr
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)),
		0,
		clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)),
		uintptr(unsafe.Pointer(&pEnum)),
	)
	if hr != sOK || pEnum == 0 {
		return result
	}
	defer comRelease(pEnum)

	now := time.Now()
	activeSessionPIDs := make(map[uint32]bool, 8)
	// Scan every active render endpoint (headphones, DACs, secondary displays, virtual cables)
	collectFlowActivePIDs(pEnum, eRender, false, now, activeSessionPIDs)
	// Scan every active capture endpoint (microphone/meeting/OBS sessions are unconditionally protected)
	collectFlowActivePIDs(pEnum, eCapture, true, now, activeSessionPIDs)

	recentAudibleMu.Lock()
	for pid, heardAt := range recentAudibleAt {
		if now.Sub(heardAt) > audioSilenceHold {
			delete(recentAudibleAt, pid)
			continue
		}
		if _, stillActive := activeSessionPIDs[pid]; stillActive {
			result[pid] = struct{}{}
		}
	}
	for pid, audibleNow := range activeSessionPIDs {
		if audibleNow {
			result[pid] = struct{}{}
		}
	}
	recentAudibleMu.Unlock()

	return result
}

func collectFlowActivePIDs(pEnum uintptr, flow uintptr, alwaysProtectActive bool, now time.Time, activeOut map[uint32]bool) {
	var pCollection uintptr
	hr, _, _ := syscall.SyscallN(
		vtblMethod(pEnum, 3), // IMMDeviceEnumerator::EnumAudioEndpoints
		pEnum,
		flow,
		deviceStateActive,
		uintptr(unsafe.Pointer(&pCollection)),
	)
	if hr != sOK || pCollection == 0 {
		return
	}
	defer comRelease(pCollection)

	var devCount uint32
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pCollection, 3), // IMMDeviceCollection::GetCount
		pCollection,
		uintptr(unsafe.Pointer(&devCount)),
	)
	if hr != sOK || devCount == 0 {
		return
	}

	for d := uint32(0); d < devCount; d++ {
		var pDevice uintptr
		hrDev, _, _ := syscall.SyscallN(
			vtblMethod(pCollection, 4), // IMMDeviceCollection::Item
			pCollection,
			uintptr(d),
			uintptr(unsafe.Pointer(&pDevice)),
		)
		if hrDev != sOK || pDevice == 0 {
			continue
		}
		collectDeviceActivePIDs(pDevice, alwaysProtectActive, now, activeOut)
		comRelease(pDevice)
	}
}

func collectDeviceActivePIDs(pDevice uintptr, alwaysProtectActive bool, now time.Time, activeOut map[uint32]bool) {
	var pMgr2 uintptr
	hr, _, _ := syscall.SyscallN(
		vtblMethod(pDevice, 3),
		pDevice,
		uintptr(unsafe.Pointer(&iidIAudioSessionMgr2)),
		clsctxAll,
		0,
		uintptr(unsafe.Pointer(&pMgr2)),
	)
	if hr != sOK || pMgr2 == 0 {
		return
	}
	defer comRelease(pMgr2)

	var pSessEnum uintptr
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pMgr2, 5),
		pMgr2,
		uintptr(unsafe.Pointer(&pSessEnum)),
	)
	if hr != sOK || pSessEnum == 0 {
		return
	}
	defer comRelease(pSessEnum)

	var count int32
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pSessEnum, 3),
		pSessEnum,
		uintptr(unsafe.Pointer(&count)),
	)
	if hr != sOK || count <= 0 {
		return
	}

	for i := int32(0); i < count; i++ {
		var pCtrl uintptr
		hr, _, _ = syscall.SyscallN(
			vtblMethod(pSessEnum, 4),
			pSessEnum,
			uintptr(i),
			uintptr(unsafe.Pointer(&pCtrl)),
		)
		if hr != sOK || pCtrl == 0 {
			continue
		}

		var state uint32
		hrState, _, _ := syscall.SyscallN(
			vtblMethod(pCtrl, 3),
			pCtrl,
			uintptr(unsafe.Pointer(&state)),
		)
		if hrState == sOK && state == audioSessionActive {
			var pid uint32
			var pCtrl2 uintptr
			hrQI, _, _ := syscall.SyscallN(
				vtblMethod(pCtrl, 0),
				pCtrl,
				uintptr(unsafe.Pointer(&iidIAudioSessionCtrl2)),
				uintptr(unsafe.Pointer(&pCtrl2)),
			)
			if hrQI == sOK && pCtrl2 != 0 {
				_, _, _ = syscall.SyscallN(
					vtblMethod(pCtrl2, 14),
					pCtrl2,
					uintptr(unsafe.Pointer(&pid)),
				)
				comRelease(pCtrl2)
			}

			if pid != 0 {
				audible := true
				if !alwaysProtectActive {
					// Query IAudioMeterInformation on playback sessions to distinguish real sound from silent zombie streams.
					var pMeter uintptr
					hrMeter, _, _ := syscall.SyscallN(
						vtblMethod(pCtrl, 0),
						pCtrl,
						uintptr(unsafe.Pointer(&iidIAudioMeterInfo)),
						uintptr(unsafe.Pointer(&pMeter)),
					)
					if hrMeter == sOK && pMeter != 0 {
						var peak float32
						hrPeak, _, _ := syscall.SyscallN(
							vtblMethod(pMeter, 3), // IAudioMeterInformation::GetPeakValue
							pMeter,
							uintptr(unsafe.Pointer(&peak)),
						)
						if hrPeak == sOK {
							audible = peak >= audiblePeakFloor
						}
						comRelease(pMeter)
					}
				}

				if audible {
					activeOut[pid] = true
					recentAudibleMu.Lock()
					recentAudibleAt[pid] = now
					recentAudibleMu.Unlock()
				} else if _, alreadyTrue := activeOut[pid]; !alreadyTrue {
					activeOut[pid] = false
				}
			}
		}
		comRelease(pCtrl)
	}
}
