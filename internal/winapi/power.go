//go:build windows && amd64

package winapi

import (
	"fmt"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	modPowrProf = syscall.NewLazyDLL("powrprof.dll")

	procGetSystemPowerStatus        = modKernel32.NewProc("GetSystemPowerStatus")
	procLocalFree                   = modKernel32.NewProc("LocalFree")
	procCallNtPowerInformation      = modPowrProf.NewProc("CallNtPowerInformation")
	procPowerSettingRegisterNotif   = modPowrProf.NewProc("PowerSettingRegisterNotification")
	procPowerSettingUnregisterNotif = modPowrProf.NewProc("PowerSettingUnregisterNotification")
	procPowerGetActualOverlayScheme      = modPowrProf.NewProc("PowerGetActualOverlayScheme")
	procPowerSetActiveOverlayScheme      = modPowrProf.NewProc("PowerSetActiveOverlayScheme")
	procPowerGetUserConfiguredACPowerMode = modPowrProf.NewProc("PowerGetUserConfiguredACPowerMode")
	procPowerGetUserConfiguredDCPowerMode = modPowrProf.NewProc("PowerGetUserConfiguredDCPowerMode")
	procPowerSetUserConfiguredACPowerMode = modPowrProf.NewProc("PowerSetUserConfiguredACPowerMode")
	procPowerSetUserConfiguredDCPowerMode = modPowrProf.NewProc("PowerSetUserConfiguredDCPowerMode")
	procPowerGetActiveScheme             = modPowrProf.NewProc("PowerGetActiveScheme")
	procPowerSetActiveScheme        = modPowrProf.NewProc("PowerSetActiveScheme")
	procPowerReadDCValueIndex       = modPowrProf.NewProc("PowerReadDCValueIndex")
	procPowerWriteDCValueIndex      = modPowrProf.NewProc("PowerWriteDCValueIndex")
	procEnumDisplaySettingsW        = modUser32.NewProc("EnumDisplaySettingsW")
	procChangeDisplaySettingsExW    = modUser32.NewProc("ChangeDisplaySettingsExW")
)

// GUID matches Windows GUID ABI (16 bytes).
type GUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	// Power broadcast setting GUIDs (verified from WinNT.h)
	GuidACDCPowerSource            = GUID{0x5D3E9A59, 0xE9D5, 0x4B00, [8]byte{0xA6, 0xBD, 0xFF, 0x34, 0xFF, 0x51, 0x65, 0x48}}
	GuidBatteryPercentageRemaining = GUID{0xA7AD8041, 0xB45A, 0x4CAE, [8]byte{0x87, 0xA3, 0xEE, 0xCB, 0xB4, 0x68, 0xA9, 0xE1}}
	GuidPowerSavingStatus          = GUID{0xE00958C0, 0xC213, 0x4ACE, [8]byte{0xAC, 0x77, 0xFE, 0xCC, 0xED, 0x2E, 0xEE, 0xA5}}
	GuidConsoleDisplayState        = GUID{0x6FE69556, 0x704A, 0x47A0, [8]byte{0x8F, 0x24, 0xC2, 0x8D, 0x93, 0x6F, 0xDA, 0x47}}

	// Windows 10/11 Power Mode Overlay GUIDs (Settings -> Power & battery slider)
	GuidOverlayBestPowerEfficiency = GUID{0x961CC777, 0x2547, 0x4F9D, [8]byte{0x81, 0x74, 0x7D, 0x86, 0x18, 0x1B, 0x8A, 0x7A}}
	GuidOverlayBalanced            = GUID{0x00000000, 0x0000, 0x0000, [8]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}}
	GuidOverlayBestPerformance     = GUID{0xDED574B5, 0x45A0, 0x4F42, [8]byte{0x87, 0x37, 0x46, 0x34, 0x5C, 0x09, 0xC2, 0x38}}

	// Processor Power Management GUIDs (verified from Windows SDK winnt.h)
	GuidProcessorSubgroup      = GUID{0x54533251, 0x82BE, 0x4824, [8]byte{0x96, 0xC1, 0x47, 0xB6, 0x0B, 0x74, 0x0D, 0x00}}
	GuidProcessorPerfBoostMode = GUID{0xBE337238, 0x0D82, 0x4146, [8]byte{0xA9, 0x60, 0x4F, 0x37, 0x49, 0xD4, 0x70, 0xC7}}
	GuidProcessorThrottleMax   = GUID{0xBC5038F7, 0x23E0, 0x4960, [8]byte{0x96, 0xDA, 0x33, 0xAB, 0xAF, 0x59, 0x35, 0xEC}}
)

const (
	deviceNotifyCallback   uint32  = 2
	pbtPowerSettingChange  uint32  = 0x8013
	systemBatteryStateInfo uintptr = 5

	// SYSTEM_POWER_CONDITION
	PowerSourceAC  uint32 = 0
	PowerSourceDC  uint32 = 1
	PowerSourceUPS uint32 = 2

	// MONITOR_DISPLAY_STATE
	DisplayStateOff    uint32 = 0
	DisplayStateOn     uint32 = 1
	DisplayStateDimmed uint32 = 2

	enumCurrentSettings uint32 = 0xFFFFFFFF
	dmDisplayFrequency  uint32 = 0x00400000
	dispChangeSuccess   int32  = 0
)

// DevModeW matches Windows x64 DEVMODEW (exact 220 bytes, verified from wingdi.h).
type DevModeW struct {
	DeviceName         [32]uint16
	SpecVersion        uint16
	DriverVersion      uint16
	Size               uint16
	DriverExtra        uint16
	Fields             uint32
	PositionX          int32
	PositionY          int32
	DisplayOrientation uint32
	DisplayFixedOutput uint32
	Color              int16
	Duplex             int16
	YResolution        int16
	TTOption           int16
	Collate            int16
	FormName           [32]uint16
	LogPixels          uint16
	BitsPerPel         uint32
	PelsWidth          uint32
	PelsHeight         uint32
	DisplayFlags       uint32
	DisplayFrequency   uint32
	ICMMethod          uint32
	ICMIntent          uint32
	MediaType          uint32
	DitherType         uint32
	Reserved1          uint32
	Reserved2          uint32
	PanningWidth       uint32
	PanningHeight      uint32
}

type SystemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte // 1 = Windows Battery Saver active
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

// SystemBatteryState matches WinNT.h SYSTEM_BATTERY_STATE (32 bytes).
type SystemBatteryState struct {
	AcOnLine          byte
	BatteryPresent    byte
	Charging          byte
	Discharging       byte
	Spare1            [3]byte
	Tag               byte
	MaxCapacity       uint32
	RemainingCapacity uint32
	Rate              int32  // mW (negative = discharging, positive = charging, -0x80000000 = unknown)
	EstimatedTime     uint32 // seconds
	DefaultAlert1     uint32
	DefaultAlert2     uint32
}

type PowerStateSnapshot struct {
	OnBattery        bool
	HasBattery       bool
	BatteryPercent   int     // 0..100, or -1 if desktop without battery
	BatterySaverOn   bool
	DisplayState     uint32
	DischargeWatts   float64 // >0 when discharging on DC, <0 when charging, 0 if unavailable
	EstimatedMinutes int     // >0 when battery remaining runtime is known
}

type deviceNotifySubscribeParams struct {
	Callback uintptr
	Context  uintptr
}

type powerBroadcastSettingHeader struct {
	PowerSetting GUID
	DataLength   uint32
}

func init() {
	if sz := unsafe.Sizeof(SystemBatteryState{}); sz != 32 {
		panic(fmt.Sprintf("winapi: SystemBatteryState size mismatch: got %d, want 32", sz))
	}
	if sz := unsafe.Sizeof(DevModeW{}); sz != 220 {
		panic(fmt.Sprintf("winapi: DevModeW size mismatch: got %d, want 220", sz))
	}
}

var (
	powerCbOnce          sync.Once
	powerCbPtr           uintptr
	powerSubscribeParams deviceNotifySubscribeParams
	powerSubscriber      struct {
		mu      sync.Mutex
		handler atomic.Pointer[func(setting GUID, dwordVal uint32)]
		handles []uintptr
	}
)

func setPowerNotifyHandler(handler func(setting GUID, dwordVal uint32)) {
	if handler == nil {
		powerSubscriber.handler.Store(nil)
		return
	}
	fn := handler
	powerSubscriber.handler.Store(&fn)
}

func powerNotifyRoutine(context uintptr, changeType uint32, settingPtr uintptr) uintptr {
	if changeType != pbtPowerSettingChange || settingPtr == 0 {
		return 0
	}
	base := nativePtr(settingPtr)
	hdr := (*powerBroadcastSettingHeader)(base)
	if hdr.DataLength < 4 {
		return 0
	}
	val := *(*uint32)(unsafe.Add(base, unsafe.Sizeof(powerBroadcastSettingHeader{})))

	if fnPtr := powerSubscriber.handler.Load(); fnPtr != nil {
		if fn := *fnPtr; fn != nil {
			fn(hdr.PowerSetting, val)
		}
	}
	return 0
}

// QuerySystemPower reads desktop/laptop AC/DC status, battery %, live milliwatt discharge rate,
// and estimated remaining battery runtime with zero WMI overhead.
func QuerySystemPower() PowerStateSnapshot {
	var sps SystemPowerStatus
	r1, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&sps)))
	if r1 == 0 {
		return PowerStateSnapshot{BatteryPercent: -1, DisplayState: DisplayStateOn}
	}
	hasBat := (sps.BatteryFlag & 128) == 0 && sps.BatteryFlag != 255
	pct := -1
	if hasBat && sps.BatteryLifePercent <= 100 {
		pct = int(sps.BatteryLifePercent)
	}

	snap := PowerStateSnapshot{
		OnBattery:      sps.ACLineStatus == 0 && hasBat,
		HasBattery:     hasBat,
		BatteryPercent: pct,
		BatterySaverOn: sps.SystemStatusFlag == 1,
		DisplayState:   DisplayStateOn,
	}

	if sps.BatteryLifeTime != 0xFFFFFFFF && sps.BatteryLifeTime > 0 {
		snap.EstimatedMinutes = int(sps.BatteryLifeTime / 60)
	}

	if hasBat {
		var sbs SystemBatteryState
		status, _, _ := procCallNtPowerInformation.Call(
			systemBatteryStateInfo,
			0,
			0,
			uintptr(unsafe.Pointer(&sbs)),
			unsafe.Sizeof(sbs),
		)
		if status == StatusSuccess {
			if snap.EstimatedMinutes <= 0 && sbs.EstimatedTime != 0xFFFFFFFF && sbs.EstimatedTime > 0 {
				snap.EstimatedMinutes = int(sbs.EstimatedTime / 60)
			}
			if uint32(sbs.Rate) != 0x80000000 && sbs.Rate != 0 {
				if sbs.Rate < 0 {
					snap.DischargeWatts = float64(-sbs.Rate) / 1000.0
					if snap.EstimatedMinutes <= 0 && sbs.RemainingCapacity > 0 {
						snap.EstimatedMinutes = int((uint64(sbs.RemainingCapacity) * 60) / uint64(-sbs.Rate))
					}
				} else if sbs.Charging != 0 {
					snap.DischargeWatts = -float64(sbs.Rate) / 1000.0
				}
			}
		}
	}
	return snap
}

func registerPowerSettingNotif(g *GUID) (uintptr, bool) {
	var hReg uintptr
	ret, _, _ := procPowerSettingRegisterNotif.Call(
		uintptr(unsafe.Pointer(g)),
		uintptr(deviceNotifyCallback),
		uintptr(unsafe.Pointer(&powerSubscribeParams)),
		uintptr(unsafe.Pointer(&hReg)),
	)
	return hReg, ret == 0 && hReg != 0
}

func unregisterPowerSettingNotif(h uintptr) {
	_, _, _ = procPowerSettingUnregisterNotif.Call(h)
}

func subscribePowerNotificationsWith(
	handler func(setting GUID, dwordVal uint32),
	registerFn func(*GUID) (uintptr, bool),
) error {
	powerSubscriber.mu.Lock()
	defer powerSubscriber.mu.Unlock()

	if len(powerSubscriber.handles) > 0 {
		setPowerNotifyHandler(handler)
		return nil
	}

	setPowerNotifyHandler(handler)

	guids := []*GUID{
		&GuidACDCPowerSource,
		&GuidBatteryPercentageRemaining,
		&GuidPowerSavingStatus,
		&GuidConsoleDisplayState,
	}

	for _, g := range guids {
		if hReg, ok := registerFn(g); ok {
			powerSubscriber.handles = append(powerSubscriber.handles, hReg)
		}
	}

	if len(powerSubscriber.handles) == 0 {
		powerSubscriber.handler.Store(nil)
		return fmt.Errorf("PowerSettingRegisterNotification failed to register any callbacks")
	}
	return nil
}

func SubscribePowerNotifications(handler func(setting GUID, dwordVal uint32)) error {
	powerCbOnce.Do(func() {
		powerCbPtr = syscall.NewCallback(powerNotifyRoutine)
		powerSubscribeParams = deviceNotifySubscribeParams{
			Callback: powerCbPtr,
			Context:  0,
		}
	})
	return subscribePowerNotificationsWith(handler, registerPowerSettingNotif)
}

func unsubscribePowerNotificationsWith(unregisterFn func(uintptr)) {
	powerSubscriber.mu.Lock()
	handles := powerSubscriber.handles
	powerSubscriber.handles = nil
	powerSubscriber.handler.Store(nil)
	powerSubscriber.mu.Unlock()

	for _, h := range handles {
		unregisterFn(h)
	}
}

func UnsubscribePowerNotifications() {
	unsubscribePowerNotificationsWith(unregisterPowerSettingNotif)
}

func GetActualOverlayPowerScheme() (GUID, error) {
	var g GUID
	if err := procPowerGetActualOverlayScheme.Find(); err != nil {
		return g, err
	}
	ret, _, _ := procPowerGetActualOverlayScheme.Call(uintptr(unsafe.Pointer(&g)))
	if ret != 0 {
		return g, fmt.Errorf("PowerGetActualOverlayScheme returned 0x%X", uint32(ret))
	}
	return g, nil
}

func SetActiveOverlayPowerScheme(g GUID) error {
	if err := procPowerSetActiveOverlayScheme.Find(); err != nil {
		return err
	}
	ret, _, _ := procPowerSetActiveOverlayScheme.Call(uintptr(unsafe.Pointer(&g)))
	if ret != 0 {
		return fmt.Errorf("PowerSetActiveOverlayScheme returned 0x%X", uint32(ret))
	}
	return nil
}

// HasPerSourcePowerModeAPI reports whether Windows 11 24H2+ explicit AC/DC power mode APIs exist.
func HasPerSourcePowerModeAPI() bool {
	return procPowerGetUserConfiguredACPowerMode.Find() == nil &&
		procPowerGetUserConfiguredDCPowerMode.Find() == nil &&
		procPowerSetUserConfiguredACPowerMode.Find() == nil &&
		procPowerSetUserConfiguredDCPowerMode.Find() == nil
}

// GetDCPowerMode reads the DC (battery) Power Mode GUID, preferring the explicit Win11 24H2+ API
// to avoid races with AC/DC transitions, falling back to PowerGetActualOverlayScheme on older OSes.
func GetDCPowerMode() (GUID, error) {
	if procPowerGetUserConfiguredDCPowerMode.Find() == nil {
		var g GUID
		ret, _, _ := procPowerGetUserConfiguredDCPowerMode.Call(uintptr(unsafe.Pointer(&g)))
		if ret == 0 {
			return g, nil
		}
		return g, fmt.Errorf("PowerGetUserConfiguredDCPowerMode returned 0x%X", uint32(ret))
	}
	return GetActualOverlayPowerScheme()
}

func setPowerModeWith(
	perSourceFound bool,
	callPerSource func(GUID) uintptr,
	apiName string,
	fallback func(GUID) error,
	g GUID,
) error {
	if perSourceFound {
		if ret := callPerSource(g); ret != 0 {
			return fmt.Errorf("%s returned 0x%X", apiName, uint32(ret))
		}
		return nil
	}
	return fallback(g)
}

func setUserConfiguredPowerMode(proc *syscall.LazyProc, apiName string, g GUID) error {
	return setPowerModeWith(
		proc.Find() == nil,
		func(guid GUID) uintptr {
			ret, _, _ := proc.Call(uintptr(unsafe.Pointer(&guid)))
			return ret
		},
		apiName,
		SetActiveOverlayPowerScheme,
		g,
	)
}

// SetDCPowerMode sets the DC (battery) Power Mode GUID explicitly without ever mutating AC mode.
func SetDCPowerMode(g GUID) error {
	return setUserConfiguredPowerMode(
		procPowerSetUserConfiguredDCPowerMode,
		"PowerSetUserConfiguredDCPowerMode",
		g,
	)
}

// GetACPowerMode reads the AC (plugged-in) Power Mode GUID.
func GetACPowerMode() (GUID, error) {
	if procPowerGetUserConfiguredACPowerMode.Find() == nil {
		var g GUID
		ret, _, _ := procPowerGetUserConfiguredACPowerMode.Call(uintptr(unsafe.Pointer(&g)))
		if ret == 0 {
			return g, nil
		}
		return g, fmt.Errorf("PowerGetUserConfiguredACPowerMode returned 0x%X", uint32(ret))
	}
	return GetActualOverlayPowerScheme()
}

// SetACPowerMode sets the AC (plugged-in) Power Mode GUID explicitly.
func SetACPowerMode(g GUID) error {
	return setUserConfiguredPowerMode(
		procPowerSetUserConfiguredACPowerMode,
		"PowerSetUserConfiguredACPowerMode",
		g,
	)
}

func GetPowerModeForSource(onBattery bool) (GUID, error) {
	if onBattery {
		return GetDCPowerMode()
	}
	return GetACPowerMode()
}

func SetPowerModeForSource(onBattery bool, g GUID) error {
	if onBattery {
		return SetDCPowerMode(g)
	}
	return SetACPowerMode(g)
}

// GetActivePowerSchemeGUID returns the active Windows power plan GUID.
func GetActivePowerSchemeGUID() (GUID, error) {
	var pGuid uintptr
	ret, _, _ := procPowerGetActiveScheme.Call(0, uintptr(unsafe.Pointer(&pGuid)))
	if ret != 0 || pGuid == 0 {
		return GUID{}, fmt.Errorf("PowerGetActiveScheme returned 0x%X", uint32(ret))
	}
	defer procLocalFree.Call(pGuid)
	g := *(*GUID)(nativePtr(pGuid))
	return g, nil
}

// ReadProcessorDCSetting reads a DC (battery) DWORD setting under SUB_PROCESSOR for the active power scheme.
func ReadProcessorDCSetting(setting GUID) (scheme GUID, val uint32, err error) {
	scheme, err = GetActivePowerSchemeGUID()
	if err != nil {
		return scheme, 0, err
	}
	ret, _, _ := procPowerReadDCValueIndex.Call(
		0,
		uintptr(unsafe.Pointer(&scheme)),
		uintptr(unsafe.Pointer(&GuidProcessorSubgroup)),
		uintptr(unsafe.Pointer(&setting)),
		uintptr(unsafe.Pointer(&val)),
	)
	if ret != 0 {
		return scheme, 0, fmt.Errorf("PowerReadDCValueIndex returned 0x%X", uint32(ret))
	}
	return scheme, val, nil
}

// WriteProcessorDCSetting writes and activates a DC (battery) DWORD setting under SUB_PROCESSOR.
func WriteProcessorDCSetting(scheme GUID, setting GUID, val uint32) error {
	ret, _, _ := procPowerWriteDCValueIndex.Call(
		0,
		uintptr(unsafe.Pointer(&scheme)),
		uintptr(unsafe.Pointer(&GuidProcessorSubgroup)),
		uintptr(unsafe.Pointer(&setting)),
		uintptr(val),
	)
	if ret != 0 {
		return fmt.Errorf("PowerWriteDCValueIndex returned 0x%X", uint32(ret))
	}
	retAct, _, _ := procPowerSetActiveScheme.Call(0, uintptr(unsafe.Pointer(&scheme)))
	if retAct != 0 {
		return fmt.Errorf("PowerSetActiveScheme returned 0x%X", uint32(retAct))
	}
	return nil
}

// GetCurrentRefreshRateHz queries the primary display's active refresh rate in Hz.
func GetCurrentRefreshRateHz() uint32 {
	var dm DevModeW
	dm.Size = uint16(unsafe.Sizeof(dm))
	r1, _, _ := procEnumDisplaySettingsW.Call(0, uintptr(enumCurrentSettings), uintptr(unsafe.Pointer(&dm)))
	if r1 == 0 {
		return 0
	}
	return dm.DisplayFrequency
}

// SetPrimaryRefreshRateHz dynamically switches the primary display refresh rate without persisting
// to the registry (so a reboot always restores naturally), verifying mode support at the same resolution.
func SetPrimaryRefreshRateHz(targetHz uint32) (prevHz uint32, err error) {
	if targetHz < 30 || targetHz > 480 {
		return 0, fmt.Errorf("invalid refresh rate %d Hz", targetHz)
	}
	var cur DevModeW
	cur.Size = uint16(unsafe.Sizeof(cur))
	r1, _, _ := procEnumDisplaySettingsW.Call(0, uintptr(enumCurrentSettings), uintptr(unsafe.Pointer(&cur)))
	if r1 == 0 {
		return 0, fmt.Errorf("EnumDisplaySettingsW(current) failed")
	}
	prevHz = cur.DisplayFrequency
	if prevHz == targetHz {
		return prevHz, nil
	}

	// Verify the display actually advertises targetHz at the exact same resolution & color depth.
	supported := false
	for idx := uint32(0); idx < 512; idx++ {
		var mode DevModeW
		mode.Size = uint16(unsafe.Sizeof(mode))
		ok, _, _ := procEnumDisplaySettingsW.Call(0, uintptr(idx), uintptr(unsafe.Pointer(&mode)))
		if ok == 0 {
			break
		}
		if mode.PelsWidth == cur.PelsWidth &&
			mode.PelsHeight == cur.PelsHeight &&
			mode.BitsPerPel == cur.BitsPerPel &&
			mode.DisplayFrequency == targetHz {
			supported = true
			break
		}
	}
	if !supported {
		return prevHz, fmt.Errorf("display does not advertise %d Hz at %dx%d", targetHz, cur.PelsWidth, cur.PelsHeight)
	}

	cur.Fields = dmDisplayFrequency
	cur.DisplayFrequency = targetHz
	res, _, _ := procChangeDisplaySettingsExW.Call(0, uintptr(unsafe.Pointer(&cur)), 0, 0, 0)
	if int32(res) != dispChangeSuccess {
		return prevHz, fmt.Errorf("ChangeDisplaySettingsExW(%d Hz) returned %d", targetHz, int32(res))
	}
	return prevHz, nil
}
