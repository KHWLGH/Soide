//go:build windows && amd64

package ui

import (
	"fmt"
	"sort"
	"time"
	"soide/internal/config"
	"soide/internal/engine"
	"soide/internal/winapi"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	flyoutWidth           = 360
	flyoutOpenGraceWindow = 280 * time.Millisecond
	flyoutCloseBounceGap  = 180 * time.Millisecond
)

type topProcSummary struct {
	Key         engine.ProcKey
	Name        string
	LowerName   string
	WSMB        float64
	IsDyed      bool
	InBlacklist bool
	CanMutate   bool
}

func shouldIgnoreFlyoutBlurDismiss(openedAt, now time.Time, fgIsTrayBounce bool) bool {
	return fgIsTrayBounce && !openedAt.IsZero() && now.Sub(openedAt) < flyoutOpenGraceWindow
}

func shouldSwallowTrayReopenBounce(dismissedByBlur bool, hiddenAt, now time.Time) bool {
	return dismissedByBlur && !hiddenAt.IsZero() && now.Sub(hiddenAt) < flyoutCloseBounceGap
}

func (s *Shell) desiredFlyoutVibrancy() mygo.Vibrancy {
	if s.cfg.UIVibrancyMode == config.UIVibrancySolid {
		return ""
	}
	return mygo.VibrancyPopover
}

func (s *Shell) desiredWindowVibrancy() mygo.Vibrancy {
	if s.cfg.UIVibrancyMode == config.UIVibrancySolid {
		return ""
	}
	return mygo.VibrancyWindow
}

// ToggleTrayFlyout opens or hides the reusable quick-control popover anchored to the tray icon.
// Reusing a single persistent flyout avoids D3D11/DComp cold-start latency and eliminates
// Windows 11 taskbar/overflow focus-bounce races that could close a newly created flyout before uncloak.
func (s *Shell) ToggleTrayFlyout() {
	s.mu.Lock()
	existing := s.flyout
	tray := s.tray
	s.mu.Unlock()

	if existing != nil && existing.IsDestroyed() {
		s.mu.Lock()
		if s.flyout == existing {
			s.flyout = nil
		}
		s.mu.Unlock()
		s.flyoutVisible.Store(false)
		existing = nil
	}

	if existing != nil && (s.flyoutVisible.Load() || existing.IsVisible()) {
		s.hideTrayFlyout(false)
		return
	}

	now := time.Now()
	// When the tray icon lives in Windows 11's overflow drawer, Shell_NotifyIconGetRect can fail;
	// clicking the icon while open fires WM_ACTIVATE(WA_INACTIVE) on mouse-down right before
	// WM_LBUTTONUP arrives. Swallow that bounce so the click cleanly closes instead of reopening.
	if shouldSwallowTrayReopenBounce(s.flyoutDismissedByBlur, s.flyoutHiddenAt, now) {
		s.flyoutDismissedByBlur = false
		return
	}

	if tray == nil {
		s.OpenOrFocusConsole()
		return
	}

	wantVibrancy := s.desiredFlyoutVibrancy()
	if existing != nil && s.flyoutVibrancy != wantVibrancy {
		s.destroyTrayFlyout()
		existing = nil
	}

	// Give the Go runtime headroom before laying out and presenting the flyout.
	s.boostMemoryLimitForUI()
	winapi.PrepareForegroundForTray()

	s.flyoutErrMsg = ""
	s.pendingFlyoutToast = ""
	s.flyoutCleanMenuOpen = false
	s.flyoutPolicyMenuOpen = false
	s.flyoutPauseMenuOpen = false
	// Synchronously refresh ultra-fast (<0.2ms) memory/power/cache counters before Show()
	// so reused flyouts never flash stale RAM % or power status while Top-3 processes load async.
	s.syncFastFlyoutTelemetry()
	s.refreshFlyoutDataAsync()

	if existing != nil {
		s.flyoutOpenedAt = time.Now()
		s.flyoutDismissedByBlur = false
		s.flyoutVisible.Store(true)
		existing.SetAnchor(mygo.Rectangle{}) // re-query live tray icon rect & DPI
		existing.Invalidate()
		existing.Show()
		existing.Focus()
		s.syncMemoryLimit()
		return
	}

	fly := mygo.NewFlyout(mygo.FlyoutOptions{
		Tray:       tray,
		Placement:  mygo.PlacementTop,
		Gap:        10,
		Width:      flyoutWidth,
		Height:     490,
		MinWidth:   flyoutWidth,
		MaxWidth:   flyoutWidth,
		FitContent: true,
		Focusable:  true,
		Hidden:     true,
		Shadow:     true,
		Vibrancy:   wantVibrancy,
		Content:    ui.View(s.renderTrayFlyout),
	})

	s.mu.Lock()
	s.flyout = fly
	s.flyoutVibrancy = wantVibrancy
	s.mu.Unlock()

	fly.OnClose(func(e *mygo.CloseEvent) {
		if s.explicitQuit.Load() || s.flyoutDestroying {
			return
		}
		e.PreventDefault()
		// Guard only against spurious Windows 11 taskbar/overflow WA_INACTIVE bounces during initial show;
		// intentional Escape or clicking another application window closes the flyout immediately.
		isTrayBounce := false
		if s.flyoutBlurCheckHook != nil {
			isTrayBounce = s.flyoutBlurCheckHook()
		} else {
			isTrayBounce = winapi.IsForegroundTaskbarOrOverflow()
		}
		if s.flyoutVisible.Load() && shouldIgnoreFlyoutBlurDismiss(s.flyoutOpenedAt, time.Now(), isTrayBounce) {
			fly.Show()
			fly.Focus()
			return
		}
		s.hideTrayFlyout(true)
	})

	fly.OnClosed(func() {
		s.mu.Lock()
		if s.flyout == fly {
			s.flyout = nil
		}
		s.mu.Unlock()
		s.flyoutVisible.Store(false)
		s.flyoutErrMsg = ""
		s.pendingFlyoutToast = ""
		s.syncMemoryLimit()
	})

	s.flyoutOpenedAt = time.Now()
	s.flyoutDismissedByBlur = false
	s.flyoutVisible.Store(true)
	fly.Show()
	fly.Focus()
	s.syncMemoryLimit()
}

func (s *Shell) hideTrayFlyout(byBlur bool) {
	s.mu.Lock()
	f := s.flyout
	s.mu.Unlock()
	s.flyoutVisible.Store(false)
	s.flyoutHiddenAt = time.Now()
	s.flyoutDismissedByBlur = byBlur
	s.flyoutErrMsg = ""
	s.pendingFlyoutToast = ""
	s.flyoutCleanMenuOpen = false
	s.flyoutPolicyMenuOpen = false
	s.flyoutPauseMenuOpen = false
	if f != nil && !f.IsDestroyed() {
		f.Hide()
	}
	s.syncMemoryLimit()
}

func (s *Shell) closeTrayFlyout() {
	s.hideTrayFlyout(false)
}

func (s *Shell) destroyTrayFlyout() {
	s.mu.Lock()
	f := s.flyout
	s.flyout = nil
	s.mu.Unlock()
	s.flyoutVisible.Store(false)
	if f != nil && !f.IsDestroyed() {
		s.flyoutDestroying = true
		f.Destroy()
		s.flyoutDestroying = false
	}
}

// openMainWindowFromFlyout defers window creation/focus out of the flyout's mid-frame UI pass,
// shows & focuses the main window while our process still owns foreground focus, then closes the flyout.
func (s *Shell) openMainWindowFromFlyout(targetTab int) {
	go func() {
		mygo.RunOnMain(func() {
			if s.explicitQuit.Load() {
				return
			}
			if targetTab >= 0 {
				s.setActiveTab(targetTab)
			}
			s.OpenOrFocusConsole()
			s.mu.Lock()
			w := s.win
			s.mu.Unlock()
			if w != nil {
				w.Show()
				w.Focus()
			}
			s.closeTrayFlyout()
		})
	}()
}

func (s *Shell) quitFromFlyout() {
	go func() {
		mygo.RunOnMain(func() {
			s.closeTrayFlyout()
			s.RequestQuit()
		})
	}()
}

func (s *Shell) invalidateFlyout() {
	if !s.flyoutVisible.Load() {
		return
	}
	s.mu.Lock()
	f := s.flyout
	s.mu.Unlock()
	if f != nil && !f.IsDestroyed() {
		f.Invalidate()
	}
}

func (s *Shell) syncFastFlyoutTelemetry() {
	if ms, err := winapi.QueryGlobalMemoryStatus(); err == nil {
		s.memStatus = ms
	}
	if ml, err := winapi.QueryMemoryListInfo(); err == nil {
		s.memList = ml
	}
	s.powerSnap = s.gov.CachedPowerState()
	s.overlayMode = s.gov.CurrentOverlayMode()
	s.dyedCount = s.ledger.DyedCount()
	s.cappedCount = s.extGuard.ActiveCapCount()
	s.lastReport = s.gov.LastReapReport()
	if wslRun, wslBytes, wslAt := s.snapshotter.LastWSLState(); !wslAt.IsZero() {
		s.wslAlive = wslRun
		s.wslResidentMB = float64(wslBytes) / (1024 * 1024)
	}
}

func (s *Shell) refreshFlyoutDataAsync() {
	s.refreshTelemetryAsync(false, true)
}

func (s *Shell) refreshFlyoutData() {
	sample := s.collectTelemetrySample(false)
	s.applyTelemetrySample(sample, false, true)
}

func (s *Shell) applyFlyoutSnapshot(snap *engine.SystemSnapshot) {
	if snap == nil {
		return
	}
	s.wslAlive = snap.WSLRunning
	s.wslResidentMB = float64(snap.WSLPrivateBytes) / (1024 * 1024)

	top := make([]topProcSummary, 0, len(snap.Procs))
	for _, p := range snap.Procs {
		if p.PrivateWSBytes < 16*1024*1024 {
			continue
		}
		canMutate := p.ExemptReason != engine.ExemptSelfOrSystem &&
			p.ExemptReason != engine.ExemptMicroWhitelist &&
			p.ExemptReason != engine.ExemptCustomWhitelist
		top = append(top, topProcSummary{
			Key:         p.Key,
			Name:        p.Name,
			LowerName:   p.LowerName,
			WSMB:        float64(p.PrivateWSBytes) / (1024 * 1024),
			IsDyed:      s.ledger.IsDyed(p.Key),
			InBlacklist: p.IsBlacklisted,
			CanMutate:   canMutate,
		})
	}
	sort.Slice(top, func(i, j int) bool {
		return top[i].WSMB > top[j].WSMB
	})
	if len(top) > 3 {
		top = top[:3]
	}
	s.flyoutTopProcs = top
}

func (s *Shell) commitQuickConfigChange() {
	s.commitConfig(0, true, nil)
}

func (s *Shell) buildQuickPolicyMenu(m *ui.Menu) {
	isStrong := s.cfg.EcoPriorityClass == config.EcoPriorityIdle
	if m.Item("后台节能：标准（低于正常）").Radio(!isStrong).Chosen() {
		s.cfg.EcoPriorityClass = config.EcoPriorityBelowNormal
		s.commitQuickConfigChange()
	}
	if m.Item("后台节能：强力（低优先级）").Radio(isStrong).Chosen() {
		s.cfg.EcoPriorityClass = config.EcoPriorityIdle
		s.commitQuickConfigChange()
	}
	m.Separator()
	if m.Item("动态抗卡顿守护 (ProBalance)").Checked(s.cfg.EnableProBalance).Chosen() {
		s.cfg.EnableProBalance = !s.cfg.EnableProBalance
		s.commitQuickConfigChange()
	}
	if m.Item("插电时启用后台节能").Checked(s.cfg.ACBackgroundEco).Chosen() {
		s.cfg.ACBackgroundEco = !s.cfg.ACBackgroundEco
		s.commitQuickConfigChange()
	}
	if m.Item("离电关闭 CPU 睿频").Checked(s.cfg.DisableCPUBoostOnDC).Chosen() {
		s.cfg.DisableCPUBoostOnDC = !s.cfg.DisableCPUBoostOnDC
		s.commitQuickConfigChange()
	}
	if m.Item("离电降为 60Hz 刷新率").Checked(s.cfg.Auto60HzOnDC).Chosen() {
		s.cfg.Auto60HzOnDC = !s.cfg.Auto60HzOnDC
		s.commitQuickConfigChange()
	}
	if m.Item("高占用自动清理").Checked(s.cfg.AutoCleanAbovePct >= 60).Chosen() {
		if s.cfg.AutoCleanAbovePct >= 60 {
			s.cfg.AutoCleanAbovePct = 0
		} else {
			s.cfg.AutoCleanAbovePct = 82
		}
		s.commitQuickConfigChange()
	}
	if m.Item("后台定时巡检").Checked(s.cfg.HouseKeepingIntervalSec > 0).Chosen() {
		if s.cfg.HouseKeepingIntervalSec > 0 {
			s.cfg.HouseKeepingIntervalSec = 0
		} else {
			s.cfg.HouseKeepingIntervalSec = 30
		}
		s.commitQuickConfigChange()
	}
	m.Separator()
	if m.Item("打开名单管理…").Icon(menuIconFor(icoShield)).Chosen() {
		s.openMainWindowFromFlyout(2)
	}
	if m.Item("打开全部设置…").Icon(menuIconFor(icoSliders)).Chosen() {
		s.openMainWindowFromFlyout(4)
	}
}

func (s *Shell) buildSingleCleanMenu(m *ui.Menu) {
	busy := s.reapBusy.Load()
	if m.Item("清理低优先级待机缓存").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("低优先级待机缓存", config.CleanAreas{StandbyLow: true})
	}
	if m.Item("清理全部待机缓存").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("全部待机缓存", config.CleanAreas{StandbyAll: true})
	}
	if m.Item("清理系统文件缓存").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("系统文件缓存", config.CleanAreas{SystemFileCache: true})
	}
	if m.Item("刷新修改的文件缓存").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("修改的文件缓存", config.CleanAreas{ModifiedFileCache: true})
	}
	if m.Item("刷新待写入内存页").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("待写入内存页", config.CleanAreas{ModifiedList: true})
	}
	m.Separator()
	if m.Item("清理注册表缓存").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("注册表缓存", config.CleanAreas{RegistryCache: true})
	}
	if m.Item("合并重复内存页").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("合并重复内存页", config.CleanAreas{CombinePages: true})
	}
	if m.Item("仅清理后台进程工作集").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("后台进程工作集", config.CleanAreas{WorkingSets: true})
	}
	if m.Item("仅清理系统工作集").Disabled(busy).Chosen() {
		s.TriggerSingleAreaCleanAsync("系统工作集", config.CleanAreas{SystemWorkingSet: true})
	}
}

func (s *Shell) buildPauseDurationMenu(m *ui.Menu) {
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
			s.invalidateWindow()
			s.invalidateFlyout()
		}
	}
}

func (s *Shell) renderTrayFlyout(c *ui.Context) {
	t := c.Theme()
	if c.Vibrancy() {
		c.Root().Background(ui.Transparent)
	}

	if s.pendingFlyoutToast != "" {
		c.Toast(s.pendingFlyoutToast)
		s.pendingFlyoutToast = ""
	}

	if s.powerSnap.DisplayState != winapi.DisplayStateOff {
		elapsed := time.Since(s.lastUIRefresh)
		if elapsed >= 2000*time.Millisecond {
			s.refreshFlyoutDataAsync()
			c.After(2000 * time.Millisecond)
		} else {
			c.After(2000*time.Millisecond - elapsed)
		}
	}

	totalGB := float64(s.memStatus.TotalPhys) / (1024 * 1024 * 1024)
	availGB := float64(s.memStatus.AvailPhys) / (1024 * 1024 * 1024)
	usedGB := totalGB - availGB
	if usedGB < 0 {
		usedGB = 0
	}
	loadFrac := clampUnit(float64(s.memStatus.MemoryLoad) / 100.0)

	const pageMB = 4096.0 / (1024 * 1024)
	var standbyPages uintptr
	for i := 0; i < 8; i++ {
		standbyPages += s.memList.PageCountByPriority[i]
	}
	standbyGB := float64(standbyPages) * pageMB / 1024.0

	loadCol := t.Accent
	loadTag := "正常"
	if int(s.memStatus.MemoryLoad) >= s.cfg.TrayDangerPct {
		loadCol = t.Danger
		loadTag = "较高"
	} else if int(s.memStatus.MemoryLoad) >= s.cfg.TrayWarnPct {
		loadCol = t.Warning
		loadTag = "偏高"
	}
	commitPct := 0
	if s.memStatus.TotalPageFile > 0 && s.memStatus.TotalPageFile >= s.memStatus.AvailPageFile {
		commitPct = int(((s.memStatus.TotalPageFile - s.memStatus.AvailPageFile) * 100) / s.memStatus.TotalPageFile)
	}

	paused, rem := s.gov.IsPaused()
	onBat := s.powerSnap.OnBattery || s.powerSnap.BatterySaverOn

	root := ui.Column(c).Width(flyoutWidth).Padding(14, 14).Gap(10)
	if !c.Vibrancy() {
		root.Background(t.Background).Radius(10).Border(1, t.Border)
	}

	root.Children(func() {
		// Header: Brand + Crisp Power Pill (zero truncation) + Open Main Window
		ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
			renderBrandIcon(c, 20, 5)
			ui.Text(c, "Soide").FontSize(14).Bold().SingleLine()

			if paused {
				statusPill(c, icoPause, fmt.Sprintf("暂停 %dm", int(rem.Minutes())+1), t.Warning)
			} else if onBat {
				lbl := "电池省电"
				if s.powerSnap.BatteryPercent >= 0 {
					if s.powerSnap.DischargeWatts > 0.1 {
						lbl = fmt.Sprintf("%d%%  %.1fW", s.powerSnap.BatteryPercent, s.powerSnap.DischargeWatts)
					} else {
						lbl = fmt.Sprintf("电量 %d%%", s.powerSnap.BatteryPercent)
					}
				}
				statusPill(c, icoBattery, lbl, t.Success)
			} else {
				statusPill(c, icoPlug, "接通电源", t.Accent)
			}

			ui.Spacer(c)

			if iconLabelButton(c, icoWindow, "主窗口", false).Padding(4, 9).Clicked() {
				s.openMainWindowFromFlyout(-1)
			}
		})

		// Hero Memory Gauge Card
		ui.Column(c).Padding(12, 14).Gap(9).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Baseline).Gap(8).Children(func() {
				ui.Text(c, fmt.Sprintf("%d%%", s.memStatus.MemoryLoad)).FontSize(27).Bold()
				ui.Text(c, fmt.Sprintf("%.1f / %.1f GB", usedGB, totalGB)).FontSize(12).TextColor(t.TextMuted).SingleLine()
				ui.Spacer(c)
				statusPill(c, nil, loadTag, loadCol)
			})

			renderThinBar(c, loadFrac, loadCol, t.Border.Alpha(0.45), 6)

			ui.Row(c).Gap(6).Children(func() {
				flyoutMiniStat(c, "可用", fmt.Sprintf("%.1f GB", availGB))
				flyoutMiniStat(c, "提交", fmt.Sprintf("%d%%", commitPct))
				flyoutMiniStat(c, "缓存", fmt.Sprintf("%.1f GB", standbyGB))
				flyoutMiniStat(c, "节能", fmt.Sprintf("%d 个", s.dyedCount))
			})
		})

		// Single-row Power Mode Switcher
		ui.Row(c).Padding(8, 11).Radius(9).Background(cardBg(t)).Border(1, t.Border).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, "电源模式").FontSize(12).TextColor(t.TextMuted).SingleLine()
			ui.Spacer(c)
			prevMode := s.overlayMode
			ui.Segmented(c, &s.overlayMode, "能效", "平衡", "性能")
			if s.overlayMode != prevMode {
				s.setOverlayModeAsync(s.overlayMode, prevMode, true)
			}
		})

		// Dual One-Click Action Row + Native Dropdown for Single-Area Clean
		busy := s.reapBusy.Load()
		ui.Row(c).Gap(6).Children(func() {
			stdLbl := "快速清理"
			if busy {
				stdLbl = "清理中..."
			}
			if primaryIconButton(c, icoZap, stdLbl, busy).Grow(1).Padding(7, 10).Clicked() {
				s.TriggerQuickReapAsync()
			}
			if iconLabelButton(c, icoScissors, "深度清理", busy).Grow(1).Justify(ui.Center).Padding(7, 10).Clicked() {
				s.TriggerDeepCleanAsync()
			}
			// Anchor strictly ABOVE the button (AnchorTopEnd -> AnchorBottomEnd) with compact item padding
			// so the dropdown NEVER overlaps its own trigger button.
			ui.PopoverMenuButton(c, "专项", s.buildSingleCleanMenu, ui.PopoverMenuButtonOptions{
				At:   ui.AnchorTopEnd,
				Self: ui.AnchorBottomEnd,
				Open: &s.flyoutCleanMenuOpen,
				Item: func(item ui.Element) { item.Padding(3, 10) },
			}).Padding(6, 9).Tooltip("选择单个内存区域立即清理")
		})

		// Last Clean Result Strip & Flyout Action Error Strip
		if rep := s.lastReport; rep != nil {
			ui.Row(c).Padding(6, 10).Radius(8).Background(t.Success.Alpha(0.10)).Border(1, t.Success.Alpha(0.24)).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Icon(c, icoCheck).Size(13, 13).TextColor(t.Success)
				ui.Text(c, formatCompactReapSummary(rep)).FontSize(11.5).TextColor(t.Text).Grow(1).Shrink(1).SingleLine()
			})
		}
		if s.flyoutErrMsg != "" {
			ui.Row(c).Padding(6, 10).Radius(8).Background(t.Danger.Alpha(0.10)).Border(1, t.Danger.Alpha(0.28)).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Icon(c, icoAlert).Size(13, 13).TextColor(t.Danger)
				ui.Text(c, s.flyoutErrMsg).FontSize(11.5).TextColor(t.Danger).Grow(1).Shrink(1).SingleLine()
			})
		}

		// Top-3 RAM Consumers Quick Preview (fixed slot height avoids FitContent double-resize hitch)
		ui.Column(c).Padding(10, 12).Gap(5).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, "内存占用前三").FontSize(11.5).FontWeight(600).TextColor(t.TextMuted)
				ui.Spacer(c)
				manageBtn := ui.ButtonBase(c).Padding(2, 6).Radius(5)
				if manageBtn.Hovered() {
					manageBtn.Background(t.SurfaceHover)
				}
				manageBtn.Children(func() {
					ui.Text(c, "全部进程").FontSize(11.5).TextColor(t.Accent)
				})
				if manageBtn.Clicked() {
					s.openMainWindowFromFlyout(1)
				}
			})

			if len(s.flyoutTopProcs) == 0 {
				ui.Row(c).Height(66).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					ui.Text(c, "正在读取进程内存占用...").FontSize(11.5).TextColor(t.TextMuted)
				})
			} else {
				for _, item := range s.flyoutTopProcs {
					p := item
					ui.Row(c).Height(22).AlignItems(ui.Center).Gap(6).Children(func() {
						if p.InBlacklist {
							ui.Icon(c, icoBan).Size(12, 12).TextColor(t.Warning)
						} else if p.IsDyed {
							ui.Icon(c, icoLeaf).Size(12, 12).TextColor(t.Success)
						} else if !p.CanMutate {
							ui.Icon(c, icoLock).Size(12, 12).TextColor(t.TextMuted)
						} else {
							ui.Icon(c, icoCpu).Size(12, 12).TextColor(t.TextMuted)
						}
						ui.Text(c, p.Name).FontSize(12).Grow(1).Shrink(1).SingleLine()
						ui.Text(c, fmt.Sprintf("%.0f MB", p.WSMB)).FontSize(11.5).FontWeight(500).TextColor(t.TextMuted).SingleLine()
						if p.CanMutate {
							if iconLabelButton(c, icoScissors, "", false).Padding(2, 5).Tooltip("释放闲置内存").Clicked() {
								s.stripProcessWSAsync(p.Key, p.Name, true)
							}
							if p.IsDyed {
								if iconLabelButton(c, icoRotateCcw, "", false).Padding(2, 5).Tooltip("恢复默认优先级").Clicked() {
									s.mutateProcessDyeAsync(p.Key, p.Name, false, true)
								}
							} else {
								if iconLabelButton(c, icoLeaf, "", false).Padding(2, 5).Tooltip("设为后台节能").Clicked() {
									s.mutateProcessDyeAsync(p.Key, p.Name, true, true)
								}
							}
						}
					})
				}
			}
		})

		// Bottom Controls: Strictly upward-anchored PopoverMenus (NEVER cover bottom buttons)
		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			ui.PopoverMenuButton(c, "快捷策略", s.buildQuickPolicyMenu, ui.PopoverMenuButtonOptions{
				At:   ui.AnchorTopStart,
				Self: ui.AnchorBottomStart,
				Open: &s.flyoutPolicyMenuOpen,
				Item: func(item ui.Element) { item.Padding(4, 10) },
			}).Padding(4, 9)

			if paused {
				if iconLabelButton(c, icoPlay, "恢复运行", false).Padding(4, 9).Clicked() {
					s.gov.TogglePauseFor(30 * time.Minute)
					s.updateTrayAppearance(true)
					s.invalidateFlyout()
					s.invalidateWindow()
				}
			} else {
				ui.PopoverMenuButton(c, "暂停", s.buildPauseDurationMenu, ui.PopoverMenuButtonOptions{
					At:   ui.AnchorTopStart,
					Self: ui.AnchorBottomStart,
					Open: &s.flyoutPauseMenuOpen,
					Item: func(item ui.Element) { item.Padding(4, 10) },
				}).Padding(4, 9)
			}

			if s.wslAlive {
				if iconLabelButton(c, icoTerminal, "WSL2", s.wslBusy.Load()).Padding(4, 8).Tooltip("释放 WSL2 内存缓存").Clicked() {
					s.TriggerWSLReliefAsync()
				}
			}

			ui.Spacer(c)

			if iconLabelButton(c, icoPower, "退出", false).Padding(4, 9).Clicked() {
				s.quitFromFlyout()
			}
		})
	})
}

func flyoutMiniStat(c *ui.Context, label, value string) {
	t := c.Theme()
	ui.Column(c).Grow(1).MinWidth(0).Padding(6, 8).Radius(7).Background(subtleSurfaceBg(t)).Gap(1).Children(func() {
		ui.Text(c, label).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
		ui.Text(c, value).FontSize(12).FontWeight(600).SingleLine()
	})
}
