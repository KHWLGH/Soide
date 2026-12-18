//go:build windows && amd64

package engine

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"soide/internal/config"
	"soide/internal/winapi"
)

type ReapTrigger uint8

const (
	TriggerManual ReapTrigger = iota
	TriggerDeepClean
	TriggerAutoLowMem
	TriggerAutoThreshold
	TriggerAutoInterval
	TriggerISLCStandby
	TriggerGameStandbyGuard
	TriggerSingleArea
)

func (t ReapTrigger) String() string {
	switch t {
	case TriggerManual:
		return "快速清理"
	case TriggerDeepClean:
		return "深度清理"
	case TriggerAutoLowMem:
		return "低内存清理"
	case TriggerAutoThreshold:
		return "自动清理"
	case TriggerAutoInterval:
		return "定时清理"
	case TriggerISLCStandby:
		return "缓存释放"
	case TriggerGameStandbyGuard:
		return "全屏轻清理"
	case TriggerSingleArea:
		return "单项清理"
	default:
		return "内存清理"
	}
}

type ReapReport struct {
	RunID                    uint64
	CompletedAt              time.Time
	Trigger                  ReapTrigger
	CustomLabel              string
	OnBattery                bool
	SkippedStripForDC        bool
	AsyncPostCleanPending    bool
	TotalElapsed             time.Duration
	SnapshotElapsed          time.Duration
	StripElapsed             time.Duration
	PurgeElapsed             time.Duration
	StrippedFullCount        int
	StrippedSoftCount        int
	ExemptCount              int
	CooldownSkippedCount     int
	FileCacheTrimmed         bool
	ModifiedFileCacheFlushed bool
	SystemWSTrimmed          bool
	ModifiedFlushed          bool
	StandbyAllPurged         bool
	CombinedMB               float64
	MemLoadBefore            uint32
	MemLoadAfter             uint32
	UsedBeforeMB             float64
	UsedAfterMB              float64
	FreedUsedMB              float64
	FreeBeforeMB             float64
	FreeAfterMB              float64
	FreedFreeZeroMB          float64
	AvailBeforeMB            float64
	AvailAfterMB             float64
	NetFreedAvailMB          float64
	StandbyBeforeMB          float64
	StandbyAfterMB           float64
	StandbyP0BeforeMB        float64
	StandbyP0AfterMB         float64
}

func (r *ReapReport) DisplayLabel() string {
	if r == nil {
		return "内存清理"
	}
	if r.CustomLabel != "" {
		return r.CustomLabel
	}
	return r.Trigger.String()
}

type trimCandidate struct {
	entry     *ProcEntry
	softOnly  bool
	softRatio int
	noDye     bool
}

type reboundRecord struct {
	preWS         int64
	preFaults     uint32
	preHardFaults uint32
}

// PostCleanUpdate reports additional memory reclaimed during Stage 2 async post-clean
// (ModifiedList flush + follow-up StandbyLow + RegistryCache + Page Combine).
type PostCleanUpdate struct {
	RunID            uint64
	ModifiedFlushed  bool
	RegistryFlushed  bool
	CombinedMB       float64
	MemLoadAfter     uint32
	UsedAfterMB      float64
	FreedUsedMB      float64
	FreeAfterMB      float64
	FreedFreeZeroMB  float64
	AvailAfterMB     float64
	NetFreedAvailMB  float64
	StandbyAfterMB   float64
	StandbyP0AfterMB float64
}

type asyncPostCleanSpec struct {
	runID         uint64
	doModified    bool
	doStandbyLow  bool
	doRegistry    bool
	doCombine     bool
	usedBeforeMB  float64
	freeBeforeMB  float64
	availBeforeMB float64
}

type backoffState struct {
	strikes int
	until   time.Time
}

const (
	reaperWorkerCount         = 16
	minPrivateWSForStripBytes = 4 * 1024 * 1024 // 4 MB floor captures small Electron/browser helpers (sum = 1-2 GB)
	defaultDCConservativePct  = 18.0
	pageSizeBytes             = 4096.0
)

type reaperWinAPIOps struct {
	openVerified      func(pid uint32, createTime int64) (uintptr, error)
	openQuota         func(pid uint32, createTime int64) (uintptr, error)
	closeHandle       func(h uintptr)
	emptyWS           func(h uintptr) error
	softTrimWS        func(h uintptr, targetMaxBytes uintptr) error
	getForegroundPID  func() uint32
	queryGlobalMem    func() (winapi.MemoryStatusEx, error)
	queryMemList      func() (winapi.SystemMemoryListInformation, error)
	execMemList       func(cmd uint32) error
	trimSysFileCache  func() error
	flushModFileCache func() (int, error)
	flushRegCache     func() error
	combinePages      func() (uintptr, error)
}

type Reaper struct {
	snapshotter *Snapshotter
	ledger      *Ledger

	cfgMu             sync.RWMutex
	extGuard          *ExtGuard
	dcConservativePct float64
	acBackgroundEco   bool
	ecoCPUCeilingPct  float64
	areas             config.CleanAreas
	onCombineDone     func(combinedMB float64)
	onPostCleanDone   func(upd PostCleanUpdate)
	recentlyUnfocused func(key ProcKey, window time.Duration) bool

	reboundMu       sync.Mutex
	backoff         map[ProcKey]backoffState
	runSeq          atomic.Uint64
	reaping         atomic.Bool
	combining       atomic.Bool
	postCleanMu     sync.Mutex
	postCleanDone   chan struct{}
	pendingPostSpec *asyncPostCleanSpec

	timerMu       sync.Mutex
	closed        bool
	reboundTimers []*time.Timer

	winOps *reaperWinAPIOps
}

func NewReaper(snapshotter *Snapshotter, ledger *Ledger) *Reaper {
	return &Reaper{
		snapshotter:       snapshotter,
		ledger:            ledger,
		dcConservativePct: defaultDCConservativePct,
		acBackgroundEco:   true,
		ecoCPUCeilingPct:  0,
		areas:             config.DefaultCleanAreas(),
		backoff:           make(map[ProcKey]backoffState, 64),
	}
}

func (r *Reaper) ops() reaperWinAPIOps {
	if r.winOps != nil {
		return *r.winOps
	}
	return reaperWinAPIOps{
		openVerified:      winapi.OpenVerifiedProcess,
		openQuota:         winapi.OpenVerifiedQuotaProcess,
		closeHandle:       winapi.CloseHandle,
		emptyWS:           winapi.EmptyProcessWorkingSet,
		softTrimWS:        winapi.SoftTrimProcessWorkingSet,
		getForegroundPID:  winapi.GetForegroundPID,
		queryGlobalMem:    winapi.QueryGlobalMemoryStatus,
		queryMemList:      winapi.QueryMemoryListInfo,
		execMemList:       winapi.ExecMemoryListCommand,
		trimSysFileCache:  winapi.TrimSystemFileCache,
		flushModFileCache: winapi.FlushModifiedFileCache,
		flushRegCache:     winapi.FlushRegistryCache,
		combinePages:      winapi.CombineIdenticalPhysicalPages,
	}
}

func (r *Reaper) SetExtGuard(extGuard *ExtGuard) {
	r.cfgMu.Lock()
	r.extGuard = extGuard
	r.cfgMu.Unlock()
}

func (r *Reaper) SetACBackgroundEco(enabled bool) {
	r.cfgMu.Lock()
	r.acBackgroundEco = enabled
	r.cfgMu.Unlock()
}

func (r *Reaper) SetEcoCPUCeilingPct(pct float64) {
	if pct < 0 {
		pct = 0
	} else if pct > 50 {
		pct = 50
	}
	r.cfgMu.Lock()
	r.ecoCPUCeilingPct = pct
	r.cfgMu.Unlock()
}

func (r *Reaper) SetDCConservativeAvailPct(pct float64) {
	if pct < 5 {
		pct = 5
	} else if pct > 60 {
		pct = 60
	}
	r.cfgMu.Lock()
	r.dcConservativePct = pct
	r.cfgMu.Unlock()
}

func (r *Reaper) SetEnableMemoryCombine(enable bool) {
	r.cfgMu.Lock()
	r.areas.CombinePages = enable
	r.cfgMu.Unlock()
}

func (r *Reaper) SetCleanAreas(areas config.CleanAreas) {
	r.cfgMu.Lock()
	r.areas = areas
	r.cfgMu.Unlock()
}

func (r *Reaper) SetOnAsyncCombineDone(fn func(combinedMB float64)) {
	r.cfgMu.Lock()
	r.onCombineDone = fn
	r.cfgMu.Unlock()
}

func (r *Reaper) SetOnPostCleanDone(fn func(upd PostCleanUpdate)) {
	r.cfgMu.Lock()
	r.onPostCleanDone = fn
	r.cfgMu.Unlock()
}

func (r *Reaper) SetRecentlyUnfocusedLookup(fn func(key ProcKey, window time.Duration) bool) {
	r.cfgMu.Lock()
	r.recentlyUnfocused = fn
	r.cfgMu.Unlock()
}

func (r *Reaper) IsInCooldown(key ProcKey) bool {
	return r.inCooldown(key, time.Now())
}

func totalStandbyMB(info winapi.SystemMemoryListInformation) float64 {
	var pages uintptr
	for i := 0; i < 8; i++ {
		pages += info.PageCountByPriority[i]
	}
	return float64(pages) * pageSizeBytes / (1024 * 1024)
}

func (r *Reaper) Reap(trigger ReapTrigger, onBattery bool) (*ReapReport, error) {
	return r.ReapAreas(trigger, onBattery, nil, "")
}

// ReapAreas executes a memory reclamation pass according to the trigger mode and cleaning areas:
//   - TriggerGameStandbyGuard: <1ms P0/P1 purge only (zero game stutter).
//   - TriggerISLCStandby: <5ms full Standby purge (ISLC stutter prevention).
//   - TriggerSingleArea: executes exactly the caller-provided areas synchronously (Mem Reduct style).
//   - TriggerManual / Auto*: fast-path parallel WS strip + configured kernel areas, with heavy Page Combining
//     and Registry Flush executed asynchronously off the fast path.
//   - TriggerDeepClean: full 9-area synchronous clean (user WS + kernel MemoryEmptyWorkingSets +
//     SystemFileCache + ModifiedFileCache volume flush + ModifiedList + full Standby P0-P7 + Registry + Combine).
func (r *Reaper) ReapAreas(trigger ReapTrigger, onBattery bool, overrideAreas *config.CleanAreas, customLabel string) (*ReapReport, error) {
	if !r.reaping.CompareAndSwap(false, true) {
		return nil, nil
	}
	defer r.reaping.Store(false)

	ops := r.ops()
	tStart := time.Now()
	memBefore, _ := ops.queryGlobalMem()
	listBefore, _ := ops.queryMemList()

	usedBefore := float64(0)
	if memBefore.TotalPhys >= memBefore.AvailPhys {
		usedBefore = float64(memBefore.TotalPhys-memBefore.AvailPhys) / (1024 * 1024)
	}

	runID := r.runSeq.Add(1)
	report := &ReapReport{
		RunID:             runID,
		Trigger:           trigger,
		CustomLabel:       customLabel,
		OnBattery:         onBattery,
		MemLoadBefore:     memBefore.MemoryLoad,
		UsedBeforeMB:      usedBefore,
		FreeBeforeMB:      float64(listBefore.FreePageCount+listBefore.ZeroPageCount) * pageSizeBytes / (1024 * 1024),
		AvailBeforeMB:     float64(memBefore.AvailPhys) / (1024 * 1024),
		StandbyBeforeMB:   totalStandbyMB(listBefore),
		StandbyP0BeforeMB: float64(listBefore.PageCountByPriority[0]) * pageSizeBytes / (1024 * 1024),
	}

	// Ultra-fast Standby-only guard paths
	if trigger == TriggerGameStandbyGuard {
		tPurge := time.Now()
		_ = ops.execMemList(winapi.MemoryPurgeLowPriorityStandbyList)
		report.PurgeElapsed = time.Since(tPurge)
		r.populateAfterMetrics(report, tStart)
		return report, nil
	}
	if trigger == TriggerISLCStandby {
		tPurge := time.Now()
		if ops.execMemList(winapi.MemoryPurgeStandbyList) == nil {
			report.StandbyAllPurged = true
		}
		report.PurgeElapsed = time.Since(tPurge)
		r.populateAfterMetrics(report, tStart)
		return report, nil
	}

	isDeep := trigger == TriggerDeepClean
	isSingle := trigger == TriggerSingleArea
	isAuto := trigger == TriggerAutoLowMem || trigger == TriggerAutoThreshold || trigger == TriggerAutoInterval

	r.cfgMu.RLock()
	extGuard := r.extGuard
	dcFloorRatio := r.dcConservativePct / 100.0
	acEco := r.acBackgroundEco
	ecoCPUCeiling := r.ecoCPUCeilingPct
	areas := r.areas
	recentFn := r.recentlyUnfocused
	r.cfgMu.RUnlock()
	allowBackgroundDye := onBattery || acEco

	if overrideAreas != nil {
		areas = *overrideAreas
	} else if isDeep {
		areas = config.AllCleanAreas()
	}

	availRatio := 1.0
	if memBefore.TotalPhys > 0 {
		availRatio = float64(memBefore.AvailPhys) / float64(memBefore.TotalPhys)
	}
	skipWSStripForBattery := onBattery && isAuto && availRatio >= dcFloorRatio
	report.SkippedStripForDC = skipWSStripForBattery

	reboundWatch := make(map[ProcKey]reboundRecord, 64)

	// Only take a full process snapshot if we need user-mode WorkingSets stripping.
	if areas.WorkingSets {
		tSnap := time.Now()
		snap, err := r.snapshotter.Capture(true)
		if err != nil {
			return nil, err
		}
		report.SnapshotElapsed = time.Since(tSnap)
		r.ledger.PruneDead(snap.AliveKeys)
		r.pruneBackoff(snap.AliveKeys)

		// Phase 1: Parallel Working-Set Stripping across all non-exempt background processes >= 4 MB
		tStrip := time.Now()
		now := time.Now()

		candidates := make([]trimCandidate, 0, 128)
		for _, p := range snap.Procs {
			noDye := false
			if p.ExemptReason != ExemptNone {
				if p.ExemptReason == ExemptSelfOrSystem && p.SafeSession0Trim {
					// Non-critical Session 0 service: allow safe WS-only trim, never EcoQoS dye.
					noDye = true
				} else {
					report.ExemptCount++
					continue
				}
			}
			if p.PrivateWSBytes < minPrivateWSForStripBytes {
				continue
			}
			// Rebound cooldown only gates automatic background cleans; explicit manual cleans always proceed.
			if isAuto && r.inCooldown(p.Key, now) {
				report.CooldownSkippedCount++
				continue
			}
			// On Standard/Auto, protect busy (>8% CPU) background encoders/compilers from WS thrashing.
			if !isDeep && !isSingle && !p.IsBlacklisted && snap.HasCPUSample && p.CPUPercent >= 8.0 {
				report.ExemptCount++
				continue
			}
			softOnly := !isDeep && !isSingle && !p.IsBlacklisted && snap.HasCPUSample && p.CPUPercent >= 1.5
			softRatio := 50
			// Cold-hot stratification: protect recently-unfocused hot Alt-Tab apps from full page-fault storms.
			if recentFn != nil && !isDeep && !isSingle && !p.IsBlacklisted && !noDye {
				if isAuto {
					if recentFn(p.Key, 30*time.Second) {
						report.ExemptCount++
						continue
					}
					if recentFn(p.Key, 90*time.Second) {
						softOnly = true
						softRatio = 50
					}
				} else if trigger == TriggerManual {
					if recentFn(p.Key, 15*time.Second) {
						softOnly = true
						softRatio = 40
					}
				}
			}
			candidates = append(candidates, trimCandidate{entry: p, softOnly: softOnly, softRatio: softRatio, noDye: noDye})
		}

		// Sort largest hogs first so big wins land immediately.
		if len(candidates) > 1 {
			sort.Slice(candidates, func(i, j int) bool {
				return candidates[i].entry.PrivateWSBytes > candidates[j].entry.PrivateWSBytes
			})
		}

		if len(candidates) > 0 {
			blThrottleFg := r.snapshotter.BlacklistThrottleForeground()
			skippedFg := make([]atomic.Bool, len(candidates))
			var fullCnt, softCnt atomic.Int32
			var wg sync.WaitGroup
			workIdx := atomic.Int32{}

			workers := reaperWorkerCount
			if len(candidates) < workers {
				workers = len(candidates)
			}

			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { _ = recover() }()
					for {
						idx := int(workIdx.Add(1) - 1)
						if idx >= len(candidates) {
							return
						}
						cand := candidates[idx]
						if r.isCandidateForeground(ops, snap, cand.entry, blThrottleFg) {
							skippedFg[idx].Store(true)
							continue
						}

						quotaOnly := false
						h, errOpen := ops.openVerified(cand.entry.Key.PID, cand.entry.Key.CreateTime)
						if (errOpen != nil || h == 0) && ops.openQuota != nil {
							h, errOpen = ops.openQuota(cand.entry.Key.PID, cand.entry.Key.CreateTime)
							quotaOnly = true
						}
						if errOpen != nil || h == 0 {
							continue
						}
						if r.isCandidateForeground(ops, snap, cand.entry, blThrottleFg) {
							skippedFg[idx].Store(true)
							ops.closeHandle(h)
							continue
						}

						shouldDye := !quotaOnly && !cand.noDye && (cand.entry.IsBlacklisted ||
							(allowBackgroundDye && (ecoCPUCeiling <= 0 || !snap.HasCPUSample || cand.entry.CPUPercent < ecoCPUCeiling)))
						dyedHere := false
						if shouldDye && !r.ledger.IsDyed(cand.entry.Key) {
							dyedHere = r.ledger.ApplyBackgroundDyeWithHandle(cand.entry.Key, h)
						}

						if r.isCandidateForeground(ops, snap, cand.entry, blThrottleFg) {
							skippedFg[idx].Store(true)
							ops.closeHandle(h)
							if dyedHere {
								r.ledger.RestoreProcess(cand.entry.Key)
							}
							continue
						}

						if !skipWSStripForBattery {
							capMB := 0
							if extGuard != nil {
								capMB = extGuard.ActiveCapMB(cand.entry.Key)
							}
							if cand.softOnly {
								if capMB > 0 {
									// Never call SoftTrimProcessWorkingSet on ExtGuard-capped processes:
									// EmptyProcessWorkingSet trims pages without altering quota flags.
									if ops.emptyWS(h) == nil {
										softCnt.Add(1)
									}
								} else {
									ratio := cand.softRatio
									if ratio <= 0 || ratio > 90 {
										ratio = 50
									}
									target := cand.entry.WorkingSet * uintptr(ratio) / 100
									if ops.softTrimWS(h, target) == nil {
										softCnt.Add(1)
									}
								}
							} else {
								if ops.emptyWS(h) == nil {
									fullCnt.Add(1)
								}
							}
						}
						ops.closeHandle(h)
					}
				}()
			}
			wg.Wait()

			report.StrippedFullCount = int(fullCnt.Load())
			report.StrippedSoftCount = int(softCnt.Load())

			if !skipWSStripForBattery {
				for idx, c := range candidates {
					if len(reboundWatch) >= 64 {
						break
					}
					if skippedFg[idx].Load() {
						continue
					}
					reboundWatch[c.entry.Key] = reboundRecord{
						preWS:         c.entry.PrivateWSBytes,
						preFaults:     c.entry.PageFaults,
						preHardFaults: c.entry.HardFaults,
					}
				}
			}
		}
		report.StripElapsed = time.Since(tStrip)
	}

	// Phase 2: Kernel Memory Lists & Caches (ordered identically to Mem Reduct v3.5.2+ / WinMemoryCleaner)
	tPurge := time.Now()

	// 2a. Kernel-wide MemoryEmptyWorkingSets (reclaims Session 0 services & system WS)
	if areas.SystemWorkingSet && !skipWSStripForBattery {
		if ops.execMemList(winapi.MemoryEmptyWorkingSets) == nil {
			report.SystemWSTrimmed = true
		}
	}

	// 2b. System File Cache working set trim
	if areas.SystemFileCache && !skipWSStripForBattery {
		if ops.trimSysFileCache() == nil {
			report.FileCacheTrimmed = true
		}
	}

	// 2c. Modified File Cache volume flush (Mem Reduct v3.5.2+: FlushFileBuffers on local fixed volumes)
	if areas.ModifiedFileCache && (!onBattery || isDeep || isSingle) {
		if flushed, errFlush := ops.flushModFileCache(); errFlush == nil && flushed > 0 {
			report.ModifiedFileCacheFlushed = true
		}
	}

	// Serialize synchronous Deep/Single-Area kernel list/cache flushes against any in-flight Stage 2
	// async post-clean so we never execute overlapping CombinePages or FlushModifiedList kernel passes.
	if (isDeep || isSingle) && (areas.ModifiedList || areas.RegistryCache || areas.CombinePages) {
		r.cancelPendingAndWaitAsyncPostClean(10 * time.Second)
	}

	// 2d. Modified Page List flush (synchronous only on Deep/Single-Area; standard/auto runs it
	// asynchronously in Stage 2 when enabled so Stage 1 stays <120ms).
	if areas.ModifiedList && (isDeep || isSingle) {
		if ops.execMemList(winapi.MemoryFlushModifiedList) == nil {
			report.ModifiedFlushed = true
		}
	}

	// 2e. Standby List purge (Full P0-P7 vs Low-Priority P0/P1)
	if areas.StandbyAll {
		if ops.execMemList(winapi.MemoryPurgeStandbyList) == nil {
			report.StandbyAllPurged = true
		}
	} else if areas.StandbyLow {
		_ = ops.execMemList(winapi.MemoryPurgeLowPriorityStandbyList)
	}

	// 2f. Deep Clean and Single-Area runs execute Registry Cache + Page Combine synchronously for complete readout
	if isDeep || isSingle {
		if areas.RegistryCache {
			_ = ops.flushRegCache()
		}
		if areas.CombinePages {
			if pagesCombined, errComb := ops.combinePages(); errComb == nil && pagesCombined > 0 {
				report.CombinedMB = float64(pagesCombined) * pageSizeBytes / (1024 * 1024)
			}
		}
	}
	report.PurgeElapsed = time.Since(tPurge)

	r.populateAfterMetrics(report, tStart)

	// Stage 2 async post-clean (strictly respects user CleanAreas toggles):
	//   - On manual Quick Clean (even on battery), run enabled ModifiedList (+ follow-up StandbyLow),
	//     RegistryCache, and CombinePages asynchronously so Stage 1 stays <120ms while dirty evicted
	//     pages still genuinely drop In-Use RAM shortly after.
	//   - On AC auto-clean, execute enabled ModifiedList / RegistryCache / CombinePages asynchronously.
	if !isDeep && !isSingle {
		doMod := !report.ModifiedFlushed && areas.ModifiedList && (trigger == TriggerManual || !onBattery)
		doFollowStandbyLow := doMod && !areas.StandbyAll && areas.StandbyLow
		doReg := areas.RegistryCache && (trigger == TriggerManual || !onBattery)
		doComb := areas.CombinePages && (trigger == TriggerManual || !onBattery)
		if doMod || doReg || doComb {
			report.AsyncPostCleanPending = true
			r.launchAsyncPostClean(asyncPostCleanSpec{
				runID:         runID,
				doModified:    doMod,
				doStandbyLow:  doFollowStandbyLow,
				doRegistry:    doReg,
				doCombine:     doComb,
				usedBeforeMB:  report.UsedBeforeMB,
				freeBeforeMB:  report.FreeBeforeMB,
				availBeforeMB: report.AvailBeforeMB,
			})
		}
	}

	if len(reboundWatch) > 0 {
		r.scheduleReboundCheck(reboundWatch)
	}

	return report, nil
}

func (r *Reaper) isCandidateForeground(ops reaperWinAPIOps, snap *SystemSnapshot, cand *ProcEntry, blThrottleFg bool) bool {
	if cand == nil {
		return false
	}
	if cand.IsBlacklisted && blThrottleFg {
		return false
	}
	liveFgPID := ops.getForegroundPID()
	if liveFgPID == 0 {
		return false
	}
	if cand.Key.PID == liveFgPID {
		return true
	}
	if snap != nil && liveFgPID != snap.ForegroundPID {
		for _, k := range snap.ExpandAppTree(liveFgPID) {
			if k == cand.Key {
				return true
			}
		}
	}
	return false
}

func (r *Reaper) launchAsyncPostClean(spec asyncPostCleanSpec) {
	r.timerMu.Lock()
	isClosed := r.closed
	r.timerMu.Unlock()
	if isClosed {
		return
	}

	r.postCleanMu.Lock()
	if r.combining.Load() {
		// Coalesce back-to-back cleans instead of silently dropping the latest Stage 2 request.
		cp := spec
		r.pendingPostSpec = &cp
		r.postCleanMu.Unlock()
		return
	}
	r.combining.Store(true)
	done := make(chan struct{})
	r.postCleanDone = done
	r.postCleanMu.Unlock()

	ops := r.ops()
	go func() {
		finished := false
		defer func() {
			_ = recover()
			if !finished {
				r.postCleanMu.Lock()
				r.pendingPostSpec = nil
				if r.postCleanDone == done {
					r.postCleanDone = nil
				}
				r.combining.Store(false)
				r.postCleanMu.Unlock()
				close(done)
			}
		}()

		cur := spec
		for {
			r.timerMu.Lock()
			closedNow := r.closed
			r.timerMu.Unlock()
			if closedNow {
				break
			}

			upd := PostCleanUpdate{RunID: cur.runID}
			if cur.doModified {
				if ops.execMemList(winapi.MemoryFlushModifiedList) == nil {
					upd.ModifiedFlushed = true
				}
				if cur.doStandbyLow {
					_ = ops.execMemList(winapi.MemoryPurgeLowPriorityStandbyList)
				}
			}
			if cur.doRegistry {
				if ops.flushRegCache() == nil {
					upd.RegistryFlushed = true
				}
			}
			if cur.doCombine {
				pagesCombined, errComb := ops.combinePages()
				if errComb == nil && pagesCombined > 0 {
					upd.CombinedMB = float64(pagesCombined) * pageSizeBytes / (1024 * 1024)
				}
			}

			memAfter, errM := ops.queryGlobalMem()
			listAfter, _ := ops.queryMemList()
			if errM == nil && memAfter.TotalPhys > 0 {
				usedAfter := float64(0)
				if memAfter.TotalPhys >= memAfter.AvailPhys {
					usedAfter = float64(memAfter.TotalPhys-memAfter.AvailPhys) / (1024 * 1024)
				}
				upd.MemLoadAfter = memAfter.MemoryLoad
				upd.UsedAfterMB = usedAfter
				upd.FreedUsedMB = cur.usedBeforeMB - usedAfter
				upd.FreeAfterMB = float64(listAfter.FreePageCount+listAfter.ZeroPageCount) * pageSizeBytes / (1024 * 1024)
				upd.FreedFreeZeroMB = upd.FreeAfterMB - cur.freeBeforeMB
				upd.AvailAfterMB = float64(memAfter.AvailPhys) / (1024 * 1024)
				upd.NetFreedAvailMB = upd.AvailAfterMB - cur.availBeforeMB
				upd.StandbyAfterMB = totalStandbyMB(listAfter)
				upd.StandbyP0AfterMB = float64(listAfter.PageCountByPriority[0]) * pageSizeBytes / (1024 * 1024)
			}

			r.cfgMu.RLock()
			postCB := r.onPostCleanDone
			combCB := r.onCombineDone
			r.cfgMu.RUnlock()
			if postCB != nil {
				postCB(upd)
			} else if combCB != nil && upd.CombinedMB > 0 {
				combCB(upd.CombinedMB)
			}

			r.timerMu.Lock()
			closedAfter := r.closed
			r.timerMu.Unlock()

			r.postCleanMu.Lock()
			if closedAfter || r.pendingPostSpec == nil {
				r.pendingPostSpec = nil
				if r.postCleanDone == done {
					r.postCleanDone = nil
				}
				r.combining.Store(false)
				finished = true
				r.postCleanMu.Unlock()
				close(done)
				return
			}
			next := *r.pendingPostSpec
			r.pendingPostSpec = nil
			r.postCleanMu.Unlock()
			cur = next
		}
	}()
}

func (r *Reaper) cancelPendingAndWaitAsyncPostClean(timeout time.Duration) {
	r.postCleanMu.Lock()
	r.pendingPostSpec = nil
	r.postCleanMu.Unlock()
	r.WaitAsyncPostClean(timeout)
}

// WaitAsyncPostClean waits up to timeout for any in-flight async post-clean
// (Registry flush / Page Combine) to finish, or returns immediately if idle.
func (r *Reaper) WaitAsyncPostClean(timeout time.Duration) {
	r.postCleanMu.Lock()
	done := r.postCleanDone
	r.postCleanMu.Unlock()
	if done == nil {
		return
	}
	if timeout <= 0 {
		select {
		case <-done:
		default:
		}
		return
	}
	tm := time.NewTimer(timeout)
	defer tm.Stop()
	select {
	case <-done:
	case <-tm.C:
	}
}

func (r *Reaper) scheduleReboundCheck(watched map[ProcKey]reboundRecord) {
	r.timerMu.Lock()
	defer r.timerMu.Unlock()
	if r.closed {
		return
	}
	var tm *time.Timer
	tm = time.AfterFunc(5*time.Second, func() {
		defer func() { _ = recover() }()
		r.timerMu.Lock()
		isClosed := r.closed
		if !isClosed {
			for i, existing := range r.reboundTimers {
				if existing == tm {
					r.reboundTimers = append(r.reboundTimers[:i], r.reboundTimers[i+1:]...)
					break
				}
			}
		}
		r.timerMu.Unlock()
		if isClosed {
			return
		}
		r.evaluateRebound(watched)
	})
	r.reboundTimers = append(r.reboundTimers, tm)
}

func (r *Reaper) populateAfterMetrics(report *ReapReport, tStart time.Time) {
	ops := r.ops()
	memAfter, _ := ops.queryGlobalMem()
	listAfter, _ := ops.queryMemList()

	usedAfter := float64(0)
	if memAfter.TotalPhys >= memAfter.AvailPhys {
		usedAfter = float64(memAfter.TotalPhys-memAfter.AvailPhys) / (1024 * 1024)
	}

	report.CompletedAt = time.Now()
	report.MemLoadAfter = memAfter.MemoryLoad
	report.UsedAfterMB = usedAfter
	report.FreedUsedMB = report.UsedBeforeMB - usedAfter
	report.FreeAfterMB = float64(listAfter.FreePageCount+listAfter.ZeroPageCount) * pageSizeBytes / (1024 * 1024)
	report.FreedFreeZeroMB = report.FreeAfterMB - report.FreeBeforeMB
	report.AvailAfterMB = float64(memAfter.AvailPhys) / (1024 * 1024)
	report.NetFreedAvailMB = report.AvailAfterMB - report.AvailBeforeMB
	report.StandbyAfterMB = totalStandbyMB(listAfter)
	report.StandbyP0AfterMB = float64(listAfter.PageCountByPriority[0]) * pageSizeBytes / (1024 * 1024)
	report.TotalElapsed = time.Since(tStart)
}

func (r *Reaper) evaluateRebound(watched map[ProcKey]reboundRecord) {
	snap, err := r.snapshotter.Capture(false)
	if err != nil {
		return
	}
	now := time.Now()

	r.reboundMu.Lock()
	defer r.reboundMu.Unlock()

	for key, rec := range watched {
		p, alive := snap.Procs[key.PID]
		if !alive || p.Key != key || rec.preWS <= 0 {
			continue
		}
		reboundRatio := float64(p.PrivateWSBytes) / float64(rec.preWS)
		var hardJump uint32
		if p.HardFaults >= rec.preHardFaults {
			hardJump = p.HardFaults - rec.preHardFaults
		}
		var softJump uint32
		if p.PageFaults >= rec.preFaults {
			softJump = p.PageFaults - rec.preFaults
		}
		// Trigger auto-clean cooldown on genuine disk/pagefile hard-fault storms (>= 256 hard faults = >= 1 MB),
		// avoiding false bans caused by harmless soft faults on browsers/IDEs.
		tripped := (reboundRatio >= 0.65 && hardJump >= 256) ||
			(p.HardFaults == 0 && rec.preHardFaults == 0 && reboundRatio >= 0.80 && softJump >= 25000)
		if tripped {
			st := r.backoff[key]
			st.strikes++
			cooldown := 15 * time.Minute
			if st.strikes == 2 {
				cooldown = 30 * time.Minute
			} else if st.strikes >= 3 {
				cooldown = 60 * time.Minute
			}
			st.until = now.Add(cooldown)
			r.backoff[key] = st
		}
	}
}

func (r *Reaper) inCooldown(key ProcKey, now time.Time) bool {
	r.reboundMu.Lock()
	st, ok := r.backoff[key]
	r.reboundMu.Unlock()
	return ok && now.Before(st.until)
}

func (r *Reaper) pruneBackoff(alive map[ProcKey]struct{}) {
	r.reboundMu.Lock()
	for k := range r.backoff {
		if _, ok := alive[k]; !ok {
			delete(r.backoff, k)
		}
	}
	r.reboundMu.Unlock()
}

func (r *Reaper) Close() {
	r.timerMu.Lock()
	r.closed = true
	timers := r.reboundTimers
	r.reboundTimers = nil
	r.timerMu.Unlock()

	for _, tm := range timers {
		if tm != nil {
			tm.Stop()
		}
	}
}
