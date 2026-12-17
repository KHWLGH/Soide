//go:build windows && amd64

package engine

import (
	"sync"
	"soide/internal/config"
	"soide/internal/winapi"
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
	IOPriority        uint32
	HasIOPriority     bool
	ThrottleCtrlMask  uint32
	ThrottleStateMask uint32
}

// busyEntry serializes per-ProcKey dye/restore transitions across OS calls.
type busyEntry struct {
	ch    chan struct{}
	epoch uint64
}

type procPolicyOps struct {
	openVerified  func(pid uint32, createTime int64) (uintptr, error)
	closeHandle   func(h uintptr)
	getMemPrio    func(h uintptr) (uint32, error)
	setMemPrio    func(h uintptr, prio uint32) error
	getPrioClass  func(h uintptr) uint32
	setPrioClass  func(h uintptr, prioClass uint32) error
	getIoPrio     func(h uintptr) (uint32, error)
	setIoPrio     func(h uintptr, ioPrio uint32) error
	getPowerThrot func(h uintptr) (winapi.ProcessPowerThrottlingState, error)
	setPowerThrot func(h uintptr, ctrlMask, stateMask uint32) error
}

// Ledger maintains an atomic rollback record of every process and OS power/display setting touched by Soide.
type Ledger struct {
	mu              sync.Mutex
	procs           map[ProcKey]SavedProcState
	keyBusy         map[ProcKey]busyEntry
	closed          bool
	restoreEpoch    uint64
	ecoPrioClass    uint32
	overlayModified bool
	originalOverlay winapi.GUID

	boostModified bool
	boostScheme   winapi.GUID
	originalBoost uint32

	cpuCapModified bool
	cpuCapScheme   winapi.GUID
	originalCPUCap uint32

	hzModified bool
	originalHz uint32

	powerRollbackPath string
	procOps           *procPolicyOps
	powerOps          *powerPolicyOps
}

func NewLedger() *Ledger {
	return &Ledger{
		procs:        make(map[ProcKey]SavedProcState, 128),
		keyBusy:      make(map[ProcKey]busyEntry, 32),
		ecoPrioClass: winapi.BelowNormalPriorityClass,
	}
}

func (l *Ledger) ops() procPolicyOps {
	if l.procOps != nil {
		return *l.procOps
	}
	return procPolicyOps{
		openVerified:  winapi.OpenVerifiedProcess,
		closeHandle:   winapi.CloseHandle,
		getMemPrio:    winapi.GetProcessMemoryPriority,
		setMemPrio:    winapi.SetProcessMemoryPriority,
		getPrioClass:  winapi.GetProcessPriorityClass,
		setPrioClass:  winapi.SetProcessPriorityClass,
		getIoPrio:     winapi.GetProcessIOPriority,
		setIoPrio:     winapi.SetProcessIOPriority,
		getPowerThrot: winapi.GetProcessPowerThrottling,
		setPowerThrot: winapi.SetProcessPowerThrottling,
	}
}

func (l *Ledger) acquireKeyLocked(key ProcKey) bool {
	if l.keyBusy == nil {
		l.keyBusy = make(map[ProcKey]busyEntry, 16)
	}
	for {
		if l.closed {
			return false
		}
		busy, ok := l.keyBusy[key]
		if !ok {
			l.keyBusy[key] = busyEntry{ch: make(chan struct{}), epoch: l.restoreEpoch}
			return true
		}
		l.mu.Unlock()
		<-busy.ch
		l.mu.Lock()
	}
}

func (l *Ledger) releaseKeyLocked(key ProcKey) {
	if busy, ok := l.keyBusy[key]; ok {
		delete(l.keyBusy, key)
		close(busy.ch)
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
	ops := l.ops()
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return 0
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

		l.mu.Lock()
		if !l.acquireKeyLocked(key) {
			l.mu.Unlock()
			break
		}
		_, stillDyed := l.procs[key]
		target := l.ecoPrioClass
		if target == 0 {
			target = winapi.BelowNormalPriorityClass
		}
		if !stillDyed {
			l.releaseKeyLocked(key)
			l.mu.Unlock()
			continue
		}
		l.mu.Unlock()

		// Never raise a process that originally ran at BELOW_NORMAL to anything higher;
		// when switching back from IDLE to BELOW_NORMAL, restore BELOW_NORMAL cleanly.
		effTarget := target
		if orig.PriorityClass == winapi.BelowNormalPriorityClass && effTarget != winapi.IdlePriorityClass {
			effTarget = winapi.BelowNormalPriorityClass
		}
		h, err := ops.openVerified(key.PID, key.CreateTime)
		if err == nil && h != 0 {
			if ops.setPrioClass(h, effTarget) == nil {
				updated++
			}
			if ops.setIoPrio != nil && orig.HasIOPriority {
				targetIO := winapi.IoPriorityLow
				if effTarget == winapi.IdlePriorityClass {
					targetIO = winapi.IoPriorityVeryLow
				}
				if orig.IOPriority >= targetIO {
					_ = ops.setIoPrio(h, targetIO)
				}
			}
			ops.closeHandle(h)
		}

		l.mu.Lock()
		l.releaseKeyLocked(key)
		l.mu.Unlock()
	}
	return updated
}

// ApplyBackgroundDye opens a verified least-privilege handle and applies triple background throttling.
func (l *Ledger) ApplyBackgroundDye(key ProcKey) bool {
	ops := l.ops()
	h, err := ops.openVerified(key.PID, key.CreateTime)
	if err != nil || h == 0 {
		return false
	}
	defer ops.closeHandle(h)
	return l.ApplyBackgroundDyeWithHandle(key, h)
}

// ApplyBackgroundDyeWithHandle records original scheduling state and applies triple throttling
// (MemoryPriority=VeryLow + EcoQoS/IgnoreTimer + BelowNormalPriorityClass) using an already-verified handle.
// Only records the process in the rollback ledger if at least one OS policy call succeeds.
func (l *Ledger) ApplyBackgroundDyeWithHandle(key ProcKey, h uintptr) bool {
	if h == 0 {
		return false
	}
	ops := l.ops()

	l.mu.Lock()
	if !l.acquireKeyLocked(key) {
		l.mu.Unlock()
		return false
	}
	startEpoch := l.restoreEpoch
	saved, exists := l.procs[key]
	targetPrio := l.ecoPrioClass
	l.mu.Unlock()

	if targetPrio == 0 {
		targetPrio = winapi.BelowNormalPriorityClass
	}

	if !exists {
		origPrio, errPrio := ops.getMemPrio(h)
		if errPrio != nil || origPrio == 0 {
			origPrio = winapi.MemoryPriorityNormal
		}
		origCPUClass := ops.getPrioClass(h)
		origThrot, _ := ops.getPowerThrot(h)
		var origIO uint32
		var hasIO bool
		if ops.getIoPrio != nil {
			if v, errIO := ops.getIoPrio(h); errIO == nil {
				origIO = v
				hasIO = true
			}
		}

		saved = SavedProcState{
			MemoryPriority:    origPrio,
			PriorityClass:     origCPUClass,
			IOPriority:        origIO,
			HasIOPriority:     hasIO,
			ThrottleCtrlMask:  origThrot.ControlMask,
			ThrottleStateMask: origThrot.StateMask,
		}
	}

	err1 := ops.setMemPrio(h, winapi.MemoryPriorityVeryLow)
	err2 := ops.setPowerThrot(h, winapi.EcoQoSAndTimerMask, winapi.EcoQoSAndTimerMask)
	var err3 error
	// Lower Win32 scheduling class (BELOW_NORMAL or IDLE) without touching HIGH/REALTIME processes.
	canLower := saved.PriorityClass == winapi.NormalPriorityClass ||
		saved.PriorityClass == winapi.AboveNormalPriorityClass ||
		(targetPrio == winapi.IdlePriorityClass && saved.PriorityClass == winapi.BelowNormalPriorityClass)
	if canLower {
		err3 = ops.setPrioClass(h, targetPrio)
	} else {
		err3 = err1 // don't count skipped CPU class change as an independent success
	}

	// 4th governance layer: throttle background disk/NVMe I/O priority (IoPriorityLow / IoPriorityVeryLow)
	// so background indexing/updates/caching never stall foreground I/O queues.
	err4 := err1
	if ops.setIoPrio != nil && saved.HasIOPriority {
		targetIO := winapi.IoPriorityLow
		if targetPrio == winapi.IdlePriorityClass {
			targetIO = winapi.IoPriorityVeryLow
		}
		canLowerIO := saved.IOPriority == winapi.IoPriorityNormal ||
			(targetIO == winapi.IoPriorityVeryLow && saved.IOPriority == winapi.IoPriorityLow)
		if canLowerIO {
			err4 = ops.setIoPrio(h, targetIO)
		}
	}

	if err1 != nil && err2 != nil && err3 != nil && err4 != nil {
		l.mu.Lock()
		l.releaseKeyLocked(key)
		l.mu.Unlock()
		return false
	}

	l.mu.Lock()
	aborted := l.closed || l.restoreEpoch != startEpoch
	if aborted {
		l.mu.Unlock()
		if !exists {
			restoreWithHandle(ops, h, saved)
		}
		l.mu.Lock()
		l.releaseKeyLocked(key)
		l.mu.Unlock()
		return false
	}
	if !exists {
		l.procs[key] = saved
	}
	l.releaseKeyLocked(key)
	l.mu.Unlock()
	return true
}

// RestoreProcess restores a single process back to its original pre-dyed priority, CPU class, and QoS state.
func (l *Ledger) RestoreProcess(key ProcKey) bool {
	ops := l.ops()
	l.mu.Lock()
	if !l.acquireKeyLocked(key) {
		l.mu.Unlock()
		return false
	}
	orig, ok := l.procs[key]
	if !ok {
		l.releaseKeyLocked(key)
		l.mu.Unlock()
		return false
	}
	delete(l.procs, key)
	l.mu.Unlock()

	restored := restoreHandleState(ops, key, orig)

	l.mu.Lock()
	l.releaseKeyLocked(key)
	l.mu.Unlock()
	return restored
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

// RestoreByPID immediately restores any dyed ledger entry matching pid without requiring
// a full NtQuerySystemInformation snapshot first (sub-0.1ms foreground un-throttle path).
func (l *Ledger) RestoreByPID(pid uint32) int {
	if pid == 0 {
		return 0
	}
	l.mu.Lock()
	var matched []ProcKey
	for k := range l.procs {
		if k.PID == pid {
			matched = append(matched, k)
		}
	}
	l.mu.Unlock()
	if len(matched) == 0 {
		return 0
	}
	return l.RestoreSubtree(matched)
}

// RestoreMatching restores every dyed process for which pred returns true.
func (l *Ledger) RestoreMatching(pred func(ProcKey) bool) int {
	if pred == nil {
		return 0
	}
	ops := l.ops()
	type restoreTarget struct {
		key  ProcKey
		orig SavedProcState
	}

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return 0
	}
	for {
		var waitCh chan struct{}
		for k, busy := range l.keyBusy {
			if pred(k) {
				waitCh = busy.ch
				break
			}
		}
		if waitCh == nil {
			break
		}
		l.mu.Unlock()
		<-waitCh
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return 0
		}
	}

	var targets []restoreTarget
	for k, v := range l.procs {
		if pred(k) {
			targets = append(targets, restoreTarget{key: k, orig: v})
			delete(l.procs, k)
			l.keyBusy[k] = busyEntry{ch: make(chan struct{}), epoch: l.restoreEpoch}
		}
	}
	l.mu.Unlock()

	restored := 0
	for _, t := range targets {
		if restoreHandleState(ops, t.key, t.orig) {
			restored++
		}
	}

	l.mu.Lock()
	for _, t := range targets {
		l.releaseKeyLocked(t.key)
	}
	l.mu.Unlock()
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
			if _, busy := l.keyBusy[k]; !busy {
				delete(l.procs, k)
			}
		}
	}
	l.mu.Unlock()
}

func (l *Ledger) SwitchToBatteryOverlay() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	pOps := l.powerOpsOrDefault()

	if !l.overlayModified {
		cur, err := pOps.getDCPowerMode()
		if err != nil {
			return false
		}
		if cur == winapi.GuidOverlayBestPowerEfficiency {
			return true
		}
		l.originalOverlay = cur
		l.overlayModified = true
		l.persistPowerJournalLocked()
		if err := pOps.setDCPowerMode(winapi.GuidOverlayBestPowerEfficiency); err != nil {
			l.overlayModified = false
			l.originalOverlay = winapi.GUID{}
			l.persistPowerJournalLocked()
			return false
		}
		return true
	}
	// Re-assert Best Power Efficiency in case an earlier legacy transition was overwritten by OS.
	_ = pOps.setDCPowerMode(winapi.GuidOverlayBestPowerEfficiency)
	return true
}

func (l *Ledger) RestoreOverlayPowerScheme() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.overlayModified {
		return false
	}
	pOps := l.powerOpsOrDefault()
	if err := pOps.setDCPowerMode(l.originalOverlay); err != nil && isAccessDeniedPowerErr(err) {
		return false
	}
	l.overlayModified = false
	l.originalOverlay = winapi.GUID{}
	l.persistPowerJournalLocked()
	return true
}

// ClearOverlayTracking forgets auto-switched DC overlay state when the user explicitly selects a mode.
func (l *Ledger) ClearOverlayTracking() {
	l.mu.Lock()
	if l.overlayModified {
		l.overlayModified = false
		l.originalOverlay = winapi.GUID{}
		l.persistPowerJournalLocked()
	}
	l.mu.Unlock()
}

// DisableCPUBoostOnBattery sets PERFBOOSTMODE=0 (Disabled) on DC and remembers the original value.
func (l *Ledger) DisableCPUBoostOnBattery() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}

	if l.boostModified {
		return true
	}
	pOps := l.powerOpsOrDefault()
	scheme, orig, err := pOps.readProcDC(winapi.GuidProcessorPerfBoostMode)
	if err != nil {
		return false
	}
	if orig == 0 {
		return true // already disabled
	}
	l.boostScheme = scheme
	l.originalBoost = orig
	l.boostModified = true
	l.persistPowerJournalLocked()
	if err := pOps.writeProcDC(scheme, winapi.GuidProcessorPerfBoostMode, 0); err != nil {
		l.boostModified = false
		l.boostScheme = winapi.GUID{}
		l.originalBoost = 0
		l.persistPowerJournalLocked()
		return false
	}
	return true
}

func (l *Ledger) RestoreCPUBoost() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.boostModified {
		return false
	}
	pOps := l.powerOpsOrDefault()
	if err := pOps.writeProcDC(l.boostScheme, winapi.GuidProcessorPerfBoostMode, l.originalBoost); err != nil && isAccessDeniedPowerErr(err) {
		return false
	}
	l.boostModified = false
	l.boostScheme = winapi.GUID{}
	l.originalBoost = 0
	l.persistPowerJournalLocked()
	return true
}

// ApplyCPUMaxStateOnBattery caps PROCTHROTTLEMAX on DC (50..99) and remembers the original value.
func (l *Ledger) ApplyCPUMaxStateOnBattery(pct uint32) bool {
	if pct >= 100 || pct < 50 {
		return l.RestoreCPUMaxState()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	pOps := l.powerOpsOrDefault()

	if !l.cpuCapModified {
		scheme, orig, err := pOps.readProcDC(winapi.GuidProcessorThrottleMax)
		if err != nil {
			return false
		}
		if orig == pct {
			return true
		}
		l.cpuCapScheme = scheme
		l.originalCPUCap = orig
		l.cpuCapModified = true
		l.persistPowerJournalLocked()
		if err := pOps.writeProcDC(scheme, winapi.GuidProcessorThrottleMax, pct); err != nil {
			l.cpuCapModified = false
			l.cpuCapScheme = winapi.GUID{}
			l.originalCPUCap = 0
			l.persistPowerJournalLocked()
			return false
		}
		return true
	}
	_ = pOps.writeProcDC(l.cpuCapScheme, winapi.GuidProcessorThrottleMax, pct)
	return true
}

func (l *Ledger) RestoreCPUMaxState() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}

	if !l.cpuCapModified {
		return false
	}
	pOps := l.powerOpsOrDefault()
	if err := pOps.writeProcDC(l.cpuCapScheme, winapi.GuidProcessorThrottleMax, l.originalCPUCap); err != nil && isAccessDeniedPowerErr(err) {
		return false
	}
	l.cpuCapModified = false
	l.cpuCapScheme = winapi.GUID{}
	l.originalCPUCap = 0
	l.persistPowerJournalLocked()
	return true
}

// SwitchTo60HzOnBattery drops primary display refresh rate to 60 Hz when currently > 60 Hz.
func (l *Ledger) SwitchTo60HzOnBattery() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}

	if l.hzModified {
		return true
	}
	pOps := l.powerOpsOrDefault()
	cur := pOps.getRefreshHz()
	if cur <= 60 {
		return false
	}
	prev, err := pOps.setRefreshHz(60)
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
	pOps := l.powerOpsOrDefault()
	if l.originalHz > 0 {
		_, _ = pOps.setRefreshHz(l.originalHz)
	}
	l.hzModified = false
	l.originalHz = 0
	return true
}

// RestoreAllProcesses restores every background-dyed process to its original priorities and EcoQoS
// without modifying Windows power overlay, CPU boost, CPU throttle cap, or display refresh rate.
func (l *Ledger) RestoreAllProcesses() int {
	ops := l.ops()
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return 0
	}
	l.restoreEpoch++
	myEpoch := l.restoreEpoch

	for {
		var waitCh chan struct{}
		for k, busy := range l.keyBusy {
			if busy.epoch < myEpoch {
				waitCh = busy.ch
				break
			}
			if _, tracked := l.procs[k]; tracked {
				waitCh = busy.ch
				break
			}
		}
		if waitCh == nil {
			break
		}
		l.mu.Unlock()
		<-waitCh
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return 0
		}
	}

	if len(l.procs) == 0 {
		l.mu.Unlock()
		return 0
	}
	if l.keyBusy == nil {
		l.keyBusy = make(map[ProcKey]busyEntry, len(l.procs))
	}
	snapshot := make(map[ProcKey]SavedProcState, len(l.procs))
	for k, v := range l.procs {
		snapshot[k] = v
		l.keyBusy[k] = busyEntry{ch: make(chan struct{}), epoch: myEpoch}
	}
	l.procs = make(map[ProcKey]SavedProcState)
	l.mu.Unlock()

	restored := 0
	for key, orig := range snapshot {
		if restoreHandleState(ops, key, orig) {
			restored++
		}
	}

	l.mu.Lock()
	for key := range snapshot {
		l.releaseKeyLocked(key)
	}
	l.mu.Unlock()
	return restored
}

func (l *Ledger) RestoreAll() (restoredProcs int, restoredOverlay bool) {
	ops := l.ops()
	l.mu.Lock()
	l.closed = true
	l.restoreEpoch++
	for len(l.keyBusy) > 0 {
		var waitCh chan struct{}
		for _, busy := range l.keyBusy {
			waitCh = busy.ch
			break
		}
		l.mu.Unlock()
		<-waitCh
		l.mu.Lock()
	}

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

	journalPath := l.powerRollbackPath
	pOps := l.powerOpsOrDefault()
	l.mu.Unlock()

	for key, orig := range snapshot {
		if restoreHandleState(ops, key, orig) {
			restoredProcs++
		}
	}

	var left powerRollbackRecord
	if needOverlay {
		if err := pOps.setDCPowerMode(origOverlay); err == nil {
			restoredOverlay = true
		} else if isAccessDeniedPowerErr(err) {
			left.OverlayModified = true
			left.OriginalOverlay = formatGUID(origOverlay)
		}
	}
	if needBoost {
		if err := pOps.writeProcDC(boostScheme, winapi.GuidProcessorPerfBoostMode, origBoost); err != nil && isAccessDeniedPowerErr(err) {
			left.BoostModified = true
			left.BoostScheme = formatGUID(boostScheme)
			left.OriginalBoost = origBoost
		}
	}
	if needCPUCap {
		if err := pOps.writeProcDC(cpuCapScheme, winapi.GuidProcessorThrottleMax, origCPUCap); err != nil && isAccessDeniedPowerErr(err) {
			left.CPUCapModified = true
			left.CPUCapScheme = formatGUID(cpuCapScheme)
			left.OriginalCPUCap = origCPUCap
		}
	}
	if needOverlay || needBoost || needCPUCap {
		_ = writeOrRemovePowerJournal(journalPath, left)
	}
	if needHz && origHz > 0 {
		_, _ = pOps.setRefreshHz(origHz)
	}
	return restoredProcs, restoredOverlay
}

func restoreHandleState(ops procPolicyOps, key ProcKey, orig SavedProcState) bool {
	h, err := ops.openVerified(key.PID, key.CreateTime)
	if err != nil || h == 0 {
		return false
	}
	defer ops.closeHandle(h)
	restoreWithHandle(ops, h, orig)
	return true
}

func restoreWithHandle(ops procPolicyOps, h uintptr, orig SavedProcState) {
	prio := orig.MemoryPriority
	if prio == 0 {
		prio = winapi.MemoryPriorityNormal
	}
	_ = ops.setMemPrio(h, prio)

	if orig.PriorityClass != 0 {
		_ = ops.setPrioClass(h, orig.PriorityClass)
	}

	if ops.setIoPrio != nil && orig.HasIOPriority {
		_ = ops.setIoPrio(h, orig.IOPriority)
	}

	// Reset EcoQoS & timer throttling back to OS-managed defaults first, then re-apply
	// only the bits that were explicitly controlled prior to Soide dyeing.
	_ = ops.setPowerThrot(h, winapi.EcoQoSAndTimerMask, 0)
	_ = ops.setPowerThrot(h, 0, 0)
	if ctrl := orig.ThrottleCtrlMask & winapi.EcoQoSAndTimerMask; ctrl != 0 {
		_ = ops.setPowerThrot(h, ctrl, orig.ThrottleStateMask&ctrl)
	}
}
