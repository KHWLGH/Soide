//go:build windows && amd64

package winapi

import (
	"fmt"
	"unsafe"
)

var (
	procCreateJobObjectW         = modKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = modKernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = modKernel32.NewProc("AssignProcessToJobObject")
)

const (
	// AssignProcessToJobObject requires PROCESS_SET_QUOTA | PROCESS_TERMINATE on the target handle.
	// Note: VeilMem NEVER sets JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so target processes are never killed.
	ProcessTerminate                uint32 = 0x0001
	JobAssignProcessAccess          uint32 = ProcessSetQuota | ProcessTerminate | ProcessQueryLimitedInformation
	JobObjectExtendedLimitInfoClass uint32 = 9
	JobObjectLimitProcessMemory     uint32 = 0x00000100
	JobObjectLimitSilentBreakawayOK uint32 = 0x00001000
)

// JobObjectBasicLimitInformation matches x64 JOBOBJECT_BASIC_LIMIT_INFORMATION (64 bytes).
type JobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	_pad0                   uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	_pad1                   uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

// IOCounters matches Windows IO_COUNTERS (48 bytes).
type IOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

// JobObjectExtendedLimitInformation matches x64 JOBOBJECT_EXTENDED_LIMIT_INFORMATION (144 bytes).
type JobObjectExtendedLimitInformation struct {
	BasicLimitInformation JobObjectBasicLimitInformation
	IoInfo                IOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

func init() {
	if sz := unsafe.Sizeof(JobObjectExtendedLimitInformation{}); sz != 144 {
		panic(fmt.Sprintf("winapi: JobObjectExtendedLimitInformation x64 size mismatch: got %d, want 144", sz))
	}
}

func CreateAnonymousJobObject() (uintptr, error) {
	hJob, _, err := procCreateJobObjectW.Call(0, 0)
	if hJob == 0 {
		return 0, fmt.Errorf("CreateJobObjectW failed: %w", err)
	}
	return hJob, nil
}

// SetJobProcessMemoryLimit configures (or clears when maxBytes == 0) per-process private commit cap.
func SetJobProcessMemoryLimit(hJob uintptr, maxBytes uintptr) error {
	var info JobObjectExtendedLimitInformation
	if maxBytes > 0 {
		info.BasicLimitInformation.LimitFlags = JobObjectLimitProcessMemory | JobObjectLimitSilentBreakawayOK
		info.ProcessMemoryLimit = maxBytes
	} else {
		info.BasicLimitInformation.LimitFlags = 0
		info.ProcessMemoryLimit = 0
	}
	r1, _, err := procSetInformationJobObject.Call(
		hJob,
		uintptr(JobObjectExtendedLimitInfoClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r1 == 0 {
		return fmt.Errorf("SetInformationJobObject failed: %w", err)
	}
	return nil
}

// AssignVerifiedPIDToJobObject opens the process handle, verifies CreateTime against PID reuse,
// and assigns it into a nested Job Object.
func AssignVerifiedPIDToJobObject(hJob uintptr, pid uint32, expectedCreateTime int64) error {
	hProc, _, err := procOpenProcess.Call(uintptr(JobAssignProcessAccess), 0, uintptr(pid))
	if hProc == 0 {
		return fmt.Errorf("OpenProcess(pid=%d) for Job failed: %w", pid, err)
	}
	defer CloseHandle(hProc)

	if !VerifyProcessCreateTime(hProc, expectedCreateTime) {
		return fmt.Errorf("PID %d exited or reused before Job assignment", pid)
	}

	r1, _, errAssign := procAssignProcessToJobObject.Call(hJob, hProc)
	if r1 == 0 {
		return fmt.Errorf("AssignProcessToJobObject(pid=%d) failed: %w", pid, errAssign)
	}
	return nil
}
