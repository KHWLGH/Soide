//go:build windows && amd64

package ui

import (
	"fmt"
	"strconv"
	"strings"
	"soide/internal/config"
	"soide/internal/winapi"

	"github.com/egoist/mygo/ui"
)

type trayActionOption struct {
	ID    string
	Label string
}

var trayActionOptions = []trayActionOption{
	{ID: config.TrayActionFlyout, Label: "弹出托盘面板"},
	{ID: config.TrayActionWindow, Label: "打开主窗口"},
	{ID: config.TrayActionQuickClean, Label: "快速清理"},
	{ID: config.TrayActionDeepClean, Label: "深度清理"},
	{ID: config.TrayActionTogglePause, Label: "暂停 / 恢复优化"},
	{ID: config.TrayActionNone, Label: "无操作"},
}

var trayActionLabels = []string{
	"弹出托盘面板",
	"打开主窗口",
	"快速清理",
	"深度清理",
	"暂停 / 恢复优化",
	"无操作",
}

func trayActionToLabel(id string) string {
	for _, opt := range trayActionOptions {
		if opt.ID == id {
			return opt.Label
		}
	}
	return trayActionOptions[0].Label
}

func labelToTrayAction(label string) string {
	for _, opt := range trayActionOptions {
		if opt.Label == label {
			return opt.ID
		}
	}
	return config.TrayActionFlyout
}

func formatIntervalDesc(mins int) string {
	if mins <= 0 {
		return ""
	}
	if mins < 60 {
		return fmt.Sprintf("每 %d 分钟自动清理", mins)
	}
	h, m := mins/60, mins%60
	if m == 0 {
		return fmt.Sprintf("每 %d 小时自动清理", h)
	}
	return fmt.Sprintf("每 %d 小时 %d 分钟自动清理", h, m)
}

func parseCustomIntervalMinutes(raw string) (int, bool) {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v < 1 || v > 1440 {
		return 0, false
	}
	return v, true
}

func (s *Shell) renderSettingsTab(c *ui.Context) {
	t := c.Theme()
	dirty := false
	dirtyDebounced := false
	resetDefaults := false
	trayVisualDirty := false
	vibrancyChanged := false

	ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
		ui.Column(c).FillWidth().Padding(0, 6, 12, 0).Gap(16).Children(func() {
			// 1. General & Tray
			settingSection(c, icoRocket, "常规与托盘", func() {
				settingRow(c, "开机自动启动", "", s.autostartErr, func() {
					if ui.Switch(c, &s.autostartEnabled).Label("开机自动启动").Disabled(s.autostartBusy.Load()).Changed() {
						s.setAutostartAsync(s.autostartEnabled)
					}
				})

				ui.Divider(c)

				settingRow(c, "启动时最小化到托盘", "", "", func() {
					if ui.Switch(c, &s.cfg.StartMinimized).Label("启动时最小化到托盘").Changed() {
						dirty = true
					}
				})

				ui.Divider(c)

				vibIdx := 0
				if s.cfg.UIVibrancyMode == config.UIVibrancySolid {
					vibIdx = 1
				}
				settingRow(c, "界面透明材质", "关闭系统模糊可显著提升核显与高刷屏上的滚动流畅度", "", func() {
					prev := vibIdx
					ui.Segmented(c, &vibIdx, "系统模糊", "高性能纯色")
					if vibIdx != prev {
						if vibIdx == 1 {
							s.cfg.UIVibrancyMode = config.UIVibrancySolid
						} else {
							s.cfg.UIVibrancyMode = config.UIVibrancyAuto
						}
						dirty = true
						vibrancyChanged = true
					}
				})

				ui.Divider(c)

				settingRow(c, "快速清理快捷键", "留空并应用可禁用全局快捷键", s.hotkeyErr, func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						submitted := ui.TextInput(c, &s.hotkeyEdit).Placeholder("留空禁用，默认 Ctrl+Alt+M").Width(160).Submitted()
						clicked := iconLabelButton(c, icoCheck, "应用", false).Clicked()
						if submitted || clicked {
							candidate := strings.TrimSpace(s.hotkeyEdit)
							if s.rebindGlobalHotkey(candidate) {
								s.cfg.GlobalHotkey = candidate
								s.cfg.Normalize()
								s.hotkeyEdit = s.cfg.GlobalHotkey
								dirty = true
								if s.cfg.GlobalHotkey == "" {
									c.Toast("已禁用全局快捷键")
								} else {
									c.Toast(fmt.Sprintf("快捷键已设为 %s", s.cfg.GlobalHotkey))
								}
							}
						}
					})
				})

				ui.Divider(c)

				leftActionLabel := trayActionToLabel(s.cfg.TrayLeftClickAction)
				settingRow(c, "托盘图标单击", "", "", func() {
					if ui.Select(c, &leftActionLabel, trayActionLabels).Width(156).Changed() {
						s.cfg.TrayLeftClickAction = labelToTrayAction(leftActionLabel)
						dirty = true
					}
				})

				ui.Divider(c)

				midActionLabel := trayActionToLabel(s.cfg.TrayMiddleClickAction)
				settingRow(c, "托盘图标中键", "", "", func() {
					if ui.Select(c, &midActionLabel, trayActionLabels).Width(156).Changed() {
						s.cfg.TrayMiddleClickAction = labelToTrayAction(midActionLabel)
						dirty = true
					}
				})

				ui.Divider(c)

				traySec := float64(s.cfg.TrayRefreshSeconds)
				settingSliderRow(c, "托盘读数刷新频率", "控制托盘图标与高内存阈值检测频率（不影响抗卡顿守护响应，息屏自动冻结）", fmt.Sprintf("%d 秒", s.cfg.TrayRefreshSeconds), &traySec, 1, 30, 1, func() {
					s.cfg.TrayRefreshSeconds = int(traySec)
					dirtyDebounced = true
				})

				ui.Divider(c)

				warnVal := float64(s.cfg.TrayWarnPct)
				settingSliderRow(c, "内存偏高警告阈值", "托盘与界面进度条切换为琥珀色提示", fmt.Sprintf("%d%%", s.cfg.TrayWarnPct), &warnVal, 50, 90, 1, func() {
					s.cfg.TrayWarnPct = int(warnVal)
					if s.cfg.TrayDangerPct < s.cfg.TrayWarnPct+5 {
						s.cfg.TrayDangerPct = min(98, s.cfg.TrayWarnPct+5)
					}
					dirtyDebounced = true
					trayVisualDirty = true
				})

				ui.Divider(c)

				dangerVal := float64(s.cfg.TrayDangerPct)
				settingSliderRow(c, "内存过高危险阈值", "托盘与界面进度条切换为红色告警", fmt.Sprintf("%d%%", s.cfg.TrayDangerPct), &dangerVal, 60, 98, 1, func() {
					s.cfg.TrayDangerPct = int(dangerVal)
					if s.cfg.TrayWarnPct > s.cfg.TrayDangerPct-5 {
						s.cfg.TrayWarnPct = max(50, s.cfg.TrayDangerPct-5)
					}
					dirtyDebounced = true
					trayVisualDirty = true
				})

				ui.Divider(c)

				settingRow(c, "后台驻留系统通知", "窗口关闭时通过 Windows 通知反馈清理结果", "", func() {
					ui.Row(c).AlignItems(ui.Center).Gap(12).Children(func() {
						ui.Text(c, "手动清理").FontSize(12).TextColor(t.TextMuted).SingleLine()
						if ui.Switch(c, &s.cfg.NotifyOnManualClean).Label("手动清理通知").Changed() {
							dirty = true
						}
						ui.Text(c, "自动清理").FontSize(12).TextColor(t.TextMuted).SingleLine()
						if ui.Switch(c, &s.cfg.NotifyOnAutoClean).Label("自动清理通知").Changed() {
							dirty = true
						}
						ui.Text(c, "静音").FontSize(12).TextColor(t.TextMuted).SingleLine()
						if ui.Switch(c, &s.cfg.NotifySilent).Label("静音通知").Changed() {
							dirty = true
						}
					})
				})
			})

			// 2. Power & Energy Saving (Energy Star X parity + high customizability)
			settingSection(c, icoBattery, "电源与节能", func() {
				settingRow(c, "快捷节能方案", "一键切换常用后台调度策略，下方各项仍可自由微调", "", func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						if iconLabelButton(c, icoZap, "流畅优先", false).Padding(4, 9).
							Tooltip("开启 ProBalance 动态抗卡顿 + 缓存自动防卡顿 + 全屏高精度定时器，专注前台跟手流畅").Clicked() {
							s.cfg.EnableProBalance = true
							s.cfg.EnableISLCGuard = true
							s.cfg.EnableGameTimerBoost = true
							s.cfg.EcoPriorityClass = config.EcoPriorityBelowNormal
							s.cfg.EcoCPUCeilingPct = 0
							s.cfg.HouseKeepingIntervalSec = 30
							dirty = true
							c.Toast("已应用「流畅优先」方案")
						}
						if iconLabelButton(c, icoSparkles, "强力省电", false).Padding(4, 9).
							Tooltip("低优先级 + 效率模式，不限 CPU 门槛，每 20 秒自动巡检").Clicked() {
							s.cfg.EcoPriorityClass = config.EcoPriorityIdle
							s.cfg.EcoCPUCeilingPct = 0
							s.cfg.HouseKeepingIntervalSec = 20
							s.cfg.ACBackgroundEco = true
							dirty = true
							c.Toast("已应用「强力省电」方案")
						}
						if iconLabelButton(c, icoLeaf, "均衡默认", false).Padding(4, 9).
							Tooltip("低于正常优先级 + 效率模式，不限 CPU 门槛，每 30 秒巡检").Clicked() {
							s.cfg.EcoPriorityClass = config.EcoPriorityBelowNormal
							s.cfg.EcoCPUCeilingPct = 0
							s.cfg.HouseKeepingIntervalSec = 30
							dirty = true
							c.Toast("已应用「均衡默认」方案")
						}
						if iconLabelButton(c, icoShield, "后台保护", false).Padding(4, 9).
							Tooltip("低于正常优先级，跳过超过 5% CPU 的后台任务，每 60 秒巡检").Clicked() {
							s.cfg.EcoPriorityClass = config.EcoPriorityBelowNormal
							s.cfg.EcoCPUCeilingPct = 5
							s.cfg.HouseKeepingIntervalSec = 60
							dirty = true
							c.Toast("已应用「后台保护」方案（>5% CPU 后台任务免降速）")
						}
					})
				})

				ui.Divider(c)

				settingRow(c, "动态抗卡顿守护 (ProBalance)", "系统 CPU 繁忙时瞬间压制高负载后台进程的 CPU 与磁盘 I/O，负载回落自动恢复", "", func() {
					if ui.Switch(c, &s.cfg.EnableProBalance).Label("动态抗卡顿守护").Changed() {
						dirty = true
					}
				})

				ui.Divider(c)

				settingRow(c, "全屏游戏高精度定时器", "插电且全屏游戏/视频时自动启用 1ms 系统时钟，退出或拔电自动恢复", "", func() {
					if ui.Switch(c, &s.cfg.EnableGameTimerBoost).Label("全屏游戏高精度定时器").Changed() {
						dirty = true
					}
				})

				ui.Divider(c)

				prioIdx := 0
				if s.cfg.EcoPriorityClass == config.EcoPriorityIdle {
					prioIdx = 1
				}
				settingRow(c, "后台节能强度", "与系统效率模式叠加生效；强力档使用最低调度优先级", "", func() {
					prev := prioIdx
					ui.Segmented(c, &prioIdx, "标准（低于正常）", "强力（低优先级）")
					if prioIdx != prev {
						if prioIdx == 1 {
							s.cfg.EcoPriorityClass = config.EcoPriorityIdle
						} else {
							s.cfg.EcoPriorityClass = config.EcoPriorityBelowNormal
						}
						dirty = true
					}
				})

				ui.Divider(c)

				cpuCeil := s.cfg.EcoCPUCeilingPct
				cpuCeilLabel := fmt.Sprintf("< %.0f%%", cpuCeil)
				if cpuCeil <= 0 {
					cpuCeilLabel = "不限"
				}
				settingSliderRow(c, "后台高 CPU 保护门槛", "设为「不限」时所有非白名单后台进程均参与节能；设值可保护后台编译与渲染", cpuCeilLabel, &cpuCeil, 0, 50, 1, func() {
					s.cfg.EcoCPUCeilingPct = cpuCeil
					dirtyDebounced = true
				})

				ui.Divider(c)

				hkSec := float64(s.cfg.HouseKeepingIntervalSec)
				hkLabel := fmt.Sprintf("%d 秒", s.cfg.HouseKeepingIntervalSec)
				if s.cfg.HouseKeepingIntervalSec == 0 {
					hkLabel = "关闭"
				}
				settingSliderRow(c, "后台定时巡检", "定期接管未切换窗口时新启动的后台进程与黑名单程序", hkLabel, &hkSec, 0, 300, 10, func() {
					s.cfg.HouseKeepingIntervalSec = int(hkSec)
					dirtyDebounced = true
				})

				ui.Divider(c)

				acEcoDesc := ""
				if !s.cfg.ACBackgroundEco {
					acEcoDesc = "已关闭，插电时仅对黑名单进程强制节能"
				}
				settingRow(c, "插电开启后台节能", acEcoDesc, "", func() {
					ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
						if s.cfg.ACBackgroundEco {
							ui.Row(c).Width(48).Shrink(0).Justify(ui.End).Children(func() {
								ui.Text(c, fmt.Sprintf("%.0f 秒", s.cfg.ACGraceSeconds)).FontSize(12.5).FontWeight(600).TextColor(t.Accent).SingleLine()
							})
							if ui.StepSlider(c, &s.cfg.ACGraceSeconds, 15, 180, 15).Label("插电后台节能延迟").Width(132).Changed() {
								if s.cfg.DCGraceSeconds > s.cfg.ACGraceSeconds {
									s.cfg.DCGraceSeconds = s.cfg.ACGraceSeconds
								}
								dirtyDebounced = true
							}
						}
						if ui.Switch(c, &s.cfg.ACBackgroundEco).Label("插电开启后台节能").Changed() {
							dirty = true
							if !s.cfg.ACBackgroundEco {
								c.Toast("已关闭插电后台节能，并恢复非黑名单进程")
							}
						}
					})
				})

				ui.Divider(c)

				settingRow(c, "拔电自动切为最佳能效", "插电或退出自动恢复", "", func() {
					if ui.Switch(c, &s.cfg.AutoBatteryOverlay).Label("拔电自动切为最佳能效").Changed() {
						dirty = true
					}
				})

				ui.Divider(c)

				settingRow(c, "电池模式关闭 CPU 睿频", "明显降低功耗与发热", "", func() {
					if ui.Switch(c, &s.cfg.DisableCPUBoostOnDC).Label("电池模式关闭 CPU 睿频").Changed() {
						dirty = true
					}
				})

				ui.Divider(c)

				cpuMax := float64(s.cfg.DCMaxCPUStatePct)
				cpuMaxLabel := fmt.Sprintf("%d%%", s.cfg.DCMaxCPUStatePct)
				if s.cfg.DCMaxCPUStatePct >= 100 {
					cpuMaxLabel = "不限"
				}
				settingSliderRow(c, "电池模式 CPU 最大性能", "", cpuMaxLabel, &cpuMax, 50, 100, 5, func() {
					s.cfg.DCMaxCPUStatePct = int(cpuMax)
					dirtyDebounced = true
				})

				ui.Divider(c)

				hzDesc := "插电自动恢复原刷新率"
				if s.displayHz > 0 {
					hzDesc = fmt.Sprintf("当前 %d Hz，插电自动恢复", s.displayHz)
				}
				settingRow(c, "电池模式屏幕降为 60Hz", hzDesc, "", func() {
					if ui.Switch(c, &s.cfg.Auto60HzOnDC).Label("电池模式屏幕降为 60Hz").Changed() {
						dirty = true
					}
				})

				ui.Divider(c)

				settingRow(c, "息屏后前台应用切入节能", "亮屏瞬间自动恢复", "", func() {
					if ui.Switch(c, &s.cfg.ScreenOffHibernate).Label("息屏后前台应用切入节能").Changed() {
						dirty = true
					}
				})

				ui.Divider(c)

				settingSliderRow(c, "电池后台节能延迟", "", fmt.Sprintf("%.0f 秒", s.cfg.DCGraceSeconds), &s.cfg.DCGraceSeconds, 3, 30, 1, func() {
					if s.cfg.DCLowBatGraceSeconds > s.cfg.DCGraceSeconds {
						s.cfg.DCLowBatGraceSeconds = s.cfg.DCGraceSeconds
					}
					dirtyDebounced = true
				})

				ui.Divider(c)

				settingSliderRow(c, "低电量后台节能延迟", "电量 ≤ 20% 时生效", fmt.Sprintf("%.0f 秒", s.cfg.DCLowBatGraceSeconds), &s.cfg.DCLowBatGraceSeconds, 1, 15, 1, func() {
					if s.cfg.DCLowBatGraceSeconds > s.cfg.DCGraceSeconds {
						s.cfg.DCGraceSeconds = s.cfg.DCLowBatGraceSeconds
					}
					dirtyDebounced = true
				})
			})

			// 3. Auto Clean Triggers
			settingSection(c, icoClock, "自动清理", func() {
				autoPctEnabled := s.cfg.AutoCleanAbovePct >= 60
				autoPctVal := float64(s.cfg.AutoCleanAbovePct)
				if autoPctVal < 60 {
					autoPctVal = 82
				}
				settingRow(c, "内存占用过高时自动清理", "全屏游戏期间不打扰", "", func() {
					ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
						if autoPctEnabled {
							ui.Row(c).Width(42).Shrink(0).Justify(ui.End).Children(func() {
								ui.Text(c, fmt.Sprintf("%d%%", s.cfg.AutoCleanAbovePct)).FontSize(12.5).FontWeight(600).TextColor(t.Accent).SingleLine()
							})
							if ui.StepSlider(c, &autoPctVal, 60, 95, 1).Label("自动清理阈值").Width(132).Changed() {
								s.cfg.AutoCleanAbovePct = int(autoPctVal)
								dirtyDebounced = true
							}
						}
						if ui.Switch(c, &autoPctEnabled).Label("开启自动清理").Changed() {
							if autoPctEnabled {
								s.cfg.AutoCleanAbovePct = int(autoPctVal)
							} else {
								s.cfg.AutoCleanAbovePct = 0
							}
							dirty = true
						}
					})
				})

				ui.Divider(c)

				intervalEnabled := s.cfg.AutoCleanIntervalMin > 0
				settingRow(c, "定时清理", formatIntervalDesc(s.cfg.AutoCleanIntervalMin), "", func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						if intervalEnabled {
							submitted := ui.TextInput(c, &s.intervalMinEdit).Placeholder("30").Width(58).Submitted()
							stepVal := float64(s.cfg.AutoCleanIntervalMin)
							if ui.Stepper(c, &stepVal, 1, 1440, 1).Label("定时清理间隔").Changed() {
								mins := int(stepVal)
								s.cfg.AutoCleanIntervalMin = mins
								s.intervalMinEdit = strconv.Itoa(mins)
								dirty = true
							}
							ui.Text(c, "分钟").FontSize(12.5).TextColor(t.TextMuted).SingleLine()
							clicked := iconLabelButton(c, icoCheck, "应用", false).Clicked()
							if submitted || clicked {
								if mins, ok := parseCustomIntervalMinutes(s.intervalMinEdit); ok {
									s.cfg.AutoCleanIntervalMin = mins
									s.intervalMinEdit = strconv.Itoa(mins)
									dirty = true
									c.Toast(formatIntervalDesc(mins))
								} else {
									s.intervalMinEdit = strconv.Itoa(s.cfg.AutoCleanIntervalMin)
									c.Toast("请输入 1–1440 之间的分钟数")
								}
							}
						}
						if ui.Switch(c, &intervalEnabled).Label("开启定时清理").Changed() {
							if intervalEnabled {
								mins, ok := parseCustomIntervalMinutes(s.intervalMinEdit)
								if !ok {
									mins = 30
								}
								s.cfg.AutoCleanIntervalMin = mins
								s.intervalMinEdit = strconv.Itoa(mins)
							} else {
								s.cfg.AutoCleanIntervalMin = 0
							}
							dirty = true
						}
					})
				})

				ui.Divider(c)

				settingRow(c, "缓存过多时自动释放", fmt.Sprintf("当待机缓存达到 %.0f MB 且空闲内存不足 %.0f MB 时自动释放，减少卡顿", s.cfg.ISLCStandbyMB, s.cfg.ISLCFreeBelowMB), "", func() {
					if ui.Switch(c, &s.cfg.EnableISLCGuard).Label("缓存过多自动释放").Changed() {
						dirty = true
					}
				})

				if s.cfg.EnableISLCGuard {
					ui.Divider(c)
					settingSliderRow(c, "待机缓存触发值", "", fmt.Sprintf("%.0f MB", s.cfg.ISLCStandbyMB), &s.cfg.ISLCStandbyMB, 1024, 16384, 512, func() { dirtyDebounced = true })
					ui.Divider(c)
					settingSliderRow(c, "空闲内存下限", "", fmt.Sprintf("%.0f MB", s.cfg.ISLCFreeBelowMB), &s.cfg.ISLCFreeBelowMB, 256, 8192, 256, func() { dirtyDebounced = true })
				}

				ui.Divider(c)

				settingRow(c, "自动释放 WSL2 内存", fmt.Sprintf("超过 %.0f MB 时触发（仅限已运行发行版）", s.cfg.WSLThresholdMB), "", func() {
					if ui.Switch(c, &s.cfg.AutoCleanWSL).Label("自动释放 WSL2 内存").Changed() {
						dirty = true
					}
				})

				if s.cfg.AutoCleanWSL {
					ui.Divider(c)
					settingSliderRow(c, "WSL2 触发阈值", "", fmt.Sprintf("%.0f MB", s.cfg.WSLThresholdMB), &s.cfg.WSLThresholdMB, 512, 8192, 256, func() { dirtyDebounced = true })
				}
			})

			// 4. Compact 2-Column 9-Area Cleaning Card (full Mem Reduct v3.5.2+ parity)
			settingSection(c, icoMemory, "快速清理项目（深度清理包含全部 9 项）", func() {
				ui.Column(c).Padding(12, 16).Gap(10).Children(func() {
					compactTogglePair(c,
						"后台进程工作集", &s.cfg.CleanAreas.WorkingSets,
						"系统工作集（内核）", &s.cfg.CleanAreas.SystemWorkingSet,
						&dirty,
					)
					ui.Divider(c)
					compactTogglePair(c,
						"系统文件缓存", &s.cfg.CleanAreas.SystemFileCache,
						"修改的文件缓存（刷盘）", &s.cfg.CleanAreas.ModifiedFileCache,
						&dirty,
					)
					ui.Divider(c)
					compactTogglePair(c,
						"低优先级待机缓存", &s.cfg.CleanAreas.StandbyLow,
						"全部待机缓存（强力）", &s.cfg.CleanAreas.StandbyAll,
						&dirty,
					)
					ui.Divider(c)
					compactTogglePair(c,
						"待写入内存页（后台异步）", &s.cfg.CleanAreas.ModifiedList,
						"注册表缓存（后台异步）", &s.cfg.CleanAreas.RegistryCache,
						&dirty,
					)
					ui.Divider(c)
					ui.Row(c).AlignItems(ui.Center).Gap(12).Children(func() {
						ui.Text(c, "合并重复内存页（后台异步）").FontSize(12.5).Grow(1).SingleLine()
						if ui.Switch(c, &s.cfg.CleanAreas.CombinePages).Label("合并重复内存页").Changed() {
							dirty = true
						}
					})
				})
			})

			// 5. Rules Shortcut & Data
			settingSection(c, icoShield, "名单与数据", func() {
				ruleSummary := fmt.Sprintf("已配置白名单 %d 条，黑名单 %d 条，内存限额 %d 项",
					len(s.cfg.WhitelistRules), len(s.cfg.BlacklistRules), len(s.cfg.ProcessMemoryCapsMB))
				settingRow(c, "白名单 / 黑名单与限额管理", ruleSummary, "", func() {
					if iconLabelButton(c, icoShieldChk, "打开名单管理", false).Clicked() {
						s.setActiveTab(2)
						s.refreshRuleMatchCacheAsync()
					}
				})

				ui.Divider(c)

				settingRow(c, "配置与日志目录", s.cfgDir, "", func() {
					if iconLabelButton(c, icoFolder, "打开", false).Clicked() {
						if err := winapi.OpenFolderInExplorer(s.cfgDir); err != nil {
							c.Toast(fmt.Sprintf("打开失败: %v", err))
						}
					}
				})

				ui.Divider(c)

				settingRow(c, "恢复默认设置", "保留白名单、黑名单、内置保护调整与限额规则", "", func() {
					if iconLabelButton(c, icoRotateCcw, "重置", false).Clicked() {
						resetDefaults = true
					}
				})
			})
		})
	})

	if resetDefaults {
		keepWL := s.cfg.WhitelistRules
		keepBL := s.cfg.BlacklistRules
		keepDisCore := s.cfg.DisabledCoreWhitelist
		keepCaps := s.cfg.ProcessMemoryCapsMB
		keepPath := s.cfg.LastRegisteredExePath
		prevVib := s.cfg.UIVibrancyMode
		s.cfg = config.Default()
		s.cfg.WhitelistRules = keepWL
		s.cfg.BlacklistRules = keepBL
		s.cfg.DisabledCoreWhitelist = keepDisCore
		s.cfg.ProcessMemoryCapsMB = keepCaps
		s.cfg.LastRegisteredExePath = keepPath
		s.intervalMinEdit = "30"
		if s.rebindGlobalHotkey(s.cfg.GlobalHotkey) {
			s.hotkeyEdit = s.cfg.GlobalHotkey
		} else if s.activeHotkey != "" {
			s.cfg.GlobalHotkey = s.activeHotkey
			s.hotkeyEdit = s.activeHotkey
		}
		dirty = true
		trayVisualDirty = true
		if prevVib != s.cfg.UIVibrancyMode {
			vibrancyChanged = true
		}
		c.Toast("已恢复默认设置")
	}

	if dirty || dirtyDebounced {
		debounce := sliderCommitDebounce
		if dirty {
			debounce = 0
		}
		s.commitConfig(debounce, trayVisualDirty, func(msg string) {
			c.Toast(msg)
		})
		if vibrancyChanged {
			s.applyVibrancyPreferenceChange()
		}
	}
}

func compactTogglePair(c *ui.Context, l1 string, v1 *bool, l2 string, v2 *bool, dirty *bool) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Gap(16).Children(func() {
		ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, l1).FontSize(12.5).Grow(1).Shrink(1).SingleLine()
			if ui.Switch(c, v1).Label(l1).Changed() {
				*dirty = true
			}
		})
		ui.Box(c).Width(1).Height(18).Background(t.Border.Alpha(0.7))
		ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, l2).FontSize(12.5).Grow(1).Shrink(1).SingleLine()
			if ui.Switch(c, v2).Label(l2).Changed() {
				*dirty = true
			}
		})
	})
}

func settingSection(c *ui.Context, icon *ui.SVG, title string, content func()) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(7).Children(func() {
		ui.Row(c).Padding(0, 4).AlignItems(ui.Center).Gap(7).Children(func() {
			if icon != nil {
				ui.Icon(c, icon).Size(14, 14).TextColor(t.Accent)
			}
			ui.Text(c, title).FontSize(12.5).FontWeight(600).TextColor(t.Text)
		})
		ui.Column(c).FillWidth().Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(content)
	})
}

func settingRow(c *ui.Context, title, desc, errMsg string, control func()) {
	t := c.Theme()
	ui.Row(c).Padding(10, 16).AlignItems(ui.Center).Gap(16).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, title).FontSize(13).FontWeight(500)
			if desc != "" {
				ui.Text(c, desc).FontSize(11.5).TextColor(t.TextMuted)
			}
			if errMsg != "" {
				ui.Text(c, errMsg).FontSize(11.5).TextColor(t.Danger)
			}
		})
		ui.Row(c).Shrink(0).AlignItems(ui.Center).Children(control)
	})
}

func settingSliderRow(c *ui.Context, title, desc, valText string, value *float64, minVal, maxVal, step float64, onChange func()) {
	t := c.Theme()
	settingRow(c, title, desc, "", func() {
		ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Row(c).Width(56).Shrink(0).Justify(ui.End).Children(func() {
				ui.Text(c, valText).FontSize(12.5).FontWeight(600).TextColor(t.Accent).SingleLine()
			})
			if ui.StepSlider(c, value, minVal, maxVal, step).Label(title).Width(152).Changed() {
				if onChange != nil {
					onChange()
				}
			}
		})
	})
}
