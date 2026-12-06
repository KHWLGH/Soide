//go:build windows && amd64

package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"veilmem/internal/config"
	"veilmem/internal/winapi"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func (s *Shell) renderAboutTab(c *ui.Context) {
	t := c.Theme()

	totalGB := float64(s.memStatus.TotalPhys) / (1024 * 1024 * 1024)
	memText := "未知"
	if totalGB > 0.1 {
		memText = fmt.Sprintf("%.1f GB", totalGB)
	}
	elevText := "标准用户权限"
	if s.isElevated {
		elevText = "管理员完整权限"
	}
	logPath := config.LogPath()
	cfgDir := filepath.Dir(s.cfgPath)
	if cfgDir == "" || cfgDir == "." {
		cfgDir = config.DataDir()
	}

	ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Gap(12).Children(func() {
			// Card 1: Brand Hero + Quick Diagnostics & Folder Actions
			ui.Column(c).FillWidth().Padding(16, 18).Gap(12).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(14).Children(func() {
					ui.Box(c).Size(52, 52).Shrink(0).Radius(12).
						Background(t.Accent.Alpha(0.14)).Border(1, t.Accent.Alpha(0.28)).Center().Children(func() {
						ui.Icon(c, icoBrand).Size(28, 28).TextColor(t.Accent)
					})

					ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, "VeilMem").FontSize(19).Bold().SingleLine()
							statusPill(c, nil, "v"+AppVersion, t.Accent)
							if s.isElevated {
								statusPill(c, icoShieldChk, "管理员模式", t.Success)
							} else {
								statusPill(c, icoAlert, "标准权限", t.Warning)
							}
						})
						ui.Text(c, "面向 Windows 10 / 11 的纯原生内存治理、后台节能与内存限额工具。").
							FontSize(12.5).TextColor(t.TextMuted)
					})

					if iconLabelButton(c, icoCopy, "复制环境信息", false).Padding(6, 12).
						Tooltip("复制版本、运行环境与规则概况到剪贴板，便于反馈问题").Clicked() {
						diag := s.buildAboutDiagnosticsText(memText, elevText, logPath)
						mygo.Clipboard.WriteText(diag)
						c.Toast("已复制运行环境信息到剪贴板")
					}
				})

				ui.Divider(c)

				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					if iconLabelButton(c, icoFolder, "打开配置目录", false).Padding(5, 11).Clicked() {
						if err := winapi.OpenFolderInExplorer(cfgDir); err != nil {
							c.Toast("无法打开配置目录: " + err.Error())
						}
					}
					if iconLabelButton(c, icoFileText, "查看运行日志", false).Padding(5, 11).Clicked() {
						if _, statErr := os.Stat(logPath); statErr != nil {
							c.Toast("当前尚未生成运行日志文件")
						} else if err := winapi.OpenFolderInExplorer(logPath); err != nil {
							c.Toast("无法打开日志文件: " + err.Error())
						}
					}

					ui.Spacer(c)

					if strings.TrimSpace(s.cfg.GlobalHotkey) != "" {
						ui.Text(c, fmt.Sprintf("全局快速清理快捷键：%s", s.cfg.GlobalHotkey)).
							FontSize(11.5).TextColor(t.TextMuted).SingleLine()
					}
				})
			})

			// Card Row 2: Runtime Environment + Safety & Design Principles
			ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Stretch).Children(func() {
				// Left Card: Runtime & File Locations
				ui.Column(c).Grow(1).MinWidth(0).Padding(14, 16).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
						ui.Icon(c, icoCpu).Size(15, 15).TextColor(t.Accent)
						ui.Text(c, "运行环境").FontSize(13.5).FontWeight(600)
					})
					ui.Divider(c)

					metricRow(c, "软件版本", "v"+AppVersion)
					metricRow(c, "运行架构", fmt.Sprintf("Windows %s（原生单文件）", runtime.GOARCH))
					metricRow(c, "图形引擎", "Direct3D 11 与云母材质")
					metricRow(c, "编译运行时", runtime.Version())
					metricRow(c, "系统物理内存", memText)
					metricRow(c, "运行权限", elevText)

					ui.Divider(c)

					aboutPathRow(c, "配置文件", s.cfgPath)
					aboutPathRow(c, "日志文件", logPath)
				})

				// Right Card: Safety & Design Guarantees
				ui.Column(c).Grow(1).MinWidth(0).Padding(14, 16).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
						ui.Icon(c, icoShieldChk).Size(15, 15).TextColor(t.Success)
						ui.Text(c, "安全与设计原则").FontSize(13.5).FontWeight(600)
					})
					ui.Divider(c)

					aboutPrincipleItem(c, icoRotateCcw, t.Accent, "退出无损回滚",
						"退出或暂停时自动撤销所有进程节能、内存限额与刷新率调整，不留系统残留。")
					aboutPrincipleItem(c, icoGamepad, t.Success, "前台与影音智能避让",
						"自动识别活动窗口、全屏游戏与全部音频播放或录制会话，不打断正常体验。")
					aboutPrincipleItem(c, icoLock, t.Warning, "纯本地离线运行",
						"配置与活动记录仅保存在本机，不发起联网请求，无广告推送与遥测上报。")
					aboutPrincipleItem(c, icoZap, t.Accent, "原生轻量低耗驻留",
						"无 WebView 运行时开销，关闭窗口驻留托盘时保持极低内存，息屏自动休眠。")
				})
			})

			// Card Row 3: CLI Arguments + Open Source Acknowledgements
			ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Stretch).Children(func() {
				// Left Card: Command-Line Switches
				ui.Column(c).Grow(1).MinWidth(0).Padding(14, 16).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
						ui.Icon(c, icoTerminal).Size(15, 15).TextColor(t.Accent)
						ui.Text(c, "常用启动参数").FontSize(13.5).FontWeight(600)
					})
					ui.Divider(c)

					aboutCLIRow(c, "-minimized", "静默驻留系统托盘启动")
					aboutCLIRow(c, "-once", "命令行单次快速清理并输出报告")
					aboutCLIRow(c, "-once -deep", "命令行执行全部 9 项深度清理")
					aboutCLIRow(c, "-headless", "无界面后台守护模式（Ctrl+C 退出）")
				})

				// Right Card: Open Source Acknowledgements
				ui.Column(c).Grow(1).MinWidth(0).Padding(14, 16).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
						ui.Icon(c, icoSparkles).Size(15, 15).TextColor(t.Accent)
						ui.Text(c, "开源组件致谢").FontSize(13.5).FontWeight(600)
					})
					ui.Divider(c)

					aboutCreditRow(c, "Go", "BSD-3-Clause", "标准库与零外部依赖原生编译工具链")
					aboutCreditRow(c, "egoist/mygo", "MIT", "Windows 原生 Direct3D 11 与云母界面框架")
					aboutCreditRow(c, "Lucide Icons", "ISC", "简洁统一的线性矢量图标设计")

					ui.Spacer(c)
					ui.Text(c, "VeilMem 致力于以透明、克制、高度可控的方式保持系统流畅与长续航。").
						FontSize(11).TextColor(t.TextMuted)
				})
			})
		})
	})
}

func (s *Shell) buildAboutDiagnosticsText(memText, elevText, logPath string) string {
	capMode := "物理控载"
	if s.cfg.MemoryCapMode == config.MemoryCapModeHardCommit {
		capMode = "严格硬顶"
	}
	lines := []string{
		fmt.Sprintf("VeilMem v%s (%s/%s)", AppVersion, runtime.GOOS, runtime.GOARCH),
		fmt.Sprintf("Runtime: %s", runtime.Version()),
		fmt.Sprintf("Memory: %s (Current Load %d%%)", memText, s.memStatus.MemoryLoad),
		fmt.Sprintf("Privilege: %s", elevText),
		fmt.Sprintf("Rules: Whitelist=%d, Blacklist=%d, MemoryCaps=%d (Mode=%s, MultiProcAgg=%v)",
			len(s.cfg.WhitelistRules), len(s.cfg.BlacklistRules), len(s.cfg.ProcessMemoryCapsMB),
			capMode, s.cfg.MemoryCapAggregateMultiProc),
		fmt.Sprintf("Config: %s", s.cfgPath),
		fmt.Sprintf("Log: %s", logPath),
	}
	return strings.Join(lines, "\n")
}

func aboutPathRow(c *ui.Context, label, fullPath string) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Gap(8).Tooltip(fullPath).Children(func() {
		ui.Text(c, label).FontSize(11.5).TextColor(t.TextMuted).Shrink(0).SingleLine()
		ui.Text(c, fullPath).FontSize(11.5).TextColor(t.Text).Grow(1).Shrink(1).SingleLine()
	})
}

func aboutPrincipleItem(c *ui.Context, icon *ui.SVG, tone ui.Color, title, desc string) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Start).Gap(9).Children(func() {
		ui.Box(c).Size(24, 24).Shrink(0).Radius(6).Background(tone.Alpha(0.13)).Center().Children(func() {
			ui.Icon(c, icon).Size(13, 13).TextColor(tone)
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, title).FontSize(12.5).FontWeight(600).SingleLine()
			ui.Text(c, desc).FontSize(11.5).TextColor(t.TextMuted)
		})
	})
}

func aboutCLIRow(c *ui.Context, flagText, desc string) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Row(c).Width(94).Shrink(0).Padding(2, 7).Radius(5).
			Background(subtleSurfaceBg(t)).Border(1, t.Border).Justify(ui.Center).Children(func() {
			ui.Text(c, flagText).FontSize(11).FontWeight(600).TextColor(t.Accent).SingleLine()
		})
		ui.Text(c, desc).FontSize(11.5).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()
	})
}

func aboutCreditRow(c *ui.Context, name, license, desc string) {
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(1).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			ui.Text(c, name).FontSize(12.5).FontWeight(600).SingleLine()
			ui.Text(c, license).FontSize(10.5).TextColor(t.TextMuted).SingleLine()
		})
		ui.Text(c, desc).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
	})
}
