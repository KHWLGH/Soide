//go:build windows && amd64

package ui

import (
	"context"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"soide/internal/config"
	"soide/internal/engine"
	"soide/internal/winapi"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func TestAllVectorSVGIconsSupported(t *testing.T) {
	all := map[string]*ui.SVG{
		"icoBrand":          icoBrand,
		"icoGauge":          icoGauge,
		"icoLayers":         icoLayers,
		"icoSliders":        icoSliders,
		"icoZap":            icoZap,
		"icoPlug":           icoPlug,
		"icoBattery":        icoBattery,
		"icoPause":          icoPause,
		"icoPlay":           icoPlay,
		"icoShield":         icoShield,
		"icoShieldChk":      icoShieldChk,
		"icoGamepad":        icoGamepad,
		"icoVolume":         icoVolume,
		"icoLeaf":           icoLeaf,
		"icoLock":           icoLock,
		"icoUnlock":         icoUnlock,
		"icoClock":          icoClock,
		"icoTerminal":       icoTerminal,
		"icoRefresh":        icoRefresh,
		"icoScissors":       icoScissors,
		"icoFolder":         icoFolder,
		"icoAlert":          icoAlert,
		"icoRotateCcw":      icoRotateCcw,
		"icoPower":          icoPower,
		"icoWindow":         icoWindow,
		"icoCheck":          icoCheck,
		"icoCpu":            icoCpu,
		"icoRocket":         icoRocket,
		"icoMemory":         icoMemory,
		"icoBan":            icoBan,
		"icoFileText":       icoFileText,
		"icoPlus":           icoPlus,
		"icoTrash":          icoTrash,
		"icoEdit":           icoEdit,
		"icoCopy":           icoCopy,
		"icoDownload":       icoDownload,
		"icoArrowLeftRight": icoArrowLeftRight,
		"icoBell":           icoBell,
		"icoSparkles":       icoSparkles,
		"icoInfo":           icoInfo,
		"icoStar":           icoStar,
		"icoExternalLink":   icoExternalLink,
	}
	for name, svg := range all {
		if svg == nil {
			t.Fatalf("icon %s is nil", name)
		}
		if unsup := svg.Unsupported(); len(unsup) > 0 {
			t.Errorf("icon %s has unsupported SVG features: %v", name, unsup)
		}
		if mi := menuIconFor(svg); mi == nil {
			t.Errorf("menuIconFor(%s) returned nil", name)
		}
	}
}

func TestShellViewsRenderAcrossAllTabs(t *testing.T) {
	cfg := config.Default()
	cfg.WhitelistRules = []config.ProcessRule{
		{Pattern: "obs64.exe", Enabled: true, Note: "直播录屏"},
		{Pattern: "powertoys.*.exe", Enabled: true, Note: "效率组件"},
		{Pattern: "blender.exe", Enabled: false, Note: "暂时停用"},
	}
	cfg.BlacklistRules = []config.ProcessRule{
		{Pattern: "*updater*.exe", Enabled: true, Note: "后台更新"},
		{Pattern: "slack.exe", Enabled: true, Note: "常驻通信"},
	}
	cfg.ProcessMemoryCapsMB = map[string]int{"chrome.exe": 2048}
	cfg.AutoCleanIntervalMin = 45
	cfg.Normalize()

	snap := engine.NewSnapshotter()
	led := engine.NewLedger()
	reap := engine.NewReaper(snap, led)
	ext := engine.NewExtGuard(cfg.ProcessMemoryCapsMB)
	gov := engine.NewGovernor(snap, led, reap, ext, cfg, nil)
	gov.ActivityLog().Add(engine.ActivityEco, "后台节能 6 个进程 (IDLE)", "chrome.exe, slack.exe 等 6 个进程")
	gov.ActivityLog().Add(engine.ActivityClean, "快速清理：76% → 48%", "释放 6144 MB · 纯空闲 +7850 MB · 耗时 145.0 ms")
	gov.ActivityLog().Add(engine.ActivityRule, "黑名单强制节能 2 个进程", "slack.exe, GoogleUpdater.exe")

	s := NewShell(gov, snap, led, reap, ext, cfg, t.TempDir()+"\\config.json", true, "", nil)
	t.Cleanup(func() { s.explicitQuit.Store(true) })
	s.lastUIRefresh = time.Now()
	s.memStatus = winapi.MemoryStatusEx{
		MemoryLoad:    58,
		TotalPhys:     32 << 30,
		AvailPhys:     13 << 30,
		TotalPageFile: 40 << 30,
		AvailPageFile: 24 << 30,
	}
	s.fileCacheInfo = winapi.SystemFileCacheInformation{
		CurrentSize: 240 << 20,
	}
	s.memList.FreePageCount = 400000
	s.memList.PageCountByPriority[0] = 150000
	s.memList.PageCountByPriority[5] = 300000
	s.dyedCount = 12
	s.cappedCount = 1
	s.pushHistorySample()
	s.allProcs = []procRowView{
		{
			Key:        engine.ProcKey{PID: 4242, CreateTime: 100},
			Name:       "chrome.exe",
			LowerName:  "chrome.exe",
			PIDStr:     "4242",
			PrivWSMB:   620.5,
			PrivWSStr:  "620.5 MB",
			CommitMB:   1840,
			CommitStr:  "1840 MB",
			CPUPct:     0.4,
			CPUStr:     "0.4%",
			StatusKind: statusDyed,
			StatusText: "已节能",
			CapMB:      2048,
			CapPct:     90,
			NearCap:    true,
			IsDyed:     true,
		},
		{
			Key:         engine.ProcKey{PID: 5510, CreateTime: 200},
			Name:        "slack.exe",
			LowerName:   "slack.exe",
			PIDStr:      "5510",
			PrivWSMB:    310.0,
			PrivWSStr:   "310.0 MB",
			CommitMB:    520,
			CommitStr:   "520 MB",
			CPUPct:      3.2,
			CPUStr:      "3.2%",
			StatusKind:  statusBlacklisted,
			StatusText:  "黑名单 · 节能",
			MatchedRule: "slack.exe",
			InBlacklist: true,
			IsDyed:      true,
		},
	}
	s.filteredProcs = s.allProcs
	s.selectedProc = 0
	s.runningProcSummary = []runningProcCount{
		{Name: "chrome.exe", LowerName: "chrome.exe", Count: 14, WSMB: 1420, MaxCommitMB: 1840},
		{Name: "Code.exe", LowerName: "code.exe", Count: 8, WSMB: 860, MaxCommitMB: 1120},
		{Name: "PowerToys.FancyZones.exe", LowerName: "powertoys.fancyzones.exe", Count: 1, WSMB: 68, MaxCommitMB: 96, IsCoreProtected: true},
		{Name: "slack.exe", LowerName: "slack.exe", Count: 3, WSMB: 310, MaxCommitMB: 490},
		{Name: "GoogleUpdater.exe", LowerName: "googleupdater.exe", Count: 1, WSMB: 18, MaxCommitMB: 32},
	}

	// Seed realistic sparkline history and sample rows for visual verification
	for i := 0; i < 36; i++ {
		s.memStatus.MemoryLoad = uint32(52 + (i*7)%19)
		s.memList.PageCountByPriority[0] = uintptr(110000 + (i*13)%90000)
		s.pushHistorySample()
	}
	s.memStatus.MemoryLoad = 58
	s.memList.PageCountByPriority[0] = 220000
	s.memList.PageCountByPriority[1] = 140000
	s.memList.PageCountByPriority[2] = 95000
	s.memList.PageCountByPriority[3] = 120000
	s.memList.PageCountByPriority[4] = 80000
	s.memList.PageCountByPriority[5] = 480000
	s.memList.PageCountByPriority[6] = 260000
	s.memList.PageCountByPriority[7] = 190000
	s.wslAlive = true
	s.wslResidentMB = 1840
	s.lastReport = &engine.ReapReport{
		Trigger:         engine.TriggerDeepClean,
		TotalElapsed:    145 * time.Millisecond,
		SnapshotElapsed: 1600 * time.Microsecond,
		StripElapsed:    28 * time.Millisecond,
		PurgeElapsed:    115 * time.Millisecond,
		MemLoadBefore:   76,
		MemLoadAfter:    48,
		FreedUsedMB:     6144,
		FreedFreeZeroMB: 7850,
	}
	s.sessionCleanCount = 3
	s.sessionFreedMB = 9420
	s.flyoutTopProcs = []topProcSummary{
		{Key: engine.ProcKey{PID: 4, CreateTime: 1}, Name: "Memory Compression", LowerName: "memory compression", WSMB: 1674, IsDyed: false, CanMutate: false},
		{Key: engine.ProcKey{PID: 4242, CreateTime: 100}, Name: "msedge.exe", LowerName: "msedge.exe", WSMB: 534, IsDyed: true, CanMutate: true},
		{Key: engine.ProcKey{PID: 5510, CreateTime: 200}, Name: "Code.exe", LowerName: "code.exe", WSMB: 420, IsDyed: false, CanMutate: true},
	}

	s.powerSnap = winapi.PowerStateSnapshot{
		OnBattery:        true,
		HasBattery:       true,
		BatteryPercent:   30,
		DischargeWatts:   25.4,
		EstimatedMinutes: 145,
		DisplayState:     winapi.DisplayStateOn,
	}
	s.dyedCount = 206
	s.overlayMode = 0
	s.displayHz = 120
	s.intervalMinEdit = "45"

	dumpDir := os.Getenv("SOIDE_DUMP_DIR")
	tabNames := []string{"overview", "process", "rules", "log", "settings", "about"}

	// Test Tray Flyout popover rendering + verify ALL 3 dropdown menus open strictly without covering buttons
	ftt := ui.NewTester(s.renderTrayFlyout, flyoutWidth, 500)
	if !ftt.HasText("30%  25.4W") || !ftt.HasText("快速清理") || !ftt.HasText("深度清理") ||
		!ftt.HasText("专项") || !ftt.HasText("电源模式") || !ftt.HasText("快捷策略") ||
		!ftt.HasText("暂停") || !ftt.HasText("提交") || !ftt.HasText("msedge.exe") {
		t.Fatal("tray flyout missing expected controls, battery watts readout, or top process summary")
	}
	if dumpDir != "" {
		if img := ftt.Image(); img != nil {
			if f, err := os.Create(filepath.Join(dumpDir, "tray_flyout.png")); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
			}
		}

		// Render each open flyout dropdown to visually verify zero button occlusion
		s.flyoutPauseMenuOpen = true
		p1 := ui.NewTester(s.renderTrayFlyout, flyoutWidth, 500)
		if img := p1.Image(); img != nil {
			if f, err := os.Create(filepath.Join(dumpDir, "flyout_menu_pause.png")); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
			}
		}
		s.flyoutPauseMenuOpen = false

		s.flyoutPolicyMenuOpen = true
		p2 := ui.NewTester(s.renderTrayFlyout, flyoutWidth, 500)
		if img := p2.Image(); img != nil {
			if f, err := os.Create(filepath.Join(dumpDir, "flyout_menu_policy.png")); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
			}
		}
		s.flyoutPolicyMenuOpen = false

		s.flyoutCleanMenuOpen = true
		p3 := ui.NewTester(s.renderTrayFlyout, flyoutWidth, 500)
		if img := p3.Image(); img != nil {
			if f, err := os.Create(filepath.Join(dumpDir, "flyout_menu_clean.png")); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
			}
		}
		s.flyoutCleanMenuOpen = false
	}

	// Test all 6 tabs at both default (980x640) and minimum (860x580) sizes.
	for _, size := range [][2]int{{980, 640}, {860, 580}} {
		for _, tab := range []int{0, 1, 2, 3, 4, 5} {
			s.activeTab = tab
			tt := ui.NewTester(s.view, size[0], size[1])
			if !tt.HasText("Soide") || !tt.HasText(config.AppVersion) {
				t.Fatalf("tab=%d size=%v missing brand title or version %s", tab, size, config.AppVersion)
			}
			if dumpDir != "" && size[0] == 980 {
				if img := tt.Image(); img != nil {
					if f, err := os.Create(filepath.Join(dumpDir, tabNames[tab]+".png")); err == nil {
						_ = png.Encode(f, img)
						_ = f.Close()
					}
				}
			}
			if dumpDir != "" && size[0] == 860 && (tab == 0 || tab == 5) {
				if img := tt.Image(); img != nil {
					if f, err := os.Create(filepath.Join(dumpDir, tabNames[tab]+"_min_860.png")); err == nil {
						_ = png.Encode(f, img)
						_ = f.Close()
					}
				}
			}
			switch tab {
			case 0:
				if !tt.HasText("内存占用") || !tt.HasText("快捷策略") || !tt.HasText("后台节能") || !tt.HasText("已提交内存") || !tt.HasText("系统文件缓存") || !tt.HasText("待机缓存分布") || !tt.HasText("专项清理") {
					t.Fatalf("overview tab missing expected headings/menus at %v", size)
				}
			case 1:
				if !tt.HasText("chrome.exe") || !tt.HasText("已节能") || !tt.HasText("slack.exe") || !tt.HasText("黑名单") || !tt.HasText("全部状态") {
					t.Fatalf("process tab missing expected rows/dropdown at %v", size)
				}
			case 2:
				if !tt.HasText("obs64.exe") || !tt.HasText("powertoys.*.exe") || !tt.HasText("通配符") || !tt.HasText("命中 1") || !tt.HasText("选择运行进程") || !tt.HasText("预设中心") {
					t.Fatalf("rules whitelist tab missing expected rule list rows at %v", size)
				}
			case 3:
				if !tt.HasText("后台节能 6 个进程 (IDLE)") || !tt.HasText("黑名单强制节能 2 个进程") {
					t.Fatalf("log tab missing expected activity entries at %v", size)
				}
			case 4:
				if !tt.HasText("常规与托盘") || !tt.HasText("托盘读数刷新频率") || !tt.HasText("后台驻留系统通知") ||
					!tt.HasText("电源与节能") || !tt.HasText("强力省电") || !tt.HasText("后台定时巡检") ||
					!tt.HasText("自动清理") || !tt.HasText("每 45 分钟自动清理") ||
					!tt.HasText("修改的文件缓存") || !tt.HasText("系统工作集") || !tt.HasText("名单与数据") {
					t.Fatalf("settings tab missing expected sections/controls at %v", size)
				}
			case 5:
				if !tt.HasText("检查更新") || !tt.HasText("复制信息") || !tt.HasText("开源仓库与支持") ||
					!tt.HasText("去 GitHub 点亮 Star") || !tt.HasText("版本与架构") ||
					!tt.HasText("MPL-2.0") || !tt.HasText("打开目录") || !tt.HasText("查看日志") || !tt.HasText("开源致谢") {
					t.Fatalf("about tab missing expected sections at %v", size)
				}
			}
		}
	}

	// Test Overview without WSL2 and without lastReport (matching typical idle launch state)
	s.activeTab = 0
	s.wslAlive = false
	s.lastReport = nil
	idleTT := ui.NewTester(s.view, 980, 640)
	if !idleTT.HasText("运行中") || !idleTT.HasText("可快速回收缓存") {
		t.Fatal("overview idle status strip missing expected plain-language summary")
	}
	if dumpDir != "" {
		if img := idleTT.Image(); img != nil {
			if f, err := os.Create(filepath.Join(dumpDir, "overview_no_wsl.png")); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
			}
		}
	}

	// Test Overview Quick Policy Popover floating panel
	s.activeTab = 0
	s.quickPolicyOpen = true
	popTT := ui.NewTester(s.view, 980, 640)
	if !popTT.HasText("快捷运行策略") || !popTT.HasText("离电关闭 CPU 睿频") || !popTT.HasText("黑名单前台也保持节能") {
		t.Fatal("overview quick policy popover missing expected controls")
	}
	if dumpDir != "" {
		if img := popTT.Image(); img != nil {
			if f, err := os.Create(filepath.Join(dumpDir, "overview_popover.png")); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
			}
		}
	}
	s.quickPolicyOpen = false

	// Test Preset Center Modal Window (Whitelist / Blacklist / Memory Caps catalog)
	s.activeTab = 2
	s.ruleSubTab = 0
	s.presetModalMode = 0
	s.presetCatIndex = 0
	s.presetSelected = map[string]bool{"code.exe": true}
	s.presetModalOpen = true
	presetTT := ui.NewTester(s.view, 980, 640)
	if !presetTT.HasText("规则预设中心") || !presetTT.HasText("开发与编译构建") || !presetTT.HasText("Visual Studio Code") || !presetTT.HasText("仅显示本机正在运行") {
		t.Fatal("preset center modal missing expected categories or controls")
	}
	if dumpDir != "" {
		if img := presetTT.Image(); img != nil {
			if f, err := os.Create(filepath.Join(dumpDir, "preset_center_modal.png")); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
			}
		}
	}
	s.presetModalOpen = false

	// Test all 4 Rules sub-tabs + Memory Cap Process Picker Modal
	s.activeTab = 2
	for _, sub := range []int{1, 2, 3} {
		s.ruleSubTab = sub
		tt := ui.NewTester(s.view, 980, 640)
		switch sub {
		case 1:
			if !tt.HasText("*updater*.exe") || !tt.HasText("黑名单进程在前台时也保持强制节能") {
				t.Fatal("rules blacklist sub-tab missing expected content")
			}
		case 2:
			if !tt.HasText("chrome.exe") || !tt.HasText("≤ 2048 MB") || !tt.HasText("物理控载") || !tt.HasText("同名多进程合计限额") || !tt.HasText("选择运行进程") {
				t.Fatal("rules memory caps sub-tab missing expected content")
			}
			if dumpDir != "" {
				if img := tt.Image(); img != nil {
					if f, err := os.Create(filepath.Join(dumpDir, "rules_caps.png")); err == nil {
						_ = png.Encode(f, img)
						_ = f.Close()
					}
				}
			}
			// Open Memory Cap Running Process Picker Modal
			s.capPickerModal = true
			capModalTT := ui.NewTester(s.view, 980, 640)
			if !capModalTT.HasText("选择运行中进程设置内存限额") || !capModalTT.HasText("Code.exe") || !capModalTT.HasText("推荐 640M") {
				t.Fatal("memory cap process picker modal missing expected running process or recommended cap")
			}
			if dumpDir != "" {
				if img := capModalTT.Image(); img != nil {
					if f, err := os.Create(filepath.Join(dumpDir, "rules_cap_modal.png")); err == nil {
						_ = png.Encode(f, img)
						_ = f.Close()
					}
				}
			}
			s.capPickerModal = false
		case 3:
			if !tt.HasText("dwm.exe") || !tt.HasText("锁定") {
				t.Fatal("rules core whitelist sub-tab missing expected content")
			}
		}
	}

	if dumpDir != "" {
		s.activeTab = 4
		full := ui.NewTester(s.view, 980, 2100)
		if img := full.Image(); img != nil {
			if f, err := os.Create(filepath.Join(dumpDir, "settings_full.png")); err == nil {
				_ = png.Encode(f, img)
				_ = f.Close()
			}
		}
	}
}

func TestTrayActionMappingAndIntervalHelpers(t *testing.T) {
	for _, opt := range trayActionOptions {
		lbl := trayActionToLabel(opt.ID)
		if lbl != opt.Label {
			t.Fatalf("trayActionToLabel(%q) = %q, want %q", opt.ID, lbl, opt.Label)
		}
		if back := labelToTrayAction(lbl); back != opt.ID {
			t.Fatalf("labelToTrayAction(%q) = %q, want %q", lbl, back, opt.ID)
		}
	}
	if mins, ok := parseCustomIntervalMinutes(" 45 "); !ok || mins != 45 {
		t.Fatalf("parseCustomIntervalMinutes(45) = (%d, %v), want (45, true)", mins, ok)
	}
	if _, ok := parseCustomIntervalMinutes("0"); ok {
		t.Fatal("parseCustomIntervalMinutes(0) unexpectedly succeeded")
	}
	if _, ok := parseCustomIntervalMinutes("1441"); ok {
		t.Fatal("parseCustomIntervalMinutes(1441) unexpectedly succeeded")
	}
	if got := formatIntervalDesc(90); got != "每 1 小时 30 分钟自动清理" {
		t.Fatalf("formatIntervalDesc(90) = %q", got)
	}
}

var testShellUIMu sync.Map // *Shell -> *sync.Mutex

func shellUIMutex(s *Shell) *sync.Mutex {
	v, _ := testShellUIMu.LoadOrStore(s, &sync.Mutex{})
	return v.(*sync.Mutex)
}

func newTestViewTester(s *Shell, w, h int) *ui.Tester {
	mu := shellUIMutex(s)
	return ui.NewTester(func(c *ui.Context) {
		mu.Lock()
		defer mu.Unlock()
		s.view(c)
	}, w, h)
}

func newTestFlyoutTester(s *Shell, w, h int) *ui.Tester {
	mu := shellUIMutex(s)
	return ui.NewTester(func(c *ui.Context) {
		mu.Lock()
		defer mu.Unlock()
		s.renderTrayFlyout(c)
	}, w, h)
}

func newTestShell(t *testing.T, cfg config.Config) *Shell {
	t.Helper()
	cfg.Normalize()
	snap := engine.NewSnapshotter()
	led := engine.NewLedger()
	reap := engine.NewReaper(snap, led)
	ext := engine.NewExtGuard(cfg.ProcessMemoryCapsMB)
	gov := engine.NewGovernor(snap, led, reap, ext, cfg, nil)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	s := NewShell(gov, snap, led, reap, ext, cfg, cfgPath, true, "", nil)
	s.lastUIRefresh = time.Now()
	mu := shellUIMutex(s)
	s.uiRunner = func(fn func()) {
		mu.Lock()
		defer mu.Unlock()
		if s.explicitQuit.Load() {
			return
		}
		fn()
	}
	t.Cleanup(func() {
		s.explicitQuit.Store(true)
		testShellUIMu.Delete(s)
	})
	s.isAutostartReg = func() bool { return false }
	s.setAutostartTask = func(bool, string) error { return nil }
	s.trimProcessWSHook = func(engine.ProcKey) error { return nil }
	s.hotkeyRegister = func(string, func()) error { return nil }
	s.hotkeyUnregister = func(string) {}
	s.trayDestroyHook = func(*mygo.Tray) {}
	s.relaunchElevatedHook = func(string, string) error { return nil }
	s.notifyDesktopHook = func(string, string, bool) {}
	return s
}

// Covers #10.1: process context menu latches target ProcKey and uses key-scoped menu IDs across reorders.
func TestProcessContextMenuLatchesProcKeyAcrossReorder(t *testing.T) {
	cfg := config.Default()
	s := newTestShell(t, cfg)
	s.setActiveTab(1)

	chromeKey := engine.ProcKey{PID: 1001, CreateTime: 111}
	codeKey := engine.ProcKey{PID: 2002, CreateTime: 222}
	chromeRow := procRowView{
		Key:        chromeKey,
		Name:       "chrome.exe",
		LowerName:  "chrome.exe",
		PIDStr:     "1001",
		PrivWSMB:   600,
		PrivWSStr:  "600.0 MB",
		CommitMB:   900,
		CommitStr:  "900 MB",
		CPUPct:     1.2,
		CPUStr:     "1.2%",
		StatusText: "正常",
	}
	codeRow := procRowView{
		Key:        codeKey,
		Name:       "code.exe",
		LowerName:  "code.exe",
		PIDStr:     "2002",
		PrivWSMB:   400,
		PrivWSStr:  "400.0 MB",
		CommitMB:   700,
		CommitStr:  "700 MB",
		CPUPct:     0.5,
		CPUStr:     "0.5%",
		StatusText: "正常",
	}
	s.allProcs = []procRowView{chromeRow, codeRow}
	s.filteredProcs = []procRowView{chromeRow, codeRow}

	trimmedCh := make(chan engine.ProcKey, 2)
	s.trimProcessWSHook = func(key engine.ProcKey) error {
		trimmedCh <- key
		return nil
	}

	// Different rows must yield distinct menu IDs even for the same action.
	if procMenuItemID(chromeKey, "strip") == procMenuItemID(codeKey, "strip") {
		t.Fatal("procMenuItemID collided for distinct ProcKeys")
	}

	tt := newTestViewTester(s, 980, 640)
	if err := tt.RightClick("chrome.exe"); err != nil {
		t.Fatalf("RightClick(chrome.exe) failed: %v", err)
	}
	if len(tt.Menu()) == 0 {
		t.Fatal("expected context menu for chrome.exe")
	}

	// Simulate background sort/refresh swapping row 0 to code.exe and row 1 to chrome.exe before user picks item.
	s.allProcs = []procRowView{codeRow, chromeRow}
	s.filteredProcs = []procRowView{codeRow, chromeRow}

	if err := tt.ChooseMenuItem("释放内存 (chrome.exe)"); err != nil {
		t.Fatalf("ChooseMenuItem failed: %v", err)
	}
	select {
	case got := <-trimmedCh:
		if got != chromeKey {
			t.Fatalf("trimmed key = %+v, want latched chromeKey %+v", got, chromeKey)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for latched process trim")
	}

	// Even if chrome.exe leaves filteredProcs between queueMenuAction and executeRowAction,
	// row index 0 (now code.exe) must NOT be targeted.
	s.filteredProcs = []procRowView{codeRow}
	s.allProcs = []procRowView{codeRow}
	s.executeRowAction(pendingRowAction{
		kind: rowActionStripWS,
		key:  chromeKey,
		row:  chromeRow,
	})
	select {
	case got := <-trimmedCh:
		if got != chromeKey {
			t.Fatalf("executeRowAction trimmed %+v instead of latched %+v", got, chromeKey)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for executeRowAction trim")
	}
}

// Covers #10.2: register new hotkey before unregistering old, and only mark dirty on success.
func TestGlobalHotkeyAtomicRebindAndSettingsDirtyGuard(t *testing.T) {
	cfg := config.Default()
	cfg.GlobalHotkey = "Ctrl+Alt+M"
	s := newTestShell(t, cfg)
	if err := cfg.Save(s.cfgPath); err != nil {
		t.Fatalf("initial Save failed: %v", err)
	}

	var ops []string
	failOn := map[string]bool{"Ctrl+Shift+X": true}
	s.hotkeyRegister = func(acc string, fn func()) error {
		ops = append(ops, "reg:"+acc)
		if failOn[acc] {
			return errors.New("hotkey already in use")
		}
		return nil
	}
	s.hotkeyUnregister = func(acc string) {
		ops = append(ops, "unreg:"+acc)
	}

	if !s.rebindGlobalHotkey("Ctrl+Alt+M") {
		t.Fatal("initial rebindGlobalHotkey failed")
	}
	ops = nil

	// Failed registration must leave previous hotkey registered and active.
	if s.rebindGlobalHotkey("Ctrl+Shift+X") {
		t.Fatal("expected rebindGlobalHotkey(Ctrl+Shift+X) to fail")
	}
	if s.activeHotkey != "Ctrl+Alt+M" {
		t.Fatalf("activeHotkey = %q after failure, want Ctrl+Alt+M", s.activeHotkey)
	}
	if s.hotkeyErr == "" {
		t.Fatal("expected hotkeyErr to be set on failure")
	}
	if !reflect.DeepEqual(ops, []string{"reg:Ctrl+Shift+X"}) {
		t.Fatalf("unexpected hotkey ops on failure: %v", ops)
	}

	// Successful rebind must register new before unregistering old.
	ops = nil
	if !s.rebindGlobalHotkey("Ctrl+Alt+N") {
		t.Fatal("expected rebindGlobalHotkey(Ctrl+Alt+N) to succeed")
	}
	if s.activeHotkey != "Ctrl+Alt+N" || s.hotkeyErr != "" {
		t.Fatalf("unexpected state after rebind success: active=%q err=%q", s.activeHotkey, s.hotkeyErr)
	}
	if !reflect.DeepEqual(ops, []string{"reg:Ctrl+Alt+N", "unreg:Ctrl+Alt+M"}) {
		t.Fatalf("ops order = %v, want [reg:Ctrl+Alt+N unreg:Ctrl+Alt+M]", ops)
	}

	// renderSettingsTab must not overwrite s.cfg.GlobalHotkey or mark dirty when registration fails.
	ops = nil
	s.activeHotkey = "Ctrl+Alt+M"
	s.cfg.GlobalHotkey = "Ctrl+Alt+M"
	_ = s.cfg.Save(s.cfgPath)
	failOn["Ctrl+Shift+X"] = true
	s.setActiveTab(4)
	s.hotkeyEdit = "Ctrl+Shift+X"

	tt := newTestViewTester(s, 980, 640)
	if err := tt.Click("应用"); err != nil {
		t.Fatalf("Click(应用) failed: %v", err)
	}
	if s.cfg.GlobalHotkey != "Ctrl+Alt+M" {
		t.Fatalf("s.cfg.GlobalHotkey mutated on failed registration: %q", s.cfg.GlobalHotkey)
	}
	if s.hotkeyErr == "" {
		t.Fatal("expected s.hotkeyErr after failed Apply in settings")
	}
	loaded := config.Load(s.cfgPath)
	if loaded.GlobalHotkey != "Ctrl+Alt+M" {
		t.Fatalf("saved config GlobalHotkey = %q, want unchanged Ctrl+Alt+M", loaded.GlobalHotkey)
	}

	// Clearing hotkey input and clicking Apply unregisters the active hotkey and persists empty string.
	ops = nil
	s.hotkeyEdit = "   "
	tt.Frame()
	if err := tt.Click("应用"); err != nil {
		t.Fatalf("Click(应用) for clearing hotkey failed: %v", err)
	}
	if s.activeHotkey != "" || s.cfg.GlobalHotkey != "" || s.hotkeyErr != "" {
		t.Fatalf("clearing hotkey left stale state: active=%q cfg=%q err=%q", s.activeHotkey, s.cfg.GlobalHotkey, s.hotkeyErr)
	}
	if !reflect.DeepEqual(ops, []string{"unreg:Ctrl+Alt+M"}) {
		t.Fatalf("ops on clear = %v, want [unreg:Ctrl+Alt+M]", ops)
	}
	if loadedCleared := config.Load(s.cfgPath); loadedCleared.GlobalHotkey != "" {
		t.Fatalf("reloaded GlobalHotkey after clear = %q, want empty", loadedCleared.GlobalHotkey)
	}
}

// Covers #10.3: OnQuit cleanup destroys and nils s.tray exactly once.
func TestCleanupOnQuitDestroysAndNilsTray(t *testing.T) {
	s := newTestShell(t, config.Default())
	dummyTray := &mygo.Tray{}
	s.tray = dummyTray
	s.activeHotkey = "Ctrl+Alt+M"

	var destroyed []*mygo.Tray
	var unregistered []string
	uninstallCalls := 0
	s.trayDestroyHook = func(tr *mygo.Tray) {
		destroyed = append(destroyed, tr)
	}
	s.hotkeyUnregister = func(acc string) {
		unregistered = append(unregistered, acc)
	}
	s.uninstallTrayHook = func() {
		uninstallCalls++
	}

	s.cleanupOnQuit()
	if s.tray != nil {
		t.Fatal("s.tray was not nilled by cleanupOnQuit")
	}
	if len(destroyed) != 1 || destroyed[0] != dummyTray {
		t.Fatalf("destroyed trays = %v, want [%p]", destroyed, dummyTray)
	}
	if len(unregistered) != 1 || unregistered[0] != "Ctrl+Alt+M" || s.activeHotkey != "" {
		t.Fatalf("hotkey cleanup mismatch: unreg=%v active=%q", unregistered, s.activeHotkey)
	}
	if uninstallCalls != 1 || !s.explicitQuit.Load() {
		t.Fatalf("unexpected uninstallCalls=%d explicitQuit=%v", uninstallCalls, s.explicitQuit.Load())
	}

	// Second call is safe and does not double-destroy.
	s.cleanupOnQuit()
	if len(destroyed) != 1 {
		t.Fatalf("cleanupOnQuit destroyed tray twice: %d", len(destroyed))
	}
}

// Covers #10.4: rowActionLiftCap deletes matching wildcard cap keys from ProcessMemoryCapsMB.
func TestRowActionLiftCapWildcardRules(t *testing.T) {
	cfg := config.Default()
	cfg.ProcessMemoryCapsMB = map[string]int{
		"msedge*":      1024,
		"*helper*.exe": 512,
		"other.exe":    256,
	}
	s := newTestShell(t, cfg)
	key := engine.ProcKey{PID: 3001, CreateTime: 55}
	s.executeRowAction(pendingRowAction{
		kind: rowActionLiftCap,
		key:  key,
		row: procRowView{
			Key:       key,
			Name:      "msedge_helper.exe",
			LowerName: "msedge_helper.exe",
			CapMB:     512,
		},
	})

	if _, exists := s.cfg.ProcessMemoryCapsMB["msedge*"]; exists {
		t.Fatal("wildcard rule msedge* was not deleted")
	}
	if _, exists := s.cfg.ProcessMemoryCapsMB["*helper*.exe"]; exists {
		t.Fatal("wildcard rule *helper*.exe was not deleted")
	}
	if s.cfg.ProcessMemoryCapsMB["other.exe"] != 256 {
		t.Fatalf("unrelated rule other.exe affected: %v", s.cfg.ProcessMemoryCapsMB)
	}

	// Single wildcard match produces descriptive rule toast and persists.
	cfg2 := config.Default()
	cfg2.ProcessMemoryCapsMB = map[string]int{"*chrome*": 1536}
	s2 := newTestShell(t, cfg2)
	key2 := engine.ProcKey{PID: 3002, CreateTime: 66}
	s2.executeRowAction(pendingRowAction{
		kind: rowActionLiftCap,
		key:  key2,
		row: procRowView{
			Key:       key2,
			Name:      "google_chrome.exe",
			LowerName: "google_chrome.exe",
			CapMB:     1536,
		},
	})
	if len(s2.cfg.ProcessMemoryCapsMB) != 0 {
		t.Fatalf("expected *chrome* rule deleted, remaining: %v", s2.cfg.ProcessMemoryCapsMB)
	}
	if !strings.Contains(s2.pendingToast, "*chrome*") {
		t.Fatalf("expected wildcard pattern in toast, got %q", s2.pendingToast)
	}
}

// Covers #10.5: applyProcessSnapshot computes HardCommit capPct and NearCap against ruleCapMB.
func TestApplyProcessSnapshotHardCommitUsesRuleCapMB(t *testing.T) {
	cfg := config.Default()
	cfg.MemoryCapMode = config.MemoryCapModeHardCommit
	s := newTestShell(t, cfg)

	k1 := engine.ProcKey{PID: 4001, CreateTime: 10}
	k2 := engine.ProcKey{PID: 4002, CreateTime: 20}
	s.activeRuleCapMBHook = func(key engine.ProcKey) (int, int) {
		switch key {
		case k1:
			// Simulate large WS cap vs smaller hard-commit rule cap (500 MB)
			return 2048, 500
		case k2:
			return 500, 0
		default:
			return 0, 0
		}
	}

	snap := &engine.SystemSnapshot{
		Procs: map[uint32]*engine.ProcEntry{
			k1.PID: {
				Key:            k1,
				Name:           "node.exe",
				LowerName:      "node.exe",
				PrivateWSBytes: 100 << 20,
				CommitBytes:    460 << 20, // 460 / 500 = 92% >= 85% NearCap
			},
			k2.PID: {
				Key:            k2,
				Name:           "python.exe",
				LowerName:      "python.exe",
				PrivateWSBytes: 90 << 20,
				CommitBytes:    200 << 20, // 200 / 500 = 40%
			},
		},
	}
	s.applyProcessSnapshot(snap)
	if len(s.allProcs) != 2 {
		t.Fatalf("allProcs len = %d, want 2", len(s.allProcs))
	}

	byKey := map[engine.ProcKey]procRowView{}
	for _, r := range s.allProcs {
		byKey[r.Key] = r
	}
	if r1 := byKey[k1]; r1.CapMB != 500 || r1.CapPct != 92 || !r1.NearCap {
		t.Fatalf("k1 HardCommit row mismatch: CapMB=%d CapPct=%d NearCap=%v (want 500, 92, true)", r1.CapMB, r1.CapPct, r1.NearCap)
	}
	if r2 := byKey[k2]; r2.CapMB != 500 || r2.CapPct != 40 || r2.NearCap {
		t.Fatalf("k2 fallback row mismatch: CapMB=%d CapPct=%d NearCap=%v (want 500, 40, false)", r2.CapMB, r2.CapPct, r2.NearCap)
	}
}

// Covers #10.6: autostart, process WS trim, and telemetry run off UI thread and marshal back;
// flyout surfaces trim errors cleanly.
func TestAsyncOffUIThreadAutostartTrimAndFlyoutErrors(t *testing.T) {
	oldDataDir := resolveDataDir
	oldLogPath := resolveLogPath
	tmpDir := t.TempDir()
	resolveDataDir = func() string { return tmpDir }
	resolveLogPath = func() string { return filepath.Join(tmpDir, "soide.log") }
	t.Cleanup(func() {
		resolveDataDir = oldDataDir
		resolveLogPath = oldLogPath
	})

	s := newTestShell(t, config.Default())

	// Async autostart runs Task Scheduler RPC off caller goroutine and marshals via uiRunner.
	var marshalCount atomic.Int32
	doneCh := make(chan struct{})
	s.uiRunner = func(fn func()) {
		marshalCount.Add(1)
		fn()
		select {
		case <-doneCh:
		default:
			close(doneCh)
		}
	}
	var setCalled atomic.Bool
	s.setAutostartTask = func(enable bool, exePath string) error {
		setCalled.Store(true)
		return errors.New("rpc unavailable")
	}
	s.autostartEnabled = false
	s.setAutostartAsync(true)
	<-doneCh
	if !setCalled.Load() || marshalCount.Load() == 0 {
		t.Fatal("setAutostartAsync did not invoke background hook + uiRunner marshal")
	}
	if s.autostartErr == "" || s.autostartEnabled {
		t.Fatalf("expected autostart rollback + err, got enabled=%v err=%q", s.autostartEnabled, s.autostartErr)
	}

	// Async flyout WS trim runs off caller goroutine and surfaces errors inside flyout view.
	flyDone := make(chan struct{})
	s.uiRunner = func(fn func()) {
		marshalCount.Add(1)
		fn()
		select {
		case <-flyDone:
		default:
			close(flyDone)
		}
	}
	s.trimProcessWSHook = func(key engine.ProcKey) error {
		return errors.New("access denied")
	}
	s.stripProcessWSAsync(engine.ProcKey{PID: 88, CreateTime: 1}, "chrome.exe", true)
	<-flyDone
	if !strings.Contains(s.flyoutErrMsg, "chrome.exe") {
		t.Fatalf("expected flyoutErrMsg to surface trim error, got %q", s.flyoutErrMsg)
	}

	// Flyout renders the error banner visibly.
	flyTT := newTestFlyoutTester(s, flyoutWidth, 520)
	if !flyTT.HasText(s.flyoutErrMsg) {
		t.Fatalf("tray flyout did not render trim error %q", s.flyoutErrMsg)
	}

	// Subsequent trim success clears flyoutErrMsg.
	flyDone2 := make(chan struct{})
	s.uiRunner = func(fn func()) {
		fn()
		select {
		case <-flyDone2:
		default:
			close(flyDone2)
		}
	}
	s.trimProcessWSHook = func(key engine.ProcKey) error { return nil }
	s.stripProcessWSAsync(engine.ProcKey{PID: 88, CreateTime: 1}, "chrome.exe", true)
	<-flyDone2
	if s.flyoutErrMsg != "" {
		t.Fatalf("expected flyoutErrMsg cleared after success, got %q", s.flyoutErrMsg)
	}

	// Telemetry refresh runs off UI thread and marshals safely via uiRunner when App isn't running.
	telDone := make(chan struct{})
	s.uiRunner = func(fn func()) {
		fn()
		select {
		case <-telDone:
		default:
			close(telDone)
		}
	}
	s.refreshTelemetryAsync(false, false)
	select {
	case <-telDone:
	case <-time.After(3 * time.Second):
		t.Fatal("refreshTelemetryAsync timed out waiting for uiRunner marshal")
	}
}

// Covers #10.7: Shell caches logPath and cfgDir once at construction instead of per frame.
func TestAboutAndSettingsUseCachedLogAndConfigPaths(t *testing.T) {
	oldDataDir := resolveDataDir
	oldLogPath := resolveLogPath
	tmpDir := t.TempDir()
	wantDir := filepath.Join(tmpDir, "data")
	wantLog := filepath.Join(wantDir, "cached.log")
	var dataCalls, logCalls atomic.Int32
	resolveDataDir = func() string {
		dataCalls.Add(1)
		return wantDir
	}
	resolveLogPath = func() string {
		logCalls.Add(1)
		return wantLog
	}
	t.Cleanup(func() {
		resolveDataDir = oldDataDir
		resolveLogPath = oldLogPath
	})

	s := newTestShell(t, config.Default())
	if dataCalls.Load() != 0 || logCalls.Load() != 1 {
		t.Fatalf("expected resolver calls == (0,1) for explicit cfgPath, got (%d,%d)", dataCalls.Load(), logCalls.Load())
	}
	if s.cfgDir != filepath.Dir(s.cfgPath) || s.logPath != wantLog {
		t.Fatalf("cached paths mismatch: cfgDir=%q logPath=%q", s.cfgDir, s.logPath)
	}

	s.setActiveTab(5) // 关于
	tt := newTestViewTester(s, 980, 640)
	tt.Frame()
	if !tt.HasText(wantLog) {
		t.Fatalf("about tab did not show cached logPath %q", wantLog)
	}
	s.setActiveTab(4) // 设置
	tt.Frame()
	tt.Frame()

	if dataCalls.Load() != 0 || logCalls.Load() != 1 {
		t.Fatalf("path resolvers called inside render frames: data=%d log=%d", dataCalls.Load(), logCalls.Load())
	}

	// Empty cfgPath resolves DataDir once at construction and caches it across renders too.
	cfgFallback := config.Default()
	cfgFallback.Normalize()
	snap2 := engine.NewSnapshotter()
	led2 := engine.NewLedger()
	reap2 := engine.NewReaper(snap2, led2)
	ext2 := engine.NewExtGuard(cfgFallback.ProcessMemoryCapsMB)
	gov2 := engine.NewGovernor(snap2, led2, reap2, ext2, cfgFallback, nil)
	s2 := NewShell(gov2, snap2, led2, reap2, ext2, cfgFallback, "", true, "", nil)
	s2.lastUIRefresh = time.Now()
	if dataCalls.Load() != 1 || logCalls.Load() != 1 {
		t.Fatalf("expected resolver calls == (1,1) after empty cfgPath NewShell, got (%d,%d)", dataCalls.Load(), logCalls.Load())
	}
	if s2.cfgDir != wantDir || s2.logPath != filepath.Join(wantDir, "soide.log") {
		t.Fatalf("fallback cached paths mismatch: cfgDir=%q logPath=%q", s2.cfgDir, s2.logPath)
	}
	s2.setActiveTab(5)
	tt2 := ui.NewTester(s2.view, 980, 640)
	tt2.Frame()
	tt2.Frame()
	if dataCalls.Load() != 1 || logCalls.Load() != 1 {
		t.Fatalf("fallback path resolvers called inside render frames: data=%d log=%d", dataCalls.Load(), logCalls.Load())
	}
}

// Covers #10.8: clearing inputs on subtab switch, resetting edit state on modals, and safe in-place edits.
func TestRulesViewSubTabClearModalResetAndInPlaceEdit(t *testing.T) {
	cfg := config.Default()
	cfg.WhitelistRules = []config.ProcessRule{
		{Pattern: "a.exe", Enabled: false, Note: "n1"},
		{Pattern: "b.exe", Enabled: true, Note: "n2"},
		{Pattern: "c.exe", Enabled: false, Note: "n3"},
	}
	cfg.BlacklistRules = []config.ProcessRule{
		{Pattern: "x.exe", Enabled: true, Note: "blk"},
	}
	s := newTestShell(t, cfg)

	// In-place collision keeps ruleEditIndex and rejects change without dropping rule.
	ok, msg := s.saveEditedRule(false, 0, "b.exe", "dup")
	if ok || !strings.Contains(msg, "已存在") {
		t.Fatalf("expected duplicate rejection, got ok=%v msg=%q", ok, msg)
	}
	if len(s.cfg.WhitelistRules) != 3 || s.cfg.WhitelistRules[0].Pattern != "a.exe" {
		t.Fatalf("whitelist mutated after rejected collision edit: %+v", s.cfg.WhitelistRules)
	}

	// Multi-line in-place edit preserves position and Enabled flag, and clears conflicting opposite rules.
	s.ruleEditIndex = 1
	s.rulePatternInput = "x.exe\ny.exe"
	s.ruleNoteInput = "updated"
	ok, _ = s.saveEditedRule(false, 1, s.rulePatternInput, s.ruleNoteInput)
	if !ok {
		t.Fatal("expected multi-line saveEditedRule to succeed")
	}
	gotPats := []string{
		s.cfg.WhitelistRules[0].Pattern,
		s.cfg.WhitelistRules[1].Pattern,
		s.cfg.WhitelistRules[2].Pattern,
		s.cfg.WhitelistRules[3].Pattern,
	}
	if !reflect.DeepEqual(gotPats, []string{"a.exe", "x.exe", "y.exe", "c.exe"}) {
		t.Fatalf("in-place rule order = %v, want [a.exe x.exe y.exe c.exe]", gotPats)
	}
	if !s.cfg.WhitelistRules[1].Enabled || !s.cfg.WhitelistRules[2].Enabled || s.cfg.WhitelistRules[0].Enabled || s.cfg.WhitelistRules[3].Enabled {
		t.Fatalf("Enabled flags not preserved cleanly: %+v", s.cfg.WhitelistRules)
	}
	if len(s.cfg.BlacklistRules) != 0 {
		t.Fatalf("conflicting blacklist rule x.exe not cleared: %+v", s.cfg.BlacklistRules)
	}
	if s.ruleEditIndex != -1 || s.rulePatternInput != "" || s.ruleNoteInput != "" {
		t.Fatalf("edit state not cleared after save: idx=%d pat=%q note=%q", s.ruleEditIndex, s.rulePatternInput, s.ruleNoteInput)
	}

	// Preset modal import resets ruleEditIndex and input buffers.
	s.setActiveTab(2)
	s.ruleSubTab = 0
	s.ruleEditIndex = 0
	s.rulePatternInput = "stale.exe"
	s.ruleNoteInput = "stale"
	s.presetModalMode = 0
	s.presetCatIndex = 0
	s.presetSelected = map[string]bool{"code.exe": true}
	s.presetModalOpen = true
	tt := newTestViewTester(s, 980, 640)
	if err := tt.Click("导入所选 (1)"); err != nil {
		t.Fatalf("Click(导入所选 (1)) failed: %v", err)
	}
	if s.ruleEditIndex != -1 || s.rulePatternInput != "" || s.ruleNoteInput != "" {
		t.Fatalf("preset modal mutation did not reset edit state: idx=%d pat=%q note=%q", s.ruleEditIndex, s.rulePatternInput, s.ruleNoteInput)
	}
	if err := tt.Click("关闭"); err != nil {
		t.Fatalf("Click(关闭) preset modal failed: %v", err)
	}

	// Switching ruleSubTab clears rulePatternInput, ruleNoteInput, and ruleEditIndex.
	s.ruleEditIndex = 0
	s.rulePatternInput = "unsaved.exe"
	s.ruleNoteInput = "draft"
	tt.Frame()
	if err := tt.Click("黑名单 (0)"); err != nil {
		t.Fatalf("Click(黑名单 (0)) failed: %v", err)
	}
	if s.ruleSubTab != 1 {
		t.Fatalf("ruleSubTab = %d, want 1", s.ruleSubTab)
	}
	if s.ruleEditIndex != -1 || s.rulePatternInput != "" || s.ruleNoteInput != "" {
		t.Fatalf("subtab switch did not clear rule inputs: idx=%d pat=%q note=%q", s.ruleEditIndex, s.rulePatternInput, s.ruleNoteInput)
	}
}

// Covers #10.9: customCapEdit clears on process selection change and on main window close.
func TestCustomCapEditClearedOnSelectionChangeAndWindowClose(t *testing.T) {
	s := newTestShell(t, config.Default())
	s.setActiveTab(1)

	k1 := engine.ProcKey{PID: 101, CreateTime: 1}
	k2 := engine.ProcKey{PID: 202, CreateTime: 2}
	s.allProcs = []procRowView{
		{Key: k1, Name: "alpha.exe", LowerName: "alpha.exe", PIDStr: "101", PrivWSStr: "300.0 MB", CommitStr: "500 MB", CPUStr: "0.2%", StatusText: "正常"},
		{Key: k2, Name: "beta.exe", LowerName: "beta.exe", PIDStr: "202", PrivWSStr: "200.0 MB", CommitStr: "400 MB", CPUStr: "0.1%", StatusText: "正常"},
	}
	s.filteredProcs = s.allProcs
	s.selectedProc = 0
	s.selectedKey = k1
	s.customCapEdit = "512"

	tt := newTestViewTester(s, 980, 640)
	if err := tt.Click("beta.exe"); err != nil {
		t.Fatalf("Click(beta.exe) failed: %v", err)
	}
	if s.selectedKey != k2 {
		t.Fatalf("selectedKey = %+v, want %+v", s.selectedKey, k2)
	}
	if s.customCapEdit != "" {
		t.Fatalf("customCapEdit = %q after selection change, want empty", s.customCapEdit)
	}

	s.customCapEdit = "1024"
	s.handleMainWindowClosed()
	if s.customCapEdit != "" || s.selectedProc != -1 || s.selectedKey != (engine.ProcKey{}) {
		t.Fatalf("handleMainWindowClosed did not reset selection/edit state: cap=%q sel=%d key=%+v", s.customCapEdit, s.selectedProc, s.selectedKey)
	}
}

// Covers #10.10: saveConfigOrToast calls notifyUser when window is closed,
// and RelaunchAsAdmin calls invalidateWindow when queuing pendingToast.
func TestSaveConfigErrorNotifiesWhenWindowClosedAndRelaunchInvalidates(t *testing.T) {
	s := newTestShell(t, config.Default())
	// Point cfgPath to an existing directory so os.WriteFile deterministically fails.
	s.cfgPath = t.TempDir()

	var mu sync.Mutex
	var notes []string
	s.notifyDesktopHook = func(title, body string, isAuto bool) {
		mu.Lock()
		notes = append(notes, title+": "+body)
		mu.Unlock()
	}

	if s.hasOpenWindow() {
		t.Fatal("expected test shell to start with no open window")
	}
	if s.saveConfigOrToast() {
		t.Fatal("expected saveConfigOrToast to fail for directory cfgPath")
	}
	if s.pendingToast != "" {
		t.Fatalf("pendingToast queued while main window closed: %q", s.pendingToast)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "配置保存失败") {
		t.Fatalf("expected desktop notification on closed-window save failure, got %v", notes)
	}

	var invCalls atomic.Int32
	s.invalidateWinHook = func() {
		invCalls.Add(1)
	}
	s.exePath = `C:\soide.exe`
	s.relaunchElevatedHook = func(exePath, args string) error {
		return errors.New("uac cancelled")
	}
	s.RelaunchAsAdmin()
	if !strings.Contains(s.pendingToast, "提权启动") {
		t.Fatalf("expected RelaunchAsAdmin failure toast, got %q", s.pendingToast)
	}
	if invCalls.Load() != 1 {
		t.Fatalf("invalidateWindow calls = %d, want 1", invCalls.Load())
	}

	s.pendingToast = ""
	s.exePath = ""
	s.RelaunchAsAdmin()
	if !strings.Contains(s.pendingToast, "无法定位当前程序路径") || invCalls.Load() != 2 {
		t.Fatalf("empty exePath branch failed: toast=%q invCalls=%d", s.pendingToast, invCalls.Load())
	}
}

func TestTriggerWSLReliefAsyncNoRaceAndAutostartBusyReset(t *testing.T) {
	cfg := config.Default()
	cfg.WSLThresholdMB = 2048
	s := newTestShell(t, cfg)

	// 1. TriggerWSLReliefAsync passes snapshotted threshold off UI thread without racy uiRunner capture.
	var hookedThresh float64
	var hookedCalls atomic.Int32
	notifyCh := make(chan string, 1)
	s.uiRunner = func(fn func()) {
		go fn()
	}
	s.wslReliefHook = func(onBattery bool, thresholdMB float64) (float64, bool, error) {
		hookedCalls.Add(1)
		hookedThresh = thresholdMB
		return 256, true, nil
	}
	s.notifyDesktopHook = func(title, body string, isAuto bool) {
		notifyCh <- title + ": " + body
	}

	s.TriggerWSLReliefAsync()
	// Mutating s.cfg.WSLThresholdMB right after calling TriggerWSLReliefAsync must not affect in-flight value.
	s.cfg.WSLThresholdMB = 4096

	select {
	case note := <-notifyCh:
		if !strings.Contains(note, "256 MB") {
			t.Fatalf("unexpected WSL relief notification: %q", note)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for TriggerWSLReliefAsync completion notification")
	}
	if hookedCalls.Load() != 1 || hookedThresh != 2048 {
		t.Fatalf("wslReliefHook calls=%d thresh=%.0f, want 1 and 2048", hookedCalls.Load(), hookedThresh)
	}
	deadline := time.Now().Add(2 * time.Second)
	for s.wslBusy.Load() {
		if time.Now().After(deadline) {
			t.Fatal("wslBusy remained true after TriggerWSLReliefAsync completed")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 2. Dropping runOnUI callback during shutdown must still reset autostartBusy.
	s.uiRunner = func(func()) {}
	taskDone := make(chan struct{})
	s.setAutostartTask = func(enable bool, exePath string) error {
		close(taskDone)
		return nil
	}
	s.setAutostartAsync(true)
	select {
	case <-taskDone:
	case <-time.After(2 * time.Second):
		t.Fatal("setAutostartAsync did not invoke setAutostartTask")
	}
	deadline = time.Now().Add(2 * time.Second)
	for s.autostartBusy.Load() {
		if time.Now().After(deadline) {
			t.Fatal("autostartBusy stayed stuck true when uiRunner dropped callback")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAboutRepoStarAndUpdateCheckFlow(t *testing.T) {
	s := newTestShell(t, config.Default())
	s.setActiveTab(5) // 关于

	var opened []string
	s.openURLHook = func(rawURL string) error {
		opened = append(opened, rawURL)
		return nil
	}
	doneCh := make(chan struct{}, 2)
	s.uiRunner = func(fn func()) {
		mu := shellUIMutex(s)
		mu.Lock()
		defer mu.Unlock()
		fn()
		doneCh <- struct{}{}
	}
	s.checkUpdateHook = func(ctx context.Context, currentVersion string) (config.UpdateCheckResult, error) {
		return config.UpdateCheckResult{
			CurrentVersion: currentVersion,
			LatestVersion:  "0.2.0",
			HasUpdate:      true,
			ReleaseURL:     "https://github.com/KHWLGH/Soide/releases/tag/v0.2.0",
			PublishedAt:    "2026-12-20",
		}, nil
	}

	tt := newTestViewTester(s, 980, 640)
	tt.Frame()

	// Clicking 去 GitHub 点亮 Star opens the repository URL.
	if err := tt.Click("去 GitHub 点亮 Star"); err != nil {
		t.Fatalf("Click(去 GitHub 点亮 Star) failed: %v", err)
	}
	tt.Frame()
	if len(opened) != 1 || opened[0] != config.RepoURL {
		t.Fatalf("expected repo/star click to open %q, got %v", config.RepoURL, opened)
	}

	// Clicking 检查更新 triggers async check and reveals 前往下载 button.
	if err := tt.Click("检查更新"); err != nil {
		t.Fatalf("Click(检查更新) failed: %v", err)
	}
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TriggerUpdateCheckAsync")
	}
	tt.Frame()
	if !tt.HasText("发现新版本 v0.2.0") || !tt.HasText("前往下载") {
		t.Fatalf("about tab missing update banner/button after check: state=%d msg=%q", s.updateState, s.updateStatusMsg)
	}
	if err := tt.Click("前往下载"); err != nil {
		t.Fatalf("Click(前往下载) failed: %v", err)
	}
	tt.Frame()
	if len(opened) != 2 || opened[1] != "https://github.com/KHWLGH/Soide/releases/tag/v0.2.0" {
		t.Fatalf("expected 前往下载 to open release URL, got %v", opened)
	}

	// Diagnostics text includes MPL-2.0 and Repository URL.
	diag := s.buildAboutDiagnosticsText("32.0 GB", "管理员模式", s.logPath)
	if !strings.Contains(diag, "License: MPL-2.0") || !strings.Contains(diag, "Repository: "+config.RepoURL) {
		t.Fatalf("diagnostics text missing license or repo URL:\n%s", diag)
	}
}

func TestFlyoutOpenGraceAndOverflowCloseBounceGuards(t *testing.T) {
	t0 := time.Now()
	// Spurious taskbar/overflow WA_INACTIVE within 280ms of opening must be blocked.
	if !shouldIgnoreFlyoutBlurDismiss(t0, t0.Add(120*time.Millisecond), true) {
		t.Fatal("expected tray-bounce blur dismiss within 280ms open grace to be ignored")
	}
	// Intentional Escape or clicking another app window (fgIsTrayBounce=false) must close immediately even at 50ms.
	if shouldIgnoreFlyoutBlurDismiss(t0, t0.Add(50*time.Millisecond), false) {
		t.Fatal("intentional non-tray dismiss must NOT be blocked during 280ms grace")
	}
	if shouldIgnoreFlyoutBlurDismiss(t0, t0.Add(320*time.Millisecond), true) {
		t.Fatal("expected blur dismiss after 280ms open grace to proceed")
	}

	// Overflow tray click: blur-hide followed by OnClick within 180ms must swallow reopen bounce.
	if !shouldSwallowTrayReopenBounce(true, t0, t0.Add(80*time.Millisecond)) {
		t.Fatal("expected close-bounce within 180ms after blur dismiss to be swallowed")
	}
	// Explicit manual hide (not blur) must NOT block reopening.
	if shouldSwallowTrayReopenBounce(false, t0, t0.Add(80*time.Millisecond)) {
		t.Fatal("manual hide should not swallow reopen")
	}
	// After 180ms, clicking tray icon again must reopen cleanly.
	if shouldSwallowTrayReopenBounce(true, t0, t0.Add(220*time.Millisecond)) {
		t.Fatal("click after 180ms should reopen flyout")
	}
}

func TestAsyncDebouncedConfigCommitCoalescesRapidSliderEdits(t *testing.T) {
	s := newTestShell(t, config.Default())
	s.asyncConfigCommit = true

	var saveCalls atomic.Int32
	var lastSavedWarn atomic.Int32
	doneCh := make(chan struct{}, 8)
	s.configCommitHook = func(cfg config.Config) error {
		saveCalls.Add(1)
		lastSavedWarn.Store(int32(cfg.TrayWarnPct))
		select {
		case doneCh <- struct{}{}:
		default:
		}
		return nil
	}

	// Simulate 10 rapid slider ticks over 10ms with 60ms debounce -> must coalesce into 1 background commit!
	for v := 60; v <= 69; v++ {
		s.cfg.TrayWarnPct = v
		s.commitConfig(60*time.Millisecond, false, nil)
		time.Sleep(time.Millisecond)
	}

	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalesced async config commit")
	}

	if got := lastSavedWarn.Load(); got != 69 {
		t.Fatalf("lastSavedWarn = %d, want final slider value 69", got)
	}
	if calls := saveCalls.Load(); calls > 2 {
		t.Fatalf("rapid slider ticks were not coalesced: saveCalls = %d, want <= 2", calls)
	}

	// Pending debounced edit must flush synchronously on shutdown.
	s.cfg.TrayWarnPct = 77
	s.commitConfig(5*time.Second, false, nil)
	s.flushPendingConfigCommit()
	if got := lastSavedWarn.Load(); got != 77 {
		t.Fatalf("flushPendingConfigCommit did not save final value 77, got %d", got)
	}
}

func TestVirtualizedViewsVibrancyAndSmoothnessControlsRender(t *testing.T) {
	cfg := config.Default()
	cfg.UIVibrancyMode = config.UIVibrancySolid
	cfg.EnableProBalance = true
	cfg.EnableGameTimerBoost = true
	s := newTestShell(t, cfg)

	// CoreWhitelistItems returns cached slice with system core & dwm.exe near the top for virtualized List.
	core1 := engine.CoreWhitelistItems()
	core2 := engine.CoreWhitelistItems()
	if len(core1) < 20 || len(core1) != len(core2) {
		t.Fatalf("unexpected CoreWhitelistItems len: %d vs %d", len(core1), len(core2))
	}
	if core1[0].Category != "系统核心" {
		t.Fatalf("expected 系统核心 first in CoreWhitelistItems, got %q (%s)", core1[0].Category, core1[0].Name)
	}
	if s.desiredWindowVibrancy() != "" || s.desiredFlyoutVibrancy() != "" {
		t.Fatal("expected solid vibrancy mode to disable Mica/Acrylic")
	}

	// Settings tab renders all new smoothness and backdrop controls cleanly.
	s.setActiveTab(4)
	tt := newTestViewTester(s, 980, 1400)
	if !tt.HasText("界面透明材质") || !tt.HasText("高性能纯色") || !tt.HasText("流畅优先") ||
		!tt.HasText("动态抗卡顿守护 (ProBalance)") || !tt.HasText("全屏游戏高精度定时器") {
		t.Fatal("settings tab missing new vibrancy or smoothness controls")
	}

	// Activity log view populates and reuses filtered cache across repeated frames at identical version.
	s.gov.ActivityLog().Add(engine.ActivityEco, "抗卡顿守护测试条目", "详情")
	s.setActiveTab(3)
	logTT := newTestViewTester(s, 980, 640)
	if !logTT.HasText("抗卡顿守护测试条目") {
		t.Fatal("virtualized log tab did not render activity entry")
	}
	ver1 := s.logCacheVer
	logTT.Frame()
	if s.logCacheVer != ver1 || len(s.logCachedFiltered) != 1 {
		t.Fatalf("log filtered cache not reused: ver=%d len=%d", s.logCacheVer, len(s.logCachedFiltered))
	}
}

func TestShellOverlayDefaultWSLTelemetryScopedAndSerializedCommitActions(t *testing.T) {
	cfg := config.Default()
	s := newTestShell(t, cfg)

	// 1. Default overlayMode starts at 1 (Balanced), not 0 (Best Power Efficiency).
	if s.overlayMode != 1 {
		t.Fatalf("initial s.overlayMode = %d, want 1 (Balanced)", s.overlayMode)
	}

	// 2. Scoped telemetry with includeProcessSnap=false still propagates WSL2 state into Shell.
	sample := telemetrySample{
		takenAt:       time.Now(),
		overlayMode:   2,
		hasWSLState:   true,
		wslAlive:      true,
		wslResidentMB: 1536,
	}
	s.applyTelemetrySample(sample, false, false)
	if !s.wslAlive || s.wslResidentMB != 1536 || s.overlayMode != 2 {
		t.Fatalf("applyTelemetrySample without snap failed to update WSL2/overlay: alive=%v mb=%.0f overlay=%d",
			s.wslAlive, s.wslResidentMB, s.overlayMode)
	}

	// 3. Stage 1 toast indicates when Stage 2 async reclamation is still pending.
	toast := formatReapToast(&engine.ReapReport{
		Trigger:               engine.TriggerManual,
		MemLoadBefore:         75,
		MemLoadAfter:          68,
		FreedUsedMB:           512,
		AsyncPostCleanPending: true,
	})
	if !strings.Contains(toast, "后台深度回收中") {
		t.Fatalf("expected pending Stage 2 indicator in toast, got %q", toast)
	}

	// 4. commitConfigWithActions executes queued actions strictly BEFORE Save & ApplyPolicy.
	s.asyncConfigCommit = true
	var seq []string
	var seqMu sync.Mutex
	doneCh := make(chan struct{}, 1)
	s.configCommitHook = func(c config.Config) error {
		seqMu.Lock()
		seq = append(seq, "save")
		seqMu.Unlock()
		return nil
	}
	s.uiRunner = func(fn func()) {
		fn()
		select {
		case doneCh <- struct{}{}:
		default:
		}
	}
	s.commitConfigWithActions(0, false, false, false, nil, func() {
		seqMu.Lock()
		seq = append(seq, "lift")
		seqMu.Unlock()
	})
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for serialized commitConfigWithActions")
	}
	seqMu.Lock()
	defer seqMu.Unlock()
	if len(seq) != 2 || seq[0] != "lift" || seq[1] != "save" {
		t.Fatalf("commitConfigWithActions ran out of order: %v, want [lift save]", seq)
	}
}
