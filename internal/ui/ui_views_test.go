//go:build windows && amd64

package ui

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
	"veilmem/internal/config"
	"veilmem/internal/engine"
	"veilmem/internal/winapi"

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

	dumpDir := os.Getenv("VEILMEM_DUMP_DIR")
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
			if !tt.HasText("VeilMem") || !tt.HasText(AppVersion) {
				t.Fatalf("tab=%d size=%v missing brand title or version %s", tab, size, AppVersion)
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
				if !tt.HasText("复制环境信息") || !tt.HasText("运行环境") || !tt.HasText("安全与设计原则") || !tt.HasText("常用启动参数") || !tt.HasText("开源组件致谢") {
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
