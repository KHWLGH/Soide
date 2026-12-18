//go:build windows && amd64

package engine

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"soide/internal/config"
	"soide/internal/winapi"
)

const (
	displayOffHibernateDelay  = 30 * time.Second
	autoLowMemCooldown        = 3 * time.Minute
	acMaintenanceInterval     = 10 * time.Second
	dcMaintenanceInterval     = 20 * time.Second
	acCapEnforceInterval      = 4 * time.Second
	dcCapEnforceInterval      = 8 * time.Second
	proBalanceInterval         = 2 * time.Second
	proBalanceSystemCPUPct     = 55.0
	proBalanceSoloTotalMinPct  = 35.0
	proBalanceHogCPUPct        = 15.0
	proBalanceSoloHogCPUPct    = 25.0
	proBalanceReleaseCPUPct    = 6.0
	proBalanceReleaseQuietDur  = 6 * time.Second
	proBalanceBusyIdleCPUPct   = 0.5
	proBalanceBusyIdleMaxTotal = 85.0
	proBalanceBusyIdleQuietDur = 12 * time.Second
	islcFastCheckInterval      = 2 * time.Second
	islcTriggerCooldown        = 90 * time.Second
	islcLowPrioMinMB           = 512.0
	gameTimerCheckInterval     = 2 * time.Second
	gameTimerResolution100ns   = uint32(10000) // 1.0 ms
	recentUnfocusedRetention  = 3 * time.Minute
	winEpochDiff100ns         = int64(116444736000000000)
)

type proBalanceEntry struct {
	name         string
	restrainedAt time.Time
	quietSince   time.Time
}

type timerBoostOps struct {
	isFullscreen func() bool
	setTimerRes  func(desired100ns uint32, set bool) (uint32, error)
}

var (
	fgHookCbOnce   sync.Once
	fgHookCbPtr    uintptr
	activeGovernor atomic.Pointer[Governor]
)

func winEventForegroundProc(
	hWinEventHook uintptr,
	event uint32,
	hwnd uintptr,
	idObject int32,
	idChild int32,
	idEventThread uint32,
	dwmsEventTime uint32,
) uintptr {
	if event != winapi.EventSystemForeground || hwnd == 0 {
		return 0
	}
	gov := activeGovernor.Load()
	if gov != nil {
		pid := winapi.GetForegroundPIDFromHwnd(hwnd)
		if pid != 0 {
			gov.onForegroundChanged(pid)
		}
	}
	return 0
}

type lowMemWatcherOps struct {
	createLowMemNotif func() (uintptr, error)
	closeHandle       func(h uintptr)
	waitTwoHandles    func(h0, h1 uintptr, timeoutMs uint32) uint32
	waitHandleTimeout func(h uintptr, timeoutMs uint32) uint32
	isFullscreen      func() bool
	reap              func(trigger ReapTrigger, onBattery bool) (*ReapReport, error)
	queryGlobalMemory func() (winapi.MemoryStatusEx, error)
}

type Governor struct {
	snapshotter *Snapshotter
	ledger      *Ledger
	reaper      *Reaper
	extGuard    *ExtGuard
	activity    *ActivityLog
	logger      *log.Logger

	mu                  sync.Mutex
	stopped             bool
	policy              config.Config
	powerState          winapi.PowerStateSnapshot
	appliedBatMode      bool
	pausedUntil         time.Time
	initialACSwept      bool
	initialBatSwept     bool
	lastFgPID           uint32
	lastFgKey           ProcKey
	lastFgTree          []ProcKey
	screenHibernated      []ProcKey
	unfocusedSince        map[ProcKey]time.Time
	recentUnfocused       map[ProcKey]time.Time
	proBalanceActive      map[ProcKey]proBalanceEntry
	lastProBalance        time.Time
	lastProBalanceLog     time.Time
	lastISLCCheck         time.Time
	lastTrayRefresh       time.Time
	lastTimerBoostCheck   time.Time
	timerBoostActive      bool
	lastAutoReap          time.Time
	lastIntervalClean     time.Time
	lastISLCClean         time.Time
	lastHouseKeeping      time.Time
	lastSlowMaint         time.Time
	lastCapEnforce        time.Time
	lastReport            *ReapReport
	lastRecordedRunID     uint64
	pendingPostClean      map[uint64]PostCleanUpdate
	sessionCleanCount     int
	sessionFreedMB        float64
	screenOffTimer        *time.Timer
	batteryOverlayTimer   *time.Timer
	pendingPowerReconcile bool
	pendingDisplayChange  bool
	pendingDisplayOn      bool
	onStateChange         func()
	onTrayRefresh         func()
	onAutoCleanDone       func(*ReapReport)

	focusCh       chan uint32
	powerWakeCh   chan struct{}
	powerEvtCh    chan struct{}
	lowMemWakeCh  chan struct{}
	maintWakeCh   chan struct{}
	stopCh        chan struct{}
	stopCtx       context.Context
	stopCancel    context.CancelFunc
	hookReadyCh   chan struct{}
	hookDoneCh    chan struct{}
	lowMemStopEvt uintptr
	hookStarted   atomic.Bool
	hookThreadID  atomic.Uint32
	hookReadyOnce sync.Once
	wg            sync.WaitGroup
	asyncWG       sync.WaitGroup
	stopOnce      sync.Once

	lowMemOps *lowMemWatcherOps
	timerOps  *timerBoostOps
}

func NewGovernor(
	snapshotter *Snapshotter,
	ledger *Ledger,
	reaper *Reaper,
	extGuard *ExtGuard,
	cfg config.Config,
	logger *log.Logger,
) *Governor {
	cfg.Normalize()
	ledger.SetEcoPriorityClass(cfg.EcoPriorityClass)
	reaper.SetDCConservativeAvailPct(cfg.DCConservativeAvailPct)
	reaper.SetACBackgroundEco(cfg.ACBackgroundEco)
	reaper.SetEcoCPUCeilingPct(cfg.EcoCPUCeilingPct)
	reaper.SetCleanAreas(cfg.CleanAreas)
	reaper.SetExtGuard(extGuard)
	snapshotter.SetRuleLists(cfg.WhitelistRules, cfg.BlacklistRules, cfg.DisabledCoreWhitelist, cfg.BlacklistThrottleForeground)
	if extGuard != nil {
		extGuard.SetPolicy(cfg.ProcessMemoryCapsMB, cfg.MemoryCapMode, cfg.MemoryCapAggregateMultiProc)
	}
	initPower := winapi.QuerySystemPower()
	stopCtx, stopCancel := context.WithCancel(context.Background())
	g := &Governor{
		snapshotter:      snapshotter,
		ledger:           ledger,
		reaper:           reaper,
		extGuard:         extGuard,
		activity:         NewActivityLog(defaultActivityCapacity),
		logger:           logger,
		policy:           cfg,
		powerState:       initPower,
		appliedBatMode:   initPower.OnBattery || initPower.BatterySaverOn,
		unfocusedSince:   make(map[ProcKey]time.Time, 64),
		recentUnfocused:  make(map[ProcKey]time.Time, 64),
		proBalanceActive: make(map[ProcKey]proBalanceEntry, 16),
		pendingPostClean: make(map[uint64]PostCleanUpdate, 4),
		focusCh:          make(chan uint32, 32),
		powerWakeCh:      make(chan struct{}, 4),
		powerEvtCh:       make(chan struct{}, 1),
		lowMemWakeCh:     make(chan struct{}, 1),
		maintWakeCh:      make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
		stopCtx:          stopCtx,
		stopCancel:       stopCancel,
		hookReadyCh:      make(chan struct{}),
		hookDoneCh:       make(chan struct{}),
	}
	reaper.SetRecentlyUnfocusedLookup(g.IsRecentlyUnfocused)
	reaper.SetOnPostCleanDone(g.handleAsyncPostCleanDone)
	return g
}

func (g *Governor) ExtGuard() *ExtGuard {
	return g.extGuard
}

func (g *Governor) ActivityLog() *ActivityLog {
	return g.activity
}

func (g *Governor) SetOnStateChange(fn func()) {
	g.mu.Lock()
	g.onStateChange = fn
	g.mu.Unlock()
}

// SetOnTrayRefresh registers a lightweight callback for periodic tray icon synchronization.
func (g *Governor) SetOnTrayRefresh(fn func()) {
	g.mu.Lock()
	g.onTrayRefresh = fn
	g.mu.Unlock()
}

// SetOnAutoCleanDone registers an optional callback invoked after background auto-cleans complete
// (e.g., to display optional Windows notifications when the main window is closed).
func (g *Governor) SetOnAutoCleanDone(fn func(*ReapReport)) {
	g.mu.Lock()
	g.onAutoCleanDone = fn
	g.mu.Unlock()
}

// TogglePauseFor pauses automatic background dyeing and auto-reap for `d` (or resumes immediately if already paused).
func (g *Governor) TogglePauseFor(d time.Duration) bool {
	g.mu.Lock()
	now := time.Now()
	if now.Before(g.pausedUntil) {
		g.pausedUntil = time.Time{}
		stopped := g.stopped
		g.mu.Unlock()
		if !stopped && g.lowMemWakeCh != nil {
			select {
			case g.lowMemWakeCh <- struct{}{}:
			default:
			}
		}
		g.activity.Add(ActivityPower, "恢复自动优化", "继续后台节能与自动内存清理")
		g.wakeMaintenanceLoop()
		g.notifyStateChange()
		return false
	}
	g.pausedUntil = now.Add(d)
	g.mu.Unlock()
	g.releaseAllProBalance(true)
	g.disableGameTimerBoost()
	g.activity.Add(ActivityPower, fmt.Sprintf("已暂停自动优化 %d 分钟", int(d.Minutes())), "")
	g.wakeMaintenanceLoop()
	g.notifyStateChange()
	return true
}

func (g *Governor) wakeMaintenanceLoop() {
	if g.maintWakeCh == nil {
		return
	}
	select {
	case g.maintWakeCh <- struct{}{}:
	default:
	}
}

// IsRecentlyUnfocused reports whether key lost foreground focus within window.
// Used by Reaper for cold-hot stratification (protecting hot Alt-Tab targets from full WS eviction).
func (g *Governor) IsRecentlyUnfocused(key ProcKey, window time.Duration) bool {
	if window <= 0 || key.PID == 0 {
		return false
	}
	g.mu.Lock()
	since, ok := g.recentUnfocused[key]
	g.mu.Unlock()
	if !ok {
		return false
	}
	return time.Since(since) < window
}

func (g *Governor) applyPostCleanUpdateLocked(upd PostCleanUpdate) (extraFreed float64, loadBefore, loadAfter uint32, applied bool) {
	if g.lastReport == nil {
		return 0, 0, 0, false
	}
	if upd.RunID != 0 && g.lastReport.RunID != 0 && g.lastReport.RunID != upd.RunID {
		return 0, 0, 0, false
	}
	cp := *g.lastReport
	cp.AsyncPostCleanPending = false
	prevGain := cp.FreedUsedMB
	if cp.FreedFreeZeroMB > prevGain {
		prevGain = cp.FreedFreeZeroMB
	}
	if upd.CombinedMB > 0 {
		cp.CombinedMB = upd.CombinedMB
	}
	if upd.ModifiedFlushed {
		cp.ModifiedFlushed = true
	}
	if upd.UsedAfterMB > 0 || upd.MemLoadAfter > 0 {
		cp.MemLoadAfter = upd.MemLoadAfter
		cp.UsedAfterMB = upd.UsedAfterMB
		cp.FreedUsedMB = upd.FreedUsedMB
		cp.FreeAfterMB = upd.FreeAfterMB
		cp.FreedFreeZeroMB = upd.FreedFreeZeroMB
		cp.AvailAfterMB = upd.AvailAfterMB
		cp.NetFreedAvailMB = upd.NetFreedAvailMB
		cp.StandbyAfterMB = upd.StandbyAfterMB
		cp.StandbyP0AfterMB = upd.StandbyP0AfterMB
	}
	newGain := cp.FreedUsedMB
	if cp.FreedFreeZeroMB > newGain {
		newGain = cp.FreedFreeZeroMB
	}
	if newGain > prevGain && newGain > 0 {
		delta := newGain - prevGain
		if prevGain < 0 {
			delta = newGain
		}
		g.sessionFreedMB += delta
		extraFreed = delta
	}
	loadBefore = cp.MemLoadBefore
	loadAfter = cp.MemLoadAfter
	g.lastReport = &cp
	return extraFreed, loadBefore, loadAfter, true
}

func (g *Governor) recordStage2Activity(extraFreed, combinedMB float64, loadBefore, loadAfter uint32) {
	if extraFreed >= 32 || combinedMB >= 16 {
		detail := fmt.Sprintf("内存占用 %d%% → %d%%", loadBefore, loadAfter)
		if extraFreed >= 32 {
			detail += fmt.Sprintf("，追加释放 %.0f MB", extraFreed)
		}
		if combinedMB >= 16 {
			detail += fmt.Sprintf("，合并重复页 %.0f MB", combinedMB)
		}
		g.activity.Add(ActivityClean, "快速清理二阶段深度回收完成", detail)
	}
}

func (g *Governor) handleAsyncPostCleanDone(upd PostCleanUpdate) {
	var extraFreed float64
	var loadBefore, loadAfter uint32
	var applied bool

	g.mu.Lock()
	if upd.RunID != 0 && (g.lastReport == nil || upd.RunID > g.lastRecordedRunID) {
		// Stage 2 finished before recordReport(rep) ran on the caller goroutine;
		// stash it by RunID so recordReport merges it deterministically without losing data.
		if g.pendingPostClean == nil {
			g.pendingPostClean = make(map[uint64]PostCleanUpdate, 4)
		}
		if len(g.pendingPostClean) >= 8 {
			var oldest uint64
			for id := range g.pendingPostClean {
				if oldest == 0 || id < oldest {
					oldest = id
				}
			}
			if oldest != 0 {
				delete(g.pendingPostClean, oldest)
			}
		}
		g.pendingPostClean[upd.RunID] = upd
		g.mu.Unlock()
		return
	}
	if upd.RunID != 0 && upd.RunID < g.lastRecordedRunID {
		// Superseded by a newer clean report; never overwrite the newer run's metrics.
		g.mu.Unlock()
		return
	}
	extraFreed, loadBefore, loadAfter, applied = g.applyPostCleanUpdateLocked(upd)
	g.mu.Unlock()

	if !applied {
		return
	}
	g.recordStage2Activity(extraFreed, upd.CombinedMB, loadBefore, loadAfter)
	g.notifyStateChange()
}

func (g *Governor) IsPaused() (bool, time.Duration) {
	g.mu.Lock()
	until := g.pausedUntil
	g.mu.Unlock()
	rem := time.Until(until)
	if rem <= 0 {
		return false, 0
	}
	return true, rem
}

func (g *Governor) isStopped() bool {
	g.mu.Lock()
	s := g.stopped
	g.mu.Unlock()
	return s
}

func (g *Governor) cancelTimerLocked(tm **time.Timer) {
	if *tm != nil {
		if (*tm).Stop() {
			g.asyncWG.Done()
		}
		*tm = nil
	}
}

func (g *Governor) ApplyPolicy(cfg config.Config) {
	cfg.Normalize()
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return
	}
	g.asyncWG.Add(1)
	defer g.asyncWG.Done()

	prevInterval := g.policy.AutoCleanIntervalMin
	prevACEco := g.policy.ACBackgroundEco
	g.policy = cfg
	if cfg.AutoCleanIntervalMin == 0 {
		g.lastIntervalClean = time.Time{}
	} else if cfg.AutoCleanIntervalMin != prevInterval {
		g.lastIntervalClean = time.Now()
	}
	onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
	if !onBat && !cfg.ACBackgroundEco {
		clear(g.unfocusedSince)
	} else if !onBat && cfg.ACBackgroundEco && !prevACEco {
		g.initialACSwept = false
	}
	g.mu.Unlock()

	prioChanged := g.ledger.SetEcoPriorityClass(cfg.EcoPriorityClass)
	g.reaper.SetDCConservativeAvailPct(cfg.DCConservativeAvailPct)
	g.reaper.SetACBackgroundEco(cfg.ACBackgroundEco)
	g.reaper.SetEcoCPUCeilingPct(cfg.EcoCPUCeilingPct)
	g.reaper.SetCleanAreas(cfg.CleanAreas)
	g.snapshotter.SetRuleLists(cfg.WhitelistRules, cfg.BlacklistRules, cfg.DisabledCoreWhitelist, cfg.BlacklistThrottleForeground)
	if g.extGuard != nil {
		g.extGuard.SetPolicy(cfg.ProcessMemoryCapsMB, cfg.MemoryCapMode, cfg.MemoryCapAggregateMultiProc)
	}

	if g.isStopped() {
		return
	}

	if prioChanged {
		if updated := g.ledger.ApplyEcoPriorityToExisting(); updated > 0 {
			prioLabel := "标准（低于正常优先级）"
			if cfg.EcoPriorityClass == config.EcoPriorityIdle {
				prioLabel = "强力（低优先级）"
			}
			g.activity.Add(ActivityEco, fmt.Sprintf("后台节能强度切换为%s", prioLabel),
				fmt.Sprintf("已同步更新 %d 个运行中的节能进程", updated))
		}
	}

	g.applyBatteryHardwareProfile(onBat, cfg)
	if !cfg.EnableProBalance {
		// Every entry in proBalanceActive was dyed exclusively by ProBalance; restore cleanly
		// so disabling ProBalance never leaves temporary-spike processes orphaned in EcoQoS.
		g.releaseAllProBalance(true)
	}
	if !cfg.EnableGameTimerBoost || onBat {
		g.disableGameTimerBoost()
	}
	if g.isStopped() {
		return
	}

	if snap, err := g.snapshotter.Capture(false); err == nil {
		if g.isStopped() {
			return
		}
		g.ledger.PruneDead(snap.AliveKeys)
		if g.extGuard != nil {
			res := g.extGuard.EnforcePersistentCaps(snap)
			g.recordCapEnforcement(res)
		}

		// Restore any dyed process that is now newly protected (e.g. added to Whitelist or Core Whitelist),
		// OR when AC background eco is disabled, restore all non-blacklisted dyed processes.
		restored := g.ledger.RestoreMatching(func(k ProcKey) bool {
			p, alive := snap.Procs[k.PID]
			if !alive || p.Key != k {
				return false
			}
			if p.ExemptReason != ExemptNone {
				return true
			}
			if !onBat && !cfg.ACBackgroundEco && !p.IsBlacklisted {
				return true
			}
			return false
		})
		if restored > 0 {
			g.logf("[Policy] Restored %d newly exempted/AC-unthrottled processes", restored)
			g.activity.Add(ActivityRule, fmt.Sprintf("恢复 %d 个豁免/非节能进程", restored), "策略或名单更新已立即生效")
		}

		// Immediately enforce Blacklist rules on currently running matching processes.
		if !g.isStopped() {
			if blCount, names := g.enforceBlacklistSnapshot(snap, cfg.BlacklistThrottleForeground); blCount > 0 {
				g.logf("[Blacklist] Immediately throttled %d blacklisted processes (%s)", blCount, summarizeNames(names, blCount))
				g.activity.Add(ActivityRule, fmt.Sprintf("黑名单强制节能 %d 个进程", blCount), summarizeNames(names, blCount))
			}
		}
	} else if !onBat && !cfg.ACBackgroundEco {
		if restored := g.ledger.RestoreAllProcesses(); restored > 0 {
			g.logf("[Power] AC background eco disabled -> restored %d processes", restored)
		}
	}

	g.wakeMaintenanceLoop()
	g.notifyStateChange()

	select {
	case g.powerWakeCh <- struct{}{}:
	default:
	}
}

// applyBatteryHardwareProfile synchronizes Windows power overlay, CPU boost, CPU max state,
// and 60Hz display refresh rate with the active AC/DC state and user preferences.
func (g *Governor) applyBatteryHardwareProfile(onBat bool, pol config.Config) {
	g.mu.Lock()
	g.cancelTimerLocked(&g.batteryOverlayTimer)
	stopped := g.stopped
	g.mu.Unlock()
	if stopped {
		return
	}

	if onBat {
		if pol.AutoBatteryOverlay {
			if ok := g.ledger.SwitchToBatteryOverlay(); ok {
				g.logf("[Power] DC power mode -> Best Power Efficiency (perSourceAPI=%v)", winapi.HasPerSourcePowerModeAPI())
				if !winapi.HasPerSourcePowerModeAPI() {
					g.mu.Lock()
					if !g.stopped {
						g.cancelTimerLocked(&g.batteryOverlayTimer)
						g.asyncWG.Add(1)
						var tm *time.Timer
						tm = time.AfterFunc(300*time.Millisecond, func() {
							defer g.asyncWG.Done()
							g.mu.Lock()
							if g.batteryOverlayTimer == tm {
								g.batteryOverlayTimer = nil
							}
							stoppedNow := g.stopped
							batNow := g.powerState.OnBattery || g.powerState.BatterySaverOn
							stillWant := g.policy.AutoBatteryOverlay
							g.mu.Unlock()
							if stoppedNow || !batNow || !stillWant {
								return
							}
							g.ledger.SwitchToBatteryOverlay()
							g.notifyStateChange()
						})
						g.batteryOverlayTimer = tm
					}
					g.mu.Unlock()
				}
			} else {
				g.logf("[Power] Warning: failed to switch DC power mode to Best Power Efficiency")
			}
		} else {
			g.ledger.RestoreOverlayPowerScheme()
		}
		if pol.DisableCPUBoostOnDC {
			g.ledger.DisableCPUBoostOnBattery()
		} else {
			g.ledger.RestoreCPUBoost()
		}
		if pol.DCMaxCPUStatePct >= 50 && pol.DCMaxCPUStatePct < 100 {
			g.ledger.ApplyCPUMaxStateOnBattery(uint32(pol.DCMaxCPUStatePct))
		} else {
			g.ledger.RestoreCPUMaxState()
		}
		if pol.Auto60HzOnDC {
			g.ledger.SwitchTo60HzOnBattery()
		} else {
			g.ledger.RestoreRefreshRate()
		}
	} else {
		g.ledger.RestoreOverlayPowerScheme()
		g.ledger.RestoreCPUBoost()
		g.ledger.RestoreCPUMaxState()
		g.ledger.RestoreRefreshRate()
	}
}

func (g *Governor) Start() error {
	activeGovernor.Store(g)

	g.mu.Lock()
	pol := g.policy
	g.mu.Unlock()

	if g.isBatteryMode() {
		g.applyBatteryHardwareProfile(true, pol)
		g.logf("[Power] Started on DC Battery (%d%%) -> EcoQoS grace=%s",
			g.powerState.BatteryPercent, g.CurrentGraceDuration())
		g.activity.Add(ActivityPower, fmt.Sprintf("以电池模式启动（电量 %d%%）", g.powerState.BatteryPercent),
			fmt.Sprintf("后台停留 %.0f 秒后生效，当前为%s节能模式", g.CurrentGraceDuration().Seconds(), ecoPriorityLabel(pol.EcoPriorityClass)))
	} else if pol.ACBackgroundEco {
		g.logf("[Power] Started on AC Power -> EcoQoS grace=%s", g.CurrentGraceDuration())
		g.activity.Add(ActivityPower, "以插电模式启动（后台节能已启用）",
			fmt.Sprintf("后台停留 %.0f 秒后生效，当前为%s节能模式", g.CurrentGraceDuration().Seconds(), ecoPriorityLabel(pol.EcoPriorityClass)))
	} else {
		g.logf("[Power] Started on AC Power -> background eco disabled")
		g.activity.Add(ActivityPower, "以插电模式启动（仅监控与黑名单生效）", "")
	}

	if err := winapi.SubscribePowerNotifications(g.handlePowerBroadcast); err != nil {
		g.logf("[Power] Warning: PowerSettingRegisterNotification unavailable: %v", err)
	}

	// Pre-warm CoreAudio session cache asynchronously so the first manual reap never waits on COM.
	winapi.WarmupAudioCacheAsync()

	g.reaper.SetRecentlyUnfocusedLookup(g.IsRecentlyUnfocused)
	g.reaper.SetOnPostCleanDone(g.handleAsyncPostCleanDone)

	if snap, err := g.snapshotter.Capture(false); err == nil {
		if snap.ForegroundPID != 0 {
			g.mu.Lock()
			g.lastFgPID = snap.ForegroundPID
			if fgP, ok := snap.Procs[snap.ForegroundPID]; ok {
				g.lastFgKey = fgP.Key
			}
			g.lastFgTree = snap.ForegroundTree
			g.mu.Unlock()
		}
		if g.extGuard != nil {
			res := g.extGuard.EnforcePersistentCaps(snap)
			g.recordCapEnforcement(res)
		}
		if blCount, names := g.enforceBlacklistSnapshot(snap, pol.BlacklistThrottleForeground); blCount > 0 {
			g.activity.Add(ActivityRule, fmt.Sprintf("启动黑名单强制节能 %d 个进程", blCount), summarizeNames(names, blCount))
		}
	}

	if hEvt, errEvt := winapi.CreateManualResetEvent(); errEvt == nil {
		g.lowMemStopEvt = hEvt
	}

	g.hookStarted.Store(true)
	g.wg.Add(5)
	go g.safeGo("WinEventHook", g.runPinnedWinEventThread)
	go g.safeGo("AdaptiveDyeLoop", g.runAdaptiveDyeLoop)
	go g.safeGo("PowerEventLoop", g.runPowerEventLoop)
	go g.safeGo("LowMemoryWatcher", g.runLowMemoryWatcher)
	go g.safeGo("MaintenanceLoop", g.runPeriodicMaintenanceLoop)

	return nil
}

func (g *Governor) safeGo(name string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			g.logf("[PanicGuard] Goroutine %s panicked (%v); rolling back OS state:\n%s",
				name, r, string(debug.Stack()))
			if g.extGuard != nil {
				g.extGuard.ReleaseAll()
			}
			if g.ledger != nil {
				g.ledger.RestoreAll()
			}
		}
	}()
	fn()
}

func (g *Governor) Stop() {
	g.stopOnce.Do(func() {
		g.SetOnStateChange(nil)
		g.SetOnTrayRefresh(nil)
		g.SetOnAutoCleanDone(nil)

		g.mu.Lock()
		g.stopped = true
		g.cancelTimerLocked(&g.screenOffTimer)
		g.cancelTimerLocked(&g.batteryOverlayTimer)
		g.mu.Unlock()

		close(g.stopCh)
		if g.stopCancel != nil {
			g.stopCancel()
		}
		winapi.SignalEvent(g.lowMemStopEvt)
		winapi.UnsubscribePowerNotifications()

		hookTimedOut := false
		if g.hookStarted.Load() {
			<-g.hookReadyCh
			if tid := g.hookThreadID.Load(); tid != 0 {
				ticker := time.NewTicker(5 * time.Millisecond)
				deadline := time.NewTimer(5 * time.Second)
			waitHookLoop:
				for {
					select {
					case <-g.hookDoneCh:
						break waitHookLoop
					default:
					}
					winapi.PostQuitToThread(tid)
					select {
					case <-g.hookDoneCh:
						break waitHookLoop
					case <-ticker.C:
					case <-deadline.C:
						hookTimedOut = true
						g.logf("[FocusHook] Warning: timed out waiting for WinEvent thread %d to exit", tid)
						break waitHookLoop
					}
				}
				ticker.Stop()
				deadline.Stop()
			} else {
				select {
				case <-g.hookDoneCh:
				case <-time.After(2 * time.Second):
					hookTimedOut = true
				}
			}
		}

		if hookTimedOut {
			wgDone := make(chan struct{})
			go func() {
				g.wg.Wait()
				close(wgDone)
			}()
			select {
			case <-wgDone:
			case <-time.After(2 * time.Second):
			}
		} else {
			g.wg.Wait()
		}
		g.asyncWG.Wait()

		if g.lowMemStopEvt != 0 {
			winapi.CloseHandle(g.lowMemStopEvt)
			g.lowMemStopEvt = 0
		}
		activeGovernor.CompareAndSwap(g, nil)

		g.disableGameTimerBoost()
		var jobsReleased int
		if g.extGuard != nil {
			jobsReleased = g.extGuard.ReleaseAll()
		}
		procs, overlay := g.ledger.RestoreAll()
		g.logf("[Ledger] Clean rollback complete: restored %d processes, lifted %d job caps, overlay restored=%v",
			procs, jobsReleased, overlay)
	})
}

// CurrentOverlayMode returns 0=最佳能效, 1=平衡, 2=最佳性能 (defaults to 1 if unavailable).
func (g *Governor) CurrentOverlayMode() int {
	cur, err := winapi.GetPowerModeForSource(g.isBatteryMode())
	if err != nil {
		return 1
	}
	switch cur {
	case winapi.GuidOverlayBestPowerEfficiency:
		return 0
	case winapi.GuidOverlayBestPerformance:
		return 2
	default:
		return 1
	}
}

// SetOverlayMode switches Windows Power Mode directly for the active AC/DC power source.
func (g *Governor) SetOverlayMode(idx int) error {
	target := winapi.GuidOverlayBalanced
	modeLabel := "平衡"
	switch idx {
	case 0:
		target = winapi.GuidOverlayBestPowerEfficiency
		modeLabel = "最佳能效"
	case 2:
		target = winapi.GuidOverlayBestPerformance
		modeLabel = "最佳性能"
	}
	onBat := g.isBatteryMode()
	if err := winapi.SetPowerModeForSource(onBat, target); err != nil {
		return err
	}
	if onBat {
		g.ledger.ClearOverlayTracking()
	}
	g.activity.Add(ActivityPower, fmt.Sprintf("手动切换系统电源模式 → %s", modeLabel), "")
	return nil
}

// CachedPowerState returns the last known AC/DC & display snapshot under lock without blocking on OS syscalls.
func (g *Governor) CachedPowerState() winapi.PowerStateSnapshot {
	g.mu.Lock()
	ps := g.powerState
	g.mu.Unlock()
	return ps
}

func (g *Governor) CurrentPowerState() winapi.PowerStateSnapshot {
	live := winapi.QuerySystemPower()
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return live
	}
	live.DisplayState = g.powerState.DisplayState
	g.powerState = live
	g.mu.Unlock()
	g.reconcilePowerMode(false)
	return live
}

func (g *Governor) reconcilePowerMode(forceNotify bool) {
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return
	}
	ps := g.powerState
	nowBat := ps.OnBattery || ps.BatterySaverOn
	modeChanged := nowBat != g.appliedBatMode
	if modeChanged {
		g.appliedBatMode = nowBat
		if nowBat {
			g.initialBatSwept = false
		}
	}
	pol := g.policy
	g.mu.Unlock()

	if modeChanged {
		g.applyBatteryHardwareProfile(nowBat, pol)
		if nowBat {
			g.disableGameTimerBoost()
		}
		if g.isStopped() {
			return
		}
		if nowBat {
			g.logf("[Power] Switched to DC/Saver (%d%%) -> EcoQoS grace=%s",
				ps.BatteryPercent, g.CurrentGraceDuration())
			g.activity.Add(ActivityPower, fmt.Sprintf("拔电切换至电池节能 (%d%%)", ps.BatteryPercent),
				fmt.Sprintf("宽限期 %s", g.CurrentGraceDuration()))
		} else if !pol.ACBackgroundEco {
			g.mu.Lock()
			clear(g.unfocusedSince)
			g.mu.Unlock()
			// Restore non-blacklisted processes while preserving persistent Blacklist rules.
			var restored int
			if snap, err := g.snapshotter.Capture(false); err == nil {
				restored = g.ledger.RestoreMatching(func(k ProcKey) bool {
					p, ok := snap.Procs[k.PID]
					return !ok || !p.IsBlacklisted
				})
			} else {
				restored = g.ledger.RestoreAllProcesses()
			}
			g.logf("[Power] Switched to AC Power (background eco off) -> restored %d processes", restored)
			g.activity.Add(ActivityPower, "接通电源（已恢复后台优先级）", fmt.Sprintf("已恢复 %d 个非黑名单进程", restored))
		} else {
			g.logf("[Power] Switched to AC Power -> grace=%s", g.CurrentGraceDuration())
			g.activity.Add(ActivityPower, "接通电源（保持插电后台节能）", fmt.Sprintf("宽限期 %s", g.CurrentGraceDuration()))
		}
		select {
		case g.powerWakeCh <- struct{}{}:
		default:
		}
	}

	if modeChanged || forceNotify {
		g.notifyStateChange()
	}
}

func (g *Governor) LastReapReport() *ReapReport {
	g.mu.Lock()
	rep := g.lastReport
	g.mu.Unlock()
	return rep
}

func (g *Governor) SessionStats() (cleanCount int, totalFreedMB float64) {
	g.mu.Lock()
	cleanCount = g.sessionCleanCount
	totalFreedMB = g.sessionFreedMB
	g.mu.Unlock()
	return cleanCount, totalFreedMB
}

func (g *Governor) recordReport(rep *ReapReport) {
	if rep == nil {
		return
	}
	var mergedStage2 bool
	var stage2Extra, stage2Comb float64
	var stage2Before, stage2After uint32
	var stage1Rep ReapReport

	g.mu.Lock()
	cp := *rep
	stage1Rep = cp
	g.lastReport = &cp
	if cp.RunID > g.lastRecordedRunID {
		g.lastRecordedRunID = cp.RunID
	}
	g.sessionCleanCount++
	gained := cp.FreedUsedMB
	if cp.FreedFreeZeroMB > gained {
		gained = cp.FreedFreeZeroMB
	}
	if gained > 0 {
		g.sessionFreedMB += gained
	}
	if cp.RunID != 0 && len(g.pendingPostClean) > 0 {
		if upd, ok := g.pendingPostClean[cp.RunID]; ok {
			delete(g.pendingPostClean, cp.RunID)
			stage2Extra, stage2Before, stage2After, mergedStage2 = g.applyPostCleanUpdateLocked(upd)
			stage2Comb = upd.CombinedMB
			if mergedStage2 && g.lastReport != nil {
				*rep = *g.lastReport
			}
		}
		for id := range g.pendingPostClean {
			if id <= g.lastRecordedRunID {
				delete(g.pendingPostClean, id)
			}
		}
	}
	g.mu.Unlock()

	ms := float64(stage1Rep.TotalElapsed.Microseconds()) / 1000.0
	g.activity.Add(ActivityClean,
		fmt.Sprintf("%s：内存占用 %d%% → %d%%", stage1Rep.DisplayLabel(), stage1Rep.MemLoadBefore, stage1Rep.MemLoadAfter),
		fmt.Sprintf("释放 %.0f MB，新增空闲 %+.0f MB，耗时 %.1f 毫秒", stage1Rep.FreedUsedMB, stage1Rep.FreedFreeZeroMB, ms))
	if mergedStage2 {
		g.recordStage2Activity(stage2Extra, stage2Comb, stage2Before, stage2After)
	}
}

func (g *Governor) TriggerManualReap() (*ReapReport, error) {
	return g.triggerUserReap(TriggerManual, nil, "")
}

func (g *Governor) TriggerDeepClean() (*ReapReport, error) {
	return g.triggerUserReap(TriggerDeepClean, nil, "")
}

// TriggerSingleAreaClean executes a Mem Reduct-style on-demand clean of one specific memory area.
func (g *Governor) TriggerSingleAreaClean(label string, areas config.CleanAreas) (*ReapReport, error) {
	return g.triggerUserReap(TriggerSingleArea, &areas, label)
}

func (g *Governor) triggerUserReap(trigger ReapTrigger, overrideAreas *config.CleanAreas, customLabel string) (*ReapReport, error) {
	ps := g.CurrentPowerState()
	g.mu.Lock()
	autoWSL := g.policy.AutoCleanWSL
	wslThresh := g.policy.WSLThresholdMB
	g.mu.Unlock()

	onBat := ps.OnBattery || ps.BatterySaverOn
	rep, err := g.reaper.ReapAreas(trigger, onBat, overrideAreas, customLabel)
	if err == nil && rep != nil {
		g.recordReport(rep)
	}

	if trigger != TriggerSingleArea && autoWSL && (!onBat || trigger == TriggerDeepClean) {
		g.launchAsyncWSLRelief(onBat, wslThresh)
	}

	return rep, err
}

func (g *Governor) launchAsyncWSLRelief(onBat bool, thresh float64) {
	if g.extGuard == nil {
		return
	}
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return
	}
	g.asyncWG.Add(1)
	g.mu.Unlock()

	go func() {
		defer g.asyncWG.Done()
		defer func() { _ = recover() }()
		_, _, _ = g.extGuard.ReliefWSL2CacheContext(g.stopCtx, g.snapshotter, nil, false, onBat, thresh)
	}()
}

func (g *Governor) runPinnedWinEventThread() {
	defer g.wg.Done()
	defer close(g.hookDoneCh)
	markHookReady := func() {
		g.hookReadyOnce.Do(func() {
			close(g.hookReadyCh)
		})
	}
	defer markHookReady()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	fgHookCbOnce.Do(func() {
		fgHookCbPtr = syscall.NewCallback(winEventForegroundProc)
	})

	winapi.EnsureThreadMessageQueue()
	g.hookThreadID.Store(winapi.CurrentThreadID())
	hHook := winapi.InstallForegroundHook(fgHookCbPtr)
	markHookReady()

	if hHook == 0 {
		g.logf("[FocusHook] Warning: SetWinEventHook returned NULL")
		return
	}
	defer winapi.UninstallWinEventHook(hHook)

	select {
	case <-g.stopCh:
		return
	default:
	}
	winapi.PumpMessageLoop()
}

func (g *Governor) onForegroundChanged(newPID uint32) {
	select {
	case g.focusCh <- newPID:
	default:
	}
}

func (g *Governor) handlePowerBroadcast(setting winapi.GUID, val uint32) {
	// Keep the OS PowerSettingRegisterNotification callback strictly non-blocking:
	// only update state flags under g.mu and signal the dedicated PowerEventLoop goroutine.
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return
	}

	enqueue := false
	switch setting {
	case winapi.GuidACDCPowerSource:
		onBat := val == winapi.PowerSourceDC || val == winapi.PowerSourceUPS
		if onBat {
			g.powerState.HasBattery = true
		}
		if g.powerState.OnBattery != onBat {
			g.powerState.OnBattery = onBat
			g.pendingPowerReconcile = true
			enqueue = true
		}
	case winapi.GuidBatteryPercentageRemaining:
		g.powerState.HasBattery = true
		if g.powerState.BatteryPercent != int(val) {
			g.powerState.BatteryPercent = int(val)
			g.pendingPowerReconcile = true
			enqueue = true
		}
	case winapi.GuidPowerSavingStatus:
		saver := (val == 1)
		if g.powerState.BatterySaverOn != saver {
			g.powerState.BatterySaverOn = saver
			g.pendingPowerReconcile = true
			enqueue = true
		}
	case winapi.GuidConsoleDisplayState:
		if g.powerState.DisplayState != val {
			g.powerState.DisplayState = val
			g.pendingDisplayChange = true
			g.pendingDisplayOn = (val == winapi.DisplayStateOn)
			enqueue = true
		}
	}
	g.mu.Unlock()

	if enqueue {
		select {
		case g.powerEvtCh <- struct{}{}:
		default:
		}
	}
}

func (g *Governor) runPowerEventLoop() {
	defer g.wg.Done()
	for {
		select {
		case <-g.stopCh:
			return
		case <-g.powerEvtCh:
			g.drainPendingPowerEvents()
		}
	}
}

func (g *Governor) drainPendingPowerEvents() {
	for {
		g.mu.Lock()
		if g.stopped {
			g.pendingPowerReconcile = false
			g.pendingDisplayChange = false
			g.mu.Unlock()
			return
		}
		doPower := g.pendingPowerReconcile
		g.pendingPowerReconcile = false
		doDisplay := g.pendingDisplayChange
		displayOn := g.pendingDisplayOn
		g.pendingDisplayChange = false
		g.mu.Unlock()

		if !doPower && !doDisplay {
			return
		}
		if doPower && !g.isStopped() {
			g.reconcilePowerMode(true)
		}
		if doDisplay && !g.isStopped() {
			g.handleDisplayTransition(displayOn)
		}
	}
}

func (g *Governor) handleDisplayTransition(displayOn bool) {
	g.mu.Lock()
	g.cancelTimerLocked(&g.screenOffTimer)
	if g.stopped {
		g.mu.Unlock()
		return
	}
	onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
	allowScreenHib := g.policy.ScreenOffHibernate
	blThrottleFg := g.policy.BlacklistThrottleForeground
	fgTree := append([]ProcKey(nil), g.lastFgTree...)
	hibList := g.screenHibernated
	g.screenHibernated = nil
	g.mu.Unlock()

	if displayOn {
		if len(hibList) > 0 {
			g.ledger.RestoreSubtree(hibList)
		}
		if len(fgTree) > 0 && !blThrottleFg {
			g.ledger.RestoreSubtree(fgTree)
		}
		if snap, err := g.snapshotter.Capture(false); err == nil && len(snap.ForegroundTree) > 0 {
			restoreKeys := filterRestorableForeground(snap, snap.ForegroundTree, blThrottleFg)
			g.ledger.RestoreSubtree(restoreKeys)
		}
		g.wakeMaintenanceLoop()
		g.notifyStateChange()
		return
	}

	g.disableGameTimerBoost()
	g.notifyStateChange()
	if onBat && allowScreenHib {
		g.mu.Lock()
		if !g.stopped && g.powerState.DisplayState == winapi.DisplayStateOff {
			g.cancelTimerLocked(&g.screenOffTimer)
			g.asyncWG.Add(1)
			var tm *time.Timer
			tm = time.AfterFunc(displayOffHibernateDelay, func() {
				defer g.asyncWG.Done()
				g.mu.Lock()
				if g.screenOffTimer == tm {
					g.screenOffTimer = nil
				}
				stoppedNow := g.stopped
				g.mu.Unlock()
				if stoppedNow {
					return
				}
				g.hibernateIdleForegroundOnScreenOff()
			})
			g.screenOffTimer = tm
		}
		g.mu.Unlock()
	}
}

func (g *Governor) canScreenOffHibernate() (bool, float64) {
	g.mu.Lock()
	ok := !g.stopped && g.powerState.DisplayState == winapi.DisplayStateOff
	cpuCeiling := g.policy.EcoCPUCeilingPct
	g.mu.Unlock()
	return ok, cpuCeiling
}

func (g *Governor) hibernateIdleForegroundOnScreenOff() {
	if paused, _ := g.IsPaused(); paused {
		return
	}
	stillOff, cpuCeiling := g.canScreenOffHibernate()
	if !stillOff {
		return
	}

	snap, err := g.snapshotter.Capture(true)
	if err != nil {
		return
	}
	if okNow, _ := g.canScreenOffHibernate(); !okNow {
		return
	}

	var dyedKeys []ProcKey
	visited := make(map[ProcKey]struct{}, len(snap.ForegroundTree))
	for _, k := range snap.ForegroundTree {
		if _, seen := visited[k]; seen {
			continue
		}
		visited[k] = struct{}{}
		p, ok := snap.Procs[k.PID]
		if !ok {
			continue
		}
		if p.ExemptReason == ExemptSelfOrSystem || p.ExemptReason == ExemptMicroWhitelist ||
			p.ExemptReason == ExemptCustomWhitelist || p.ExemptReason == ExemptActiveAudio {
			continue
		}
		if cpuCeiling > 0 && snap.HasCPUSample && p.CPUPercent >= cpuCeiling {
			continue
		}
		if okNow, _ := g.canScreenOffHibernate(); !okNow {
			if len(dyedKeys) > 0 {
				g.ledger.RestoreSubtree(dyedKeys)
			}
			return
		}
		if !g.ledger.IsDyed(k) && g.ledger.ApplyBackgroundDye(k) {
			dyedKeys = append(dyedKeys, k)
		}
	}
	if len(dyedKeys) > 0 {
		g.mu.Lock()
		if g.stopped || g.powerState.DisplayState != winapi.DisplayStateOff {
			g.mu.Unlock()
			g.ledger.RestoreSubtree(dyedKeys)
			return
		}
		g.screenHibernated = append(g.screenHibernated, dyedKeys...)
		g.mu.Unlock()
		g.activity.Add(ActivityEco, fmt.Sprintf("息屏前台节能 %d 个进程", len(dyedKeys)), "亮屏瞬间自动恢复")
	}
}

func filterRestorableForeground(snap *SystemSnapshot, keys []ProcKey, blacklistThrottleFg bool) []ProcKey {
	if !blacklistThrottleFg || snap == nil {
		return keys
	}
	out := make([]ProcKey, 0, len(keys))
	for _, k := range keys {
		if p, ok := snap.Procs[k.PID]; ok && p.IsBlacklisted {
			continue
		}
		out = append(out, k)
	}
	return out
}

func (g *Governor) runAdaptiveDyeLoop() {
	defer g.wg.Done()

	timer := time.NewTimer(time.Hour)
	timerArmed := false
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}

	rearmTimer := func(d time.Duration) {
		if timerArmed && !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d)
		timerArmed = true
	}

	stopTimer := func() {
		if timerArmed {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerArmed = false
		}
	}

	if g.isBatteryMode() {
		rearmTimer(400 * time.Millisecond)
	} else if g.isACBackgroundEcoEnabled() {
		rearmTimer(g.CurrentGraceDuration())
	}

	for {
		select {
		case <-g.stopCh:
			if timerArmed {
				timer.Stop()
			}
			return

		case newFgPID := <-g.focusCh:
			nextDue, hasPending, allowDye, ok := g.handleForegroundFocusEvent(newFgPID)
			if !ok {
				continue
			}
			if allowDye && hasPending {
				rearmTimer(nextDue)
			} else if !allowDye {
				stopTimer()
			}
			g.notifyStateChange()

		case <-g.powerWakeCh:
			g.mu.Lock()
			pending := len(g.unfocusedSince)
			swept := g.initialACSwept
			g.mu.Unlock()
			if g.isBatteryMode() {
				rearmTimer(300 * time.Millisecond)
			} else if g.isACBackgroundEcoEnabled() {
				if pending > 0 || !swept {
					rearmTimer(300 * time.Millisecond)
				}
			} else {
				stopTimer()
			}

		case <-timer.C:
			timerArmed = false
			nextWait := g.processPendingGraceQueue()
			if nextWait > 0 {
				rearmTimer(nextWait)
			}
		}
	}
}

func (g *Governor) handleForegroundFocusEvent(newFgPID uint32) (nextDue time.Duration, hasPending bool, allowDye bool, ok bool) {
	g.mu.Lock()
	blThrottleFg := g.policy.BlacklistThrottleForeground
	g.mu.Unlock()

	// Zero-latency foreground un-throttle: restore the newly focused PID's CPU/Memory/I/O/EcoQoS
	// immediately (<0.1 ms) BEFORE taking a full NtQuerySystemInformation process snapshot.
	fastRestored := 0
	if newFgPID != 0 && !blThrottleFg {
		fastRestored = g.ledger.RestoreByPID(newFgPID)
	}

	snap, err := g.snapshotter.Capture(false)
	if err != nil {
		return 0, false, false, false
	}

	paused, _ := g.IsPaused()
	newTree := snap.ExpandAppTree(newFgPID)
	if len(newTree) > 0 {
		restorable := filterRestorableForeground(snap, newTree, blThrottleFg)
		treeRestored := g.ledger.RestoreSubtree(restorable)
		if totalRestored := fastRestored + treeRestored; totalRestored > 0 {
			if fgProc, hasFg := snap.Procs[newFgPID]; hasFg {
				g.activity.Add(ActivityEco, fmt.Sprintf("恢复前台 %s", fgProc.Name),
					fmt.Sprintf("整树恢复 %d 个进程", totalRestored))
			}
		}
		if blThrottleFg && !paused {
			for _, k := range newTree {
				if p, hasP := snap.Procs[k.PID]; hasP && p.IsBlacklisted && !g.ledger.IsDyed(k) {
					g.ledger.ApplyBackgroundDye(k)
				}
			}
		}
	} else if fastRestored > 0 {
		if fgProc, hasFg := snap.Procs[newFgPID]; hasFg {
			g.activity.Add(ActivityEco, fmt.Sprintf("恢复前台 %s", fgProc.Name),
				fmt.Sprintf("极速恢复 %d 个进程", fastRestored))
		}
	}
	if g.extGuard != nil {
		g.extGuard.EnforcePersistentCaps(snap)
	}

	newTreeKeySet := make(map[ProcKey]struct{}, len(newTree)+1)
	var newFgKey ProcKey
	if fgP, hasFg := snap.Procs[newFgPID]; hasFg {
		newFgKey = fgP.Key
		newTreeKeySet[newFgKey] = struct{}{}
	}
	for _, k := range newTree {
		newTreeKeySet[k] = struct{}{}
	}

	now := time.Now()
	grace := g.CurrentGraceDuration()
	allowDye = g.isBatteryMode() || g.isACBackgroundEcoEnabled()
	var immediateBlacklist []ProcKey

	g.mu.Lock()
	for k := range g.unfocusedSince {
		if _, alive := snap.AliveKeys[k]; !alive {
			delete(g.unfocusedSince, k)
		}
	}
	for k, ts := range g.recentUnfocused {
		if _, alive := snap.AliveKeys[k]; !alive || now.Sub(ts) > recentUnfocusedRetention {
			delete(g.recentUnfocused, k)
		}
	}
	for k := range newTreeKeySet {
		delete(g.recentUnfocused, k)
		delete(g.proBalanceActive, k)
	}
	trackUnfocused := func(prevKey ProcKey) {
		if prevKey.PID == 0 {
			return
		}
		if _, stillFg := newTreeKeySet[prevKey]; stillFg {
			return
		}
		p, alive := snap.Procs[prevKey.PID]
		if !alive || p.Key != prevKey {
			return
		}
		if p.IsBlacklisted {
			immediateBlacklist = append(immediateBlacklist, prevKey)
			return
		}
		g.recentUnfocused[prevKey] = now
		if allowDye {
			if _, already := g.unfocusedSince[prevKey]; !already {
				g.unfocusedSince[prevKey] = now
			}
		}
	}
	for _, prevMember := range g.lastFgTree {
		trackUnfocused(prevMember)
	}
	if g.lastFgKey.PID != 0 {
		trackUnfocused(g.lastFgKey)
	}

	if allowDye {
		for k := range newTreeKeySet {
			delete(g.unfocusedSince, k)
		}
	} else {
		clear(g.unfocusedSince)
	}
	g.lastFgPID = newFgPID
	g.lastFgKey = newFgKey
	g.lastFgTree = newTree
	nextDue, hasPending = computeEarliestDue(g.unfocusedSince, now, grace)
	g.mu.Unlock()

	// Blacklisted processes that just lost focus are throttled immediately (0s grace, even on AC with AC eco off).
	if len(immediateBlacklist) > 0 && !paused {
		seenBL := make(map[ProcKey]struct{}, len(immediateBlacklist))
		dyedBL := 0
		var blNames []string
		for _, k := range immediateBlacklist {
			if _, done := seenBL[k]; done || g.ledger.IsDyed(k) {
				continue
			}
			seenBL[k] = struct{}{}
			if g.ledger.ApplyBackgroundDye(k) {
				dyedBL++
				if p, hasP := snap.Procs[k.PID]; hasP {
					blNames = appendUniqueName(blNames, p.Name)
				}
			}
		}
		if dyedBL > 0 {
			g.activity.Add(ActivityRule, fmt.Sprintf("黑名单失焦立即节能 %d 个进程", dyedBL),
				summarizeNames(blNames, dyedBL))
		}
	}

	return nextDue, hasPending, allowDye, true
}

func (g *Governor) enforceBlacklistSnapshot(snap *SystemSnapshot, throttleFg bool) (int, []string) {
	if snap == nil {
		return 0, nil
	}
	visited := make(map[ProcKey]struct{}, 16)
	dyed := 0
	var names []string
	for _, p := range snap.Procs {
		if !p.IsBlacklisted {
			continue
		}
		if !throttleFg && p.ExemptReason == ExemptForegroundTree {
			continue
		}
		if _, done := visited[p.Key]; done || g.ledger.IsDyed(p.Key) {
			continue
		}
		visited[p.Key] = struct{}{}
		if g.ledger.ApplyBackgroundDye(p.Key) {
			dyed++
			names = appendUniqueName(names, p.Name)
		}
	}
	return dyed, names
}

func canDyeProcessByCPU(snap *SystemSnapshot, p *ProcEntry, cpuCeiling float64) bool {
	if p == nil {
		return false
	}
	if p.IsBlacklisted {
		return true
	}
	if cpuCeiling <= 0 || !snap.HasCPUSample {
		return true
	}
	return p.CPUPercent < cpuCeiling
}

func (g *Governor) processPendingGraceQueue() time.Duration {
	if paused, rem := g.IsPaused(); paused {
		g.mu.Lock()
		hasPending := len(g.unfocusedSince) > 0
		g.mu.Unlock()
		if hasPending {
			if snap, err := g.snapshotter.Capture(false); err == nil {
				g.ledger.PruneDead(snap.AliveKeys)
				g.mu.Lock()
				for k := range g.unfocusedSince {
					if _, alive := snap.AliveKeys[k]; !alive {
						delete(g.unfocusedSince, k)
					}
				}
				g.mu.Unlock()
			}
		}
		return rem
	}

	grace := g.CurrentGraceDuration()
	now := time.Now()
	onBat := g.isBatteryMode()

	g.mu.Lock()
	pol := g.policy
	g.mu.Unlock()

	if !onBat && !pol.ACBackgroundEco {
		g.mu.Lock()
		clear(g.unfocusedSince)
		g.mu.Unlock()
		return 0
	}

	snap, err := g.snapshotter.Capture(true)
	if err != nil {
		return 0
	}
	g.ledger.PruneDead(snap.AliveKeys)
	if g.extGuard != nil {
		g.extGuard.EnforcePersistentCaps(snap)
	}

	// Only wait for a CPU delta sample if user configured a non-zero CPU protection ceiling.
	if pol.EcoCPUCeilingPct > 0 && !snap.HasCPUSample {
		return 350 * time.Millisecond
	}

	g.mu.Lock()
	doBootSweep := false
	if onBat {
		if !g.initialBatSwept {
			g.initialBatSwept = true
			doBootSweep = true
		}
	} else if !g.initialACSwept {
		g.initialACSwept = true
		doBootSweep = true
	}
	g.mu.Unlock()

	if doBootSweep {
		g.mu.Lock()
		for _, p := range snap.Procs {
			if p.ExemptReason == ExemptNone && canDyeProcessByCPU(snap, p, pol.EcoCPUCeilingPct) && !g.ledger.IsDyed(p.Key) {
				if _, tracked := g.unfocusedSince[p.Key]; !tracked {
					g.unfocusedSince[p.Key] = now.Add(-grace)
				}
			}
		}
		g.mu.Unlock()
	}

	var shortestRemaining time.Duration
	g.mu.Lock()
	var dueKeys []ProcKey
	for key, since := range g.unfocusedSince {
		p, alive := snap.Procs[key.PID]
		if !alive || p.Key != key || p.ExemptReason != ExemptNone {
			delete(g.unfocusedSince, key)
			continue
		}
		elapsed := now.Sub(since)
		if elapsed < grace {
			rem := grace - elapsed
			if shortestRemaining == 0 || rem < shortestRemaining {
				shortestRemaining = rem
			}
			continue
		}
		delete(g.unfocusedSince, key)
		dueKeys = append(dueKeys, key)
	}
	g.mu.Unlock()

	// Deduplicated tree expansion: eliminates O(N^2) duplicate OpenProcess/SetProcessInformation storms
	// when multi-process trees (e.g. Chrome/Electron) have dozens of PIDs maturing simultaneously.
	visited := make(map[ProcKey]struct{}, len(dueKeys)*2)
	dyedNow := 0
	var dyedNames []string

	for _, key := range dueKeys {
		p, ok := snap.Procs[key.PID]
		if !ok || p.Key != key || p.ExemptReason != ExemptNone {
			continue
		}
		if !canDyeProcessByCPU(snap, p, pol.EcoCPUCeilingPct) {
			continue
		}
		for _, member := range snap.ExpandAppTree(key.PID) {
			if _, seen := visited[member]; seen {
				continue
			}
			visited[member] = struct{}{}
			if g.ledger.IsDyed(member) {
				continue
			}
			mp, ok := snap.Procs[member.PID]
			if !ok || mp.Key != member || mp.ExemptReason != ExemptNone {
				continue
			}
			if !canDyeProcessByCPU(snap, mp, pol.EcoCPUCeilingPct) {
				continue
			}
			if g.ledger.ApplyBackgroundDye(member) {
				dyedNow++
				dyedNames = appendUniqueName(dyedNames, mp.Name)
			}
		}
	}

	if dyedNow > 0 {
		prioLabel := ecoPriorityLabel(pol.EcoPriorityClass)
		g.logf("[Governor] Dyed %d background processes -> Prio=1 + %s + EcoQoS (total=%d)",
			dyedNow, prioLabel, g.ledger.DyedCount())
		g.activity.Add(ActivityEco, fmt.Sprintf("后台节能 %d 个进程 (%s)", dyedNow, prioLabel),
			summarizeNames(dyedNames, dyedNow))
		g.notifyStateChange()
	}
	return shortestRemaining
}

// runHouseKeepingSweep catches newly spawned background processes and auto-restarted helpers
// even when the user never switches foreground windows (matching Energy Star X HouseKeeping).
func (g *Governor) runHouseKeepingSweep() {
	if paused, _ := g.IsPaused(); paused {
		return
	}

	g.mu.Lock()
	pol := g.policy
	onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
	g.mu.Unlock()

	snap, err := g.snapshotter.Capture(true)
	if err != nil {
		return
	}
	g.ledger.PruneDead(snap.AliveKeys)

	blDyed, blNames := g.enforceBlacklistSnapshot(snap, pol.BlacklistThrottleForeground)
	if blDyed > 0 {
		g.activity.Add(ActivityRule, fmt.Sprintf("巡检黑名单强制节能 %d 个进程", blDyed), summarizeNames(blNames, blDyed))
	}

	allowEco := onBat || pol.ACBackgroundEco
	if !allowEco {
		if blDyed > 0 {
			g.notifyStateChange()
		}
		return
	}

	now := time.Now()
	grace := g.CurrentGraceDuration()
	visited := make(map[ProcKey]struct{}, 32)
	dyedNow := 0
	var dyedNames []string
	var newlyQueued bool

	g.mu.Lock()
	for k := range g.unfocusedSince {
		if _, alive := snap.AliveKeys[k]; !alive {
			delete(g.unfocusedSince, k)
		}
	}
	pendingCopy := make(map[ProcKey]time.Time, len(g.unfocusedSince))
	for k, v := range g.unfocusedSince {
		pendingCopy[k] = v
	}
	g.mu.Unlock()

	for _, p := range snap.Procs {
		if p.ExemptReason != ExemptNone || p.IsBlacklisted {
			continue
		}
		if g.ledger.IsDyed(p.Key) {
			continue
		}
		if !canDyeProcessByCPU(snap, p, pol.EcoCPUCeilingPct) {
			continue
		}
		// Respect any active unexpired focus-loss grace entry.
		if since, tracked := pendingCopy[p.Key]; tracked && now.Sub(since) < grace {
			continue
		}

		// For freshly launched background processes younger than grace, queue them instead of throttling mid-startup.
		age := processAgeFromFiletime(p.Key.CreateTime, now)
		if age > 0 && age < grace {
			g.mu.Lock()
			if _, tracked := g.unfocusedSince[p.Key]; !tracked {
				g.unfocusedSince[p.Key] = now
				newlyQueued = true
			}
			g.mu.Unlock()
			continue
		}

		for _, member := range snap.ExpandAppTree(p.Key.PID) {
			if _, seen := visited[member]; seen {
				continue
			}
			visited[member] = struct{}{}
			if g.ledger.IsDyed(member) {
				continue
			}
			mp, ok := snap.Procs[member.PID]
			if !ok || mp.ExemptReason != ExemptNone {
				continue
			}
			if !canDyeProcessByCPU(snap, mp, pol.EcoCPUCeilingPct) {
				continue
			}
			if g.ledger.ApplyBackgroundDye(member) {
				dyedNow++
				dyedNames = appendUniqueName(dyedNames, mp.Name)
			}
		}
	}

	if newlyQueued {
		select {
		case g.powerWakeCh <- struct{}{}:
		default:
		}
	}
	if dyedNow > 0 {
		prioLabel := ecoPriorityLabel(pol.EcoPriorityClass)
		g.logf("[HouseKeeping] Swept %d new background processes -> %s + EcoQoS (total=%d)",
			dyedNow, prioLabel, g.ledger.DyedCount())
		g.activity.Add(ActivityEco, fmt.Sprintf("定时巡检节能 %d 个后台进程", dyedNow), summarizeNames(dyedNames, dyedNow))
		g.notifyStateChange()
	} else if blDyed > 0 {
		g.notifyStateChange()
	}
}

func (g *Governor) getLowMemOps() lowMemWatcherOps {
	if g.lowMemOps != nil {
		return *g.lowMemOps
	}
	return lowMemWatcherOps{
		createLowMemNotif: winapi.CreateLowMemoryNotification,
		closeHandle:       winapi.CloseHandle,
		waitTwoHandles:    winapi.WaitForTwoHandles,
		waitHandleTimeout: winapi.WaitHandleTimeout,
		isFullscreen:      winapi.IsForegroundFullscreenApp,
		reap:              g.reaper.Reap,
		queryGlobalMemory: winapi.QueryGlobalMemoryStatus,
	}
}

func (g *Governor) waitLowMemSleep(d time.Duration) bool {
	if d <= 0 {
		select {
		case <-g.stopCh:
			return true
		default:
			return false
		}
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-g.stopCh:
		return true
	case <-g.lowMemWakeCh:
		return false
	case <-tm.C:
		return false
	}
}

func (g *Governor) runLowMemoryWatcher() {
	defer g.wg.Done()

	ops := g.getLowMemOps()
	hLowMem, err := ops.createLowMemNotif()
	if err != nil || hLowMem == 0 {
		g.logf("[LowMem] Warning: CreateMemoryResourceNotification failed: %v", err)
		return
	}
	defer ops.closeHandle(hLowMem)

	for {
		select {
		case <-g.stopCh:
			return
		default:
		}

		// Do not poll the level-triggered hLowMem handle while paused or during cooldown;
		// waiting on hLowMem while OS memory stays low would return immediately and spin CPU.
		if paused, pauseRem := g.IsPaused(); paused {
			if g.waitLowMemSleep(pauseRem) {
				return
			}
			continue
		}

		g.mu.Lock()
		lastAuto := g.lastAutoReap
		g.mu.Unlock()
		if !lastAuto.IsZero() {
			sinceLast := time.Since(lastAuto)
			if sinceLast < autoLowMemCooldown {
				if g.waitLowMemSleep(autoLowMemCooldown - sinceLast) {
					return
				}
				continue
			}
		}

		var waitRes uint32
		if g.lowMemStopEvt != 0 {
			waitRes = ops.waitTwoHandles(g.lowMemStopEvt, hLowMem, 10000)
			if waitRes == winapi.WaitObject0 {
				return
			}
			if waitRes != winapi.WaitObject1 {
				continue
			}
		} else {
			waitRes = ops.waitHandleTimeout(hLowMem, 2500)
			if waitRes != winapi.WaitObject0 {
				continue
			}
		}

		if paused, _ := g.IsPaused(); paused {
			continue
		}

		g.mu.Lock()
		lastAuto = g.lastAutoReap
		onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
		autoWSL := g.policy.AutoCleanWSL
		wslThresh := g.policy.WSLThresholdMB
		dcPct := g.policy.DCConservativeAvailPct
		g.mu.Unlock()

		if !lastAuto.IsZero() && time.Since(lastAuto) < autoLowMemCooldown {
			continue
		}

		g.mu.Lock()
		g.lastAutoReap = time.Now()
		g.mu.Unlock()

		trigger := TriggerAutoLowMem
		if ops.isFullscreen() {
			trigger = TriggerGameStandbyGuard
		}

		if rep, err := ops.reap(trigger, onBat); err == nil && rep != nil {
			g.recordReport(rep)
			g.logf("[AutoReap] %s -> used %d%%->%d%% (freed %.0f MB, free+zero %+.0f MB) in %.1f ms",
				trigger.String(), rep.MemLoadBefore, rep.MemLoadAfter, rep.FreedUsedMB, rep.FreedFreeZeroMB,
				float64(rep.TotalElapsed.Microseconds())/1000.0)
			g.notifyStateChange()
			g.notifyAutoCleanDone(rep)

			if trigger == TriggerAutoLowMem && autoWSL && g.extGuard != nil {
				allowWSL := !onBat
				if onBat && rep.AvailBeforeMB > 0 {
					if ms, errMS := ops.queryGlobalMemory(); errMS == nil && ms.TotalPhys > 0 {
						availPct := float64(ms.AvailPhys) * 100.0 / float64(ms.TotalPhys)
						allowWSL = availPct < dcPct
					}
				}
				if allowWSL {
					_, _, _ = g.extGuard.ReliefWSL2CacheContext(g.stopCtx, g.snapshotter, nil, false, onBat, wslThresh)
				}
			}
		}
	}
}

func (g *Governor) isBatteryMode() bool {
	g.mu.Lock()
	b := g.powerState.OnBattery || g.powerState.BatterySaverOn
	g.mu.Unlock()
	return b
}

func (g *Governor) isACBackgroundEcoEnabled() bool {
	g.mu.Lock()
	v := g.policy.ACBackgroundEco
	g.mu.Unlock()
	return v
}

func (g *Governor) CurrentGraceDuration() time.Duration {
	g.mu.Lock()
	ps := g.powerState
	pol := g.policy
	g.mu.Unlock()

	if ps.BatterySaverOn || (ps.OnBattery && ps.BatteryPercent >= 0 && ps.BatteryPercent <= 20) {
		return time.Duration(pol.DCLowBatGraceSeconds * float64(time.Second))
	}
	if ps.OnBattery {
		return time.Duration(pol.DCGraceSeconds * float64(time.Second))
	}
	return time.Duration(pol.ACGraceSeconds * float64(time.Second))
}

func computeEarliestDue(unfocusedSince map[ProcKey]time.Time, now time.Time, grace time.Duration) (time.Duration, bool) {
	if len(unfocusedSince) == 0 {
		return 0, false
	}
	var minRem time.Duration
	first := true
	for _, since := range unfocusedSince {
		rem := grace - now.Sub(since)
		if rem < 50*time.Millisecond {
			rem = 50 * time.Millisecond
		}
		if first || rem < minRem {
			minRem = rem
			first = false
		}
	}
	return minRem, true
}

// runPeriodicMaintenanceLoop drives two decoupled cadences inside a single lightweight goroutine:
//   - Fast cadence (TrayRefreshSeconds, 1-30s): microsecond GlobalMemoryStatusEx tray sync + threshold check.
//   - Slow cadence (10s AC / 20s DC) + HouseKeeping cadence: power reconcile, Job Object caps, ISLC/interval clean,
//     and periodic background process HouseKeeping sweep.
//
// Skips all work while the display is off for zero-wakeup battery discipline.
func computeNextMaintenanceDelay(
	now time.Time,
	dispOff, paused, onBat, hasCaps, timerBoostActive bool,
	pol config.Config,
	lastTray, lastPB, lastISLC, lastCap, lastTimer, lastSlow, lastHK time.Time,
) time.Duration {
	if dispOff {
		return 15 * time.Second
	}
	traySec := pol.TrayRefreshSeconds
	if traySec < 1 {
		traySec = 2
	}
	dueIn := func(last time.Time, interval time.Duration) time.Duration {
		if last.IsZero() {
			return interval
		}
		rem := interval - now.Sub(last)
		if rem < 0 {
			return 0
		}
		return rem
	}

	minDelay := dueIn(lastTray, time.Duration(traySec)*time.Second)
	consider := func(d time.Duration) {
		if d < minDelay {
			minDelay = d
		}
	}

	slowInt := acMaintenanceInterval
	if onBat {
		slowInt = dcMaintenanceInterval
	}
	consider(dueIn(lastSlow, slowInt))

	if !paused {
		if pol.EnableProBalance {
			consider(dueIn(lastPB, proBalanceInterval))
		}
		if pol.EnableISLCGuard {
			consider(dueIn(lastISLC, islcFastCheckInterval))
		}
		if pol.EnableGameTimerBoost || timerBoostActive {
			consider(dueIn(lastTimer, gameTimerCheckInterval))
		}
		if hasCaps {
			capInt := acCapEnforceInterval
			if onBat {
				capInt = dcCapEnforceInterval
			}
			consider(dueIn(lastCap, capInt))
		}
	} else if timerBoostActive {
		consider(dueIn(lastTimer, gameTimerCheckInterval))
	}

	if pol.HouseKeepingIntervalSec > 0 {
		consider(dueIn(lastHK, time.Duration(pol.HouseKeepingIntervalSec)*time.Second))
	}

	if minDelay < 250*time.Millisecond {
		return 250 * time.Millisecond
	}
	if minDelay > 15*time.Second {
		return 15 * time.Second
	}
	return minDelay
}

func (g *Governor) runPeriodicMaintenanceLoop() {
	defer g.wg.Done()

	nextDelay := func(now time.Time) time.Duration {
		paused, _ := g.IsPaused()
		hasCaps := g.extGuard != nil && g.extGuard.HasCapRules()
		g.mu.Lock()
		dispOff := g.powerState.DisplayState == winapi.DisplayStateOff
		onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
		pol := g.policy
		tbActive := g.timerBoostActive
		lastTray := g.lastTrayRefresh
		lastPB := g.lastProBalance
		lastISLC := g.lastISLCCheck
		lastCap := g.lastCapEnforce
		lastTimer := g.lastTimerBoostCheck
		lastSlow := g.lastSlowMaint
		lastHK := g.lastHouseKeeping
		g.mu.Unlock()
		return computeNextMaintenanceDelay(
			now, dispOff, paused, onBat, hasCaps, tbActive, pol,
			lastTray, lastPB, lastISLC, lastCap, lastTimer, lastSlow, lastHK,
		)
	}

	timer := time.NewTimer(nextDelay(time.Now()))
	defer timer.Stop()

	for {
		wokenEarly := false
		select {
		case <-g.stopCh:
			return
		case <-g.maintWakeCh:
			wokenEarly = true
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}

		g.mu.Lock()
		dispOff := g.powerState.DisplayState == winapi.DisplayStateOff
		pol := g.policy
		onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
		lastTray := g.lastTrayRefresh
		lastTimer := g.lastTimerBoostCheck
		tbActive := g.timerBoostActive
		lastSlow := g.lastSlowMaint
		lastCap := g.lastCapEnforce
		lastHK := g.lastHouseKeeping
		lastPB := g.lastProBalance
		lastISLCCheck := g.lastISLCCheck
		g.mu.Unlock()

		now := time.Now()
		if !dispOff {
			paused, _ := g.IsPaused()

			traySec := pol.TrayRefreshSeconds
			if traySec < 1 {
				traySec = 2
			}
			trayInt := time.Duration(traySec) * time.Second
			if (!wokenEarly && lastTray.IsZero()) || (!lastTray.IsZero() && now.Sub(lastTray) >= trayInt) {
				g.mu.Lock()
				g.lastTrayRefresh = now
				g.mu.Unlock()
				g.notifyTrayRefresh()
				g.checkFastThresholdTrigger()
			}

			if (pol.EnableGameTimerBoost && !paused) || tbActive {
				if lastTimer.IsZero() || now.Sub(lastTimer) >= gameTimerCheckInterval || wokenEarly {
					g.mu.Lock()
					g.lastTimerBoostCheck = now
					g.mu.Unlock()
					g.reconcileGameTimerBoost(onBat, false, paused, pol.EnableGameTimerBoost)
				}
			}

			// Fast 2-tier ISLC Standby bloat guard (checked on its own 2s cadence, independent of TrayRefreshSeconds).
			if pol.EnableISLCGuard && !paused && (lastISLCCheck.IsZero() || now.Sub(lastISLCCheck) >= islcFastCheckInterval) {
				g.mu.Lock()
				g.lastISLCCheck = now
				g.mu.Unlock()
				g.checkFastISLCGuard(now, onBat, pol)
			}

			needCap := g.extGuard != nil && g.extGuard.HasCapRules() && !paused
			capDue := false
			if needCap {
				capInt := acCapEnforceInterval
				if onBat {
					capInt = dcCapEnforceInterval
				}
				capDue = lastCap.IsZero() || now.Sub(lastCap) >= capInt
			}
			pbDue := pol.EnableProBalance && !paused && (lastPB.IsZero() || now.Sub(lastPB) >= proBalanceInterval)

			// Share a single lightweight Snapshotter.Capture(false) between ProBalance and ExtGuard caps.
			if capDue || pbDue {
				g.mu.Lock()
				if capDue {
					g.lastCapEnforce = now
				}
				if pbDue {
					g.lastProBalance = now
				}
				g.mu.Unlock()

				if snap, err := g.snapshotter.Capture(false); err == nil {
					if capDue && g.extGuard != nil {
						res := g.extGuard.EnforcePersistentCaps(snap)
						if res.NewlyCapped > 0 || res.Trimmed > 0 {
							g.recordCapEnforcement(res)
							g.notifyStateChange()
						}
					}
					if pbDue {
						g.runProBalanceTick(snap, now)
					}
				}
			}

			slowInterval := acMaintenanceInterval
			if onBat {
				slowInterval = dcMaintenanceInterval
			}
			if lastSlow.IsZero() || now.Sub(lastSlow) >= slowInterval {
				g.mu.Lock()
				g.lastSlowMaint = now
				g.mu.Unlock()

				_ = g.CurrentPowerState()
				g.checkSlowAutoTriggers()
			}

			if pol.HouseKeepingIntervalSec > 0 {
				hkInt := time.Duration(pol.HouseKeepingIntervalSec) * time.Second
				if lastHK.IsZero() {
					g.mu.Lock()
					g.lastHouseKeeping = now
					g.mu.Unlock()
				} else if now.Sub(lastHK) >= hkInt {
					g.mu.Lock()
					g.lastHouseKeeping = now
					g.mu.Unlock()
					g.runHouseKeepingSweep()
				}
			}
		}
		timer.Reset(nextDelay(time.Now()))
	}
}

// checkFastThresholdTrigger evaluates memory load percentage threshold on the fast tray cadence (1-30s).
func (g *Governor) checkFastThresholdTrigger() {
	if paused, _ := g.IsPaused(); paused {
		return
	}
	g.mu.Lock()
	pol := g.policy
	onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
	lastAuto := g.lastAutoReap
	g.mu.Unlock()

	if pol.AutoCleanAbovePct < 60 {
		return
	}
	now := time.Now()
	if now.Sub(lastAuto) < autoLowMemCooldown {
		return
	}
	ms, errMS := winapi.QueryGlobalMemoryStatus()
	if errMS != nil || int(ms.MemoryLoad) < pol.AutoCleanAbovePct {
		return
	}

	g.mu.Lock()
	g.lastAutoReap = now
	g.mu.Unlock()

	trig := TriggerAutoThreshold
	if winapi.IsForegroundFullscreenApp() {
		trig = TriggerGameStandbyGuard
	}
	if rep, err := g.reaper.Reap(trig, onBat); err == nil && rep != nil {
		g.recordReport(rep)
		g.logf("[AutoThreshold] %s (%d%% >= %d%%) -> freed %.0f MB in %.1f ms",
			trig.String(), rep.MemLoadBefore, pol.AutoCleanAbovePct, rep.FreedUsedMB,
			float64(rep.TotalElapsed.Microseconds())/1000.0)
		g.notifyStateChange()
		g.notifyAutoCleanDone(rep)

		if trig == TriggerAutoThreshold && pol.AutoCleanWSL && !onBat {
			g.launchAsyncWSLRelief(onBat, pol.WSLThresholdMB)
		}
	}
}

// checkFastISLCGuard executes a 2-tier Standby bloat purge:
//  1. If P0+P1 low-priority standby >= 512 MB, purge P0/P1 first (<2 ms) to preserve hot P5-P7 caches.
//  2. Only escalate to full P0-P7 Standby purge if Free+Zero still remains below ISLCFreeBelowMB.
func (g *Governor) checkFastISLCGuard(now time.Time, onBat bool, pol config.Config) {
	if !pol.EnableISLCGuard {
		return
	}
	g.mu.Lock()
	lastISLC := g.lastISLCClean
	g.mu.Unlock()
	if !lastISLC.IsZero() && now.Sub(lastISLC) < islcTriggerCooldown {
		return
	}

	ml, errML := winapi.QueryMemoryListInfo()
	if errML != nil {
		return
	}
	standbyMB := totalStandbyMB(ml)
	freeZeroMB := float64(ml.FreePageCount+ml.ZeroPageCount) * pageSizeBytes / (1024 * 1024)
	if standbyMB < pol.ISLCStandbyMB || freeZeroMB >= pol.ISLCFreeBelowMB {
		return
	}

	g.mu.Lock()
	g.lastISLCClean = now
	g.mu.Unlock()

	lowPrioMB := float64(ml.PageCountByPriority[0]+ml.PageCountByPriority[1]) * pageSizeBytes / (1024 * 1024)
	var rep *ReapReport
	var err error
	if lowPrioMB >= islcLowPrioMinMB {
		rep, err = g.reaper.ReapAreas(TriggerGameStandbyGuard, onBat, nil, "缓存轻释放 (P0/P1)")
		if err == nil && rep != nil && rep.FreeAfterMB >= pol.ISLCFreeBelowMB {
			g.recordReport(rep)
			g.logf("[ISLC] Tier-1 P0/P1 purge sufficient: Free+Zero %.0f->%.0f MB in %.1f ms",
				rep.FreeBeforeMB, rep.FreeAfterMB, float64(rep.TotalElapsed.Microseconds())/1000.0)
			g.notifyStateChange()
			g.notifyAutoCleanDone(rep)
			return
		}
	}

	if rep2, err2 := g.reaper.Reap(TriggerISLCStandby, onBat); err2 == nil && rep2 != nil {
		g.recordReport(rep2)
		g.logf("[ISLC] Tier-2 full Standby purge: Standby %.0f->%.0f MB, Free+Zero %.0f->%.0f MB in %.1f ms",
			rep2.StandbyBeforeMB, rep2.StandbyAfterMB, rep2.FreeBeforeMB, rep2.FreeAfterMB,
			float64(rep2.TotalElapsed.Microseconds())/1000.0)
		g.notifyStateChange()
		g.notifyAutoCleanDone(rep2)
	}
}

// proBalanceThresholds scales per-process CPU thresholds by logical core count so high-core
// CPUs (16-32T) still catch multi-thread background hogs while 4-core CPUs don't false-trigger on idle systems.
func proBalanceThresholds(numCPU int) (hogPct, soloHogPct, releasePct float64) {
	if numCPU <= 0 {
		numCPU = runtime.NumCPU()
	}
	if numCPU < 1 {
		numCPU = 1
	}
	oneCore := 100.0 / float64(numCPU)
	hogPct = oneCore
	if hogPct > proBalanceHogCPUPct {
		hogPct = proBalanceHogCPUPct
	}
	if hogPct < 6.0 {
		hogPct = 6.0
	}

	soloHogPct = 2.0 * oneCore
	if soloHogPct < proBalanceSoloHogCPUPct {
		soloHogPct = proBalanceSoloHogCPUPct
	}
	if soloHogPct > 40.0 {
		soloHogPct = 40.0
	}

	releasePct = hogPct * 0.45
	if releasePct > proBalanceReleaseCPUPct {
		releasePct = proBalanceReleaseCPUPct
	}
	if releasePct < 2.0 {
		releasePct = 2.0
	}
	return hogPct, soloHogPct, releasePct
}

// runProBalanceTick dynamically detects CPU contention and immediately restrains non-exempt
// high-CPU background processes (0s grace, even when ACBackgroundEco is off), automatically
// restoring them once their CPU usage settles while honoring EcoCPUCeilingPct and regular grace rules.
func (g *Governor) runProBalanceTick(snap *SystemSnapshot, now time.Time) {
	if snap == nil || !snap.HasCPUSample {
		return
	}
	g.mu.Lock()
	pol := g.policy
	onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
	stopped := g.stopped
	g.mu.Unlock()
	if stopped || !pol.EnableProBalance {
		return
	}

	grace := g.CurrentGraceDuration()
	hogPct, soloHogPct, releasePct := proBalanceThresholds(snap.NumCPU)

	totalCPU := 0.0
	for _, p := range snap.Procs {
		if p.CPUPercent > 0 {
			totalCPU += p.CPUPercent
		}
	}
	if totalCPU > 100.0 {
		totalCPU = 100.0
	}

	var toRestrain []*ProcEntry
	var toRelease []ProcKey

	g.mu.Lock()
	// Prune dead processes and evaluate active restraints for release.
	for k, st := range g.proBalanceActive {
		p, alive := snap.Procs[k.PID]
		if !alive || p.Key != k {
			delete(g.proBalanceActive, k)
			continue
		}
		if p.ExemptReason != ExemptNone {
			delete(g.proBalanceActive, k)
			if !(p.IsBlacklisted && pol.BlacklistThrottleForeground) {
				toRelease = append(toRelease, k)
			}
			continue
		}
		// If user configured EcoCPUCeilingPct > 0 to protect busy background builds/renders,
		// immediately release any restrained process above that ceiling.
		if pol.EcoCPUCeilingPct > 0 && p.CPUPercent >= pol.EcoCPUCeilingPct {
			delete(g.proBalanceActive, k)
			if !p.IsBlacklisted {
				toRelease = append(toRelease, k)
			}
			continue
		}

		calmQuiet := p.CPUPercent < releasePct && totalCPU < proBalanceSystemCPUPct
		busyIdle := p.CPUPercent < proBalanceBusyIdleCPUPct && totalCPU < proBalanceBusyIdleMaxTotal
		if calmQuiet || busyIdle {
			reqQuietDur := proBalanceReleaseQuietDur
			if !calmQuiet {
				reqQuietDur = proBalanceBusyIdleQuietDur
			}
			if st.quietSince.IsZero() {
				st.quietSince = now
				g.proBalanceActive[k] = st
			} else if now.Sub(st.quietSince) >= reqQuietDur {
				delete(g.proBalanceActive, k)
				// Only keep dyed if regular EcoQoS/Blacklist genuinely qualifies right now
				// (including having satisfied regular grace period and EcoCPUCeilingPct).
				keepDyed := p.IsBlacklisted
				if !keepDyed && (onBat || pol.ACBackgroundEco) && canDyeProcessByCPU(snap, p, pol.EcoCPUCeilingPct) {
					if since, tracked := g.unfocusedSince[k]; tracked {
						keepDyed = now.Sub(since) >= grace
					} else {
						keepDyed = now.Sub(st.restrainedAt) >= grace
					}
				}
				if !keepDyed {
					toRelease = append(toRelease, k)
				}
			}
		} else if !st.quietSince.IsZero() {
			st.quietSince = time.Time{}
			g.proBalanceActive[k] = st
		}
	}

	// Identify new background CPU hogs during contention or multi-core runaway spikes.
	for _, p := range snap.Procs {
		if p.ExemptReason != ExemptNone || p.IsBlacklisted {
			continue
		}
		if pol.EcoCPUCeilingPct > 0 && p.CPUPercent >= pol.EcoCPUCeilingPct {
			continue
		}
		if _, already := g.proBalanceActive[p.Key]; already {
			continue
		}
		if g.ledger.IsDyed(p.Key) {
			continue
		}
		hog := (totalCPU >= proBalanceSystemCPUPct && p.CPUPercent >= hogPct) ||
			(totalCPU >= proBalanceSoloTotalMinPct && p.CPUPercent >= soloHogPct)
		if hog {
			toRestrain = append(toRestrain, p)
		}
	}
	g.mu.Unlock()

	restoredCnt := 0
	for _, k := range toRelease {
		if g.ledger.RestoreProcess(k) {
			restoredCnt++
		}
	}

	restrainedCnt := 0
	var restrainedNames []string
	for _, p := range toRestrain {
		if g.ledger.ApplyBackgroundDye(p.Key) {
			g.mu.Lock()
			if !g.stopped {
				g.proBalanceActive[p.Key] = proBalanceEntry{name: p.Name, restrainedAt: now}
			}
			g.mu.Unlock()
			restrainedCnt++
			restrainedNames = appendUniqueName(restrainedNames, p.Name)
		}
	}

	if restrainedCnt > 0 {
		g.mu.Lock()
		canLog := now.Sub(g.lastProBalanceLog) >= 15*time.Second
		if canLog {
			g.lastProBalanceLog = now
		}
		g.mu.Unlock()
		if canLog {
			g.logf("[ProBalance] Restrained %d background CPU hog(s) at %.0f%% total CPU (%s)",
				restrainedCnt, totalCPU, summarizeNames(restrainedNames, restrainedCnt))
			g.activity.Add(ActivityEco, fmt.Sprintf("抗卡顿守护临时压制 %d 个高占用后台", restrainedCnt),
				fmt.Sprintf("%s（系统 CPU %.0f%%，负载回落后自动恢复）", summarizeNames(restrainedNames, restrainedCnt), totalCPU))
		}
		g.notifyStateChange()
	} else if restoredCnt > 0 {
		g.notifyStateChange()
	}
}

func (g *Governor) releaseAllProBalance(restoreProcesses bool) {
	g.mu.Lock()
	if len(g.proBalanceActive) == 0 {
		g.mu.Unlock()
		return
	}
	keys := make([]ProcKey, 0, len(g.proBalanceActive))
	for k := range g.proBalanceActive {
		keys = append(keys, k)
	}
	clear(g.proBalanceActive)
	g.mu.Unlock()
	if restoreProcesses {
		g.ledger.RestoreSubtree(keys)
	}
}

func (g *Governor) getTimerBoostOps() timerBoostOps {
	if g.timerOps != nil {
		return *g.timerOps
	}
	return timerBoostOps{
		isFullscreen: winapi.IsForegroundFullscreenApp,
		setTimerRes:  winapi.SetTimerResolution,
	}
}

func (g *Governor) reconcileGameTimerBoost(onBat, dispOff, paused, enable bool) {
	tOps := g.getTimerBoostOps()
	g.mu.Lock()
	stopped := g.stopped
	active := g.timerBoostActive
	g.mu.Unlock()

	want := enable && !onBat && !dispOff && !paused && !stopped && tOps.isFullscreen()
	if want && !active {
		if actual, err := tOps.setTimerRes(gameTimerResolution100ns, true); err == nil {
			g.mu.Lock()
			if g.stopped {
				g.mu.Unlock()
				_, _ = tOps.setTimerRes(gameTimerResolution100ns, false)
				return
			}
			g.timerBoostActive = true
			g.mu.Unlock()
			g.logf("[TimerBoost] Enabled 1ms fullscreen timer resolution (actual=%.2f ms)", float64(actual)/10000.0)
			g.activity.Add(ActivityPower, "全屏高精度定时器已启用", fmt.Sprintf("当前系统时钟精度 %.2f ms", float64(actual)/10000.0))
		}
	} else if !want && active {
		g.disableGameTimerBoost()
	}
}

func (g *Governor) disableGameTimerBoost() {
	g.mu.Lock()
	wasActive := g.timerBoostActive
	g.timerBoostActive = false
	g.mu.Unlock()
	if !wasActive {
		return
	}
	tOps := g.getTimerBoostOps()
	_, _ = tOps.setTimerRes(gameTimerResolution100ns, false)
	g.logf("[TimerBoost] Released fullscreen high-precision timer resolution")
}

// checkSlowAutoTriggers evaluates optional periodic cleanup interval (ISLC is handled on the fast cadence).
func (g *Governor) checkSlowAutoTriggers() {
	if paused, _ := g.IsPaused(); paused {
		return
	}

	g.mu.Lock()
	pol := g.policy
	onBat := g.powerState.OnBattery || g.powerState.BatterySaverOn
	lastInt := g.lastIntervalClean
	g.mu.Unlock()

	now := time.Now()

	// Optional periodic cleanup interval
	if pol.AutoCleanIntervalMin > 0 {
		interval := time.Duration(pol.AutoCleanIntervalMin) * time.Minute
		if lastInt.IsZero() {
			g.mu.Lock()
			g.lastIntervalClean = now
			g.mu.Unlock()
		} else if now.Sub(lastInt) >= interval {
			g.mu.Lock()
			g.lastIntervalClean = now
			g.mu.Unlock()
			if !winapi.IsForegroundFullscreenApp() {
				if rep, err := g.reaper.Reap(TriggerAutoInterval, onBat); err == nil && rep != nil {
					g.recordReport(rep)
					g.logf("[AutoInterval] Every %dm -> freed %.0f MB in %.1f ms",
						pol.AutoCleanIntervalMin, rep.FreedUsedMB,
						float64(rep.TotalElapsed.Microseconds())/1000.0)
					g.notifyStateChange()
					g.notifyAutoCleanDone(rep)
				}
			}
		}
	}
}

func processAgeFromFiletime(createTime int64, now time.Time) time.Duration {
	if createTime <= winEpochDiff100ns {
		return 0
	}
	created := time.Unix(0, (createTime-winEpochDiff100ns)*100)
	if created.After(now) {
		return 0
	}
	return now.Sub(created)
}

func ecoPriorityLabel(mode string) string {
	if mode == config.EcoPriorityIdle {
		return "强力"
	}
	return "标准"
}

func appendUniqueName(names []string, name string) []string {
	if name == "" || len(names) >= 4 {
		return names
	}
	for _, n := range names {
		if strings.EqualFold(n, name) {
			return names
		}
	}
	return append(names, name)
}

func summarizeNames(names []string, total int) string {
	if len(names) == 0 {
		return ""
	}
	if len(names) > 3 {
		names = names[:3]
	}
	joined := strings.Join(names, ", ")
	if total > len(names) {
		return fmt.Sprintf("%s 等 %d 个进程", joined, total)
	}
	return joined
}

func (g *Governor) notifyStateChange() {
	g.mu.Lock()
	fn := g.onStateChange
	g.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (g *Governor) notifyTrayRefresh() {
	g.mu.Lock()
	fn := g.onTrayRefresh
	g.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (g *Governor) notifyAutoCleanDone(rep *ReapReport) {
	if rep == nil {
		return
	}
	g.mu.Lock()
	fn := g.onAutoCleanDone
	g.mu.Unlock()
	if fn != nil {
		fn(rep)
	}
}

func (g *Governor) recordCapEnforcement(res CapEnforcementSummary) {
	if res.Trimmed > 0 {
		detail := summarizeNames(res.TrimmedNames, res.Trimmed)
		g.logf("[MemCap] Trimmed %d over-limit process(es) (%s)", res.Trimmed, detail)
		g.activity.Add(ActivityRule, fmt.Sprintf("内存限额超标回收 %d 个实例", res.Trimmed), detail)
	} else if res.NewlyCapped > 0 {
		g.logf("[MemCap] Armed memory cap on %d process(es)", res.NewlyCapped)
		g.activity.Add(ActivityRule, fmt.Sprintf("内存限额生效 %d 个实例", res.NewlyCapped), "")
	}
}

func (g *Governor) logf(format string, args ...any) {
	if g.logger != nil {
		g.logger.Printf(format, args...)
	}
}
