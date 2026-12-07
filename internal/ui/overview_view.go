//go:build windows && amd64

package ui

import (
	"fmt"
	"veilmem/internal/config"

	"github.com/egoist/mygo/ui"
)

func clampUnit(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func (s *Shell) renderOverviewTab(c *ui.Context) {
	t := c.Theme()

	totalGB := float64(s.memStatus.TotalPhys) / (1024 * 1024 * 1024)
	availGB := float64(s.memStatus.AvailPhys) / (1024 * 1024 * 1024)
	usedGB := totalGB - availGB
	if usedGB < 0 {
		usedGB = 0
	}
	loadFrac := clampUnit(float64(s.memStatus.MemoryLoad) / 100.0)

	const pageMB = 4096.0 / (1024 * 1024)
	freeZeroMB := float64(s.memList.FreePageCount+s.memList.ZeroPageCount) * pageMB
	modifiedMB := float64(s.memList.ModifiedPageCount) * pageMB

	var totalStandbyPages uintptr
	var maxBucketPages uintptr = 1
	for i := 0; i < 8; i++ {
		cnt := s.memList.PageCountByPriority[i]
		totalStandbyPages += cnt
		if cnt > maxBucketPages {
			maxBucketPages = cnt
		}
	}
	standbyTotalMB := float64(totalStandbyPages) * pageMB
	p0MB := float64(s.memList.PageCountByPriority[0]) * pageMB

	loadColor := t.Accent
	loadTag := "正常"
	if int(s.memStatus.MemoryLoad) >= s.cfg.TrayDangerPct {
		loadColor = t.Danger
		loadTag = "较高"
	} else if int(s.memStatus.MemoryLoad) >= s.cfg.TrayWarnPct {
		loadColor = t.Warning
		loadTag = "偏高"
	}

	commitTotalGB := float64(s.memStatus.TotalPageFile) / (1024 * 1024 * 1024)
	commitAvailGB := float64(s.memStatus.AvailPageFile) / (1024 * 1024 * 1024)
	commitUsedGB := commitTotalGB - commitAvailGB
	if commitUsedGB < 0 {
		commitUsedGB = 0
	}
	commitPct := 0
	if commitTotalGB > 0.01 {
		commitPct = int((commitUsedGB / commitTotalGB) * 100.0)
	}
	fileCacheMB := float64(s.fileCacheInfo.CurrentSize) / (1024 * 1024)

	// Row 1: Three spacious, balanced KPI Cards
	ui.Row(c).Shrink(0).Gap(12).AlignItems(ui.Stretch).Children(func() {
		// KPI 1: Memory Usage
		ui.Column(c).Grow(1).MinWidth(0).Padding(14, 16).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Icon(c, icoMemory).Size(14, 14).TextColor(loadColor)
				ui.Text(c, "内存占用").FontSize(12).TextColor(t.TextMuted).SingleLine()
				ui.Spacer(c)
				statusPill(c, nil, loadTag, loadColor)
			})
			ui.Row(c).AlignItems(ui.Baseline).Gap(8).Children(func() {
				ui.Text(c, fmt.Sprintf("%d%%", s.memStatus.MemoryLoad)).FontSize(26).Bold().SingleLine().Shrink(0)
				ui.Text(c, fmt.Sprintf("%.1f / %.1f GB", usedGB, totalGB)).FontSize(12).TextColor(t.TextMuted).SingleLine()
			})
			renderThinBar(c, loadFrac, loadColor, t.Border.Alpha(0.45), 6)
		})

		// KPI 2: Available Memory
		ui.Column(c).Grow(1).MinWidth(0).Padding(14, 16).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Icon(c, icoGauge).Size(14, 14).TextColor(t.Success)
				ui.Text(c, "可用内存").FontSize(12).TextColor(t.TextMuted).SingleLine()
			})
			ui.Row(c).AlignItems(ui.Baseline).Gap(6).Children(func() {
				ui.Text(c, fmt.Sprintf("%.2f", availGB)).FontSize(26).Bold().SingleLine().Shrink(0)
				ui.Text(c, "GB").FontSize(12.5).TextColor(t.TextMuted).SingleLine()
			})
			ui.Text(c, fmt.Sprintf("空闲 %s，待机 %.1f GB", formatBytesMB(freeZeroMB), standbyTotalMB/1024.0)).
				FontSize(11.5).TextColor(t.TextMuted).SingleLine()
		})

		// KPI 3: Session Reclaimed / Background Power Saving
		ui.Column(c).Grow(1).MinWidth(0).Padding(14, 16).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Icon(c, icoLeaf).Size(14, 14).TextColor(t.Accent)
				ui.Text(c, "清理与节能").FontSize(12).TextColor(t.TextMuted).SingleLine()
			})
			ui.Row(c).AlignItems(ui.Baseline).Gap(6).Children(func() {
				if s.sessionCleanCount > 0 {
					ui.Text(c, formatBytesMB(s.sessionFreedMB)).FontSize(24).Bold().SingleLine().Shrink(0)
					ui.Text(c, fmt.Sprintf("已清理 %d 次", s.sessionCleanCount)).FontSize(12).TextColor(t.TextMuted).SingleLine()
				} else {
					ui.Text(c, fmt.Sprintf("%d", s.dyedCount)).FontSize(26).Bold().SingleLine().Shrink(0)
					ui.Text(c, "个节能进程").FontSize(12).TextColor(t.TextMuted).SingleLine()
				}
			})
			ui.Text(c, fmt.Sprintf("节能 %d 进程，限额 %d 项", s.dyedCount, s.cappedCount)).
				FontSize(11.5).TextColor(t.TextMuted).SingleLine()
		})
	})

	// Row 2: Dual Detail Cards (Left card richly filled to visually balance Right P0-P7 card)
	ui.Row(c).Grow(1).MinHeight(0).Gap(12).AlignItems(ui.Stretch).Children(func() {
		// Left Card: Memory Trend + Power & Eco Quick Controls + Memory Breakdown + Optional WSL2
		ui.Column(c).Grow(1).MinWidth(0).MinHeight(0).Padding(14, 16).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, "内存趋势").FontSize(13.5).FontWeight(600)
				ui.Spacer(c)
				legendDot(c, loadColor, "占用比例")
				legendDot(c, t.Warning, "低优先级缓存")
			})

			s.renderHistorySparkline(c, loadColor)

			ui.Divider(c)

			// Core Runtime Controls: Power Mode + Background Eco Strength + Auto Clean Switch
			ui.Column(c).Shrink(0).Gap(7).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "电源模式").FontSize(12.5).TextColor(t.TextMuted).SingleLine()
					ui.Spacer(c)
					prevMode := s.overlayMode
					ui.Segmented(c, &s.overlayMode, "能效", "平衡", "性能")
					if s.overlayMode != prevMode {
						if err := s.gov.SetOverlayMode(s.overlayMode); err != nil {
							s.overlayMode = prevMode
							c.Toast("当前系统不支持切换电源模式")
						} else {
							s.invalidateFlyout()
						}
					}
				})

				prioIdx := 0
				if s.cfg.EcoPriorityClass == config.EcoPriorityIdle {
					prioIdx = 1
				}
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "后台节能").FontSize(12.5).TextColor(t.TextMuted).SingleLine()
					ui.Spacer(c)
					prevPrio := prioIdx
					ui.Segmented(c, &prioIdx, "标准", "强力")
					if prioIdx != prevPrio {
						if prioIdx == 1 {
							s.cfg.EcoPriorityClass = config.EcoPriorityIdle
						} else {
							s.cfg.EcoPriorityClass = config.EcoPriorityBelowNormal
						}
						s.commitQuickConfigChange()
					}
				})

				autoOn := s.cfg.AutoCleanAbovePct >= 60
				autoStatus := "已关闭"
				if autoOn {
					autoStatus = fmt.Sprintf("超过 %d%% 自动清理", s.cfg.AutoCleanAbovePct)
				}
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "高占用自动清理").FontSize(12.5).TextColor(t.TextMuted).SingleLine()
					ui.Spacer(c)
					ui.Text(c, autoStatus).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
					if ui.Switch(c, &autoOn).Label("高占用自动清理").Changed() {
						if autoOn {
							s.cfg.AutoCleanAbovePct = 82
						} else {
							s.cfg.AutoCleanAbovePct = 0
						}
						s.commitQuickConfigChange()
					}
				})
			})

			ui.Divider(c)

			ui.Column(c).Shrink(0).Gap(5).Children(func() {
				if commitTotalGB > 0.01 {
					metricRow(c, "已提交内存", fmt.Sprintf("%.1f / %.1f GB (%d%%)", commitUsedGB, commitTotalGB, commitPct))
				}
				if fileCacheMB > 0.5 {
					metricRow(c, "系统文件缓存", formatBytesMB(fileCacheMB))
				}
				metricRow(c, "空闲与待写入", fmt.Sprintf("空闲 %s，待写入 %s", formatBytesMB(freeZeroMB), formatBytesMB(modifiedMB)))
			})

			if s.wslAlive {
				ui.Row(c).Shrink(0).Padding(5, 10).Radius(8).Background(subtleSurfaceBg(t)).Border(1, t.Border).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Icon(c, icoTerminal).Size(14, 14).TextColor(t.Accent)
					ui.Text(c, fmt.Sprintf("WSL2 占用 %.0f MB", s.wslResidentMB)).FontSize(12).FontWeight(500).Grow(1).Shrink(1).SingleLine()
					wslText := "释放缓存"
					if s.wslBusy.Load() {
						wslText = "释放中..."
					}
					if iconLabelButton(c, icoRefresh, wslText, s.wslBusy.Load()).Padding(3, 9).Clicked() {
						s.TriggerWSLReliefAsync()
					}
				})
			}
		})

		// Right Card: System Cache Distribution (Standby P0-P7) with non-overlapping dropdown
		ui.Column(c).Grow(1).MinWidth(0).MinHeight(0).Padding(14, 16).Gap(10).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, "待机缓存分布").FontSize(13.5).FontWeight(600).SingleLine()
				ui.Text(c, fmt.Sprintf("共 %s", formatBytesMB(standbyTotalMB))).FontSize(12).TextColor(t.TextMuted).SingleLine()
				ui.Spacer(c)

				ui.PopoverMenuButton(c, "专项清理", s.buildSingleCleanMenu, ui.PopoverMenuButtonOptions{
					At:   ui.AnchorBottomEnd,
					Self: ui.AnchorTopEnd,
				}).Padding(3, 9)
			})

			ui.Column(c).Grow(1).MinHeight(0).Gap(7).Padding(4, 0, 0, 0).Children(func() {
				for prio := 0; prio < 8; prio++ {
					pages := s.memList.PageCountByPriority[prio]
					mb := float64(pages) * pageMB
					frac := clampUnit(float64(pages) / float64(maxBucketPages))

					tag := fmt.Sprintf("P%d", prio)
					roleNote := "普通"
					barCol := t.Accent.Alpha(0.82)
					if prio <= 1 {
						roleNote = "低优"
						if prio == 0 {
							barCol = t.Warning
						} else {
							barCol = t.Accent.Alpha(0.58)
						}
					} else if prio >= 5 {
						roleNote = "常用"
						barCol = t.TextMuted.Alpha(0.52)
					}

					ui.Row(c).Grow(1).AlignItems(ui.Center).Gap(10).Children(func() {
						lbl := ui.Text(c, tag).Width(22).Shrink(0).FontSize(12).FontWeight(600)
						if prio == 0 {
							lbl.TextColor(t.Warning)
						} else if prio >= 5 {
							lbl.TextColor(t.TextMuted)
						}
						ui.Text(c, roleNote).Width(34).Shrink(0).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
						ui.Box(c).Grow(1).MinWidth(40).Children(func() {
							renderThinBar(c, frac, barCol, t.Border.Alpha(0.38), 7)
						})
						ui.Row(c).Width(64).Shrink(0).Justify(ui.End).Children(func() {
							ui.Text(c, fmt.Sprintf("%.0f MB", mb)).FontSize(12).TextColor(t.Text).SingleLine()
						})
					})
				}
			})
		})
	})

	// Row 3: Structured, Plain-Language Status Strip (no "A · B · C" middle-dot chains)
	ui.Row(c).Shrink(0).Padding(10, 14).Radius(10).Background(cardBg(t)).Border(1, t.Border).AlignItems(ui.Center).Gap(12).Children(func() {
		if rep := s.lastReport; rep != nil {
			pillTone := t.Accent
			pillIcon := icoZap
			if rep.Trigger == 1 { // TriggerDeepClean
				pillIcon = icoScissors
				pillTone = t.Success
			}
			statusPill(c, pillIcon, rep.DisplayLabel(), pillTone)
			ui.Text(c, formatReapToast(rep)).FontSize(12).Grow(1).Shrink(1).SingleLine()
		} else {
			statusPill(c, icoShieldChk, "运行中", t.Success)
			autoDesc := "自动清理已关闭"
			if s.cfg.AutoCleanAbovePct >= 60 {
				autoDesc = fmt.Sprintf("内存超过 %d%% 时自动清理", s.cfg.AutoCleanAbovePct)
			}
			ui.Text(c, autoDesc).FontSize(12).TextColor(t.Text).SingleLine()

			ui.Box(c).Width(1).Height(14).Shrink(0).Background(t.Border)

			ecoLabel := "标准后台节能"
			if s.cfg.EcoPriorityClass == config.EcoPriorityIdle {
				ecoLabel = "强力后台节能"
			}
			ui.Text(c, fmt.Sprintf("%s（切至后台 %.0f 秒后生效）", ecoLabel, s.gov.CurrentGraceDuration().Seconds())).
				FontSize(12).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()

			ui.Text(c, fmt.Sprintf("可快速回收缓存 %s", formatBytesMB(p0MB))).
				FontSize(11.5).TextColor(t.TextMuted).SingleLine()
		}
	})
}

// renderQuickPolicyPopover renders a clean floating control panel anchored strictly below
// the Overview header button (never covering the trigger button).
func (s *Shell) renderQuickPolicyPopover(c *ui.Context) {
	t := c.Theme()
	dirty := false

	ui.Column(c).Width(328).Padding(12, 14).Gap(10).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			ui.Icon(c, icoSliders).Size(14, 14).TextColor(t.Accent)
			ui.Text(c, "快捷运行策略").FontSize(13).FontWeight(600)
			ui.Spacer(c)
			moreBtn := ui.ButtonBase(c).Padding(2, 6).Radius(5)
			if moreBtn.Hovered() {
				moreBtn.Background(t.SurfaceHover)
			}
			moreBtn.Children(func() {
				ui.Text(c, "全部设置").FontSize(11.5).TextColor(t.Accent)
			})
			if moreBtn.Clicked() {
				s.quickPolicyOpen = false
				s.setActiveTab(4)
			}
		})

		ui.Divider(c)

		popSwitchRow := func(title, sub string, val *bool) {
			ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
					ui.Text(c, title).FontSize(12.5).FontWeight(500).SingleLine()
					if sub != "" {
						ui.Text(c, sub).FontSize(11).TextColor(t.TextMuted).SingleLine()
					}
				})
				if ui.Switch(c, val).Label(title).Changed() {
					dirty = true
				}
			})
		}

		popSwitchRow("插电时启用后台节能", "关闭后插电仅执行黑名单规则", &s.cfg.ACBackgroundEco)
		popSwitchRow("离电关闭 CPU 睿频", "使用电池时显著降低机身发热和功耗", &s.cfg.DisableCPUBoostOnDC)
		hzSub := "使用电池时自动降为 60Hz，插电自动恢复"
		if s.displayHz > 0 {
			hzSub = fmt.Sprintf("当前屏幕 %d Hz，插电自动恢复", s.displayHz)
		}
		popSwitchRow("离电降为 60Hz 刷新率", hzSub, &s.cfg.Auto60HzOnDC)
		popSwitchRow("黑名单前台也保持节能", "开启后黑名单软件在前台同样受限速保护", &s.cfg.BlacklistThrottleForeground)

		hkOn := s.cfg.HouseKeepingIntervalSec > 0
		hkSub := "定期接管未切换窗口时新启动的后台软件"
		if hkOn {
			hkSub = fmt.Sprintf("当前每 %d 秒自动巡检一次", s.cfg.HouseKeepingIntervalSec)
		}
		ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
				ui.Text(c, "后台定时巡检").FontSize(12.5).FontWeight(500).SingleLine()
				ui.Text(c, hkSub).FontSize(11).TextColor(t.TextMuted).SingleLine()
			})
			if ui.Switch(c, &hkOn).Label("后台定时巡检").Changed() {
				if hkOn {
					s.cfg.HouseKeepingIntervalSec = 30
				} else {
					s.cfg.HouseKeepingIntervalSec = 0
				}
				dirty = true
			}
		})
	})

	if dirty {
		s.commitQuickConfigChange()
	}
}

func (s *Shell) renderHistorySparkline(c *ui.Context, loadCol ui.Color) {
	t := c.Theme()

	ui.Box(c).Grow(1).MinHeight(50).FillWidth().Radius(8).Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(r, t.Border.Alpha(0.20), 8)
		if r.W <= 12 || r.H <= 12 {
			return
		}
		padX := float32(8)
		padY := float32(7)
		innerW := r.W - padX*2
		innerH := r.H - padY*2

		gridCol := t.Border.Alpha(0.45)
		for _, frac := range []float32{0.25, 0.50, 0.75} {
			gy := r.Y + padY + innerH*frac
			p.Fill(ui.Rect{X: r.X + padX, Y: gy, W: innerW, H: 1}, gridCol, 0)
		}

		slotW := innerW / float32(historyRingLen)
		barW := slotW - 2.0
		if barW < 2.0 {
			barW = 2.0
		}

		barCol := loadCol.Alpha(0.78)
		p0Col := t.Warning.Alpha(0.88)

		cnt := s.historyCnt
		startSlot := historyRingLen - cnt
		for i := 0; i < cnt; i++ {
			ringIdx := (s.historyHead - cnt + i + historyRingLen) % historyRingLen
			loadPct := float32(s.loadHistory[ringIdx]) / 100.0
			p0Pct := float32(s.p0History[ringIdx]) / 100.0

			x := r.X + padX + float32(startSlot+i)*slotW
			hLoad := innerH * loadPct
			if hLoad < 3 {
				hLoad = 3
			}
			p.Fill(ui.Rect{X: x, Y: r.Y + padY + (innerH - hLoad), W: barW, H: hLoad}, barCol, 2)

			if p0Pct > 0.004 {
				hP0 := innerH * p0Pct
				if hP0 < 3.5 {
					hP0 = 3.5
				}
				if hP0 > hLoad {
					hP0 = hLoad
				}
				p.Fill(ui.Rect{X: x, Y: r.Y + padY + (innerH - hP0), W: barW, H: hP0}, p0Col, 1.5)
			}
		}
	})
}

func renderThinBar(c *ui.Context, frac float64, fillCol, trackCol ui.Color, height float32) {
	f := float32(clampUnit(frac))
	rad := height / 2
	ui.Box(c).Height(height).FillWidth().Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(r, trackCol, rad)
		w := r.W * f
		if f > 0 && w < height {
			w = height
		}
		if w > r.W {
			w = r.W
		}
		if w > 0 {
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: w, H: r.H}, fillCol, rad)
		}
	})
}

func legendDot(c *ui.Context, col ui.Color, label string) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Gap(5).Children(func() {
		ui.Box(c).Size(7, 7).Radius(4).Background(col)
		ui.Text(c, label).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
	})
}

func metricRow(c *ui.Context, label string, value string) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).SingleLine()
		ui.Spacer(c)
		ui.Text(c, value).FontSize(12.5).FontWeight(600).SingleLine()
	})
}
