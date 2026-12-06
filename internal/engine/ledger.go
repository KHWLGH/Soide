//go:build windows && amd64

package engine

import (
	"sync"
	"veilmem/internal/config"
	"veilmem/internal/winapi"
)

// ProcKey uniquely identifies a process instance, preventing Windows PID reuse collisions.
type ProcKey struct {
	PID        uint32
	CreateTime int64
}

// SavedProcState stores the pre-modification scheduling state of a process for clean rollback.
type SavedProcState struct {
	MemoryPriority    uint32
	PriorityClass     uint32
	ThrottleCtrlMask  uint32
	ThrottleStateMask uint32
}

// Ledger maintains an atomic rollback record of every process and OS power/display setting touched by VeilMem.
type Ledger struct {
	mu              sync.Mutex
	procs           map[ProcKey]SavedProcState
	ecoPrioClass    uint32
	overlayModified bool
	originalOverlay winapi.GUID

	boostModified  bool
	boostScheme    winapi.GUID
	originalBoost  uint32

	cpuCapModified bool
	cpuCapScheme   winapi.GUID
	originalCPUCap uint32

	hzModified bool
	originalHz uint32
}

func NewLedger() *Ledger {
	return &Ledger{
		procs:        make(map[ProcKey]SavedProcState, 128),
		ecoPrioClass: winapi.BelowNormalPriorityClass,
	}
}

// SetEcoPriorityClass configures the Win32 CPU scheduling class applied to dyed background processes
// ("below_normal" -> BELOW_NORMAL_PRIORITY_CLASS, "idle" -> IDLE_PRIORITY_CLASS matching Energy Star X).
func (l *Ledger) SetEcoPriorityClass(mode string) bool {
	target := winapi.BelowNormalPriorityClass
	if mode == config.EcoPriorityIdle {
		target = winapi.IdlePriorityClass
	}
	l.mu.Lock()
	changed := l.ecoPrioClass != target
	l.ecoPrioClass = target
	l.mu.Unlock()
	return changed
}

func (l *Ledger) EcoPriorityClass() uint32 {
	l.mu.Lock()
	c := l.ecoPrioClass
	l.mu.Unlock()
	if c == 0 {
		return winapi.BelowNormalPriorityClass
	}
	return c
}

// ApplyEcoPriorityToExisting updates the Win32 CPU priority class of all currently dyed processes
// without altering their saved pre-dye rollback baseline.
func (l *Ledger) ApplyEcoPriorityToExisting() int {
	l.mu.Lock()
	target := l.ecoPrioClass
	if target == 0 {
		target = winapi.BelowNormalPriorityClass
	}
	snapshot := make(map[ProcKey]SavedProcState, len(l.procs))
	for k, v := range l.procs {
		snapshot[k] = v
	}
	l.mu.Unlock()

	updated := 0
	for key, orig := range snapshot {
		if orig.PriorityClass != winapi.NormalPriorityClass &&
			orig.PriorityClass != winapi.AboveNormalPriorityClass &&
			orig.PriorityClass != winapi.BelowNormalPriorityClass {
			continue
		}
		// Never raise a process that originally ran at BELOW_NORMAL to anything higher;
		// when switching back from IDLE to BELOW_NORMAL, restore BELOW_NORMAL cleanly.
		effTarget := target
		if orig.PriorityClass == winapi.BelowNormalPriorityClass && effTarget != winapi.IdlePriorityClass {
			effTarget = winapi.BelowNormalPriorityClass
		}
		h, err := winapi.OpenVerifiedProcess(key.PID, key.CreateTime)
		if err != nil || h == 0 {
			continue
		}
		if winapi.SetProcessPriorityClass(h, effTarget) == nil {
			updated++
		}
		winapi.CloseHandle(h)
	}
	return updated
}

// ApplyBackgroundDye opens a verified least-privilege handle and applies triple background throttling.
func (l *Ledger) ApplyBackgroundDye(key ProcKey) bool {
	h, err := winapi.OpenVerifiedProcess(key.PID, key.CreateTime)
	if err != nil || h == 0 {
		return false
	}
	defer winapi.CloseHandle(h)
	return l.ApplyBackgroundDyeWithHandle(key, h)
}

// ApplyBackgroundDyeWithHandle records original scheduling state and applies triple throttling
// (MemoryPriority=VeryLow + EcoQoS/IgnoreTimer + BelowNormalPriorityClass) using an already-verified handle.
// Only records the process in the rollback ledger if at least one OS policy call succeeds.
func (l *Ledger) ApplyBackgroundDyeWithHandle(key ProcKey, h uintptr) bool {
	if h == 0 {
		return false
	}

	l.mu.Lock()
	saved, exists := l.procs[key]
	targetPrio := l.ecoPrioClass
	l.mu.Unlock()
	if targetPrio == 0 {
		targetPrio = winapi.BelowNormalPriorityClass
	}

	if !exists {
		origPrio, errPrio := winapi.GetProcessMemoryPriority(h)
		if errPrio != nil || origPrio == 0 {
			origPrio = winapi.MemoryPriorityNormal
		}
		origCPUClass := winapi.GetProcessPriorityClass(h)
		origThrot, _ := winapi.GetProcessPowerThrottling(h)

		saved = SavedProcState{
			MemoryPriority:    origPrio,
			PriorityClass:     origCPUClass,
			ThrottleCtrlMask:  origThrot.ControlMask,
			ThrottleStateMask: origThrot.StateMask,
		}
	}

	err1 := winapi.SetProcessMemoryPriority(h, winapi.MemoryPriorityVeryLow)
	err2 := winapi.SetProcessPowerThrottling(h, winapi.EcoQoSAndTimerMask, winapi.EcoQoSAndTimerMask)
	var err3 error
	// Lower Win32 scheduling class (BELOW_NORMAL or IDLE) without touching HIGH/REALTIME processes.
	canLower := saved.PriorityClass == winapi.NormalPriorityClass ||
		saved.PriorityClass == winapi.AboveNormalPriorityClass ||
		(targetPrio == winapi.IdlePriorityClass && saved.PriorityClass == winapi.BelowNormalPriorityClass)
	if canLower {
		err3 = winapi.SetProcessPriorityClass(h, targetPrio)
	} else {
		err3 = err1 // don't count skipped CPU class change as an independent success
	}

	if err1 != nil && err2 != nil && err3 != nil {
		return false
	}

	if !exists {
		l.mu.Lock()
		if _, raced := l.procs[key]; !raced {
			l.procs[key] = saved
		}
		l.mu.Unlock()
	}
	return true
}

// RestoreProcess restores a single process back to its original pre-dyed priority, CPU class, and QoS state.
func (l *Ledger) RestoreProcess(key ProcKey) bool {
	l.mu.Lock()
	orig, ok := l.procs[key]
	if ok {
		delete(l.procs, key)
	}
	l.mu.Unlock()

	if !ok {
		return false
	}
	return restoreHandleState(key, orig)
}

func (l *Ledger) RestoreSubtree(keys []ProcKey) int {
	restored := 0
	for _, k := range keys {
		if l.RestoreProcess(k) {
			restored++
		}
	}
	return restored
}

// RestoreMatching restores every dyed process for which pred returns true.
func (l *Ledger) RestoreMatching(pred func(ProcKey) bool) int {
	if pred == nil {
		return 0
	}
	l.mu.Lock()
	var targets []struct {
		key  ProcKey
		orig SavedProcState
	}
	for k, v := range l.procs {
		if pred(k) {
			targets = append(targets, struct {
				key  ProcKey
				orig SavedProcState
			}{key: k, orig: v})
			delete(l.procs, k)
		}
	}
	l.mu.Unlock()

	restored := 0
	for _, t := range targets {
		if restoreHandleState(t.key, t.orig) {
			restored++
		}
	}
	return restored
}

func (l *Ledger) IsDyed(key ProcKey) bool {
	l.mu.Lock()
	_, ok := l.procs[key]
	l.mu.Unlock()
	return ok
}

func (l *Ledger) DyedCount() int {
	l.mu.Lock()
	n := len(l.procs)
	l.mu.Unlock()
	return n
}

func (l *Ledger) PruneDead(alive map[ProcKey]struct{}) {
	l.mu.Lock()
	for k := range l.procs {
		if _, ok := alive[k]; !ok {
			delete(l.procs, k)
		}
	}
	l.mu.Unlock()
}

func (l *Ledger) SwitchToBatteryOverlay() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.overlayModified {
		cur, err := winapi.GetDCPowerMode()
		if err != nil {
			return false
		}
		if cur == winapi.GuidOverlayBestPowerEfficiency {
			return true
		}
		if err := winapi.SetDCPowerMode(winapi.GuidOverlayBestPowerEfficiency); err != nil {
			return false
		}
		l.originalOverlay = cur
		l.overlayModified = true
		return true
	}
	// Re-assert Best Power Efficiency in case an earlier legacy transition was overwritten by OS.
	_ = winapi.SetDCPowerMode(winapi.GuidOverlayBestPowerEfficiency)
	return true
}

func (l *Ledger) RestoreOverlayPowerScheme() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.overlayModified {
		return false
	}
	_ = winapi.SetDCPowerMode(l.originalOverlay)
	l.overlayModified = false
	return true
}

// ClearOverlayTracking forgets auto-switched DC overlay state when the user explicitly selects a mode.
func (l *Ledger) ClearOverlayTracking() {
	l.mu.Lock()
	l.overlayModified = false
	l.mu.Unlock()
}

// DisableCPUBoostOnBattery sets PERFBOOSTMODE=0 (Disabled) on DC and remembers the original value.
func (l *Ledger) DisableCPUBoostOnBattery() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.boostModified {
		return true
	}
	scheme, orig, err := winapi.ReadProcessorDCSetting(winapi.GuidProcessorPerfBoostMode)
	if err != nil {
		return false
	}
	if orig == 0 {
		return true // already disabled
	}
	if err := winapi.WriteProcessorDCSetting(scheme, winapi.GuidProcessorPerfBoostMode, 0); err != nil {
		return false
	}
	l.boostScheme = scheme
	l.originalBoost = orig
	l.boostModified = true
	return true
}

func (l *Ledger) RestoreCPUBoost() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.boostModified {
		return false
	}
	_ = winapi.WriteProcessorDCSetting(l.boostScheme, winapi.GuidProcessorPerfBoostMode, l.originalBoost)
	l.boostModified = false
	return true
}

// ApplyCPUMaxStateOnBattery caps PROCTHROTTLEMAX on DC (50..99) and remembers the original value.
func (l *Ledger) ApplyCPUMaxStateOnBattery(pct uint32) bool {
	if pct >= 100 || pct < 50 {
		return l.RestoreCPUMaxState()
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.cpuCapModified {
		scheme, orig, err := winapi.ReadProcessorDCSetting(winapi.GuidProcessorThrottleMax)
		if err != nil {
			return false
		}
		if orig == pct {
			return true
		}
		if err := winapi.WriteProcessorDCSetting(scheme, winapi.GuidProcessorThrottleMax, pct); err != nil {
			return false
		}
		l.cpuCapScheme = scheme
		l.originalCPUCap = orig
		l.cpuCapModified = true
		return true
	}
	_ = winapi.WriteProcessorDCSetting(l.cpuCapScheme, winapi.GuidProcessorThrottleMax, pct)
	return true
}

func (l *Ledger) RestoreCPUMaxState() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.cpuCapModified {
		return false
	}
	_ = winapi.WriteProcessorDCSetting(l.cpuCapScheme, winapi.GuidProcessorThrottleMax, l.originalCPUCap)
	l.cpuCapModified = false
	return true
}

// SwitchTo60HzOnBattery drops primary display refresh rate to 60 Hz when currently > 60 Hz.
func (l *Ledger) SwitchTo60HzOnBattery() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.hzModified {
		return true
	}
	cur := winapi.GetCurrentRefreshRateHz()
	if cur <= 60 {
		return false
	}
	prev, err := winapi.SetPrimaryRefreshRateHz(60)
	if err != nil || prev <= 60 {
		return false
	}
	l.originalHz = prev
	l.hzModified = true
	return true
}

func (l *Ledger) RestoreRefreshRate() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.hzModified {
		return false
	}
	if l.originalHz > 0 {
		_, _ = winapi.SetPrimaryRefreshRateHz(l.originalHz)
	}
	l.hzModified = false
	l.originalHz = 0
	return true
}

// RestoreAllProcesses restores every background-dyed process to its original priorities and EcoQoS
// without modifying Windows power overlay, CPU boost, CPU throttle cap, or display refresh rate.
func (l *Ledger) RestoreAllProcesses() int {
	l.mu.Lock()
	if len(l.procs) == 0 {
		l.mu.Unlock()
		return 0
	}
	snapshot := make(map[ProcKey]SavedProcState, len(l.procs))
	for k, v := range l.procs {
		snapshot[k] = v
	}
	l.procs = make(map[ProcKey]SavedProcState)
	l.mu.Unlock()

	restored := 0
	for key, orig := range snapshot {
		if restoreHandleState(key, orig) {
			restored++
		}
	}
	return restored
}

func (l *Ledger) RestoreAll() (restoredProcs int, restoredOverlay bool) {
	l.mu.Lock()
	snapshot := make(map[ProcKey]SavedProcState, len(l.procs))
	for k, v := range l.procs {
		snapshot[k] = v
	}
	l.procs = make(map[ProcKey]SavedProcState)

	needOverlay := l.overlayModified
	origOverlay := l.originalOverlay
	l.overlayModified = false

	needBoost := l.boostModified
	boostScheme, origBoost := l.boostScheme, l.originalBoost
	l.boostModified = false

	needCPUCap := l.cpuCapModified
	cpuCapScheme, origCPUCap := l.cpuCapScheme, l.originalCPUCap
	l.cpuCapModified = false

	needHz := l.hzModified
	origHz := l.originalHz
	l.hzModified = false
	l.originalHz = 0
	l.mu.Unlock()

	for key, orig := range snapshot {
		if restoreHandleState(key, orig) {
			restoredProcs++
		}
	}
	if needOverlay {
		if err := winapi.SetDCPowerMode(origOverlay); err == nil {
			restoredOverlay = true
		}
	}
	if needBoost {
		_ = winapi.WriteProcessorDCSetting(boostScheme, winapi.GuidProcessorPerfBoostMode, origBoost)
	}
	if needCPUCap {
		_ = winapi.WriteProcessorDCSetting(cpuCapScheme, winapi.GuidProcessorThrottleMax, origCPUCap)
	}
	if needHz && origHz > 0 {
		_, _ = winapi.SetPrimaryRefreshRateHz(origHz)
	}
	return restoredProcs, restoredOverlay
}

func restoreHandleState(key ProcKey, orig SavedProcState) bool {
	h, err := winapi.OpenVerifiedProcess(key.PID, key.CreateTime)
	if err != nil || h == 0 {
		return false
	}
	defer winapi.CloseHandle(h)

	prio := orig.MemoryPriority
	if prio == 0 {
		prio = winapi.MemoryPriorityNormal
	}
	_ = winapi.SetProcessMemoryPriority(h, prio)

	if orig.PriorityClass != 0 {
		_ = winapi.SetProcessPriorityClass(h, orig.PriorityClass)
	}

	if orig.ThrottleCtrlMask == 0 && orig.ThrottleStateMask == 0 {
		_ = winapi.SetProcessPowerThrottling(h, winapi.EcoQoSAndTimerMask, 0)
		_ = winapi.SetProcessPowerThrottling(h, 0, 0)
	} else {
		_ = winapi.SetProcessPowerThrottling(h, winapi.EcoQoSAndTimerMask, orig.ThrottleStateMask&winapi.EcoQoSAndTimerMask)
	}
	return true
}
