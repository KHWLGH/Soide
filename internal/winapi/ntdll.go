//go:build windows && amd64

package winapi

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	modNtdll    = syscall.NewLazyDLL("ntdll.dll")
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modShell32  = syscall.NewLazyDLL("shell32.dll")
	modDwmapi   = syscall.NewLazyDLL("dwmapi.dll")

	procNtQuerySystemInformation   = modNtdll.NewProc("NtQuerySystemInformation")
	procNtSetSystemInformation     = modNtdll.NewProc("NtSetSystemInformation")
	procNtQueryInformationProcess  = modNtdll.NewProc("NtQueryInformationProcess")
	procNtSetInformationProcess    = modNtdll.NewProc("NtSetInformationProcess")
	procNtSetTimerResolution       = modNtdll.NewProc("NtSetTimerResolution")
	procNtQueryTimerResolution     = modNtdll.NewProc("NtQueryTimerResolution")
	procOpenProcess                = modKernel32.NewProc("OpenProcess")
	procCloseHandle                = modKernel32.NewProc("CloseHandle")
	procGetCurrentProcess          = modKernel32.NewProc("GetCurrentProcess")
	procGetProcessTimes            = modKernel32.NewProc("GetProcessTimes")
	procGetPriorityClass           = modKernel32.NewProc("GetPriorityClass")
	procSetPriorityClass           = modKernel32.NewProc("SetPriorityClass")
	procSetProcessInformation      = modKernel32.NewProc("SetProcessInformation")
	procGetProcessInformation      = modKernel32.NewProc("GetProcessInformation")
	procGetProcessWorkingSetSizeEx = modKernel32.NewProc("GetProcessWorkingSetSizeEx")
	procSetProcessWorkingSetSizeEx = modKernel32.NewProc("SetProcessWorkingSetSizeEx")
	procK32EmptyWorkingSet         = modKernel32.NewProc("K32EmptyWorkingSet")
	procK32GetProcessMemoryInfo    = modKernel32.NewProc("K32GetProcessMemoryInfo")
	procGlobalMemoryStatusEx       = modKernel32.NewProc("GlobalMemoryStatusEx")
	procCreateMemoryResourceNotif  = modKernel32.NewProc("CreateMemoryResourceNotification")
	procQueryMemoryResourceNotif   = modKernel32.NewProc("QueryMemoryResourceNotification")
	procCreateEventW               = modKernel32.NewProc("CreateEventW")
	procSetEvent                   = modKernel32.NewProc("SetEvent")
	procWaitForSingleObject        = modKernel32.NewProc("WaitForSingleObject")
	procWaitForMultipleObjects     = modKernel32.NewProc("WaitForMultipleObjects")
	procHeapSetInformation         = modKernel32.NewProc("HeapSetInformation")
	procAttachConsole              = modKernel32.NewProc("AttachConsole")
	procAllocConsole               = modKernel32.NewProc("AllocConsole")
	procGetConsoleWindow           = modKernel32.NewProc("GetConsoleWindow")
	procCreateMutexW               = modKernel32.NewProc("CreateMutexW")
	procGetForegroundWindow        = modUser32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId   = modUser32.NewProc("GetWindowThreadProcessId")
	procEnumChildWindows           = modUser32.NewProc("EnumChildWindows")
	procGetWindowRect              = modUser32.NewProc("GetWindowRect")
	procGetWindowLongPtrW          = modUser32.NewProc("GetWindowLongPtrW")
	procIsZoomed                   = modUser32.NewProc("IsZoomed")
	procGetClassNameW              = modUser32.NewProc("GetClassNameW")
	procGetAsyncKeyState           = modUser32.NewProc("GetAsyncKeyState")
	procMonitorFromWindow          = modUser32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW            = modUser32.NewProc("GetMonitorInfoW")
	procSetWinEventHook            = modUser32.NewProc("SetWinEventHook")
	procUnhookWinEvent             = modUser32.NewProc("UnhookWinEvent")
	procPeekMessageW               = modUser32.NewProc("PeekMessageW")
	procGetMessageW                = modUser32.NewProc("GetMessageW")
	procTranslateMessage           = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW           = modUser32.NewProc("DispatchMessageW")
	procPostThreadMessageW         = modUser32.NewProc("PostThreadMessageW")
	procMessageBoxW                = modUser32.NewProc("MessageBoxW")
	procGetCurrentThreadId         = modKernel32.NewProc("GetCurrentThreadId")
	procShellExecuteW              = modShell32.NewProc("ShellExecuteW")
	procSHQueryUserNotification    = modShell32.NewProc("SHQueryUserNotificationState")
	procDwmGetWindowAttribute      = modDwmapi.NewProc("DwmGetWindowAttribute")
	procGetLogicalDrives           = modKernel32.NewProc("GetLogicalDrives")
	procGetDriveTypeW              = modKernel32.NewProc("GetDriveTypeW")
	procCreateFileW                = modKernel32.NewProc("CreateFileW")
	procFlushFileBuffers           = modKernel32.NewProc("FlushFileBuffers")
)

const (
	StatusSuccess            uintptr = 0x00000000
	StatusInfoLengthMismatch uintptr = 0xC0000004

	// SYSTEM_INFORMATION_CLASS (aligned with System Informer phnt)
	SystemProcessInformationClass         uint32 = 5
	SystemMemoryListInformationClass      uint32 = 80
	SystemFileCacheInformationExClass     uint32 = 81
	SystemCombinePhysicalMemoryInfoClass  uint32 = 130
	SystemRegistryReconciliationInfoClass uint32 = 155

	// SYSTEM_MEMORY_LIST_COMMAND
	MemoryCaptureAccessedBits         uint32 = 0
	MemoryCaptureAndResetAccessedBits uint32 = 1
	MemoryEmptyWorkingSets            uint32 = 2
	MemoryFlushModifiedList           uint32 = 3
	MemoryPurgeStandbyList            uint32 = 4
	MemoryPurgeLowPriorityStandbyList uint32 = 5

	// Process access rights (least-privilege mask: zero VM_READ / VM_WRITE / CREATE_THREAD)
	ProcessSetQuota                uint32 = 0x0100
	ProcessSetInformation          uint32 = 0x0200
	ProcessQueryLimitedInformation uint32 = 0x1000
	LeastPrivProcessAccess         uint32 = ProcessSetQuota | ProcessSetInformation | ProcessQueryLimitedInformation
	QuotaOnlyProcessAccess         uint32 = ProcessSetQuota | ProcessQueryLimitedInformation

	// Win32 CPU scheduling priority classes
	NormalPriorityClass      uint32 = 0x00000020
	IdlePriorityClass        uint32 = 0x00000040
	HighPriorityClass        uint32 = 0x00000080
	RealtimePriorityClass    uint32 = 0x00000100
	BelowNormalPriorityClass uint32 = 0x00004000
	AboveNormalPriorityClass uint32 = 0x00008000

	// PROCESS_INFORMATION_CLASS (Win32 SetProcessInformation / GetProcessInformation)
	ProcessMemoryPriorityClass  uint32 = 0
	ProcessPowerThrottlingClass uint32 = 4

	// Native NTDLL PROCESSINFOCLASS for disk I/O scheduling priority
	ProcessIoPriorityInfoClass uint32 = 33

	// IO_PRIORITY_HINT values for NtQueryInformationProcess / NtSetInformationProcess(ProcessIoPriority)
	IoPriorityVeryLow  uint32 = 0
	IoPriorityLow      uint32 = 1
	IoPriorityNormal   uint32 = 2
	IoPriorityHigh     uint32 = 3
	IoPriorityCritical uint32 = 4

	// Memory priority levels
	MemoryPriorityVeryLow     uint32 = 1
	MemoryPriorityLow         uint32 = 2
	MemoryPriorityMedium      uint32 = 3
	MemoryPriorityBelowNormal uint32 = 4
	MemoryPriorityNormal      uint32 = 5

	// Power throttling flags (EcoQoS + Timer suppression)
	ProcessPowerThrottlingCurrentVersion        uint32 = 1
	ProcessPowerThrottlingExecutionSpeed        uint32 = 0x1
	ProcessPowerThrottlingIgnoreTimerResolution uint32 = 0x4
	EcoQoSAndTimerMask                          uint32 = ProcessPowerThrottlingExecutionSpeed | ProcessPowerThrottlingIgnoreTimerResolution

	// SetProcessWorkingSetSizeEx hard/soft quota flags
	QuotaLimitsHardWSMinEnable  uint32 = 0x00000001
	QuotaLimitsHardWSMinDisable uint32 = 0x00000002
	QuotaLimitsHardWSMaxEnable  uint32 = 0x00000004
	QuotaLimitsHardWSMaxDisable uint32 = 0x00000008
	SoftWorkingSetFlags         uint32 = QuotaLimitsHardWSMinDisable | QuotaLimitsHardWSMaxDisable
	HardMaxWorkingSetFlags      uint32 = QuotaLimitsHardWSMinDisable | QuotaLimitsHardWSMaxEnable

	// LowMemoryResourceNotification & wait constants
	LowMemoryResourceNotification uint32 = 0
	WaitObject0                   uint32 = 0x00000000
	WaitObject1                   uint32 = 0x00000001
	WaitTimeout                   uint32 = 0x00000102
	ProcessSynchronize            uint32 = 0x00100000

	// HeapOptimizeResources
	HeapOptimizeResourcesClass          uint32 = 3
	HeapOptimizeResourcesCurrentVersion uint32 = 1

	// WinEventHook, Monitor, Fullscreen & Message Queue constants
	EventSystemForeground  uint32  = 0x0003
	WinEventOutOfContext   uint32  = 0x0000
	WinEventSkipOwnProc    uint32  = 0x0002
	MonitorDefaultToNull   uintptr = 0x00000000
	WmQuit                 uint32  = 0x0012
	PmNoRemove             uint32  = 0x0000
	SwShowNormal           uintptr = 1
	AttachParentProcess    uintptr = ^uintptr(0) // (DWORD)-1
	gwlStyle               uintptr = ^uintptr(15) // (int)-16
	wsCaption              uintptr = 0x00C00000
	dwmwaExtendedFrameBnds uintptr = 9
	qunsRunningD3DFullScr  uint32  = 3
	qunsPresentationMode   uint32  = 4

	// Volume Modified File Cache flush constants
	driveFixed         uint32  = 3
	genericWrite       uint32  = 0x40000000
	fileShareReadWrite uint32  = 0x00000001 | 0x00000002
	openExisting       uint32  = 3
	invalidHandleValue uintptr = ^uintptr(0)

	// MessageBoxW flags for fatal GUI startup notices
	mbOK          uintptr = 0x00000000
	mbIconWarning uintptr = 0x00000030
	mbTopMost     uintptr = 0x00040000
)

// UnicodeString matches Windows x64 UNICODE_STRING (16 bytes).
type UnicodeString struct {
	Length        uint16
	MaximumLength uint16
	_pad          uint32
	Buffer        *uint16
}

// SystemProcessInformation matches Windows 10/11 x64 SYSTEM_PROCESS_INFORMATION (exact 256 bytes header).
type SystemProcessInformation struct {
	NextEntryOffset              uint32
	NumberOfThreads              uint32
	WorkingSetPrivateSize        int64
	HardFaultCount               uint32
	NumberOfThreadsHighWatermark uint32
	CycleTime                    uint64
	CreateTime                   int64
	UserTime                     int64
	KernelTime                   int64
	ImageName                    UnicodeString
	BasePriority                 int32
	_pad0                        uint32
	UniqueProcessId              uintptr
	InheritedFromUniqueProcessId uintptr
	HandleCount                  uint32
	SessionId                    uint32
	UniqueProcessKey             uintptr
	PeakVirtualSize              uintptr
	VirtualSize                  uintptr
	PageFaultCount               uint32
	_pad1                        uint32
	PeakWorkingSetSize           uintptr
	WorkingSetSize               uintptr
	QuotaPeakPagedPoolUsage      uintptr
	QuotaPagedPoolUsage          uintptr
	QuotaPeakNonPagedPoolUsage   uintptr
	QuotaNonPagedPoolUsage       uintptr
	PagefileUsage                uintptr
	PeakPagefileUsage            uintptr
	PrivatePageCount             uintptr
	ReadOperationCount           int64
	WriteOperationCount          int64
	OtherOperationCount          int64
	ReadTransferCount            int64
	WriteTransferCount           int64
	OtherTransferCount           int64
}

// SystemMemoryListInformation matches phnt SYSTEM_MEMORY_LIST_INFORMATION on x64.
type SystemMemoryListInformation struct {
	ZeroPageCount             uintptr
	FreePageCount             uintptr
	ModifiedPageCount         uintptr
	ModifiedNoWritePageCount  uintptr
	BadPageCount              uintptr
	PageCountByPriority       [8]uintptr
	RepurposedPagesByPriority [8]uintptr
	ModifiedPageCountPageFile uintptr
}

// SystemFileCacheInformation matches x64 SYSTEM_FILECACHE_INFORMATION.
type SystemFileCacheInformation struct {
	CurrentSize                           uintptr
	PeakSize                              uintptr
	PageFaultCount                        uint32
	_pad0                                 uint32
	MinimumWorkingSet                     uintptr
	MaximumWorkingSet                     uintptr
	CurrentSizeIncludingTransitionInPages uintptr
	PeakSizeIncludingTransitionInPages    uintptr
	TransitionRePurposeCount              uint32
	Flags                                 uint32
}

// MemoryCombineInformationEx matches x64 MEMORY_COMBINE_INFORMATION_EX (24 bytes).
type MemoryCombineInformationEx struct {
	Handle        uintptr
	PagesCombined uintptr
	Flags         uint32
	_pad          uint32
}

type MemoryPriorityInformation struct {
	MemoryPriority uint32
}

type ProcessPowerThrottlingState struct {
	Version     uint32
	ControlMask uint32
	StateMask   uint32
}

type MemoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

type HeapOptimizeResourcesInfo struct {
	Version uint32
	Flags   uint32
}

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type monitorInfo struct {
	Size    uint32
	Monitor winRect
	Work    winRect
	Flags   uint32
}

type Msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	PtX     int32
	PtY     int32
	_pad    uint32
}

func init() {
	if sz := unsafe.Sizeof(SystemProcessInformation{}); sz != 256 {
		panic(fmt.Sprintf("winapi: SystemProcessInformation x64 size mismatch: got %d, want 256", sz))
	}
	if sz := unsafe.Sizeof(MemoryCombineInformationEx{}); sz != 24 {
		panic(fmt.Sprintf("winapi: MemoryCombineInformationEx x64 size mismatch: got %d, want 24", sz))
	}
}

// nativePtr converts an OS/COM unmanaged address to unsafe.Pointer cleanly for go vet.
func nativePtr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

func isInvalidStdHandle(h syscall.Handle) bool {
	return h == 0 || h == syscall.InvalidHandle
}

func getStdHandles() (outH, errH, inH syscall.Handle) {
	outH, _ = syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE)
	errH, _ = syscall.GetStdHandle(syscall.STD_ERROR_HANDLE)
	inH, _ = syscall.GetStdHandle(syscall.STD_INPUT_HANDLE)
	return outH, errH, inH
}

func rebindConsoleStdHandles(outBefore, errBefore, inBefore syscall.Handle) {
	if isInvalidStdHandle(outBefore) {
		if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
			os.Stdout = f
		} else if h, err := syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE); err == nil && !isInvalidStdHandle(h) {
			os.Stdout = os.NewFile(uintptr(h), "/dev/stdout")
		}
	}
	if isInvalidStdHandle(errBefore) {
		if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
			os.Stderr = f
		} else if h, err := syscall.GetStdHandle(syscall.STD_ERROR_HANDLE); err == nil && !isInvalidStdHandle(h) {
			os.Stderr = os.NewFile(uintptr(h), "/dev/stderr")
		}
	}
	if isInvalidStdHandle(inBefore) {
		if f, err := os.OpenFile("CONIN$", os.O_RDONLY, 0); err == nil {
			os.Stdin = f
		} else if h, err := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE); err == nil && !isInvalidStdHandle(h) {
			os.Stdin = os.NewFile(uintptr(h), "/dev/stdin")
		}
	}
}

// AttachParentConsole attaches a windowsgui process to its parent terminal AND rebinds
// Go's os.Stdout / os.Stderr / os.Stdin when they were uninitialized (preserving pipes/redirects).
func AttachParentConsole() bool {
	outBefore, errBefore, inBefore := getStdHandles()

	r1, _, _ := procAttachConsole.Call(AttachParentProcess)
	if r1 == 0 {
		return false
	}

	rebindConsoleStdHandles(outBefore, errBefore, inBefore)
	return true
}

func ensureConsoleWith(
	hasConsoleWindow func() bool,
	attachParent func() bool,
	allocConsole func() bool,
	stdHandles func() (outH, errH, inH syscall.Handle),
	rebind func(outBefore, errBefore, inBefore syscall.Handle),
) bool {
	if hasConsoleWindow() {
		return true
	}
	if attachParent() {
		return true
	}
	outH, errH, inH := stdHandles()
	if !isInvalidStdHandle(outH) || !isInvalidStdHandle(errH) || !isInvalidStdHandle(inH) {
		return false
	}
	if !allocConsole() {
		return false
	}
	rebind(outH, errH, inH)
	return true
}

// EnsureConsole ensures an interactive console exists when running headless without a parent
// console or redirected stdio pipes, allocating a new console and rebinding Go stdio streams.
func EnsureConsole() bool {
	return ensureConsoleWith(
		func() bool {
			hwnd, _, _ := procGetConsoleWindow.Call()
			return hwnd != 0
		},
		AttachParentConsole,
		func() bool {
			r1, _, _ := procAllocConsole.Call()
			return r1 != 0
		},
		getStdHandles,
		rebindConsoleStdHandles,
	)
}

// WaitForPIDExit blocks until target PID terminates (or timeoutMs elapses).
// Used during elevated relaunch so the new admin instance waits cleanly for the previous instance's lock release.
func WaitForPIDExit(pid uint32, timeoutMs uint32) {
	if pid == 0 {
		return
	}
	h, _, _ := procOpenProcess.Call(uintptr(ProcessSynchronize), 0, uintptr(pid))
	if h == 0 {
		return
	}
	defer CloseHandle(h)
	_, _, _ = procWaitForSingleObject.Call(h, uintptr(timeoutMs))
}

// ShowWarningMessageBox displays a native Windows warning dialog for fatal GUI startup errors
// (such as launching the GUI while a -headless daemon already holds the single-instance mutex).
func ShowWarningMessageBox(title, text string) {
	tPtr, errT := syscall.UTF16PtrFromString(title)
	mPtr, errM := syscall.UTF16PtrFromString(text)
	if errT != nil || errM != nil {
		return
	}
	_, _, _ = procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(mPtr)),
		uintptr(unsafe.Pointer(tPtr)),
		mbOK|mbIconWarning|mbTopMost,
	)
	runtime.KeepAlive(tPtr)
	runtime.KeepAlive(mPtr)
}

func RelaunchElevated(exePath string, args string) error {
	verb, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	file, err := syscall.UTF16PtrFromString(exePath)
	if err != nil {
		return err
	}
	var paramsPtr *uint16
	if args != "" {
		paramsPtr, _ = syscall.UTF16PtrFromString(args)
	}
	ret, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(paramsPtr)),
		0,
		SwShowNormal,
	)
	if ret <= 32 {
		return fmt.Errorf("ShellExecuteW(runas) failed (code=%d): %w", ret, callErr)
	}
	return nil
}

func QuerySystemProcessBuffer(buf []byte) ([]byte, error) {
	if len(buf) < 512*1024 {
		buf = make([]byte, 512*1024)
	}
	for {
		var retLen uint32
		status, _, _ := procNtQuerySystemInformation.Call(
			uintptr(SystemProcessInformationClass),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&retLen)),
		)
		if status == StatusSuccess {
			return buf, nil
		}
		if uint32(status) == uint32(StatusInfoLengthMismatch) {
			newCap := int(retLen) + 64*1024
			if newCap <= len(buf) {
				newCap = len(buf) * 2
			}
			buf = make([]byte, newCap)
			continue
		}
		return buf, fmt.Errorf("NtQuerySystemInformation(SystemProcessInformation) failed: 0x%X", uint32(status))
	}
}

func QueryMemoryListInfo() (SystemMemoryListInformation, error) {
	var info SystemMemoryListInformation
	var retLen uint32
	status, _, _ := procNtQuerySystemInformation.Call(
		uintptr(SystemMemoryListInformationClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if status != StatusSuccess {
		return info, fmt.Errorf("NtQuerySystemInformation(SystemMemoryListInformation) failed: 0x%X", uint32(status))
	}
	return info, nil
}

func ExecMemoryListCommand(cmd uint32) error {
	c := cmd
	status, _, _ := procNtSetSystemInformation.Call(
		uintptr(SystemMemoryListInformationClass),
		uintptr(unsafe.Pointer(&c)),
		unsafe.Sizeof(c),
	)
	if status != StatusSuccess {
		return fmt.Errorf("NtSetSystemInformation(cmd=%d) failed: 0x%X", cmd, uint32(status))
	}
	return nil
}

// CombineIdenticalPhysicalPages invokes NtSetSystemInformation(SystemCombinePhysicalMemoryInformation=130)
// to deduplicate identical read-only physical pages across processes with zero disk paging.
func CombineIdenticalPhysicalPages() (uintptr, error) {
	var info MemoryCombineInformationEx
	status, _, _ := procNtSetSystemInformation.Call(
		uintptr(SystemCombinePhysicalMemoryInfoClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if status != StatusSuccess {
		return 0, fmt.Errorf("SystemCombinePhysicalMemoryInformation failed: 0x%X", uint32(status))
	}
	return info.PagesCombined, nil
}

// FlushRegistryCache invokes SystemRegistryReconciliationInformation (155) to release idle registry hive cache.
func FlushRegistryCache() error {
	status, _, _ := procNtSetSystemInformation.Call(
		uintptr(SystemRegistryReconciliationInfoClass),
		0,
		0,
	)
	if status != StatusSuccess {
		return fmt.Errorf("SystemRegistryReconciliationInformation failed: 0x%X", uint32(status))
	}
	return nil
}

func QuerySystemFileCache() (SystemFileCacheInformation, error) {
	var info SystemFileCacheInformation
	var retLen uint32
	status, _, _ := procNtQuerySystemInformation.Call(
		uintptr(SystemFileCacheInformationExClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if status != StatusSuccess {
		return info, fmt.Errorf("NtQuerySystemInformation(SystemFileCacheInformationEx) failed: 0x%X", uint32(status))
	}
	return info, nil
}

func TrimSystemFileCache() error {
	info := SystemFileCacheInformation{
		MinimumWorkingSet: ^uintptr(0),
		MaximumWorkingSet: ^uintptr(0),
	}
	status, _, _ := procNtSetSystemInformation.Call(
		uintptr(SystemFileCacheInformationExClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if status != StatusSuccess {
		return fmt.Errorf("NtSetSystemInformation(SystemFileCacheInformationEx) failed: 0x%X", uint32(status))
	}
	return nil
}

// FixedDriveLetters returns all mounted local fixed drive letters (e.g. ["C", "D"]),
// excluding removable, optical, and network volumes that could stall on flush.
func FixedDriveLetters() []string {
	mask, _, _ := procGetLogicalDrives.Call()
	if mask == 0 {
		return nil
	}
	out := make([]string, 0, 4)
	for i := 0; i < 26; i++ {
		if (mask & (1 << uint(i))) == 0 {
			continue
		}
		letter := string(rune('A' + i))
		root, err := syscall.UTF16PtrFromString(letter + `:\`)
		if err != nil {
			continue
		}
		dt, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(root)))
		if uint32(dt) == driveFixed {
			out = append(out, letter)
		}
	}
	return out
}

// FlushModifiedFileCache flushes modified file-system cache buffers on all local fixed volumes
// via FlushFileBuffers(\\.\X:), matching Mem Reduct v3.5.2+'s "Modified file cache" area.
// Requires Administrator privileges; silently skips locked or inaccessible volumes.
func FlushModifiedFileCache() (int, error) {
	letters := FixedDriveLetters()
	if len(letters) == 0 {
		return 0, fmt.Errorf("no fixed drives found")
	}
	flushed := 0
	var lastErr error
	for _, letter := range letters {
		volPath, err := syscall.UTF16PtrFromString(`\\.\` + letter + `:`)
		if err != nil {
			continue
		}
		h, _, openErr := procCreateFileW.Call(
			uintptr(unsafe.Pointer(volPath)),
			uintptr(genericWrite),
			uintptr(fileShareReadWrite),
			0,
			uintptr(openExisting),
			0,
			0,
		)
		if h == 0 || h == invalidHandleValue {
			lastErr = openErr
			continue
		}
		r1, _, flushErr := procFlushFileBuffers.Call(h)
		CloseHandle(h)
		if r1 != 0 {
			flushed++
		} else {
			lastErr = flushErr
		}
	}
	if flushed == 0 && lastErr != nil {
		return 0, fmt.Errorf("FlushModifiedFileCache failed: %w", lastErr)
	}
	return flushed, nil
}

func QueryGlobalMemoryStatus() (MemoryStatusEx, error) {
	var ms MemoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	r1, _, err := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms)))
	if r1 == 0 {
		return ms, fmt.Errorf("GlobalMemoryStatusEx failed: %w", err)
	}
	return ms, nil
}

func VerifyProcessCreateTime(hProcess uintptr, expectedCreateTime int64) bool {
	if hProcess == 0 || expectedCreateTime <= 0 {
		return false
	}
	var creation, exit, kernel, user int64
	r1, _, _ := procGetProcessTimes.Call(
		hProcess,
		uintptr(unsafe.Pointer(&creation)),
		uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r1 == 0 {
		return false
	}
	return creation == expectedCreateTime
}

func OpenLeastPrivProcess(pid uint32) (uintptr, error) {
	h, _, err := procOpenProcess.Call(uintptr(LeastPrivProcessAccess), 0, uintptr(pid))
	if h == 0 {
		return 0, err
	}
	return h, nil
}

func OpenVerifiedProcess(pid uint32, expectedCreateTime int64) (uintptr, error) {
	h, err := OpenLeastPrivProcess(pid)
	if err != nil || h == 0 {
		return 0, err
	}
	if !VerifyProcessCreateTime(h, expectedCreateTime) {
		CloseHandle(h)
		return 0, fmt.Errorf("PID %d reused or exited", pid)
	}
	return h, nil
}

// OpenVerifiedQuotaProcess requests only PROCESS_SET_QUOTA | PROCESS_QUERY_LIMITED_INFORMATION
// so working-set caps succeed on more sandboxed/restricted processes than full-control masks.
func OpenVerifiedQuotaProcess(pid uint32, expectedCreateTime int64) (uintptr, error) {
	h, _, err := procOpenProcess.Call(uintptr(QuotaOnlyProcessAccess), 0, uintptr(pid))
	if h == 0 {
		return 0, err
	}
	if !VerifyProcessCreateTime(h, expectedCreateTime) {
		CloseHandle(h)
		return 0, fmt.Errorf("PID %d reused or exited", pid)
	}
	return h, nil
}

func CloseHandle(h uintptr) {
	if h != 0 && h != invalidHandleValue {
		_, _, _ = procCloseHandle.Call(h)
	}
}

// TryAcquireInstanceMutex creates or opens a named Win32 mutex for mutual exclusion between
// GUI and headless instances. If the mutex already exists, the opened handle is closed before
// returning an error wrapping syscall.ERROR_ALREADY_EXISTS so no handle is leaked.
func TryAcquireInstanceMutex(name string) (uintptr, error) {
	if strings.TrimSpace(name) == "" {
		return 0, fmt.Errorf("instance mutex name must not be empty")
	}
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	h, _, lastErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	runtime.KeepAlive(namePtr)
	if h == 0 {
		return 0, fmt.Errorf("CreateMutexW(%q) failed: %w", name, lastErr)
	}
	if lastErr == syscall.ERROR_ALREADY_EXISTS {
		CloseHandle(h)
		return 0, fmt.Errorf("instance mutex %q already exists: %w", name, lastErr)
	}
	return h, nil
}

// ReleaseHandle closes a Win32 handle such as one returned by TryAcquireInstanceMutex.
func ReleaseHandle(h uintptr) {
	CloseHandle(h)
}

func GetProcessPriorityClass(hProcess uintptr) uint32 {
	r1, _, _ := procGetPriorityClass.Call(hProcess)
	return uint32(r1)
}

func SetProcessPriorityClass(hProcess uintptr, prioClass uint32) error {
	if prioClass == 0 {
		return nil
	}
	r1, _, err := procSetPriorityClass.Call(hProcess, uintptr(prioClass))
	if r1 == 0 {
		return err
	}
	return nil
}

func GetProcessMemoryPriority(hProcess uintptr) (uint32, error) {
	var info MemoryPriorityInformation
	r1, _, err := procGetProcessInformation.Call(
		hProcess,
		uintptr(ProcessMemoryPriorityClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r1 == 0 {
		return MemoryPriorityNormal, err
	}
	return info.MemoryPriority, nil
}

func SetProcessMemoryPriority(hProcess uintptr, prio uint32) error {
	info := MemoryPriorityInformation{MemoryPriority: prio}
	r1, _, err := procSetProcessInformation.Call(
		hProcess,
		uintptr(ProcessMemoryPriorityClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r1 == 0 {
		return err
	}
	return nil
}

// GetProcessIOPriority queries a process's Windows I/O priority hint via NtQueryInformationProcess(ProcessIoPriority).
func GetProcessIOPriority(hProcess uintptr) (uint32, error) {
	if hProcess == 0 {
		return IoPriorityNormal, fmt.Errorf("invalid process handle")
	}
	var ioPrio uint32
	var retLen uint32
	r1, _, _ := procNtQueryInformationProcess.Call(
		hProcess,
		uintptr(ProcessIoPriorityInfoClass),
		uintptr(unsafe.Pointer(&ioPrio)),
		unsafe.Sizeof(ioPrio),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r1 != StatusSuccess {
		return IoPriorityNormal, fmt.Errorf("NtQueryInformationProcess(ProcessIoPriority) NTSTATUS=0x%08X", uint32(r1))
	}
	return ioPrio, nil
}

// SetProcessIOPriority sets a process's Windows disk/file I/O scheduling priority hint
// via NtSetInformationProcess(ProcessIoPriority). Requires PROCESS_SET_INFORMATION.
func SetProcessIOPriority(hProcess uintptr, ioPrio uint32) error {
	if hProcess == 0 {
		return fmt.Errorf("invalid process handle")
	}
	r1, _, _ := procNtSetInformationProcess.Call(
		hProcess,
		uintptr(ProcessIoPriorityInfoClass),
		uintptr(unsafe.Pointer(&ioPrio)),
		unsafe.Sizeof(ioPrio),
	)
	if r1 != StatusSuccess {
		return fmt.Errorf("NtSetInformationProcess(ProcessIoPriority=%d) NTSTATUS=0x%08X", ioPrio, uint32(r1))
	}
	return nil
}

// QueryTimerResolution returns the platform's (min, max, current) timer resolution in 100ns units
// (note: Windows defines min as coarsest e.g. 156250 = 15.625ms and max as finest e.g. 5000 = 0.5ms).
func QueryTimerResolution() (minRes, maxRes, curRes uint32, err error) {
	r1, _, _ := procNtQueryTimerResolution.Call(
		uintptr(unsafe.Pointer(&minRes)),
		uintptr(unsafe.Pointer(&maxRes)),
		uintptr(unsafe.Pointer(&curRes)),
	)
	if r1 != StatusSuccess {
		return 0, 0, 0, fmt.Errorf("NtQueryTimerResolution NTSTATUS=0x%08X", uint32(r1))
	}
	return minRes, maxRes, curRes, nil
}

// SetTimerResolution requests (set=true) or releases (set=false) a high-precision system timer
// resolution in 100ns units (e.g. 10000 = 1.0 ms) via ntdll!NtSetTimerResolution.
func SetTimerResolution(desired100ns uint32, set bool) (actual100ns uint32, err error) {
	var setFlag uintptr
	if set {
		setFlag = 1
	}
	r1, _, _ := procNtSetTimerResolution.Call(
		uintptr(desired100ns),
		setFlag,
		uintptr(unsafe.Pointer(&actual100ns)),
	)
	if r1 != StatusSuccess {
		return 0, fmt.Errorf("NtSetTimerResolution(%d, %v) NTSTATUS=0x%08X", desired100ns, set, uint32(r1))
	}
	return actual100ns, nil
}

func GetProcessPowerThrottling(hProcess uintptr) (ProcessPowerThrottlingState, error) {
	state := ProcessPowerThrottlingState{Version: ProcessPowerThrottlingCurrentVersion}
	r1, _, err := procGetProcessInformation.Call(
		hProcess,
		uintptr(ProcessPowerThrottlingClass),
		uintptr(unsafe.Pointer(&state)),
		unsafe.Sizeof(state),
	)
	if r1 == 0 {
		return ProcessPowerThrottlingState{Version: ProcessPowerThrottlingCurrentVersion}, err
	}
	return state, nil
}

func SetProcessPowerThrottling(hProcess uintptr, controlMask, stateMask uint32) error {
	state := ProcessPowerThrottlingState{
		Version:     ProcessPowerThrottlingCurrentVersion,
		ControlMask: controlMask,
		StateMask:   stateMask,
	}
	r1, _, err := procSetProcessInformation.Call(
		hProcess,
		uintptr(ProcessPowerThrottlingClass),
		uintptr(unsafe.Pointer(&state)),
		unsafe.Sizeof(state),
	)
	if r1 == 0 {
		return err
	}
	return nil
}

func EmptyProcessWorkingSet(hProcess uintptr) error {
	r1, _, err := procK32EmptyWorkingSet.Call(hProcess)
	if r1 == 0 {
		return err
	}
	return nil
}

type processMemoryCountersEx struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

// QueryProcessWorkingSetBytes queries the live resident WorkingSetSize (in bytes)
// for a process handle opened with PROCESS_QUERY_LIMITED_INFORMATION.
func QueryProcessWorkingSetBytes(hProcess uintptr) (uintptr, error) {
	if hProcess == 0 {
		return 0, fmt.Errorf("invalid process handle")
	}
	var pmc processMemoryCountersEx
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r1, _, err := procK32GetProcessMemoryInfo.Call(
		hProcess,
		uintptr(unsafe.Pointer(&pmc)),
		uintptr(pmc.CB),
	)
	if r1 == 0 {
		return 0, err
	}
	return pmc.WorkingSetSize, nil
}

// SoftTrimProcessWorkingSet immediately trims excess cold pages down to targetMaxBytes while
// keeping the hottest working set resident, then restores the process's original working-set
// quota so it is never permanently capped. Preserves any existing HARDWS_MAX_ENABLE cap.
func SoftTrimProcessWorkingSet(hProcess uintptr, targetMaxBytes uintptr) error {
	const (
		minFloor  = 1024 * 1024 // >= 20 pages floor per Win32 docs
		minTarget = 4 * 1024 * 1024
	)
	if targetMaxBytes < minTarget {
		targetMaxBytes = minTarget
	}
	if origMin, origMax, origFlags, qErr := GetProcessWorkingSetQuota(hProcess); qErr == nil {
		if origFlags&QuotaLimitsHardWSMaxEnable != 0 {
			return EmptyProcessWorkingSet(hProcess)
		}
		if err := HardCapProcessWorkingSet(hProcess, targetMaxBytes); err == nil {
			_ = RestoreProcessWorkingSetQuota(hProcess, origMin, origMax, origFlags)
			return nil
		}
	}
	r1, _, err := procSetProcessWorkingSetSizeEx.Call(
		hProcess,
		minFloor,
		targetMaxBytes,
		uintptr(SoftWorkingSetFlags),
	)
	if r1 == 0 {
		return err
	}
	return nil
}

func GetProcessWorkingSetQuota(hProcess uintptr) (minBytes, maxBytes uintptr, flags uint32, err error) {
	r1, _, callErr := procGetProcessWorkingSetSizeEx.Call(
		hProcess,
		uintptr(unsafe.Pointer(&minBytes)),
		uintptr(unsafe.Pointer(&maxBytes)),
		uintptr(unsafe.Pointer(&flags)),
	)
	if r1 == 0 {
		return 0, 0, 0, callErr
	}
	return minBytes, maxBytes, flags, nil
}

// HardCapProcessWorkingSet configures a kernel-enforced physical RAM (Working Set) ceiling
// using QUOTA_LIMITS_HARDWS_MAX_ENABLE. Excess pages are moved to Standby/Pagefile rather than
// failing virtual allocations, so target applications stay stable without OOM crashes.
func HardCapProcessWorkingSet(hProcess uintptr, maxBytes uintptr) error {
	const (
		minFloor  = 1024 * 1024
		minMaxCap = 4 * 1024 * 1024
	)
	if maxBytes < minMaxCap {
		maxBytes = minMaxCap
	}
	minBytes := uintptr(minFloor)
	if minBytes > maxBytes/4 {
		minBytes = maxBytes / 4
	}
	r1, _, err := procSetProcessWorkingSetSizeEx.Call(
		hProcess,
		minBytes,
		maxBytes,
		uintptr(HardMaxWorkingSetFlags),
	)
	if r1 == 0 {
		return err
	}
	return nil
}

// RestoreProcessWorkingSetQuota removes any Soide-installed hard working-set ceiling and
// restores the process's original working-set quota bounds.
func RestoreProcessWorkingSetQuota(hProcess uintptr, origMin, origMax uintptr, origFlags uint32) error {
	if origMin < 200*1024 {
		origMin = 200 * 1024
	}
	if origMax < origMin+1024*1024 {
		origMax = origMin + 1024*1024
	}
	flags := origFlags
	if flags&QuotaLimitsHardWSMaxEnable == 0 {
		flags |= QuotaLimitsHardWSMaxDisable
	}
	if flags&QuotaLimitsHardWSMinEnable == 0 {
		flags |= QuotaLimitsHardWSMinDisable
	}
	r1, _, err := procSetProcessWorkingSetSizeEx.Call(
		hProcess,
		origMin,
		origMax,
		uintptr(flags),
	)
	if r1 == 0 {
		return err
	}
	return nil
}

var (
	uwpEnumMu     sync.Mutex
	uwpEnumOnce   sync.Once
	uwpEnumCbPtr  uintptr
	uwpHostPID    uint32
	uwpResolvedID uint32
)

func uwpChildEnumProc(childHwnd uintptr, _ uintptr) uintptr {
	var cpid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(childHwnd, uintptr(unsafe.Pointer(&cpid)))
	if cpid != 0 && cpid != uwpHostPID {
		uwpResolvedID = cpid
		return 0 // stop enumeration
	}
	return 1 // continue
}

func resolveForegroundPIDForHwnd(hwnd uintptr) uint32 {
	if hwnd == 0 {
		return 0
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return 0
	}

	// Resolve UWP Store apps hosted inside ApplicationFrameWindow (ApplicationFrameHost.exe).
	var clsBuf [64]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
	if n > 0 && strings.EqualFold(syscall.UTF16ToString(clsBuf[:n]), "ApplicationFrameWindow") {
		uwpEnumOnce.Do(func() {
			uwpEnumCbPtr = syscall.NewCallback(uwpChildEnumProc)
		})
		uwpEnumMu.Lock()
		uwpHostPID = pid
		uwpResolvedID = 0
		_, _, _ = procEnumChildWindows.Call(hwnd, uwpEnumCbPtr, 0)
		resolved := uwpResolvedID
		uwpEnumMu.Unlock()
		if resolved != 0 {
			return resolved
		}
	}
	return pid
}

func GetForegroundPID() uint32 {
	hwnd, _, _ := procGetForegroundWindow.Call()
	return resolveForegroundPIDForHwnd(hwnd)
}

func GetForegroundPIDFromHwnd(hwnd uintptr) uint32 {
	return resolveForegroundPIDForHwnd(hwnd)
}

// IsTaskbarOrTrayClassName reports whether a Win32 window class belongs to the Windows taskbar,
// Windows 11 tray overflow drawer, or MyGo's hidden tray host window.
func IsTaskbarOrTrayClassName(className string) bool {
	switch strings.ToLower(strings.TrimSpace(className)) {
	case "shell_traywnd",
		"shell_secondarytraywnd",
		"notifyiconoverflowwindow",
		"toplevelwindowforoverflowxamlisland",
		"mygoapp":
		return true
	default:
		return false
	}
}

// IsForegroundTaskbarOrOverflow detects whether the current OS foreground window is the Windows
// taskbar/tray overflow drawer (or transiently empty) and the user is NOT pressing Escape.
// Used to distinguish spurious Win11 tray focus bounces from intentional click-away or Escape closes.
func IsForegroundTaskbarOrOverflow() bool {
	const vkEscape = 0x1B
	if procGetAsyncKeyState.Find() == nil {
		st, _, _ := procGetAsyncKeyState.Call(uintptr(vkEscape))
		if uint16(st)&0x8000 != 0 {
			return false
		}
	}
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return true
	}
	var clsBuf [64]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
	if n == 0 {
		return false
	}
	return IsTaskbarOrTrayClassName(syscall.UTF16ToString(clsBuf[:n]))
}

// IsForegroundFullscreenApp detects whether the user is running a fullscreen game, presentation,
// or borderless fullscreen video/app while avoiding false positives on desktop shells or normal
// maximized windows (even when taskbar auto-hide is enabled).
func IsForegroundFullscreenApp() bool {
	var state uint32
	if procSHQueryUserNotification.Find() == nil {
		hr, _, _ := procSHQueryUserNotification.Call(uintptr(unsafe.Pointer(&state)))
		if hr == StatusSuccess && (state == qunsRunningD3DFullScr || state == qunsPresentationMode) {
			return true
		}
	}

	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return false
	}

	var clsBuf [64]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
	if n > 0 {
		cls := strings.ToLower(syscall.UTF16ToString(clsBuf[:n]))
		if cls == "progman" || cls == "workerw" || cls == "shell_traywnd" || cls == "shell_secondarytraywnd" {
			return false
		}
	}

	// Normal maximized window with a title bar (e.g. Chrome/Explorer with auto-hide taskbar) is not fullscreen.
	zoomed, _, _ := procIsZoomed.Call(hwnd)
	if zoomed != 0 {
		style, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlStyle)
		if (style & wsCaption) == wsCaption {
			return false
		}
	}

	var wr winRect
	gotRect := false
	if procDwmGetWindowAttribute.Find() == nil {
		hr, _, _ := procDwmGetWindowAttribute.Call(hwnd, dwmwaExtendedFrameBnds, uintptr(unsafe.Pointer(&wr)), unsafe.Sizeof(wr))
		if hr == StatusSuccess {
			gotRect = true
		}
	}
	if !gotRect {
		r1, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
		if r1 == 0 {
			return false
		}
	}

	hMon, _, _ := procMonitorFromWindow.Call(hwnd, MonitorDefaultToNull)
	if hMon == 0 {
		return false
	}

	var mi monitorInfo
	mi.Size = uint32(unsafe.Sizeof(mi))
	r2, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if r2 == 0 {
		return false
	}

	monW := mi.Monitor.Right - mi.Monitor.Left
	monH := mi.Monitor.Bottom - mi.Monitor.Top
	if monW <= 0 || monH <= 0 {
		return false
	}

	return wr.Left <= mi.Monitor.Left &&
		wr.Top <= mi.Monitor.Top &&
		wr.Right >= mi.Monitor.Right &&
		wr.Bottom >= mi.Monitor.Bottom
}

func CreateLowMemoryNotification() (uintptr, error) {
	h, _, err := procCreateMemoryResourceNotif.Call(uintptr(LowMemoryResourceNotification))
	if h == 0 {
		return 0, err
	}
	return h, nil
}

func IsLowMemorySignaled(hNotif uintptr) bool {
	var state int32
	r1, _, _ := procQueryMemoryResourceNotif.Call(hNotif, uintptr(unsafe.Pointer(&state)))
	return r1 != 0 && state != 0
}

func CreateManualResetEvent() (uintptr, error) {
	h, _, err := procCreateEventW.Call(0, 1, 0, 0)
	if h == 0 {
		return 0, err
	}
	return h, nil
}

func SignalEvent(h uintptr) {
	if h != 0 {
		_, _, _ = procSetEvent.Call(h)
	}
}

func WaitHandleTimeout(h uintptr, timeoutMs uint32) uint32 {
	r1, _, _ := procWaitForSingleObject.Call(h, uintptr(timeoutMs))
	return uint32(r1)
}

// WaitForTwoHandles waits until either h0 or h1 is signaled (returning WaitObject0 / WaitObject1) or timeoutMs elapses.
func WaitForTwoHandles(h0, h1 uintptr, timeoutMs uint32) uint32 {
	handles := [2]uintptr{h0, h1}
	r1, _, _ := procWaitForMultipleObjects.Call(
		2,
		uintptr(unsafe.Pointer(&handles[0])),
		0, // bWaitAll = FALSE
		uintptr(timeoutMs),
	)
	return uint32(r1)
}

func InstallForegroundHook(callbackPtr uintptr) uintptr {
	hHook, _, _ := procSetWinEventHook.Call(
		uintptr(EventSystemForeground),
		uintptr(EventSystemForeground),
		0,
		callbackPtr,
		0,
		0,
		uintptr(WinEventOutOfContext|WinEventSkipOwnProc),
	)
	return hHook
}

func UninstallWinEventHook(hHook uintptr) {
	if hHook != 0 {
		_, _, _ = procUnhookWinEvent.Call(hHook)
	}
}

func EnsureThreadMessageQueue() {
	var msg Msg
	_, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, uintptr(PmNoRemove))
}

func CurrentThreadID() uint32 {
	tid, _, _ := procGetCurrentThreadId.Call()
	return uint32(tid)
}

func PostQuitToThread(threadID uint32) bool {
	if threadID == 0 {
		return false
	}
	r1, _, _ := procPostThreadMessageW.Call(uintptr(threadID), uintptr(WmQuit), 0, 0)
	return r1 != 0
}

func PumpMessageLoop() {
	var msg Msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func OptimizeSelfResources() {
	info := HeapOptimizeResourcesInfo{
		Version: HeapOptimizeResourcesCurrentVersion,
		Flags:   0,
	}
	_, _, _ = procHeapSetInformation.Call(
		0,
		uintptr(HeapOptimizeResourcesClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	hSelf, _, _ := procGetCurrentProcess.Call()
	if hSelf != 0 {
		_, _, _ = procK32EmptyWorkingSet.Call(hSelf)
	}
}
