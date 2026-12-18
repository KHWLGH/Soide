//go:build windows && amd64

package ui

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"soide/internal/config"
	"soide/internal/engine"
	"soide/internal/winapi"

	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/locales/zh-Hans"
	"github.com/egoist/mygo/ui"
)

const (
	historyRingLen      = 48
	activeUIMemLimit    = int64(128 << 20)
	idleTrayMemLimit    = int64(32 << 20)
	memLimitRelaxDelay  = 10 * time.Second
	sliderCommitDebounce = 180 * time.Millisecond
)

type procStatusKind uint8

const (
	statusMonitor procStatusKind = iota
	statusForeground
	statusAudio
	statusCustomWL
	statusCoreWL
	statusSystem
	statusDyed
	statusBlacklisted
	statusCooldown
)

type procRowView struct {
	Key               engine.ProcKey
	Name              string
	LowerName         string
	PIDStr            string
	PrivWSMB          float64
	PrivWSStr         string
	CommitMB          float64
	CommitStr         string
	CPUPct            float64
	CPUStr            string
	StatusKind        procStatusKind
	StatusText        string
	MatchedRule       string
	CapMB             int
	CapPct            int
	NearCap           bool
	IsDyed            bool
	IsSystemCore      bool
	IsCoreProtected   bool
	IsDynamicExempt   bool
	InCustomWhitelist bool
	InBlacklist       bool
	IsWSL             bool
}

type pendingRowActionKind uint8

const (
	rowActionNone pendingRowActionKind = iota
	rowActionStripWS
	rowActionDye
	rowActionRestore
	rowActionSetCap
	rowActionLiftCap
	rowActionAddWhitelist
	rowActionRemoveWhitelist
	rowActionAddBlacklist
	rowActionRemoveBlacklist
	rowActionReliefWSL
)

type updateCheckState uint8

const (
	updateIdle updateCheckState = iota
	updateChecking
	updateUpToDate
	updateAvailable
	updateError
)

type pendingRowAction struct {
	kind  pendingRowActionKind
	key   engine.ProcKey
	row   procRowView
	capMB int
}

var (
	resolveLogPath = config.LogPath
	resolveDataDir = config.DataDir
)

type telemetrySample struct {
	takenAt          time.Time
	memStatus        winapi.MemoryStatusEx
	hasMemStatus     bool
	memList          winapi.SystemMemoryListInformation
	hasMemList       bool
	fileCacheInfo    winapi.SystemFileCacheInformation
	hasFileCache     bool
	powerSnap        winapi.PowerStateSnapshot
	overlayMode      int
	displayHz        uint32
	fullscreenActive bool
	dyedCount        int
	cappedCount      int
	cleanCount       int
	freedMB          float64
	hasWSLState      bool
	wslAlive         bool
	wslResidentMB    float64
	lastReport       *engine.ReapReport
	snap             *engine.SystemSnapshot
}

type Shell struct {
	gov         *engine.Governor
	snapshotter *engine.Snapshotter
	ledger      *engine.Ledger
	reaper      *engine.Reaper
	extGuard    *engine.ExtGuard
	logger      *log.Logger

	cfgPath     string
	cfgDir      string
	logPath     string
	exePath     string
	isElevated  bool
	privWarning string
	cfg         config.Config

	explicitQuit      atomic.Bool
	reapBusy          atomic.Bool
	wslBusy           atomic.Bool
	updateCheckBusy   atomic.Bool
	autostartBusy     atomic.Bool
	procSnapBusy      atomic.Bool
	procSnapQueued    atomic.Bool
	telemetryBusy     atomic.Bool
	telemetryWantAud  atomic.Bool
	telemetryWantFly  atomic.Bool
	telemetryWantProc atomic.Bool
	ruleCacheBusy     atomic.Bool
	uiUpdatePending   atomic.Bool
	trayUpdatePending atomic.Bool
	flyoutVisible     atomic.Bool
	activeTabAtomic   atomic.Int32
	activeHotkey      string
	lastTrayPct       int
	lastTrayBat       bool
	lastTrayWarn      int
	lastTrayDanger    int
	lastTrayDark      bool
	trayDark          bool
	lastTrayTooltip   string

	mu                sync.Mutex
	tray              *mygo.Tray
	win               *mygo.Window
	winVibrancy       mygo.Vibrancy
	winReopening      bool
	winRestoreBounds  mygo.Rectangle
	winRestoreMax     bool
	flyout            *mygo.Window
	flyoutVibrancy    mygo.Vibrancy
	flyoutDestroying  bool
	memLimitTimer     *time.Timer
	uninstallTrayHook func()

	// Serialized async config commit queue (prevents disk fsync & ApplyPolicy from blocking UI frames).
	asyncConfigCommit  bool
	commitMu           sync.Mutex
	commitTimer        *time.Timer
	commitWorkerBusy   bool
	commitPending      bool
	commitCfg          config.Config
	commitRefreshTray  bool
	commitRefreshProc  bool
	commitRefreshRules bool
	commitActions      []func()
	commitDoneCh       chan struct{}
	configCommitHook   func(cfg config.Config) error

	// Testability hooks (nil uses production mygo / winapi implementations).
	uiRunner             func(fn func())
	flyoutBlurCheckHook  func() bool
	hotkeyRegister       func(acc string, fn func()) error
	hotkeyUnregister     func(acc string)
	trayDestroyHook      func(t *mygo.Tray)
	isAutostartReg       func() bool
	setAutostartTask     func(enable bool, exePath string) error
	trimProcessWSHook    func(key engine.ProcKey) error
	relaunchElevatedHook func(exePath, args string) error
	notifyDesktopHook    func(title, body string, isAuto bool)
	activeRuleCapMBHook  func(key engine.ProcKey) (int, int)
	invalidateWinHook    func()
	wslReliefHook        func(onBattery bool, thresholdMB float64) (float64, bool, error)
	checkUpdateHook      func(ctx context.Context, currentVersion string) (config.UpdateCheckResult, error)
	openURLHook          func(rawURL string) error

	// View state (read/mutated strictly on MyGo main thread)
	activeTab             int // 0=概览, 1=进程, 2=名单, 3=日志, 4=设置, 5=关于
	sortMode              int
	lastUIRefresh         time.Time
	flyoutOpenedAt        time.Time
	flyoutHiddenAt        time.Time
	flyoutDismissedByBlur bool
	pendingToast          string
	flyoutErrMsg          string
	pendingFlyoutToast    string
	queuedRowAction    pendingRowAction
	memStatus          winapi.MemoryStatusEx
	memList            winapi.SystemMemoryListInformation
	fileCacheInfo      winapi.SystemFileCacheInformation
	powerSnap          winapi.PowerStateSnapshot
	fullscreenActive   bool
	dyedCount          int
	cappedCount        int
	sessionCleanCount  int
	sessionFreedMB     float64
	wslAlive           bool
	wslResidentMB      float64
	autostartEnabled   bool
	autostartErr       string
	overlayMode        int
	displayHz          uint32
	lastReport         *engine.ReapReport
	flyoutTopProcs     []topProcSummary

	// Zero-allocation fixed ring buffer for Overview memory & P0 sparkline
	loadHistory [historyRingLen]uint8
	p0History   [historyRingLen]uint8
	historyHead int
	historyCnt  int

	procTableState ui.ListState
	procFilterMode int // 0=全部, 1=可优化, 2=已节能, 3=白名单, 4=黑名单, 5=限额
	selectedProc   int
	selectedKey    engine.ProcKey
	menuTargetKey  engine.ProcKey
	menuTargetRow  procRowView
	filterQuery    string
	customCapEdit  string
	allProcs       []procRowView
	filteredProcs  []procRowView

	// Preset Center Modal & Flyout Menu Open state
	presetModalOpen      bool
	presetModalMode      int // 0=白名单, 1=黑名单, 2=内存限额
	presetCatIndex       int
	presetSearch         string
	presetOnlyRunning    bool
	presetSelected       map[string]bool
	flyoutCleanMenuOpen  bool
	flyoutPolicyMenuOpen bool
	flyoutPauseMenuOpen  bool

	// Rules manager (Whitelist / Blacklist / Caps / Core Protection) & Popover/Modal state
	quickPolicyOpen     bool
	ruleSubTab          int
	ruleSearch          string
	rulePatternInput    string
	ruleNoteInput       string
	ruleEditIndex       int
	rulePickerModal     bool
	rulePickerQuery     string
	ruleClearConfirm    bool
	capRuleNameInput    string
	capRuleMBInput      string
	capPickerModal      bool
	capPickerQuery      string
	runningProcSummary  []runningProcCount
	procSummaryVersion  uint64
	ruleMatchCacheVer   uint64
	ruleMatchCache      map[string]ruleMatchSummary
	ruleListState       ui.ListState
	capListState        ui.ListState
	coreListState       ui.ListState
	rulePickerListState ui.ListState
	capPickerListState  ui.ListState

	// Activity log view state & filtered cache
	logFilterKind     int
	logSearch         string
	logListState      ui.ListState
	logCacheVer       uint64
	logCacheFilter    int
	logCacheSearch    string
	logCacheTotal     int
	logCachedFiltered []engine.ActivityEntry

	exclusionsEdit   string
	hotkeyEdit       string
	hotkeyErr        string
	intervalMinEdit  string
	updateState      updateCheckState
	updateLatestVer  string
	updateReleaseURL string
	updateStatusMsg  string
}

func NewShell(
	gov *engine.Governor,
	snapshotter *engine.Snapshotter,
	ledger *engine.Ledger,
	reaper *engine.Reaper,
	extGuard *engine.ExtGuard,
	cfg config.Config,
	cfgPath string,
	isElevated bool,
	privWarning string,
	logger *log.Logger,
) *Shell {
	exe, _ := os.Executable()
	if absExe, err := filepath.Abs(exe); err == nil {
		exe = absExe
	}
	cfgDir := filepath.Dir(cfgPath)
	var logPath string
	if cfgDir == "" || cfgDir == "." {
		cfgDir = resolveDataDir()
		logPath = filepath.Join(cfgDir, "soide.log")
	} else {
		logPath = resolveLogPath()
	}
	initInterval := "30"
	if cfg.AutoCleanIntervalMin > 0 {
		initInterval = fmt.Sprintf("%d", cfg.AutoCleanIntervalMin)
	}
	s := &Shell{
		gov:             gov,
		snapshotter:     snapshotter,
		ledger:          ledger,
		reaper:          reaper,
		extGuard:        extGuard,
		logger:          logger,
		cfgPath:         cfgPath,
		cfgDir:          cfgDir,
		logPath:         logPath,
		exePath:         exe,
		isElevated:      isElevated,
		privWarning:     privWarning,
		cfg:             cfg,
		overlayMode:     1,
		lastTrayPct:     -1,
		selectedProc:    -1,
		ruleEditIndex:   -1,
		exclusionsEdit:  cfg.ExclusionsCSV(),
		hotkeyEdit:      cfg.GlobalHotkey,
		intervalMinEdit: initInterval,
	}
	s.procTableState.Selected = &s.selectedProc
	s.procTableState.RoundRows = true
	s.procTableState.KeepOffset = true
	s.procTableState.Key = func(row int) any {
		if row >= 0 && row < len(s.filteredProcs) {
			return s.filteredProcs[row].Key
		}
		return row
	}
	s.procTableState.CellMenu = s.buildProcessCellMenu
	return s
}

func (s *Shell) runOnUI(fn func()) {
	if fn == nil {
		return
	}
	if s.uiRunner != nil {
		s.uiRunner(fn)
		return
	}
	if mygo.App.IsReady() {
		mygo.RunOnMain(fn)
	}
}

func (s *Shell) setActiveTab(tab int) {
	s.activeTab = tab
	s.activeTabAtomic.Store(int32(tab))
}

func (s *Shell) registerHotkey(acc string, fn func()) error {
	if s.hotkeyRegister != nil {
		return s.hotkeyRegister(acc, fn)
	}
	return mygo.GlobalShortcut.Register(acc, fn)
}

func (s *Shell) unregisterHotkey(acc string) {
	if s.hotkeyUnregister != nil {
		s.hotkeyUnregister(acc)
		return
	}
	mygo.GlobalShortcut.Unregister(acc)
}

func (s *Shell) checkAutostartRegistered() bool {
	if s.isAutostartReg != nil {
		return s.isAutostartReg()
	}
	return winapi.IsAutostartTaskRegistered()
}

func (s *Shell) applyAutostartTask(enable bool, exePath string) error {
	if s.setAutostartTask != nil {
		return s.setAutostartTask(enable, exePath)
	}
	return winapi.SetAutostartTask(enable, exePath)
}

func (s *Shell) trimProcessWS(key engine.ProcKey) error {
	if s.trimProcessWSHook != nil {
		return s.trimProcessWSHook(key)
	}
	h, err := winapi.OpenVerifiedProcess(key.PID, key.CreateTime)
	if err != nil || h == 0 {
		if err != nil {
			return err
		}
		return fmt.Errorf("无法打开进程句柄")
	}
	errEmpty := winapi.EmptyProcessWorkingSet(h)
	winapi.CloseHandle(h)
	if errEmpty != nil {
		return errEmpty
	}
	_ = winapi.ExecMemoryListCommand(winapi.MemoryPurgeLowPriorityStandbyList)
	return nil
}

func (s *Shell) relaunchElevated(exePath, args string) error {
	if s.relaunchElevatedHook != nil {
		return s.relaunchElevatedHook(exePath, args)
	}
	return winapi.RelaunchElevated(exePath, args)
}

func (s *Shell) destroyTray() {
	s.mu.Lock()
	tray := s.tray
	s.tray = nil
	s.mu.Unlock()
	if tray != nil {
		if s.trayDestroyHook != nil {
			s.trayDestroyHook(tray)
		} else {
			tray.Destroy()
		}
	}
}

func (s *Shell) cleanupOnQuit() {
	s.explicitQuit.Store(true)
	s.flushPendingConfigCommit()
	s.mu.Lock()
	if s.memLimitTimer != nil {
		s.memLimitTimer.Stop()
		s.memLimitTimer = nil
	}
	s.mu.Unlock()
	if s.uninstallTrayHook != nil {
		s.uninstallTrayHook()
		s.uninstallTrayHook = nil
	}
	if s.activeHotkey != "" {
		s.unregisterHotkey(s.activeHotkey)
		s.activeHotkey = ""
	}
	s.destroyTrayFlyout()
	s.destroyTray()
	s.gov.Stop()
}

func cloneConfigForAsync(cfg config.Config) config.Config {
	cp := cfg
	if cfg.WhitelistRules != nil {
		cp.WhitelistRules = append([]config.ProcessRule(nil), cfg.WhitelistRules...)
	}
	if cfg.BlacklistRules != nil {
		cp.BlacklistRules = append([]config.ProcessRule(nil), cfg.BlacklistRules...)
	}
	if cfg.DisabledCoreWhitelist != nil {
		cp.DisabledCoreWhitelist = append([]string(nil), cfg.DisabledCoreWhitelist...)
	}
	if cfg.CustomExclusions != nil {
		cp.CustomExclusions = append([]string(nil), cfg.CustomExclusions...)
	}
	if cfg.ProcessMemoryCapsMB != nil {
		cp.ProcessMemoryCapsMB = make(map[string]int, len(cfg.ProcessMemoryCapsMB))
		for k, v := range cfg.ProcessMemoryCapsMB {
			cp.ProcessMemoryCapsMB[k] = v
		}
	}
	return cp
}

func (s *Shell) reportConfigSaveError(err error) {
	if err == nil {
		return
	}
	msg := fmt.Sprintf("配置保存失败（%v）", err)
	s.logf("[Config] Save(%s) failed: %v", s.cfgPath, err)
	if s.hasOpenWindow() {
		s.pendingToast = msg
		s.invalidateWindow()
	} else {
		if s.hasFlyout() {
			s.flyoutErrMsg = msg
			s.pendingFlyoutToast = msg
			s.invalidateFlyout()
		}
		s.notifyUser("Soide · 配置保存失败", msg, false)
	}
}

func (s *Shell) saveConfigOrToast() bool {
	if err := s.cfg.Save(s.cfgPath); err != nil {
		s.reportConfigSaveError(err)
		return false
	}
	return true
}

// commitConfig persists s.cfg and applies it to Governor.
// In live GUI runs (asyncConfigCommit=true), disk fsync and OS policy application execute on a
// serialized background worker with optional debounce (for sliders) so UI frames never stutter.
func (s *Shell) commitConfig(debounce time.Duration, refreshTray bool, syncOnError func(errMsg string)) bool {
	return s.commitConfigWithActions(debounce, refreshTray, false, false, syncOnError)
}

// commitConfigWithActions executes optional OS rollback/cleanup actions strictly serialized with
// config persistence and Governor.ApplyPolicy on the single commit worker, then updates UI state.
func (s *Shell) commitConfigWithActions(
	debounce time.Duration,
	refreshTray, refreshProc, refreshRules bool,
	syncOnError func(errMsg string),
	actions ...func(),
) bool {
	s.cfg.Normalize()
	if !s.asyncConfigCommit {
		for _, fn := range actions {
			if fn != nil {
				fn()
			}
		}
		savedOK := s.saveConfigOrToast()
		if !savedOK && syncOnError != nil && s.pendingToast != "" {
			msg := s.pendingToast
			s.pendingToast = ""
			syncOnError(msg)
		}
		s.gov.ApplyPolicy(s.cfg)
		s.cappedCount = s.extGuard.ActiveCapCount()
		if refreshTray {
			s.updateTrayAppearance(true)
		}
		if refreshProc {
			s.rebuildProcessRowsAsync()
		}
		if refreshRules {
			s.refreshRuleMatchCacheAsync()
		}
		s.invalidateWindow()
		s.invalidateFlyout()
		return savedOK
	}

	snap := cloneConfigForAsync(s.cfg)
	s.commitMu.Lock()
	s.commitCfg = snap
	s.commitPending = true
	if refreshTray {
		s.commitRefreshTray = true
	}
	if refreshProc {
		s.commitRefreshProc = true
	}
	if refreshRules {
		s.commitRefreshRules = true
	}
	for _, fn := range actions {
		if fn != nil {
			s.commitActions = append(s.commitActions, fn)
		}
	}
	if s.commitDoneCh == nil {
		s.commitDoneCh = make(chan struct{})
	}
	if s.commitTimer != nil {
		s.commitTimer.Stop()
		s.commitTimer = nil
	}
	if debounce > 0 {
		s.commitTimer = time.AfterFunc(debounce, func() {
			s.startConfigCommitWorker()
		})
		s.commitMu.Unlock()
	} else {
		s.commitMu.Unlock()
		s.startConfigCommitWorker()
	}
	return true
}

func (s *Shell) startConfigCommitWorker() {
	s.commitMu.Lock()
	if s.commitWorkerBusy || !s.commitPending {
		s.commitMu.Unlock()
		return
	}
	s.commitWorkerBusy = true
	s.commitMu.Unlock()

	go func() {
		for {
			s.commitMu.Lock()
			if !s.commitPending {
				s.commitWorkerBusy = false
				if s.commitDoneCh != nil {
					close(s.commitDoneCh)
					s.commitDoneCh = nil
				}
				s.commitMu.Unlock()
				return
			}
			cfgSnap := s.commitCfg
			wantTray := s.commitRefreshTray
			wantProc := s.commitRefreshProc
			wantRules := s.commitRefreshRules
			pendingActions := s.commitActions
			s.commitActions = nil
			s.commitPending = false
			s.commitRefreshTray = false
			s.commitRefreshProc = false
			s.commitRefreshRules = false
			hook := s.configCommitHook
			cfgPath := s.cfgPath
			s.commitMu.Unlock()

			for _, fn := range pendingActions {
				if fn != nil {
					fn()
				}
			}

			var saveErr error
			if hook != nil {
				saveErr = hook(cfgSnap)
			} else {
				saveErr = cfgSnap.Save(cfgPath)
			}
			if !s.explicitQuit.Load() {
				s.gov.ApplyPolicy(cfgSnap)
			}
			activeCaps := s.extGuard.ActiveCapCount()

			s.runOnUI(func() {
				if s.explicitQuit.Load() {
					return
				}
				if saveErr != nil {
					s.reportConfigSaveError(saveErr)
				} else if s.hasFlyout() {
					s.flyoutErrMsg = ""
				}
				if wantTray {
					s.updateTrayAppearance(true)
				}
				s.cappedCount = activeCaps
				if wantProc && s.hasOpenWindow() && s.activeTab == 1 {
					s.rebuildProcessRowsAsync()
				}
				if wantRules && s.hasOpenWindow() && s.activeTab == 2 {
					s.refreshRuleMatchCacheAsync()
				}
				s.invalidateWindow()
				s.invalidateFlyout()
			})
		}
	}()
}

// flushPendingConfigCommit synchronously saves any debounced config edit before shutdown.
func (s *Shell) flushPendingConfigCommit() {
	s.commitMu.Lock()
	if s.commitTimer != nil {
		s.commitTimer.Stop()
		s.commitTimer = nil
	}
	hasPending := s.commitPending
	cfgSnap := s.commitCfg
	pendingActions := s.commitActions
	s.commitActions = nil
	s.commitPending = false
	doneCh := s.commitDoneCh
	hook := s.configCommitHook
	cfgPath := s.cfgPath
	s.commitMu.Unlock()

	for _, fn := range pendingActions {
		if fn != nil {
			fn()
		}
	}
	if hasPending {
		if hook != nil {
			_ = hook(cfgSnap)
		} else {
			_ = cfgSnap.Save(cfgPath)
		}
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (s *Shell) boostMemoryLimitForUI() {
	s.mu.Lock()
	if s.memLimitTimer != nil {
		s.memLimitTimer.Stop()
		s.memLimitTimer = nil
	}
	s.mu.Unlock()
	debug.SetMemoryLimit(activeUIMemLimit)
}

func (s *Shell) syncMemoryLimit() {
	active := s.hasOpenWindow() || s.hasFlyout()
	s.mu.Lock()
	if s.memLimitTimer != nil {
		s.memLimitTimer.Stop()
		s.memLimitTimer = nil
	}
	if active {
		s.mu.Unlock()
		debug.SetMemoryLimit(activeUIMemLimit)
		return
	}
	if s.explicitQuit.Load() {
		s.mu.Unlock()
		return
	}
	s.memLimitTimer = time.AfterFunc(memLimitRelaxDelay, func() {
		if s.explicitQuit.Load() || s.hasOpenWindow() || s.hasFlyout() {
			return
		}
		debug.SetMemoryLimit(idleTrayMemLimit)
		runtime.GC()
		debug.FreeOSMemory()
	})
	s.mu.Unlock()
}

func (s *Shell) setOverlayModeAsync(targetIdx, prevIdx int, fromFlyout bool) {
	go func() {
		err := s.gov.SetOverlayMode(targetIdx)
		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			if err != nil {
				s.overlayMode = prevIdx
				msg := "当前系统不支持切换电源模式"
				if fromFlyout {
					s.flyoutErrMsg = msg
					s.pendingFlyoutToast = msg
				} else {
					s.pendingToast = msg
				}
			} else {
				s.overlayMode = targetIdx
				if fromFlyout {
					s.flyoutErrMsg = ""
				}
			}
			s.invalidateWindow()
			s.invalidateFlyout()
		})
	}()
}

func (s *Shell) mutateProcessDyeAsync(key engine.ProcKey, name string, dye bool, fromFlyout bool) {
	go func() {
		var ok bool
		if dye {
			ok = s.ledger.ApplyBackgroundDye(key)
		} else {
			ok = s.ledger.RestoreProcess(key)
		}
		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			var msg string
			if !ok {
				if dye {
					msg = fmt.Sprintf("无法设置 %s（权限不足或已退出）", name)
				} else {
					msg = fmt.Sprintf("无法恢复 %s（权限不足或已退出）", name)
				}
				if fromFlyout {
					s.flyoutErrMsg = msg
					s.pendingFlyoutToast = msg
				} else {
					s.pendingToast = msg
				}
			} else {
				if dye {
					msg = fmt.Sprintf("已将 %s 设为节能模式", name)
				} else {
					msg = fmt.Sprintf("已恢复 %s 默认优先级", name)
				}
				if fromFlyout {
					s.flyoutErrMsg = ""
				} else {
					s.pendingToast = msg
				}
			}
			if s.hasFlyout() {
				s.refreshFlyoutDataAsync()
			}
			if s.hasOpenWindow() && s.activeTab == 1 {
				s.rebuildProcessRowsAsync()
			}
			s.invalidateWindow()
			s.invalidateFlyout()
		})
	}()
}

func (s *Shell) applyVibrancyPreferenceChange() {
	// Destroy cached flyout so next open uses the updated vibrancy surface.
	s.destroyTrayFlyout()

	s.mu.Lock()
	w := s.win
	needWinRecreate := w != nil && s.winVibrancy != s.desiredWindowVibrancy()
	s.mu.Unlock()

	if needWinRecreate && !s.explicitQuit.Load() {
		go func() {
			s.runOnUI(func() {
				if s.explicitQuit.Load() {
					return
				}
				s.mu.Lock()
				cur := s.win
				if cur == nil || s.winVibrancy == s.desiredWindowVibrancy() {
					s.mu.Unlock()
					return
				}
				s.winReopening = true
				s.win = nil
				s.mu.Unlock()

				wasMax := cur.IsMaximized()
				var prevBounds mygo.Rectangle
				if !wasMax {
					prevBounds = cur.Bounds()
				}

				cur.Destroy()

				s.mu.Lock()
				s.winRestoreBounds = prevBounds
				s.winRestoreMax = wasMax
				s.winReopening = false
				s.mu.Unlock()
				s.OpenOrFocusConsole()
			})
		}()
	}
}

// notifyUser delivers immediate visual feedback: in-window Toast when the console is open,
// or a native Windows notification (reusing the single tray icon) when running silently in tray.
// Never queues stale pendingToast while the main window is closed.
func (s *Shell) notifyUser(title, body string, isAuto bool) {
	if s.hasOpenWindow() {
		s.pendingToast = body
		s.invalidateWindow()
		return
	}
	if s.notifyDesktopHook != nil {
		s.notifyDesktopHook(title, body, isAuto)
		return
	}
	allow := s.cfg.NotifyOnManualClean
	if isAuto {
		allow = s.cfg.NotifyOnAutoClean
	}
	s.mu.Lock()
	tray := s.tray
	s.mu.Unlock()
	if !allow || tray == nil || !mygo.App.IsReady() {
		return
	}
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:     "soide-status",
		Title:  title,
		Body:   body,
		Silent: s.cfg.NotifySilent,
		Image:  RenderAppIconPNG(),
	})
	_ = n.Show()
}

func (s *Shell) Run(forceMinimized bool) error {
	s.asyncConfigCommit = true
	mygo.App.SetName("Soide")
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}

	mygo.App.OnSecondInstance(func(args []string, cwd string) {
		if slices.Contains(args, "-minimized") || slices.Contains(args, "--minimized") {
			return
		}
		s.OpenOrFocusConsole()
	})

	mygo.App.OnWindowAllClosed(func() {})

	mygo.App.OnWillQuit(func(e *mygo.QuitEvent) {
		if !s.explicitQuit.Load() {
			e.PreventDefault()
		}
	})

	mygo.App.OnQuit(s.cleanupOnQuit)

	s.gov.SetOnStateChange(func() {
		if s.explicitQuit.Load() {
			return
		}
		if !s.uiUpdatePending.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer s.uiUpdatePending.Store(false)
			if s.explicitQuit.Load() {
				return
			}
			hasWin := s.hasOpenWindow()
			hasFly := s.hasFlyout()
			needAudio := hasWin && s.activeTabAtomic.Load() == 1
			needSnap := needAudio || hasFly
			var sample telemetrySample
			var bgOverlay int
			var bgWSLAlive bool
			var bgWSLMB float64
			hasBgSync := false
			if hasWin || hasFly {
				sample = s.collectTelemetrySampleScoped(needAudio, needSnap)
			} else {
				// Keep cached overlay mode and WSL2 visibility accurate even while minimized to tray.
				bgOverlay = s.gov.CurrentOverlayMode()
				wslRun, wslBytes, _ := s.snapshotter.LastWSLState()
				bgWSLAlive = wslRun
				bgWSLMB = float64(wslBytes) / (1024 * 1024)
				hasBgSync = true
			}
			s.runOnUI(func() {
				if s.explicitQuit.Load() {
					return
				}
				winOpen := s.hasOpenWindow()
				flyOpen := s.hasFlyout()
				if winOpen || flyOpen {
					s.applyTelemetrySample(sample, winOpen && s.activeTab == 1, flyOpen)
					s.invalidateWindow()
					s.invalidateFlyout()
				} else if hasBgSync {
					s.overlayMode = bgOverlay
					s.wslAlive = bgWSLAlive
					s.wslResidentMB = bgWSLMB
				}
				s.updateTrayAppearanceWithSample(sample.memStatus, sample.hasMemStatus, sample.powerSnap, false)
			})
		}()
	})

	s.gov.SetOnTrayRefresh(func() {
		if s.explicitQuit.Load() {
			return
		}
		if !s.trayUpdatePending.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer s.trayUpdatePending.Store(false)
			ps := s.gov.CachedPowerState()
			if ps.DisplayState == winapi.DisplayStateOff {
				return
			}
			ms, err := winapi.QueryGlobalMemoryStatus()
			if err != nil {
				return
			}
			s.runOnUI(func() {
				if s.explicitQuit.Load() {
					return
				}
				s.updateTrayAppearanceWithSample(ms, true, ps, false)
			})
		}()
	})

	s.gov.SetOnAutoCleanDone(func(rep *engine.ReapReport) {
		if rep == nil || s.explicitQuit.Load() {
			return
		}
		go func() {
			s.runOnUI(func() {
				if s.explicitQuit.Load() {
					return
				}
				s.updateTrayAppearance(true)
				s.notifyUser("Soide · "+rep.DisplayLabel(), formatCompactReapSummary(rep), true)
			})
		}()
	})

	mygo.App.WhenReady(func() {
		if err := s.gov.Start(); err != nil {
			s.logf("[Fatal] Governor start failed: %v", err)
			s.RequestQuit()
			return
		}

		s.initSystemTray()
		s.rebindGlobalHotkey(s.cfg.GlobalHotkey)
		s.refreshAutostartAsync(true)
		s.refreshTelemetryAsync(false, false)
		s.updateTrayAppearance(true)

		if !forceMinimized && !s.cfg.StartMinimized {
			s.OpenOrFocusConsole()
		} else {
			s.syncMemoryLimit()
		}
	})

	return mygo.App.Run()
}

func (s *Shell) RequestQuit() {
	s.explicitQuit.Store(true)
	mygo.App.Quit()
}

func (s *Shell) RelaunchAsAdmin() {
	if s.exePath == "" {
		s.pendingToast = "无法定位当前程序路径"
		s.invalidateWindow()
		return
	}
	waitArg := fmt.Sprintf("-wait-pid %d", os.Getpid())
	if err := s.relaunchElevated(s.exePath, waitArg); err != nil {
		s.pendingToast = fmt.Sprintf("提权启动已取消或失败: %v", err)
		s.invalidateWindow()
		return
	}
	s.RequestQuit()
}

func (s *Shell) hasOpenWindow() bool {
	s.mu.Lock()
	ok := s.win != nil
	s.mu.Unlock()
	return ok
}

func (s *Shell) hasFlyout() bool {
	if !s.flyoutVisible.Load() {
		return false
	}
	s.mu.Lock()
	ok := s.flyout != nil
	s.mu.Unlock()
	return ok
}

func (s *Shell) OpenOrFocusConsole() {
	s.boostMemoryLimitForUI()

	s.mu.Lock()
	existing := s.win
	s.mu.Unlock()

	if existing != nil {
		s.refreshTelemetryAsync(s.activeTab == 1, false)
		if s.activeTab == 2 {
			s.refreshRuleMatchCacheAsync()
		}
		existing.Show()
		existing.Focus()
		existing.Invalidate()
		return
	}

	s.refreshAutostartAsync(false)
	s.refreshTelemetryAsync(s.activeTab == 1, false)
	if s.activeTab == 2 {
		s.refreshRuleMatchCacheAsync()
	}

	vib := s.desiredWindowVibrancy()
	s.mu.Lock()
	restoreBounds := s.winRestoreBounds
	restoreMax := s.winRestoreMax
	s.winRestoreBounds = mygo.Rectangle{}
	s.winRestoreMax = false
	s.mu.Unlock()

	winOpts := mygo.WindowOptions{
		Title:          "Soide",
		Width:          980,
		Height:         640,
		MinWidth:       860,
		MinHeight:      580,
		TitleBarStyle:  mygo.TitleBarHidden,
		TitleBarHeight: 40,
		Vibrancy:       vib,
		Content:        ui.View(s.view),
	}
	if !restoreMax && restoreBounds.Width >= 860 && restoreBounds.Height >= 580 {
		winOpts.Width = restoreBounds.Width
		winOpts.Height = restoreBounds.Height
		pos := mygo.Point{X: restoreBounds.X, Y: restoreBounds.Y}
		winOpts.Position = &pos
	}
	win := mygo.NewWindow(winOpts)
	if restoreMax {
		win.Maximize()
	}
	_ = win.SetIcon(RenderAppIconPNG())

	s.mu.Lock()
	s.win = win
	s.winVibrancy = vib
	s.mu.Unlock()

	win.OnClosed(func() {
		s.mu.Lock()
		if s.win == win {
			s.win = nil
		}
		reopening := s.winReopening
		s.mu.Unlock()

		if reopening {
			return
		}
		s.handleMainWindowClosed()
		s.syncMemoryLimit()
	})
}

func (s *Shell) handleMainWindowClosed() {
	s.pendingToast = ""
	s.allProcs = nil
	s.filteredProcs = nil
	s.runningProcSummary = nil
	s.ruleMatchCache = nil
	s.logCachedFiltered = nil
	s.selectedProc = -1
	s.selectedKey = engine.ProcKey{}
	s.menuTargetKey = engine.ProcKey{}
	s.menuTargetRow = procRowView{}
	s.customCapEdit = ""
}

func (s *Shell) closeConsoleToTray() {
	s.mu.Lock()
	w := s.win
	s.mu.Unlock()
	if w != nil {
		w.Close()
	}
}

func (s *Shell) invalidateWindow() {
	s.mu.Lock()
	w := s.win
	hook := s.invalidateWinHook
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	if w != nil {
		w.Invalidate()
	}
}

func (s *Shell) TriggerQuickReapAsync() {
	s.runReapAsync(false, "", nil)
}

func (s *Shell) TriggerDeepCleanAsync() {
	s.runReapAsync(true, "", nil)
}

func (s *Shell) TriggerSingleAreaCleanAsync(label string, areas config.CleanAreas) {
	cp := areas
	s.runReapAsync(false, label, &cp)
}

func (s *Shell) runReapAsync(deep bool, singleLabel string, singleAreas *config.CleanAreas) {
	if !s.reapBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.reapBusy.Store(false)
		defer func() {
			if r := recover(); r != nil {
				s.logf("[PanicGuard] Reap(deep=%v, single=%q) panicked (%v):\n%s", deep, singleLabel, r, string(debug.Stack()))
			}
		}()

		var rep *engine.ReapReport
		var err error
		if singleAreas != nil {
			rep, err = s.gov.TriggerSingleAreaClean(singleLabel, *singleAreas)
		} else if deep {
			rep, err = s.gov.TriggerDeepClean()
		} else {
			rep, err = s.gov.TriggerManualReap()
		}
		sample := s.collectTelemetrySample(s.hasOpenWindow() && s.activeTabAtomic.Load() == 1)

		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			winOpen := s.hasOpenWindow()
			flyOpen := s.hasFlyout()
			s.applyTelemetrySample(sample, winOpen && s.activeTab == 1, flyOpen)
			s.updateTrayAppearance(true)
			if err != nil {
				s.notifyUser("Soide · 清理失败", fmt.Sprintf("清理失败: %v", err), false)
			} else if rep != nil {
				s.notifyUser("Soide · "+rep.DisplayLabel(), formatReapToast(rep), false)
			}
			s.invalidateWindow()
			s.invalidateFlyout()
		})
	}()
}

func formatBytesMB(mb float64) string {
	if mb >= 1024 || mb <= -1024 {
		return fmt.Sprintf("%.2f GB", mb/1024.0)
	}
	return fmt.Sprintf("%.0f MB", mb)
}

func formatReapToast(rep *engine.ReapReport) string {
	ms := float64(rep.TotalElapsed.Microseconds()) / 1000.0
	parts := fmt.Sprintf("%s完成（耗时 %.0f 毫秒），内存占用 %d%% → %d%%",
		rep.DisplayLabel(), ms, rep.MemLoadBefore, rep.MemLoadAfter)
	if rep.FreedUsedMB >= 10 {
		parts += fmt.Sprintf("，已释放 %s", formatBytesMB(rep.FreedUsedMB))
	}
	if rep.FreedFreeZeroMB >= 16 {
		parts += fmt.Sprintf("，新增空闲 %s", formatBytesMB(rep.FreedFreeZeroMB))
	}
	if rep.CombinedMB >= 8 {
		parts += fmt.Sprintf("，合并重复页 %s", formatBytesMB(rep.CombinedMB))
	}
	if rep.AsyncPostCleanPending {
		parts += "（后台深度回收中）"
	}
	return parts
}

func formatCompactReapSummary(rep *engine.ReapReport) string {
	ms := float64(rep.TotalElapsed.Microseconds()) / 1000.0
	if rep.FreedUsedMB >= 10 {
		return fmt.Sprintf("%s释放 %s，占用 %d%% → %d%%（%.0f ms）",
			rep.DisplayLabel(), formatBytesMB(rep.FreedUsedMB), rep.MemLoadBefore, rep.MemLoadAfter, ms)
	}
	if rep.FreedFreeZeroMB >= 16 {
		return fmt.Sprintf("%s新增空闲 %s（%.0f ms）",
			rep.DisplayLabel(), formatBytesMB(rep.FreedFreeZeroMB), ms)
	}
	return fmt.Sprintf("%s已完成，当前占用 %d%%（%.0f ms）",
		rep.DisplayLabel(), rep.MemLoadAfter, ms)
}

func (s *Shell) TriggerWSLReliefAsync() {
	if !s.wslBusy.CompareAndSwap(false, true) {
		return
	}
	wslThresh := s.cfg.WSLThresholdMB

	go func(thresh float64) {
		defer s.wslBusy.Store(false)
		defer func() {
			if r := recover(); r != nil {
				s.logf("[PanicGuard] WSLRelief panicked (%v):\n%s", r, string(debug.Stack()))
			}
		}()
		ps := s.gov.CurrentPowerState()
		onBat := ps.OnBattery || ps.BatterySaverOn
		var (
			freedMB  float64
			executed bool
			err      error
		)
		if s.wslReliefHook != nil {
			freedMB, executed, err = s.wslReliefHook(onBat, thresh)
		} else {
			freedMB, executed, err = s.extGuard.ReliefWSL2Cache(s.snapshotter, nil, true, onBat, thresh)
		}
		sample := s.collectTelemetrySample(s.hasOpenWindow() && s.activeTabAtomic.Load() == 1)

		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			winOpen := s.hasOpenWindow()
			flyOpen := s.hasFlyout()
			s.applyTelemetrySample(sample, winOpen && s.activeTab == 1, flyOpen)
			s.updateTrayAppearance(true)
			if err != nil {
				s.notifyUser("Soide · WSL2", err.Error(), false)
			} else if executed {
				s.notifyUser("Soide · WSL2 内存释放", fmt.Sprintf("已释放 WSL2 内存约 %.0f MB", freedMB), false)
			}
			s.invalidateWindow()
			s.invalidateFlyout()
		})
	}(wslThresh)
}

func (s *Shell) openURL(rawURL string) error {
	if s.openURLHook != nil {
		return s.openURLHook(rawURL)
	}
	return winapi.OpenURL(rawURL)
}

func (s *Shell) TriggerUpdateCheckAsync() {
	if s.explicitQuit.Load() || !s.updateCheckBusy.CompareAndSwap(false, true) {
		return
	}
	currentVer := config.AppVersion
	hook := s.checkUpdateHook

	go func(cur string, checkFn func(context.Context, string) (config.UpdateCheckResult, error)) {
		defer s.updateCheckBusy.Store(false)
		defer func() {
			if r := recover(); r != nil {
				s.logf("[PanicGuard] UpdateCheck panicked (%v):\n%s", r, string(debug.Stack()))
			}
		}()

		var (
			res config.UpdateCheckResult
			err error
		)
		if checkFn != nil {
			res, err = checkFn(context.Background(), cur)
		} else {
			res, err = config.CheckLatestRelease(context.Background(), cur)
		}

		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			if err != nil {
				s.updateState = updateError
				s.updateLatestVer = ""
				s.updateReleaseURL = config.ReleasesURL
				s.updateStatusMsg = err.Error()
				if s.hasOpenWindow() {
					s.pendingToast = "检查更新失败：" + err.Error()
				}
			} else if res.NoReleaseYet {
				s.updateState = updateUpToDate
				s.updateLatestVer = res.CurrentVersion
				s.updateReleaseURL = config.ReleasesURL
				s.updateStatusMsg = fmt.Sprintf("当前 v%s（仓库暂未发布正式 Release）", res.CurrentVersion)
				if s.hasOpenWindow() {
					s.pendingToast = "仓库暂未发布正式 Release"
				}
			} else if res.HasUpdate {
				s.updateState = updateAvailable
				s.updateLatestVer = res.LatestVersion
				s.updateReleaseURL = res.ReleaseURL
				if res.PublishedAt != "" {
					s.updateStatusMsg = fmt.Sprintf("可更新至 v%s（发布于 %s）", res.LatestVersion, res.PublishedAt)
				} else {
					s.updateStatusMsg = fmt.Sprintf("可更新至 v%s", res.LatestVersion)
				}
				if s.hasOpenWindow() {
					s.pendingToast = fmt.Sprintf("发现新版本 v%s", res.LatestVersion)
				}
			} else {
				s.updateState = updateUpToDate
				s.updateLatestVer = res.LatestVersion
				s.updateReleaseURL = res.ReleaseURL
				s.updateStatusMsg = fmt.Sprintf("当前已是最新版本 v%s", res.CurrentVersion)
				if s.hasOpenWindow() {
					s.pendingToast = "当前已是最新版本"
				}
			}
			s.invalidateWindow()
		})
	}(currentVer, hook)
}

func (s *Shell) initSystemTray() {
	ms, _ := winapi.QueryGlobalMemoryStatus()
	ps := s.gov.CurrentPowerState()

	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:      "soide-main",
		Icon:    RenderDynamicTrayPNGWithThresholds(true, int(ms.MemoryLoad), ps.OnBattery || ps.BatterySaverOn, s.cfg.TrayWarnPct, s.cfg.TrayDangerPct),
		ToolTip: s.buildTrayTooltip(ms, ps),
	})
	if err != nil {
		s.logf("[Tray] NewTray error: %v", err)
		return
	}
	s.mu.Lock()
	s.tray = tray
	s.mu.Unlock()
	s.trayDark = tray.Dark()
	s.lastTrayDark = s.trayDark

	tray.OnClick(func() {
		s.executeTrayAction(s.cfg.TrayLeftClickAction)
	})

	if uninstall, ok := winapi.InstallTrayMiddleClickHook(func() {
		go func() {
			s.runOnUI(func() {
				if s.explicitQuit.Load() {
					return
				}
				s.executeTrayAction(s.cfg.TrayMiddleClickAction)
			})
		}()
	}); ok {
		s.uninstallTrayHook = uninstall
	}

	tray.OnRightClick(func() {
		s.closeTrayFlyout()
		s.overlayMode = s.gov.CurrentOverlayMode()
		if wslRun, wslBytes, wslAt := s.snapshotter.LastWSLState(); !wslAt.IsZero() {
			s.wslAlive = wslRun
			s.wslResidentMB = float64(wslBytes) / (1024 * 1024)
		}
		s.refreshTelemetryAsync(false, false)
		menu := s.buildTrayContextMenu()
		tray.SetMenu(menu)
		tray.PopUpMenu()
		tray.SetMenu(nil)
	})

	tray.OnAppearanceChange(func() {
		s.trayDark = tray.Dark()
		s.updateTrayAppearance(true)
	})
}

func (s *Shell) executeTrayAction(action string) {
	switch action {
	case config.TrayActionFlyout:
		s.ToggleTrayFlyout()
	case config.TrayActionWindow:
		s.OpenOrFocusConsole()
		s.closeTrayFlyout()
	case config.TrayActionQuickClean:
		s.TriggerQuickReapAsync()
	case config.TrayActionDeepClean:
		s.TriggerDeepCleanAsync()
	case config.TrayActionTogglePause:
		nowPaused := s.gov.TogglePauseFor(30 * time.Minute)
		if nowPaused {
			s.notifyUser("Soide", "已暂停自动优化 30 分钟", false)
		} else {
			s.notifyUser("Soide", "已恢复自动优化", false)
		}
		s.updateTrayAppearance(true)
		s.invalidateWindow()
		s.invalidateFlyout()
	case config.TrayActionNone:
	}
}

func (s *Shell) buildTrayContextMenu() *mygo.Menu {
	paused, rem := s.gov.IsPaused()

	pauseLabel := "暂停自动优化"
	pauseIcon := icoPause
	if paused {
		pauseLabel = fmt.Sprintf("恢复自动优化（剩余 %d 分钟）", int(rem.Minutes())+1)
		pauseIcon = icoPlay
	}

	applyMenuCfg := func(mut func(*config.Config), toast string, refreshTray bool) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) {
			mut(&s.cfg)
			s.commitConfig(0, refreshTray, nil)
			if toast != "" {
				s.notifyUser("Soide", toast, false)
			}
		}
	}

	toggleArea := func(fn func(*config.CleanAreas)) func(*mygo.MenuItem, *mygo.Window) {
		return applyMenuCfg(func(c *config.Config) { fn(&c.CleanAreas) }, "", false)
	}

	// Power & Eco Quick Custom Submenu
	curOverlay := s.overlayMode
	setOverlayItem := func(label string, idx int) *mygo.MenuItem {
		targetIdx := idx
		lbl := label
		return &mygo.MenuItem{
			Label:   lbl,
			Type:    mygo.MenuItemCheckbox,
			Checked: curOverlay == targetIdx,
			Click: func(*mygo.MenuItem, *mygo.Window) {
				prev := s.overlayMode
				s.overlayMode = targetIdx
				s.setOverlayModeAsync(targetIdx, prev, false)
			},
		}
	}

	powerEcoSub := []*mygo.MenuItem{
		setOverlayItem("系统电源模式：最佳能效", 0),
		setOverlayItem("系统电源模式：平衡", 1),
		setOverlayItem("系统电源模式：最佳性能", 2),
		mygo.Separator(),
		{
			Label:   "后台节能强度：标准（低于正常）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.EcoPriorityClass == config.EcoPriorityBelowNormal,
			Click:   applyMenuCfg(func(c *config.Config) { c.EcoPriorityClass = config.EcoPriorityBelowNormal }, "", false),
		},
		{
			Label:   "后台节能强度：强力（低优先级）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.EcoPriorityClass == config.EcoPriorityIdle,
			Click:   applyMenuCfg(func(c *config.Config) { c.EcoPriorityClass = config.EcoPriorityIdle }, "", false),
		},
		{
			Label:   "插电时启用后台节能",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.ACBackgroundEco,
			Click:   applyMenuCfg(func(c *config.Config) { c.ACBackgroundEco = !c.ACBackgroundEco }, "", false),
		},
		{
			Label:   "动态抗卡顿守护 (ProBalance)",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.EnableProBalance,
			Click:   applyMenuCfg(func(c *config.Config) { c.EnableProBalance = !c.EnableProBalance }, "", false),
		},
		{
			Label:   "全屏游戏高精度定时器",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.EnableGameTimerBoost,
			Click:   applyMenuCfg(func(c *config.Config) { c.EnableGameTimerBoost = !c.EnableGameTimerBoost }, "", false),
		},
		{
			Label:   "黑名单前台也保持节能",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.BlacklistThrottleForeground,
			Click:   applyMenuCfg(func(c *config.Config) { c.BlacklistThrottleForeground = !c.BlacklistThrottleForeground }, "", false),
		},
		{
			Label:   "后台定时巡检",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.HouseKeepingIntervalSec > 0,
			Click: applyMenuCfg(func(c *config.Config) {
				if c.HouseKeepingIntervalSec > 0 {
					c.HouseKeepingIntervalSec = 0
				} else {
					c.HouseKeepingIntervalSec = 30
				}
			}, "", false),
		},
		mygo.Separator(),
		{
			Label:   "离电切为最佳能效",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.AutoBatteryOverlay,
			Click:   applyMenuCfg(func(c *config.Config) { c.AutoBatteryOverlay = !c.AutoBatteryOverlay }, "", false),
		},
		{
			Label:   "离电关闭 CPU 睿频",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.DisableCPUBoostOnDC,
			Click:   applyMenuCfg(func(c *config.Config) { c.DisableCPUBoostOnDC = !c.DisableCPUBoostOnDC }, "", false),
		},
		{
			Label:   "离电降为 60Hz 刷新率",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.Auto60HzOnDC,
			Click:   applyMenuCfg(func(c *config.Config) { c.Auto60HzOnDC = !c.Auto60HzOnDC }, "", false),
		},
		{
			Label:   "息屏后前台应用切入节能",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.ScreenOffHibernate,
			Click:   applyMenuCfg(func(c *config.Config) { c.ScreenOffHibernate = !c.ScreenOffHibernate }, "", false),
		},
	}

	// Auto Clean Policy Quick Custom Submenu
	autoThresholdItem := func(label string, pct int) *mygo.MenuItem {
		p := pct
		return &mygo.MenuItem{
			Label:   label,
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.AutoCleanAbovePct == p,
			Click:   applyMenuCfg(func(c *config.Config) { c.AutoCleanAbovePct = p }, "", false),
		}
	}
	autoIntervalItem := func(label string, mins int) *mygo.MenuItem {
		m := mins
		return &mygo.MenuItem{
			Label:   label,
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.AutoCleanIntervalMin == m,
			Click: applyMenuCfg(func(c *config.Config) {
				c.AutoCleanIntervalMin = m
				if m > 0 {
					s.intervalMinEdit = fmt.Sprintf("%d", m)
				}
			}, "", false),
		}
	}

	autoCleanSub := []*mygo.MenuItem{
		autoThresholdItem("阈值自动清理：关闭", 0),
		autoThresholdItem("阈值自动清理：≥ 75%", 75),
		autoThresholdItem("阈值自动清理：≥ 82%", 82),
		autoThresholdItem("阈值自动清理：≥ 85%", 85),
		autoThresholdItem("阈值自动清理：≥ 90%", 90),
	}
	if pct := s.cfg.AutoCleanAbovePct; pct >= 60 && pct != 75 && pct != 82 && pct != 85 && pct != 90 {
		autoCleanSub = append(autoCleanSub, autoThresholdItem(fmt.Sprintf("阈值自动清理：≥ %d%%（自定义）", pct), pct))
	}
	autoCleanSub = append(autoCleanSub,
		mygo.Separator(),
		autoIntervalItem("定时清理：关闭", 0),
		autoIntervalItem("定时清理：每 15 分钟", 15),
		autoIntervalItem("定时清理：每 30 分钟", 30),
		autoIntervalItem("定时清理：每 60 分钟", 60),
		autoIntervalItem("定时清理：每 120 分钟", 120),
	)
	if mins := s.cfg.AutoCleanIntervalMin; mins > 0 && mins != 15 && mins != 30 && mins != 60 && mins != 120 {
		autoCleanSub = append(autoCleanSub, autoIntervalItem(fmt.Sprintf("定时清理：每 %d 分钟（自定义）", mins), mins))
	}
	autoCleanSub = append(autoCleanSub,
		mygo.Separator(),
		&mygo.MenuItem{
			Label:   "缓存膨胀自动释放 (ISLC)",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.EnableISLCGuard,
			Click:   applyMenuCfg(func(c *config.Config) { c.EnableISLCGuard = !c.EnableISLCGuard }, "", false),
		},
		&mygo.MenuItem{
			Label:   "自动释放 WSL2 内存",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.AutoCleanWSL,
			Click:   applyMenuCfg(func(c *config.Config) { c.AutoCleanWSL = !c.AutoCleanWSL }, "", false),
		},
	)

	// Tray Refresh & Notification Quick Custom Submenu
	trayRefreshItem := func(label string, sec int) *mygo.MenuItem {
		v := sec
		return &mygo.MenuItem{
			Label:   label,
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.TrayRefreshSeconds == v,
			Click:   applyMenuCfg(func(c *config.Config) { c.TrayRefreshSeconds = v }, "", true),
		}
	}
	trayPrefSub := []*mygo.MenuItem{
		trayRefreshItem("托盘刷新：1 秒（实时）", 1),
		trayRefreshItem("托盘刷新：2 秒（推荐）", 2),
		trayRefreshItem("托盘刷新：5 秒", 5),
		trayRefreshItem("托盘刷新：10 秒（低功耗）", 10),
	}
	if sec := s.cfg.TrayRefreshSeconds; sec != 1 && sec != 2 && sec != 5 && sec != 10 {
		trayPrefSub = append(trayPrefSub, trayRefreshItem(fmt.Sprintf("托盘刷新：%d 秒（自定义）", sec), sec))
	}
	trayPrefSub = append(trayPrefSub,
		mygo.Separator(),
		&mygo.MenuItem{
			Label:   "手动清理推送系统通知",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.NotifyOnManualClean,
			Click:   applyMenuCfg(func(c *config.Config) { c.NotifyOnManualClean = !c.NotifyOnManualClean }, "", false),
		},
		&mygo.MenuItem{
			Label:   "自动清理推送系统通知",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.NotifyOnAutoClean,
			Click:   applyMenuCfg(func(c *config.Config) { c.NotifyOnAutoClean = !c.NotifyOnAutoClean }, "", false),
		},
		&mygo.MenuItem{
			Label:   "通知静音（无提示音）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.NotifySilent,
			Click:   applyMenuCfg(func(c *config.Config) { c.NotifySilent = !c.NotifySilent }, "", false),
		},
	)

	areasSub := []*mygo.MenuItem{
		{
			Label:   "后台进程工作集",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.WorkingSets,
			Click:   toggleArea(func(a *config.CleanAreas) { a.WorkingSets = !a.WorkingSets }),
		},
		{
			Label:   "系统工作集（内核）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.SystemWorkingSet,
			Click:   toggleArea(func(a *config.CleanAreas) { a.SystemWorkingSet = !a.SystemWorkingSet }),
		},
		{
			Label:   "系统文件缓存",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.SystemFileCache,
			Click:   toggleArea(func(a *config.CleanAreas) { a.SystemFileCache = !a.SystemFileCache }),
		},
		{
			Label:   "修改的文件缓存（刷盘）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.ModifiedFileCache,
			Click:   toggleArea(func(a *config.CleanAreas) { a.ModifiedFileCache = !a.ModifiedFileCache }),
		},
		{
			Label:   "低优系统缓存 (P0/P1)",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.StandbyLow,
			Click:   toggleArea(func(a *config.CleanAreas) { a.StandbyLow = !a.StandbyLow }),
		},
		{
			Label:   "全部待机缓存（强力）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.StandbyAll,
			Click:   toggleArea(func(a *config.CleanAreas) { a.StandbyAll = !a.StandbyAll }),
		},
		{
			Label:   "待写入内存页（后台异步）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.ModifiedList,
			Click:   toggleArea(func(a *config.CleanAreas) { a.ModifiedList = !a.ModifiedList }),
		},
		{
			Label:   "注册表缓存（后台异步）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.RegistryCache,
			Click:   toggleArea(func(a *config.CleanAreas) { a.RegistryCache = !a.RegistryCache }),
		},
		{
			Label:   "合并重复内存页（后台异步）",
			Type:    mygo.MenuItemCheckbox,
			Checked: s.cfg.CleanAreas.CombinePages,
			Click:   toggleArea(func(a *config.CleanAreas) { a.CombinePages = !a.CombinePages }),
		},
	}

	singleItem := func(label string, areas config.CleanAreas) *mygo.MenuItem {
		a := areas
		l := label
		return &mygo.MenuItem{
			Label:    l,
			Disabled: s.reapBusy.Load(),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.TriggerSingleAreaCleanAsync(l, a)
			},
		}
	}

	singleAreaSub := []*mygo.MenuItem{
		singleItem("仅清后台进程工作集", config.CleanAreas{WorkingSets: true}),
		singleItem("仅清系统工作集 (内核)", config.CleanAreas{SystemWorkingSet: true}),
		singleItem("仅清系统文件缓存", config.CleanAreas{SystemFileCache: true}),
		singleItem("仅刷修改的文件缓存", config.CleanAreas{ModifiedFileCache: true}),
		singleItem("仅清低优待机缓存 (P0/P1)", config.CleanAreas{StandbyLow: true}),
		singleItem("仅清全部待机缓存", config.CleanAreas{StandbyAll: true}),
		singleItem("仅刷待写入内存页", config.CleanAreas{ModifiedList: true}),
		singleItem("仅清注册表缓存", config.CleanAreas{RegistryCache: true}),
		singleItem("仅合并重复内存页", config.CleanAreas{CombinePages: true}),
	}

	items := []*mygo.MenuItem{
		{
			Label: "打开主窗口",
			Icon:  menuIconFor(icoWindow),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.OpenOrFocusConsole()
			},
		},
		{
			Label: "白名单 / 黑名单管理",
			Icon:  menuIconFor(icoShield),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.setActiveTab(2)
				s.OpenOrFocusConsole()
			},
		},
		{
			Label: "实时活动日志",
			Icon:  menuIconFor(icoFileText),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.setActiveTab(3)
				s.OpenOrFocusConsole()
			},
		},
		mygo.Separator(),
		{
			Label:       "快速清理",
			Icon:        menuIconFor(icoZap),
			Accelerator: s.cfg.GlobalHotkey,
			Disabled:    s.reapBusy.Load(),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.TriggerQuickReapAsync()
			},
		},
		{
			Label:    "深度清理（全部 9 项）",
			Icon:     menuIconFor(icoScissors),
			Disabled: s.reapBusy.Load(),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.TriggerDeepCleanAsync()
			},
		},
		{
			Label:   "单项立即清理",
			Icon:    menuIconFor(icoMemory),
			Submenu: singleAreaSub,
		},
		{
			Label:   "快速清理项目",
			Icon:    menuIconFor(icoSliders),
			Submenu: areasSub,
		},
		mygo.Separator(),
		{
			Label:   "电源与节能",
			Icon:    menuIconFor(icoBattery),
			Submenu: powerEcoSub,
		},
		{
			Label:   "自动清理策略",
			Icon:    menuIconFor(icoClock),
			Submenu: autoCleanSub,
		},
		{
			Label:   "托盘与通知",
			Icon:    menuIconFor(icoBell),
			Submenu: trayPrefSub,
		},
	}

	if s.wslAlive {
		items = append(items, &mygo.MenuItem{
			Label:    fmt.Sprintf("释放 WSL2 内存 (%.0f MB)", s.wslResidentMB),
			Icon:     menuIconFor(icoTerminal),
			Disabled: s.wslBusy.Load(),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.TriggerWSLReliefAsync()
			},
		})
	}

	var pauseMenuItem *mygo.MenuItem
	if paused {
		pauseMenuItem = &mygo.MenuItem{
			Label: pauseLabel,
			Icon:  menuIconFor(pauseIcon),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.gov.TogglePauseFor(30 * time.Minute)
				s.notifyUser("Soide", "已恢复自动优化", false)
				s.updateTrayAppearance(true)
				s.invalidateWindow()
				s.invalidateFlyout()
			},
		}
	} else {
		pauseForItem := func(label string, d time.Duration) *mygo.MenuItem {
			dur := d
			lbl := label
			return &mygo.MenuItem{
				Label: lbl,
				Click: func(*mygo.MenuItem, *mygo.Window) {
					s.gov.TogglePauseFor(dur)
					s.notifyUser("Soide", "已"+lbl, false)
					s.updateTrayAppearance(true)
					s.invalidateWindow()
					s.invalidateFlyout()
				},
			}
		}
		pauseMenuItem = &mygo.MenuItem{
			Label: pauseLabel,
			Icon:  menuIconFor(pauseIcon),
			Submenu: []*mygo.MenuItem{
				pauseForItem("暂停 15 分钟", 15*time.Minute),
				pauseForItem("暂停 30 分钟", 30*time.Minute),
				pauseForItem("暂停 1 小时", 60*time.Minute),
				pauseForItem("暂停 2 小时", 120*time.Minute),
				pauseForItem("暂停 4 小时", 240*time.Minute),
			},
		}
	}

	items = append(items,
		mygo.Separator(),
		pauseMenuItem,
		mygo.Separator(),
		&mygo.MenuItem{
			Label: "关于 Soide",
			Icon:  menuIconFor(icoInfo),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.setActiveTab(5)
				s.OpenOrFocusConsole()
			},
		},
		&mygo.MenuItem{
			Label: "退出 Soide",
			Icon:  menuIconFor(icoPower),
			Click: func(*mygo.MenuItem, *mygo.Window) {
				s.RequestQuit()
			},
		},
	)

	return mygo.NewMenu(items)
}

func (s *Shell) updateTrayAppearance(force bool) {
	ps := s.gov.CachedPowerState()
	if !force && ps.DisplayState == winapi.DisplayStateOff {
		return
	}
	ms, err := winapi.QueryGlobalMemoryStatus()
	if err != nil {
		return
	}
	s.updateTrayAppearanceWithSample(ms, true, ps, force)
}

func (s *Shell) updateTrayAppearanceWithSample(ms winapi.MemoryStatusEx, hasMS bool, ps winapi.PowerStateSnapshot, force bool) {
	s.mu.Lock()
	tray := s.tray
	s.mu.Unlock()
	if tray == nil {
		return
	}
	if !force && ps.DisplayState == winapi.DisplayStateOff {
		return
	}
	if !hasMS {
		var err error
		ms, err = winapi.QueryGlobalMemoryStatus()
		if err != nil {
			return
		}
	}
	onBat := ps.OnBattery || ps.BatterySaverOn
	pct := int(ms.MemoryLoad)
	if pct > 99 {
		pct = 99
	}

	iconDirty := force ||
		pct != s.lastTrayPct ||
		onBat != s.lastTrayBat ||
		s.cfg.TrayWarnPct != s.lastTrayWarn ||
		s.cfg.TrayDangerPct != s.lastTrayDanger ||
		s.trayDark != s.lastTrayDark

	if iconDirty {
		s.lastTrayPct = pct
		s.lastTrayBat = onBat
		s.lastTrayWarn = s.cfg.TrayWarnPct
		s.lastTrayDanger = s.cfg.TrayDangerPct
		s.lastTrayDark = s.trayDark
		_ = tray.SetIcon(RenderDynamicTrayPNGWithThresholds(s.trayDark, pct, onBat, s.cfg.TrayWarnPct, s.cfg.TrayDangerPct), false)
	}

	tip := s.buildTrayTooltip(ms, ps)
	if force || tip != s.lastTrayTooltip {
		s.lastTrayTooltip = tip
		tray.SetToolTip(tip)
	}
}

func (s *Shell) buildTrayTooltip(ms winapi.MemoryStatusEx, ps winapi.PowerStateSnapshot) string {
	availGB := float64(ms.AvailPhys) / (1024 * 1024 * 1024)
	commitPct := 0
	if ms.TotalPageFile > 0 && ms.TotalPageFile >= ms.AvailPageFile {
		commitPct = int(((ms.TotalPageFile - ms.AvailPageFile) * 100) / ms.TotalPageFile)
	}
	mode := "接通电源"
	if ps.OnBattery || ps.BatterySaverOn {
		if ps.DischargeWatts > 0.1 {
			mode = fmt.Sprintf("电池 %.1fW", ps.DischargeWatts)
		} else {
			mode = "电池省电"
		}
	}
	if paused, _ := s.gov.IsPaused(); paused {
		mode += "（已暂停）"
	}
	return fmt.Sprintf("Soide：内存 %d%%，已提交 %d%%，可用 %.1f GB（%s）",
		ms.MemoryLoad, commitPct, availGB, mode)
}

func canonicalHotkey(raw string) string {
	parts := strings.Split(raw, "+")
	var mods []string
	var keys []string
	for _, p := range parts {
		tok := strings.ToLower(strings.TrimSpace(p))
		if tok == "" {
			continue
		}
		switch tok {
		case "control":
			tok = "ctrl"
		case "win", "windows", "meta", "cmd", "command":
			tok = "super"
		}
		switch tok {
		case "ctrl", "alt", "shift", "super":
			mods = append(mods, tok)
		default:
			keys = append(keys, tok)
		}
	}
	sort.Strings(mods)
	return strings.Join(append(mods, keys...), "+")
}

func (s *Shell) rebindGlobalHotkey(newKey string) bool {
	newKey = strings.TrimSpace(newKey)
	prevHotkey := strings.TrimSpace(s.activeHotkey)
	if newKey == "" {
		if prevHotkey != "" {
			s.unregisterHotkey(prevHotkey)
			s.activeHotkey = ""
		}
		s.hotkeyErr = ""
		return true
	}
	if prevHotkey != "" && canonicalHotkey(newKey) == canonicalHotkey(prevHotkey) {
		s.hotkeyErr = ""
		s.activeHotkey = newKey
		return true
	}
	if err := s.registerHotkey(newKey, func() {
		s.TriggerQuickReapAsync()
	}); err != nil {
		s.hotkeyErr = fmt.Sprintf("快捷键占用或无效: %v", err)
		return false
	}
	if prevHotkey != "" {
		s.unregisterHotkey(prevHotkey)
	}
	s.hotkeyErr = ""
	s.activeHotkey = newKey
	return true
}

func (s *Shell) refreshAutostartAsync(syncExePath bool) {
	elevated := s.isElevated
	exe := s.exePath
	lastPath := s.cfg.LastRegisteredExePath
	go func() {
		registered := s.checkAutostartRegistered()
		updatedExePath := false
		if registered && syncExePath && elevated && exe != "" && !strings.EqualFold(lastPath, exe) {
			if s.applyAutostartTask(true, exe) == nil {
				updatedExePath = true
			}
		}
		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			s.autostartEnabled = registered
			if updatedExePath {
				s.cfg.LastRegisteredExePath = exe
				s.commitConfig(0, false, nil)
			}
			s.invalidateWindow()
		})
	}()
}

func (s *Shell) setAutostartAsync(target bool) {
	if !s.autostartBusy.CompareAndSwap(false, true) {
		return
	}
	s.autostartErr = ""
	exe := s.exePath
	go func() {
		defer s.autostartBusy.Store(false)
		err := s.applyAutostartTask(target, exe)
		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			if err != nil {
				s.autostartErr = fmt.Sprintf("设置失败: %v", err)
				s.autostartEnabled = !target
			} else {
				s.autostartErr = ""
				s.autostartEnabled = target
				if target {
					s.cfg.LastRegisteredExePath = exe
					s.pendingToast = "已开启开机自启"
				} else {
					s.cfg.LastRegisteredExePath = ""
					s.pendingToast = "已关闭开机自启"
				}
				s.commitConfig(0, false, nil)
			}
			s.invalidateWindow()
		})
	}()
}

func (s *Shell) pushHistorySample() {
	loadVal := uint8(min(100, int(s.memStatus.MemoryLoad)))
	var p0Pct uint8
	if s.memStatus.TotalPhys > 0 {
		p0Bytes := uint64(s.memList.PageCountByPriority[0]) * 4096
		p0Pct = uint8(min(100, int((p0Bytes*100)/s.memStatus.TotalPhys)))
	}
	s.loadHistory[s.historyHead] = loadVal
	s.p0History[s.historyHead] = p0Pct
	s.historyHead = (s.historyHead + 1) % historyRingLen
	if s.historyCnt < historyRingLen {
		s.historyCnt++
	}
}

func (s *Shell) collectTelemetrySample(includeAudio bool) telemetrySample {
	return s.collectTelemetrySampleScoped(includeAudio, true)
}

func (s *Shell) collectTelemetrySampleScoped(includeAudio bool, includeProcessSnap bool) telemetrySample {
	sample := telemetrySample{
		takenAt:          time.Now(),
		powerSnap:        s.gov.CurrentPowerState(),
		overlayMode:      s.gov.CurrentOverlayMode(),
		displayHz:        winapi.GetCurrentRefreshRateHz(),
		fullscreenActive: winapi.IsForegroundFullscreenApp(),
		dyedCount:        s.ledger.DyedCount(),
		cappedCount:      s.extGuard.ActiveCapCount(),
		lastReport:       s.gov.LastReapReport(),
	}
	sample.cleanCount, sample.freedMB = s.gov.SessionStats()
	if ms, err := winapi.QueryGlobalMemoryStatus(); err == nil {
		sample.memStatus = ms
		sample.hasMemStatus = true
	}
	if ml, err := winapi.QueryMemoryListInfo(); err == nil {
		sample.memList = ml
		sample.hasMemList = true
	}
	if fc, err := winapi.QuerySystemFileCache(); err == nil {
		sample.fileCacheInfo = fc
		sample.hasFileCache = true
	}
	if includeProcessSnap || includeAudio {
		if snap, err := s.snapshotter.Capture(includeAudio); err == nil {
			sample.snap = snap
			sample.hasWSLState = true
			sample.wslAlive = snap.WSLRunning
			sample.wslResidentMB = float64(snap.WSLPrivateBytes) / (1024 * 1024)
		}
	} else {
		// Reuse Snapshotter's cached WSL2 state from Governor ticks; only refresh via lightweight
		// Capture(false) if no process snapshot has been taken in the last 10 seconds.
		wslRun, wslBytes, wslAt := s.snapshotter.LastWSLState()
		if wslAt.IsZero() || time.Since(wslAt) >= 10*time.Second {
			if snap, err := s.snapshotter.Capture(false); err == nil {
				wslRun = snap.WSLRunning
				wslBytes = snap.WSLPrivateBytes
				wslAt = snap.TakenAt
			}
		}
		if !wslAt.IsZero() {
			sample.hasWSLState = true
			sample.wslAlive = wslRun
			sample.wslResidentMB = float64(wslBytes) / (1024 * 1024)
		}
	}
	return sample
}

func (s *Shell) applyTelemetrySample(sample telemetrySample, buildProcessRows bool, buildFlyoutTop bool) {
	if !sample.takenAt.IsZero() {
		s.lastUIRefresh = sample.takenAt
	} else {
		s.lastUIRefresh = time.Now()
	}
	if sample.hasMemStatus {
		s.memStatus = sample.memStatus
	}
	if sample.hasMemList {
		s.memList = sample.memList
	}
	if sample.hasFileCache {
		s.fileCacheInfo = sample.fileCacheInfo
	}
	s.powerSnap = sample.powerSnap
	s.overlayMode = sample.overlayMode
	s.displayHz = sample.displayHz
	s.fullscreenActive = sample.fullscreenActive
	s.dyedCount = sample.dyedCount
	s.cappedCount = sample.cappedCount
	s.sessionCleanCount = sample.cleanCount
	s.sessionFreedMB = sample.freedMB
	s.lastReport = sample.lastReport
	s.pushHistorySample()

	if sample.hasWSLState {
		s.wslAlive = sample.wslAlive
		s.wslResidentMB = sample.wslResidentMB
	}
	if sample.snap != nil {
		s.wslAlive = sample.snap.WSLRunning
		s.wslResidentMB = float64(sample.snap.WSLPrivateBytes) / (1024 * 1024)
		if buildProcessRows {
			s.applyProcessSnapshot(sample.snap)
		}
		if buildFlyoutTop {
			s.applyFlyoutSnapshot(sample.snap)
		}
	}
}

func (s *Shell) refreshTelemetryAsync(withProcessList bool, withFlyout bool) {
	s.lastUIRefresh = time.Now()
	if withProcessList {
		s.telemetryWantAud.Store(true)
		s.telemetryWantProc.Store(true)
	}
	if withFlyout {
		s.telemetryWantFly.Store(true)
		s.telemetryWantProc.Store(true)
	}
	if !s.telemetryBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.telemetryBusy.Store(false)
		for {
			if s.explicitQuit.Load() {
				return
			}
			wantAud := s.telemetryWantAud.Swap(false)
			wantFly := s.telemetryWantFly.Swap(false)
			wantProc := s.telemetryWantProc.Swap(false)
			sample := s.collectTelemetrySampleScoped(wantAud, wantProc || wantAud || wantFly)
			s.runOnUI(func() {
				if s.explicitQuit.Load() {
					return
				}
				winOpen := s.hasOpenWindow()
				flyOpen := s.hasFlyout()
				s.applyTelemetrySample(sample, wantAud && winOpen && s.activeTab == 1, wantFly || flyOpen)
				s.updateTrayAppearanceWithSample(sample.memStatus, sample.hasMemStatus, sample.powerSnap, false)
				if winOpen {
					s.invalidateWindow()
				}
				if flyOpen {
					s.invalidateFlyout()
				}
			})
			if !s.telemetryWantAud.Load() && !s.telemetryWantFly.Load() && !s.telemetryWantProc.Load() {
				return
			}
		}
	}()
}

func (s *Shell) rebuildProcessRowsAsync() {
	if !s.procSnapBusy.CompareAndSwap(false, true) {
		s.procSnapQueued.Store(true)
		return
	}
	go func() {
		defer s.procSnapBusy.Store(false)
		for {
			if s.explicitQuit.Load() {
				return
			}
			s.procSnapQueued.Store(false)
			snap, err := s.snapshotter.Capture(true)
			s.runOnUI(func() {
				if s.explicitQuit.Load() || err != nil || snap == nil {
					return
				}
				s.applyProcessSnapshot(snap)
				s.invalidateWindow()
			})
			if !s.procSnapQueued.Load() {
				return
			}
		}
	}()
}

func (s *Shell) refreshTelemetry(withProcessList bool) {
	sample := s.collectTelemetrySample(withProcessList)
	s.applyTelemetrySample(sample, withProcessList, false)
}

func (s *Shell) rebuildProcessRows() {
	snap, err := s.snapshotter.Capture(true)
	if err != nil {
		return
	}
	s.applyProcessSnapshot(snap)
}

func (s *Shell) lookupRuleCapMB(key engine.ProcKey) (int, int) {
	if s.activeRuleCapMBHook != nil {
		return s.activeRuleCapMBHook(key)
	}
	return s.extGuard.ActiveRuleCapMB(key)
}

func (s *Shell) applyProcessSnapshot(snap *engine.SystemSnapshot) {
	if snap == nil {
		return
	}
	s.syncSelectedProcess()

	s.wslAlive = snap.WSLRunning
	s.wslResidentMB = float64(snap.WSLPrivateBytes) / (1024 * 1024)
	s.dyedCount = s.ledger.DyedCount()
	s.cappedCount = s.extGuard.ActiveCapCount()

	rows := make([]procRowView, 0, len(snap.Procs))
	for _, p := range snap.Procs {
		if p.PrivateWSBytes < 4*1024*1024 && p.CommitBytes < 16*1024*1024 {
			continue
		}
		privMB := float64(p.PrivateWSBytes) / (1024 * 1024)
		commitMB := float64(p.CommitBytes) / (1024 * 1024)
		dyed := s.ledger.IsDyed(p.Key)
		wsCapMB, ruleCapMB := s.lookupRuleCapMB(p.Key)
		capMB := wsCapMB
		if capMB <= 0 {
			capMB = ruleCapMB
		}
		statusKind := statusMonitor
		status := "正常"

		isSystemCore := p.ExemptReason == engine.ExemptSelfOrSystem
		isCoreProtected := isSystemCore || p.ExemptReason == engine.ExemptMicroWhitelist
		inCustomWhitelist := p.ExemptReason == engine.ExemptCustomWhitelist
		isDynamicExempt := p.ExemptReason == engine.ExemptForegroundTree || p.ExemptReason == engine.ExemptActiveAudio
		isWSL := p.LowerName == "vmmemwsl" || p.LowerName == "vmmemwsl.exe" || (p.LowerName == "vmmem" && snap.WSLRunning)

		switch p.ExemptReason {
		case engine.ExemptForegroundTree:
			statusKind = statusForeground
			status = "前台"
		case engine.ExemptActiveAudio:
			statusKind = statusAudio
			status = "音频中"
		case engine.ExemptCustomWhitelist:
			statusKind = statusCustomWL
			status = "白名单"
		case engine.ExemptMicroWhitelist:
			statusKind = statusCoreWL
			status = "系统保护"
		case engine.ExemptSelfOrSystem:
			statusKind = statusSystem
			status = "系统核心"
		default:
			if p.IsBlacklisted {
				statusKind = statusBlacklisted
				if dyed {
					status = "黑名单（节能中）"
				} else {
					status = "黑名单"
				}
			} else if dyed {
				statusKind = statusDyed
				status = "已节能"
			} else if s.reaper.IsInCooldown(p.Key) {
				statusKind = statusCooldown
				status = "暂缓"
			}
		}

		capPct := 0
		nearCap := false
		if s.cfg.MemoryCapMode == config.MemoryCapModeHardCommit {
			commitCapMB := ruleCapMB
			if commitCapMB <= 0 {
				commitCapMB = wsCapMB
			}
			if commitCapMB > 0 {
				capMB = commitCapMB
				capPct = int((commitMB * 100.0) / float64(commitCapMB))
				nearCap = engine.IsNearCap(p.CommitBytes, commitCapMB)
			}
		} else if capMB > 0 {
			capPct = int((privMB * 100.0) / float64(capMB))
			nearCap = engine.IsNearCap(p.PrivateWSBytes, capMB)
		}

		rows = append(rows, procRowView{
			Key:               p.Key,
			Name:              p.Name,
			LowerName:         p.LowerName,
			PIDStr:            fmt.Sprintf("%d", p.Key.PID),
			PrivWSMB:          privMB,
			PrivWSStr:         fmt.Sprintf("%.1f MB", privMB),
			CommitMB:          commitMB,
			CommitStr:         fmt.Sprintf("%.0f MB", commitMB),
			CPUPct:            p.CPUPercent,
			CPUStr:            fmt.Sprintf("%.1f%%", p.CPUPercent),
			StatusKind:        statusKind,
			StatusText:        status,
			MatchedRule:       p.MatchedRule,
			CapMB:             capMB,
			CapPct:            capPct,
			NearCap:           nearCap,
			IsDyed:            dyed,
			IsSystemCore:      isSystemCore,
			IsCoreProtected:   isCoreProtected,
			IsDynamicExempt:   isDynamicExempt,
			InCustomWhitelist: inCustomWhitelist,
			InBlacklist:       p.IsBlacklisted,
			IsWSL:             isWSL,
		})
	}

	s.sortProcessRows(rows)
	s.allProcs = rows
	s.applyProcessFilter()
}

func (s *Shell) sortProcessRows(rows []procRowView) {
	sort.Slice(rows, func(i, j int) bool {
		switch s.sortMode {
		case 1:
			if rows[i].CommitMB != rows[j].CommitMB {
				return rows[i].CommitMB > rows[j].CommitMB
			}
		case 2:
			if rows[i].CPUPct != rows[j].CPUPct {
				return rows[i].CPUPct > rows[j].CPUPct
			}
		case 3:
			if rows[i].LowerName != rows[j].LowerName {
				return rows[i].LowerName < rows[j].LowerName
			}
		}
		if rows[i].PrivWSMB != rows[j].PrivWSMB {
			return rows[i].PrivWSMB > rows[j].PrivWSMB
		}
		return rows[i].Key.PID < rows[j].Key.PID
	})
}

func (s *Shell) syncSelectedProcess() {
	var curKey engine.ProcKey
	if s.selectedProc >= 0 && s.selectedProc < len(s.filteredProcs) {
		curKey = s.filteredProcs[s.selectedProc].Key
	}
	if curKey != s.selectedKey {
		s.customCapEdit = ""
		s.selectedKey = curKey
	}
}

func (s *Shell) findFilteredProc(key engine.ProcKey) (int, procRowView, bool) {
	if key.PID == 0 {
		return -1, procRowView{}, false
	}
	for idx, r := range s.filteredProcs {
		if r.Key == key {
			return idx, r, true
		}
	}
	return -1, procRowView{}, false
}

func (s *Shell) findAllProc(key engine.ProcKey) (procRowView, bool) {
	if key.PID == 0 {
		return procRowView{}, false
	}
	for _, r := range s.allProcs {
		if r.Key == key {
			return r, true
		}
	}
	return procRowView{}, false
}

func (s *Shell) applyProcessFilter() {
	s.syncSelectedProcess()

	q := strings.ToLower(strings.TrimSpace(s.filterQuery))
	if q == "" && s.procFilterMode == 0 {
		s.filteredProcs = s.allProcs
	} else {
		out := make([]procRowView, 0, len(s.allProcs))
		for _, r := range s.allProcs {
			switch s.procFilterMode {
			case 1: // 已节能
				if !r.IsDyed {
					continue
				}
			case 2: // 白名单
				if !r.InCustomWhitelist {
					continue
				}
			case 3: // 黑名单
				if !r.InBlacklist {
					continue
				}
			case 4: // 已设限额
				if r.CapMB <= 0 {
					continue
				}
			case 5: // 可优化
				if r.IsCoreProtected || r.InCustomWhitelist || r.IsDynamicExempt {
					continue
				}
			}
			if q != "" && !strings.Contains(r.LowerName, q) && !strings.Contains(r.PIDStr, q) && !strings.Contains(strings.ToLower(r.StatusText), q) {
				continue
			}
			out = append(out, r)
		}
		s.filteredProcs = out
	}

	s.selectedProc = -1
	if s.selectedKey.PID != 0 {
		for idx, r := range s.filteredProcs {
			if r.Key == s.selectedKey {
				s.selectedProc = idx
				break
			}
		}
		if s.selectedProc < 0 {
			s.selectedKey = engine.ProcKey{}
			s.customCapEdit = ""
		}
	}
}

func (s *Shell) view(c *ui.Context) {
	t := c.Theme()
	if c.Vibrancy() {
		c.Root().Background(ui.Transparent)
	}

	s.activeTabAtomic.Store(int32(s.activeTab))
	s.syncSelectedProcess()

	if s.queuedRowAction.kind != rowActionNone {
		act := s.queuedRowAction
		s.queuedRowAction = pendingRowAction{}
		s.executeRowAction(act)
	}

	if s.pendingToast != "" {
		c.Toast(s.pendingToast)
		s.pendingToast = ""
	}

	onBat := s.powerSnap.OnBattery || s.powerSnap.BatterySaverOn
	refreshInterval := 2000 * time.Millisecond
	if onBat {
		refreshInterval = 4500 * time.Millisecond
	}

	// Zero-FPS freeze while monitor is off: wake up automatically via handleDisplayTransition when lit.
	if s.powerSnap.DisplayState != winapi.DisplayStateOff {
		elapsed := time.Since(s.lastUIRefresh)
		if elapsed >= refreshInterval {
			s.refreshTelemetryAsync(s.activeTab == 1, false)
			if s.activeTab == 2 && len(s.runningProcSummary) == 0 {
				s.refreshRuleMatchCacheAsync()
			}
			c.After(refreshInterval)
		} else {
			c.After(refreshInterval - elapsed)
		}
	}

	tb := c.TitleBar()
	headerH := tb.Height
	if headerH < 40 {
		headerH = 40
	}

	root := ui.Row(c).Fill()
	if !c.Vibrancy() {
		root.Background(t.Background)
	}

	root.Children(func() {
		// Left Fluent Navigation Rail (lets native Windows 11 Mica shine through cleanly)
		ui.Column(c).Width(204).Shrink(0).FillHeight().Padding(0, 10, 14, 10).Children(func() {
			// Brand title strip (draggable)
			ui.Row(c).Height(headerH).Shrink(0).Padding(0, 8).AlignItems(ui.Center).Gap(8).DragWindow().Children(func() {
				renderBrandIcon(c, 22, 5)
				ui.Text(c, "Soide").FontSize(15).Bold()
				ui.Text(c, config.AppVersion).FontSize(11).TextColor(t.TextMuted)
			})

			ui.Box(c).Height(6).Shrink(0)

			// Primary Navigation Items
			ui.Column(c).Gap(3).Children(func() {
				s.renderNavItem(c, 0, icoGauge, "概览", "")
				dyedTag := ""
				if s.dyedCount > 0 {
					dyedTag = fmt.Sprintf("%d", s.dyedCount)
				}
				s.renderNavItem(c, 1, icoLayers, "进程", dyedTag)
				ruleBadge := ""
				if n := len(s.cfg.WhitelistRules) + len(s.cfg.BlacklistRules) + len(s.cfg.ProcessMemoryCapsMB); n > 0 {
					ruleBadge = fmt.Sprintf("%d", n)
				}
				s.renderNavItem(c, 2, icoShield, "名单", ruleBadge)
				s.renderNavItem(c, 3, icoFileText, "日志", "")
				s.renderNavItem(c, 4, icoSliders, "设置", "")
				s.renderNavItem(c, 5, icoInfo, "关于", "")
			})

			ui.Spacer(c)

			// Power & Pause Status Card pinned to bottom of sidebar
			paused, rem := s.gov.IsPaused()
			ui.Column(c).Padding(11, 12).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
				modeIcon := icoPlug
				modeTone := t.Accent
				modeTitle := "接通电源"
				modeSub := ""
				if s.displayHz > 0 {
					modeSub = fmt.Sprintf("%d Hz", s.displayHz)
				}

				if paused {
					modeIcon = icoPause
					modeTone = t.Warning
					modeTitle = "已暂停"
					modeSub = fmt.Sprintf("剩余 %d 分钟", int(rem.Minutes())+1)
				} else if onBat {
					modeIcon = icoBattery
					modeTone = t.Success
					if s.powerSnap.BatteryPercent >= 0 {
						modeTitle = fmt.Sprintf("电池 %d%%", s.powerSnap.BatteryPercent)
					} else {
						modeTitle = "电池供电"
					}
					if s.powerSnap.DischargeWatts > 0.1 {
						modeSub = fmt.Sprintf("%.1f W", s.powerSnap.DischargeWatts)
						if s.powerSnap.EstimatedMinutes > 0 {
							modeSub += fmt.Sprintf("，余 %dh%02dm", s.powerSnap.EstimatedMinutes/60, s.powerSnap.EstimatedMinutes%60)
						}
					}
				}

				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Box(c).Size(28, 28).Radius(7).Background(modeTone.Alpha(0.14)).Center().Children(func() {
						ui.Icon(c, modeIcon).Size(15, 15).TextColor(modeTone)
					})
					ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
						ui.Text(c, modeTitle).FontSize(12.5).FontWeight(600).SingleLine()
						if modeSub != "" {
							ui.Text(c, modeSub).FontSize(11).TextColor(t.TextMuted).SingleLine()
						}
					})
				})

				if paused {
					if iconLabelButton(c, icoPlay, "恢复运行", false).FillWidth().Justify(ui.Center).Clicked() {
						s.gov.TogglePauseFor(30 * time.Minute)
						s.updateTrayAppearance(true)
						s.invalidateFlyout()
						c.Toast("已恢复自动优化")
					}
				} else {
					ui.PopoverMenuButton(c, "暂停优化", func(m *ui.Menu) {
						durations := []struct {
							label string
							dur   time.Duration
						}{
							{"暂停 15 分钟", 15 * time.Minute},
							{"暂停 30 分钟", 30 * time.Minute},
							{"暂停 1 小时", 60 * time.Minute},
							{"暂停 2 小时", 120 * time.Minute},
							{"暂停 4 小时", 240 * time.Minute},
						}
						for _, opt := range durations {
							o := opt
							if m.Item(o.label).Chosen() {
								s.gov.TogglePauseFor(o.dur)
								s.updateTrayAppearance(true)
								c.Toast("已" + o.label)
							}
						}
					}, ui.PopoverMenuButtonOptions{
						At:   ui.AnchorTopStart,
						Self: ui.AnchorBottomStart,
					}).FillWidth()
				}
			})

			ui.Box(c).Height(8).Shrink(0)

			// Global Clean CTAs
			busy := s.reapBusy.Load()
			reapLabel := "快速清理"
			if busy {
				reapLabel = "清理中..."
			}
			quickTip := "快速清理"
			if s.cfg.GlobalHotkey != "" {
				quickTip = fmt.Sprintf("快速清理 (%s)", s.cfg.GlobalHotkey)
			}
			ui.Column(c).Gap(6).Children(func() {
				if primaryIconButton(c, icoZap, reapLabel, busy).
					FillWidth().
					Tooltip(quickTip).
					Clicked() {
					s.TriggerQuickReapAsync()
				}
				if iconLabelButton(c, icoScissors, "深度清理", busy).
					FillWidth().
					Justify(ui.Center).
					Tooltip("清理全部 9 项系统内存与缓存（含文件刷盘）").
					Clicked() {
					s.TriggerDeepCleanAsync()
				}
			})
		})

		// Vertical hairline divider between sidebar and workspace
		ui.Box(c).Width(1).FillHeight().Shrink(0).Background(t.Border.Alpha(0.75))

		// Right Main Content Pane
		paneBg := t.Background.Alpha(0.58)
		if t.Dark {
			paneBg = t.Background.Alpha(0.42)
		}
		ui.Column(c).Grow(1).MinWidth(0).FillHeight().Background(paneBg).Children(func() {
			// Top draggable page header (reserves native Windows caption button inset on the right)
			rightPad := tb.Right + 16
			if rightPad < 148 {
				rightPad = 148
			}
			ui.Row(c).Height(headerH).Shrink(0).Padding(0, rightPad, 0, 20).AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Row(c).Grow(1).FillHeight().AlignItems(ui.Center).Gap(10).DragWindow().Children(func() {
					pageTitle := "概览"
					switch s.activeTab {
					case 1:
						pageTitle = "进程"
					case 2:
						pageTitle = "名单管理"
					case 3:
						pageTitle = "活动日志"
					case 4:
						pageTitle = "设置"
					case 5:
						pageTitle = "关于"
					}
					ui.Text(c, pageTitle).FontSize(14.5).FontWeight(600).SingleLine()

					ui.Spacer(c)

					if s.fullscreenActive {
						statusPill(c, icoGamepad, "全屏中", t.Accent)
					}
					if s.wslAlive {
						statusPill(c, icoTerminal, fmt.Sprintf("WSL2 %.0f MB", s.wslResidentMB), t.TextMuted)
					}
				})
				if s.activeTab == 0 {
					policyAnchor := iconLabelButton(c, icoSliders, "快捷策略", false).Padding(4, 10)
					if policyAnchor.Clicked() {
						s.quickPolicyOpen = !s.quickPolicyOpen
					}
					ui.Popover(c, policyAnchor, &s.quickPolicyOpen, func() {
						s.renderQuickPolicyPopover(c)
					})
				}
			})

			// Non-elevated inline notice banner
			if !s.isElevated {
				ui.Row(c).Shrink(0).Margin(0, 18, 10, 18).Padding(8, 12).Gap(10).AlignItems(ui.Center).
					Radius(8).Background(t.Warning.Alpha(0.12)).Border(1, t.Warning.Alpha(0.32)).Children(func() {
					ui.Icon(c, icoAlert).Size(15, 15).TextColor(t.Warning)
					ui.Text(c, "需要管理员权限以启用完整清理与开机自启").
						FontSize(12).TextColor(t.Text).Grow(1).Shrink(1).SingleLine()
					if iconLabelButton(c, icoShield, "管理员重启", false).Clicked() {
						s.RelaunchAsAdmin()
					}
				})
			}

			// Active page content
			ui.Column(c).Grow(1).MinHeight(0).Padding(4, 18, 16, 18).Gap(12).Children(func() {
				switch s.activeTab {
				case 0:
					s.renderOverviewTab(c)
				case 1:
					s.renderProcessTab(c)
				case 2:
					s.renderRulesTab(c)
				case 3:
					s.renderLogTab(c)
				case 4:
					s.renderSettingsTab(c)
				case 5:
					s.renderAboutTab(c)
				}
			})
		})
	})
}

func (s *Shell) renderNavItem(c *ui.Context, tabIdx int, icon *ui.SVG, label string, countBadge string) {
	t := c.Theme()
	active := s.activeTab == tabIdx

	btn := ui.ButtonBase(c).
		FillWidth().
		Height(36).
		Padding(0, 10, 0, 8).
		Radius(8).
		AlignItems(ui.Center).
		Justify(ui.Start).
		Gap(10)

	if active {
		btn.Background(cardBg(t)).Border(1, t.Border.Alpha(0.8))
	} else if btn.Pressed() {
		btn.Background(t.SurfacePressed.Alpha(0.65))
	} else if btn.Hovered() {
		btn.Background(t.SurfaceHover.Alpha(0.55))
	}

	btn.Children(func() {
		indCol := ui.Transparent
		if active {
			indCol = t.Accent
		}
		ui.Box(c).Width(3).Height(16).Radius(2).Shrink(0).Background(indCol)

		icCol := t.TextMuted
		txtCol := t.TextMuted
		if active {
			icCol = t.Accent
			txtCol = t.Text
		}
		ui.Icon(c, icon).Size(16, 16).TextColor(icCol)
		lbl := ui.Text(c, label).FontSize(13).TextColor(txtCol).SingleLine()
		if active {
			lbl.FontWeight(600)
		}

		ui.Spacer(c)

		if countBadge != "" {
			ui.Box(c).Padding(1, 6).Radius(999).Background(t.Accent.Alpha(0.14)).Children(func() {
				ui.Text(c, countBadge).FontSize(11).FontWeight(600).TextColor(t.Accent).SingleLine()
			})
		}
	})

	if btn.Clicked() && s.activeTab != tabIdx {
		s.setActiveTab(tabIdx)
		if tabIdx == 1 {
			s.rebuildProcessRowsAsync()
		} else if tabIdx == 2 {
			s.refreshRuleMatchCacheAsync()
		}
	}
}

func (s *Shell) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Printf(format, args...)
	}
}
