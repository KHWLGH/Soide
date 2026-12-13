//go:build windows && amd64

package ui

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
	"soide/internal/config"
	"soide/internal/engine"
	"soide/internal/winapi"

	"github.com/egoist/mygo/ui"
)

// TestExportDocsShowcase renders crisp 2x HiDPI headless showcase screenshots for documentation
// when SOIDE_SHOWCASE_DIR is set (e.g. SOIDE_SHOWCASE_DIR=docs/images). Skipped in normal test runs.
func TestExportDocsShowcase(t *testing.T) {
	outDir := os.Getenv("SOIDE_SHOWCASE_DIR")
	if outDir == "" {
		t.Skip("set SOIDE_SHOWCASE_DIR to export headless showcase screenshots")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s) failed: %v", outDir, err)
	}

	cfg := config.Default()
	cfg.WhitelistRules = []config.ProcessRule{
		{Pattern: "obs64.exe", Enabled: true, Note: "直播与录屏"},
		{Pattern: "powertoys.*.exe", Enabled: true, Note: "桌面效率组件"},
		{Pattern: "Code.exe", Enabled: true, Note: "代码编辑器"},
		{Pattern: "blender.exe", Enabled: false, Note: "3D 渲染（暂时停用）"},
	}
	cfg.BlacklistRules = []config.ProcessRule{
		{Pattern: "*updater*.exe", Enabled: true, Note: "后台自动更新"},
		{Pattern: "slack.exe", Enabled: true, Note: "常驻办公通信"},
		{Pattern: "baidunetdisk.exe", Enabled: true, Note: "云盘后台同步"},
	}
	cfg.ProcessMemoryCapsMB = map[string]int{
		"chrome.exe": 2048,
		"msedge.exe": 1536,
		"slack.exe":  768,
	}
	cfg.AutoCleanIntervalMin = 45
	cfg.DisableCPUBoostOnDC = true
	cfg.Auto60HzOnDC = true
	cfg.Normalize()

	snap := engine.NewSnapshotter()
	led := engine.NewLedger()
	reap := engine.NewReaper(snap, led)
	ext := engine.NewExtGuard(cfg.ProcessMemoryCapsMB)
	gov := engine.NewGovernor(snap, led, reap, ext, cfg, nil)

	// Populate rich, realistic activity entries (oldest first so newest appears at top).
	gov.ActivityLog().Add(engine.ActivityPower, "拔电切换至电池节能 (42%)", "宽限期 8s · 电源模式切为最佳能效")
	gov.ActivityLog().Add(engine.ActivityEco, "后台节能 24 个进程 (标准)", "msedge.exe, WeChat.exe, Notion.exe 等 24 个进程")
	gov.ActivityLog().Add(engine.ActivityRule, "黑名单失焦立即节能 3 个进程", "slack.exe, GoogleUpdater.exe, baidunetdisk.exe")
	gov.ActivityLog().Add(engine.ActivityClean, "快速清理：内存占用 74% → 52%", "释放 4.80 GB，新增空闲 +5.90 GB，耗时 62.4 毫秒")
	gov.ActivityLog().Add(engine.ActivityEco, "恢复前台 Code.exe", "整树恢复 8 个进程")
	gov.ActivityLog().Add(engine.ActivityRule, "内存限额超标回收 2 个实例", "chrome.exe 等 2 个进程")
	gov.ActivityLog().Add(engine.ActivityClean, "深度清理：内存占用 76% → 48%", "释放 6.00 GB，新增空闲 +7.67 GB，耗时 145.0 毫秒")
	gov.ActivityLog().Add(engine.ActivityEco, "定时巡检节能 6 个后台进程", "chrome.exe, slack.exe, DingTalk.exe 等 6 个进程")

	s := NewShell(gov, snap, led, reap, ext, cfg, `D:\Tools\Soide\config.json`, true, "", nil)
	t.Cleanup(func() { s.explicitQuit.Store(true) })
	s.cfgDir = `D:\Tools\Soide`
	s.logPath = `D:\Tools\Soide\soide.log`
	s.autostartEnabled = true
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

	// Realistic 48-sample memory trend curve spanning the full sparkline width.
	loadTrend := []uint32{
		49, 50, 52, 53, 55, 57, 58, 60, 62, 63, 65, 67,
		69, 71, 73, 75, 76, 76, 51, 48, 49, 50, 52, 53,
		55, 56, 58, 60, 61, 63, 65, 67, 69, 71, 73, 75,
		74, 52, 50, 51, 52, 53, 54, 55, 56, 57, 58, 58,
	}
	p0Trend := []uintptr{
		95000, 108000, 122000, 136000, 150000, 165000, 180000, 198000, 215000, 232000, 250000, 270000,
		290000, 315000, 340000, 365000, 385000, 395000, 42000, 48000, 62000, 78000, 94000, 112000,
		130000, 148000, 166000, 184000, 204000, 224000, 246000, 268000, 290000, 314000, 338000, 360000,
		345000, 52000, 66000, 84000, 102000, 122000, 144000, 164000, 182000, 198000, 212000, 220000,
	}
	for i := range loadTrend {
		s.memStatus.MemoryLoad = loadTrend[i]
		s.memList.PageCountByPriority[0] = p0Trend[i]
		s.pushHistorySample()
	}

	s.memStatus.MemoryLoad = 58
	s.memList.FreePageCount = 400000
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
	s.dyedCount = 148
	s.cappedCount = 3
	s.sessionCleanCount = 3
	s.sessionFreedMB = 9420
	s.overlayMode = 0
	s.displayHz = 60
	s.intervalMinEdit = "45"
	s.powerSnap = winapi.PowerStateSnapshot{
		OnBattery:        true,
		HasBattery:       true,
		BatteryPercent:   64,
		DischargeWatts:   11.8,
		EstimatedMinutes: 275,
		DisplayState:     winapi.DisplayStateOn,
	}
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

	s.allProcs = []procRowView{
		{
			Key: engine.ProcKey{PID: 2904, CreateTime: 10}, Name: "vmmemWSL", LowerName: "vmmemwsl",
			PIDStr: "2904", PrivWSMB: 1840.0, PrivWSStr: "1840.0 MB", CommitMB: 2048, CommitStr: "2048 MB",
			CPUPct: 0.6, CPUStr: "0.6%", StatusKind: statusMonitor, StatusText: "正常", IsWSL: true,
		},
		{
			Key: engine.ProcKey{PID: 4242, CreateTime: 20}, Name: "chrome.exe", LowerName: "chrome.exe",
			PIDStr: "4242", PrivWSMB: 620.5, PrivWSStr: "620.5 MB", CommitMB: 1840, CommitStr: "1840 MB",
			CPUPct: 0.4, CPUStr: "0.4%", StatusKind: statusDyed, StatusText: "已节能",
			CapMB: 2048, CapPct: 90, NearCap: true, IsDyed: true,
		},
		{
			Key: engine.ProcKey{PID: 8120, CreateTime: 30}, Name: "Code.exe", LowerName: "code.exe",
			PIDStr: "8120", PrivWSMB: 542.8, PrivWSStr: "542.8 MB", CommitMB: 1180, CommitStr: "1180 MB",
			CPUPct: 4.6, CPUStr: "4.6%", StatusKind: statusForeground, StatusText: "前台", IsDynamicExempt: true,
		},
		{
			Key: engine.ProcKey{PID: 6318, CreateTime: 40}, Name: "msedge.exe", LowerName: "msedge.exe",
			PIDStr: "6318", PrivWSMB: 418.2, PrivWSStr: "418.2 MB", CommitMB: 960, CommitStr: "960 MB",
			CPUPct: 0.2, CPUStr: "0.2%", StatusKind: statusDyed, StatusText: "已节能",
			CapMB: 1536, CapPct: 62, IsDyed: true,
		},
		{
			Key: engine.ProcKey{PID: 5510, CreateTime: 50}, Name: "slack.exe", LowerName: "slack.exe",
			PIDStr: "5510", PrivWSMB: 310.4, PrivWSStr: "310.4 MB", CommitMB: 520, CommitStr: "520 MB",
			CPUPct: 0.3, CPUStr: "0.3%", StatusKind: statusBlacklisted, StatusText: "黑名单（节能中）",
			MatchedRule: "slack.exe", InBlacklist: true, IsDyed: true,
		},
		{
			Key: engine.ProcKey{PID: 9412, CreateTime: 60}, Name: "Spotify.exe", LowerName: "spotify.exe",
			PIDStr: "9412", PrivWSMB: 246.0, PrivWSStr: "246.0 MB", CommitMB: 410, CommitStr: "410 MB",
			CPUPct: 1.8, CPUStr: "1.8%", StatusKind: statusAudio, StatusText: "音频中", IsDynamicExempt: true,
		},
		{
			Key: engine.ProcKey{PID: 7732, CreateTime: 70}, Name: "obs64.exe", LowerName: "obs64.exe",
			PIDStr: "7732", PrivWSMB: 218.5, PrivWSStr: "218.5 MB", CommitMB: 385, CommitStr: "385 MB",
			CPUPct: 2.4, CPUStr: "2.4%", StatusKind: statusCustomWL, StatusText: "白名单",
			MatchedRule: "obs64.exe", InCustomWhitelist: true,
		},
		{
			Key: engine.ProcKey{PID: 5084, CreateTime: 80}, Name: "WeChat.exe", LowerName: "wechat.exe",
			PIDStr: "5084", PrivWSMB: 192.3, PrivWSStr: "192.3 MB", CommitMB: 340, CommitStr: "340 MB",
			CPUPct: 0.1, CPUStr: "0.1%", StatusKind: statusDyed, StatusText: "已节能", IsDyed: true,
		},
		{
			Key: engine.ProcKey{PID: 1124, CreateTime: 90}, Name: "dwm.exe", LowerName: "dwm.exe",
			PIDStr: "1124", PrivWSMB: 134.6, PrivWSStr: "134.6 MB", CommitMB: 210, CommitStr: "210 MB",
			CPUPct: 1.1, CPUStr: "1.1%", StatusKind: statusCoreWL, StatusText: "系统保护", IsCoreProtected: true,
		},
		{
			Key: engine.ProcKey{PID: 6890, CreateTime: 100}, Name: "GoogleUpdater.exe", LowerName: "googleupdater.exe",
			PIDStr: "6890", PrivWSMB: 28.4, PrivWSStr: "28.4 MB", CommitMB: 54, CommitStr: "54 MB",
			CPUPct: 0.0, CPUStr: "0.0%", StatusKind: statusBlacklisted, StatusText: "黑名单（节能中）",
			MatchedRule: "*updater*.exe", InBlacklist: true, IsDyed: true,
		},
	}
	s.filteredProcs = s.allProcs
	s.selectedProc = 1 // Highlight chrome.exe so bottom contextual action bar is fully populated
	s.selectedKey = s.allProcs[1].Key

	s.runningProcSummary = []runningProcCount{
		{Name: "chrome.exe", LowerName: "chrome.exe", Count: 14, WSMB: 1620, MaxCommitMB: 1840},
		{Name: "msedge.exe", LowerName: "msedge.exe", Count: 9, WSMB: 940, MaxCommitMB: 1120},
		{Name: "Code.exe", LowerName: "code.exe", Count: 8, WSMB: 860, MaxCommitMB: 1180},
		{Name: "slack.exe", LowerName: "slack.exe", Count: 4, WSMB: 420, MaxCommitMB: 520},
		{Name: "obs64.exe", LowerName: "obs64.exe", Count: 1, WSMB: 218, MaxCommitMB: 385},
		{Name: "PowerToys.FancyZones.exe", LowerName: "powertoys.fancyzones.exe", Count: 1, WSMB: 68, MaxCommitMB: 96, IsCoreProtected: true},
		{Name: "GoogleUpdater.exe", LowerName: "googleupdater.exe", Count: 1, WSMB: 28, MaxCommitMB: 54},
	}

	s.flyoutTopProcs = []topProcSummary{
		{Key: engine.ProcKey{PID: 4, CreateTime: 1}, Name: "Memory Compression", LowerName: "memory compression", WSMB: 1480, IsDyed: false, CanMutate: false},
		{Key: engine.ProcKey{PID: 4242, CreateTime: 20}, Name: "chrome.exe", LowerName: "chrome.exe", WSMB: 620, IsDyed: true, CanMutate: true},
		{Key: engine.ProcKey{PID: 8120, CreateTime: 30}, Name: "Code.exe", LowerName: "code.exe", WSMB: 543, IsDyed: false, CanMutate: true},
	}

	enc := png.Encoder{CompressionLevel: png.BestCompression}
	savePNG := func(name string, view func(*ui.Context), w, h int, dark bool) {
		t.Helper()
		tt := ui.NewTester(view, w, h)
		tt.SetScale(2)
		if dark {
			tt.SetDark(true)
		}
		img := tt.Image()
		if img == nil {
			t.Fatalf("nil image rendered for %s", name)
		}
		f, err := os.Create(filepath.Join(outDir, name))
		if err != nil {
			t.Fatalf("Create(%s) failed: %v", name, err)
		}
		if err := enc.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatalf("Encode(%s) failed: %v", name, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("Close(%s) failed: %v", name, err)
		}
	}

	// Main console views (Light + Dark hero overview)
	s.activeTab = 0
	savePNG("overview.png", s.view, 980, 640, false)
	savePNG("overview-dark.png", s.view, 980, 640, true)

	s.activeTab = 1
	savePNG("process.png", s.view, 980, 640, false)

	s.activeTab = 2
	s.ruleSubTab = 0
	savePNG("rules.png", s.view, 980, 640, false)

	s.ruleSubTab = 2
	savePNG("rules-caps.png", s.view, 980, 640, false)

	s.ruleSubTab = 0
	s.presetModalMode = 0
	s.presetCatIndex = 0
	s.presetSelected = map[string]bool{"go.exe": true, "rustc.exe": true}
	s.presetModalOpen = true
	savePNG("preset-center.png", s.view, 980, 640, false)
	s.presetModalOpen = false

	s.activeTab = 3
	savePNG("log.png", s.view, 980, 640, false)

	s.activeTab = 4
	savePNG("settings.png", s.view, 980, 640, false)

	s.activeTab = 5
	savePNG("about.png", s.view, 980, 640, false)

	// Tray flyout popover (Light + Dark)
	savePNG("tray-flyout.png", s.renderTrayFlyout, flyoutWidth, 508, false)
	savePNG("tray-flyout-dark.png", s.renderTrayFlyout, flyoutWidth, 508, true)
}
