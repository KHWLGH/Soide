//go:build windows && amd64

package engine

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"veilmem/internal/config"
	"veilmem/internal/winapi"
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
	CompletedAt              time.Time
	Trigger                  ReapTrigger
	CustomLabel              string
	OnBattery                bool
	SkippedStripForDC        bool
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
	entry    *ProcEntry
	softOnly bool
}

type reboundRecord struct {
	preWS     int64
	preFaults uint32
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

type Reaper struct {
	snapshotter *Snapshotter
	ledger      *Ledger

	cfgMu             sync.RWMutex
	dcConservativePct float64
	acBackgroundEco   bool
	ecoCPUCeilingPct  float64
	areas             config.CleanAreas
	onCombineDone     func(combinedMB float64)

	reboundMu sync.Mutex
	backoff   map[ProcKey]backoffState
	reaping   atomic.Bool
	combining atomic.Bool

	timerMu       sync.Mutex
	closed        bool
	reboundTimers []*time.Timer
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

	tStart := time.Now()
	memBefore, _ := winapi.QueryGlobalMemoryStatus()
	listBefore, _ := winapi.QueryMemoryListInfo()

	usedBefore := float64(0)
	if memBefore.TotalPhys >= memBefore.AvailPhys {
		usedBefore = float64(memBefore.TotalPhys-memBefore.AvailPhys) / (1024 * 1024)
	}

	report := &ReapReport{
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
		_ = winapi.ExecMemoryListCommand(winapi.MemoryPurgeLowPriorityStandbyList)
		report.PurgeElapsed = time.Since(tPurge)
		r.populateAfterMetrics(report, tStart)
		return report, nil
	}
	if trigger == TriggerISLCStandby {
		tPurge := time.Now()
		if winapi.ExecMemoryListCommand(winapi.MemoryPurgeStandbyList) == nil {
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
	dcFloorRatio := r.dcConservativePct / 100.0
	acEco := r.acBackgroundEco
	ecoCPUCeiling := r.ecoCPUCeilingPct
	areas := r.areas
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
			if p.ExemptReason != ExemptNone {
				report.ExemptCount++
				continue
			}
			if p.PrivateWSBytes < minPrivateWSForStripBytes {
				continue
			}
			if !isDeep && !isSingle && r.inCooldown(p.Key, now) {
				report.CooldownSkippedCount++
				continue
			}
			// On Standard/Auto, protect busy (>8% CPU) background encoders/compilers from WS thrashing.
			if !isDeep && !isSingle && !p.IsBlacklisted && snap.HasCPUSample && p.CPUPercent >= 8.0 {
				report.ExemptCount++
				continue
			}
			softOnly := !isDeep && !isSingle && !p.IsBlacklisted && snap.HasCPUSample && p.CPUPercent >= 1.5
			candidates = append(candidates, trimCandidate{entry: p, softOnly: softOnly})
		}

		// Sort largest hogs first so big wins land immediately.
		if len(candidates) > 1 {
			sort.Slice(candidates, func(i, j int) bool {
				return candidates[i].entry.PrivateWSBytes > candidates[j].entry.PrivateWSBytes
			})
		}

		if len(candidates) > 0 {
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
						h, errOpen := winapi.OpenVerifiedProcess(cand.entry.Key.PID, cand.entry.Key.CreateTime)
						if errOpen != nil || h == 0 {
							continue
						}
						shouldDye := cand.entry.IsBlacklisted ||
							(allowBackgroundDye && (ecoCPUCeiling <= 0 || !snap.HasCPUSample || cand.entry.CPUPercent < ecoCPUCeiling))
						if shouldDye && !r.ledger.IsDyed(cand.entry.Key) {
							r.ledger.ApplyBackgroundDyeWithHandle(cand.entry.Key, h)
						}

						if !skipWSStripForBattery {
							if cand.softOnly {
								target := cand.entry.WorkingSet * 50 / 100
								if winapi.SoftTrimProcessWorkingSet(h, target) == nil {
									softCnt.Add(1)
								}
							} else {
								if winapi.EmptyProcessWorkingSet(h) == nil {
									fullCnt.Add(1)
								}
							}
						}
						winapi.CloseHandle(h)
					}
				}()
			}
			wg.Wait()

			report.StrippedFullCount = int(fullCnt.Load())
			report.StrippedSoftCount = int(softCnt.Load())

			if !skipWSStripForBattery {
				limit := len(candidates)
				if limit > 64 {
					limit = 64
				}
				for _, c := range candidates[:limit] {
					reboundWatch[c.entry.Key] = reboundRecord{
						preWS:     c.entry.PrivateWSBytes,
						preFaults: c.entry.PageFaults,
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
		if winapi.ExecMemoryListCommand(winapi.MemoryEmptyWorkingSets) == nil {
			report.SystemWSTrimmed = true
		}
	}

	// 2b. System File Cache working set trim
	if areas.SystemFileCache && !skipWSStripForBattery {
		if winapi.TrimSystemFileCache() == nil {
			report.FileCacheTrimmed = true
		}
	}

	// 2c. Modified File Cache volume flush (Mem Reduct v3.5.2+: FlushFileBuffers on local fixed volumes)
	if areas.ModifiedFileCache && (!onBattery || isDeep || isSingle) {
		if flushed, errFlush := winapi.FlushModifiedFileCache(); errFlush == nil && flushed > 0 {
			report.ModifiedFileCacheFlushed = true
		}
	}

	// 2d. Modified Page List flush (writes dirty emptied WS pages out so they become reclaimable Standby/Free)
	if areas.ModifiedList && (!onBattery || isDeep || isSingle) {
		if winapi.ExecMemoryListCommand(winapi.MemoryFlushModifiedList) == nil {
			report.ModifiedFlushed = true
		}
	}

	// 2e. Standby List purge (Full P0-P7 vs Low-Priority P0/P1)
	if areas.StandbyAll {
		if winapi.ExecMemoryListCommand(winapi.MemoryPurgeStandbyList) == nil {
			report.StandbyAllPurged = true
		}
	} else if areas.StandbyLow {
		_ = winapi.ExecMemoryListCommand(winapi.MemoryPurgeLowPriorityStandbyList)
	}

	// 2f. Deep Clean and Single-Area runs execute Registry Cache + Page Combine synchronously for complete readout
	if isDeep || isSingle {
		if areas.RegistryCache {
			_ = winapi.FlushRegistryCache()
		}
		if areas.CombinePages {
			if pagesCombined, errComb := winapi.CombineIdenticalPhysicalPages(); errComb == nil && pagesCombined > 0 {
				report.CombinedMB = float64(pagesCombined) * pageSizeBytes / (1024 * 1024)
			}
		}
	}
	report.PurgeElapsed = time.Since(tPurge)

	r.populateAfterMetrics(report, tStart)

	// On Standard/Auto AC runs, execute slower Registry + Page Combine asynchronously AFTER reporting fast-path results
	if !isDeep && !isSingle && !onBattery && (areas.CombinePages || areas.RegistryCache) {
		r.launchAsyncPostClean(areas.RegistryCache, areas.CombinePages)
	}

	if len(reboundWatch) > 0 {
		r.scheduleReboundCheck(reboundWatch)
	}

	return report, nil
}

func (r *Reaper) launchAsyncPostClean(doRegistry, doCombine bool) {
	if !r.combining.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer r.combining.Store(false)
		defer func() { _ = recover() }()

		r.timerMu.Lock()
		isClosed := r.closed
		r.timerMu.Unlock()
		if isClosed {
			return
		}

		if doRegistry {
			_ = winapi.FlushRegistryCache()
		}
		if doCombine {
			pagesCombined, errComb := winapi.CombineIdenticalPhysicalPages()
			if errComb == nil && pagesCombined > 0 {
				mb := float64(pagesCombined) * pageSizeBytes / (1024 * 1024)
				r.cfgMu.RLock()
				cb := r.onCombineDone
				r.cfgMu.RUnlock()
				if cb != nil {
					cb(mb)
				}
			}
		}
	}()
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
	memAfter, _ := winapi.QueryGlobalMemoryStatus()
	listAfter, _ := winapi.QueryMemoryListInfo()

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
		var faultJump uint32
		if p.PageFaults >= rec.preFaults {
			faultJump = p.PageFaults - rec.preFaults
		}
		if reboundRatio >= 0.60 && faultJump >= 2000 {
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
