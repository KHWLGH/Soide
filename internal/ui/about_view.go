//go:build windows && amd64

package ui

import (
	"fmt"
	"os"
	"runtime"
	"soide/internal/config"
	"soide/internal/winapi"
	"strings"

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
	elevText := "标准权限"
	if s.isElevated {
		elevText = "管理员模式"
	}
	logPath := s.logPath
	cfgDir := s.cfgDir
	checkingUpdate := s.updateCheckBusy.Load()

	ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Gap(10).Children(func() {
			// Card 1: Clean Brand Header + Update Check
			ui.Column(c).FillWidth().Padding(14, 18).Gap(10).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
				ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Center).Children(func() {
					renderBrandIcon(c, 48, 12)

					ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, "Soide").FontSize(18).Bold().SingleLine()
							statusPill(c, nil, "v"+config.AppVersion, t.Accent)
							if s.isElevated {
								statusPill(c, icoShieldChk, elevText, t.Success)
							} else {
								statusPill(c, icoAlert, elevText, t.Warning)
							}
						})
						ui.Text(c, "Windows 原生内存治理与后台节能工具").
							FontSize(12.5).TextColor(t.TextMuted).SingleLine()
					})

					ui.Row(c).AlignItems(ui.Center).Gap(8).Shrink(0).Children(func() {
						checkLabel := "检查更新"
						if checkingUpdate {
							checkLabel = "检查中…"
						}
						if iconLabelButton(c, icoRefresh, checkLabel, checkingUpdate).Padding(6, 11).
							Tooltip("从 GitHub Releases 检查最新版本").Clicked() {
							s.updateState = updateChecking
							s.updateStatusMsg = "正在连接 GitHub 检查最新版本…"
							s.TriggerUpdateCheckAsync()
						}

						if iconLabelButton(c, icoCopy, "复制信息", false).Padding(6, 11).
							Tooltip("复制版本与运行环境信息到剪贴板").Clicked() {
							mygo.Clipboard.WriteText(s.buildAboutDiagnosticsText(memText, elevText, logPath))
							c.Toast("已复制环境信息")
						}
					})
				})

				if s.updateState != updateIdle {
					ui.Divider(c)
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
						switch s.updateState {
						case updateChecking:
							statusPill(c, icoRefresh, "检查中", t.Accent)
							ui.Text(c, s.updateStatusMsg).FontSize(12).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()
						case updateAvailable:
							statusPill(c, icoSparkles, "发现新版本 v"+s.updateLatestVer, t.Accent)
							ui.Text(c, s.updateStatusMsg).FontSize(12).TextColor(t.Text).Grow(1).Shrink(1).SingleLine()
							targetURL := s.updateReleaseURL
							if targetURL == "" {
								targetURL = config.ReleasesURL
							}
							if primaryIconButton(c, icoDownload, "前往下载", false).Padding(5, 11).
								Tooltip(targetURL).Clicked() {
								if err := s.openURL(targetURL); err != nil {
									c.Toast("无法打开浏览器: " + err.Error())
								}
							}
						case updateUpToDate:
							statusPill(c, icoCheck, "已是最新", t.Success)
							ui.Text(c, s.updateStatusMsg).FontSize(12).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()
							if iconLabelButton(c, icoExternalLink, "发布页", false).Padding(4, 9).
								Tooltip(config.ReleasesURL).Clicked() {
								if err := s.openURL(config.ReleasesURL); err != nil {
									c.Toast("无法打开浏览器: " + err.Error())
								}
							}
						case updateError:
							statusPill(c, icoAlert, "检查失败", t.Warning)
							ui.Text(c, s.updateStatusMsg).FontSize(12).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()
							if iconLabelButton(c, icoExternalLink, "打开发布页", false).Padding(4, 9).
								Tooltip(config.ReleasesURL).Clicked() {
								if err := s.openURL(config.ReleasesURL); err != nil {
									c.Toast("无法打开浏览器: " + err.Error())
								}
							}
						}
					})
				}
			})

			// Card 2: Open-Source Repository & Star Call-to-Action
			ui.Row(c).FillWidth().Padding(13, 18).Gap(12).AlignItems(ui.Center).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						ui.Text(c, "开源仓库与支持").FontSize(13.5).FontWeight(600).SingleLine()
						ui.Text(c, "github.com/KHWLGH/Soide").FontSize(12).TextColor(t.TextMuted).SingleLine()
					})
					ui.Text(c, "如果 Soide 帮你省下了内存或电量，欢迎前往 GitHub 点一颗 Star 支持作者").
						FontSize(12).TextColor(t.TextMuted).SingleLine()
				})

				if primaryIconButton(c, icoStar, "去 GitHub 点亮 Star", false).Padding(6, 13).
					Tooltip("打开 GitHub 仓库主页 (" + config.RepoURL + ")").Clicked() {
					if err := s.openURL(config.RepoURL); err != nil {
						c.Toast("无法打开浏览器: " + err.Error())
					}
				}
			})

			// Card 3: Runtime & Paths (compact key-value rows)
			ui.Column(c).FillWidth().Padding(13, 18).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
				metricRow(c, "版本与架构", fmt.Sprintf("v%s (Windows %s)", config.AppVersion, runtime.GOARCH))
				metricRow(c, "开源协议", "MPL-2.0")
				metricRow(c, "编译运行时", runtime.Version())
				metricRow(c, "系统物理内存", memText)

				ui.Divider(c)

				ui.Row(c).AlignItems(ui.Center).Gap(10).Tooltip(s.cfgPath).Children(func() {
					ui.Text(c, "配置文件").FontSize(12).TextColor(t.TextMuted).Shrink(0).SingleLine()
					ui.Text(c, s.cfgPath).FontSize(11.5).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()
					if iconLabelButton(c, icoFolder, "打开目录", false).Padding(4, 10).Clicked() {
						if err := winapi.OpenFolderInExplorer(cfgDir); err != nil {
							c.Toast("无法打开目录: " + err.Error())
						}
					}
				})

				ui.Row(c).AlignItems(ui.Center).Gap(10).Tooltip(logPath).Children(func() {
					ui.Text(c, "运行日志").FontSize(12).TextColor(t.TextMuted).Shrink(0).SingleLine()
					ui.Text(c, logPath).FontSize(11.5).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()
					if iconLabelButton(c, icoFileText, "查看日志", false).Padding(4, 10).Clicked() {
						if _, statErr := os.Stat(logPath); statErr != nil {
							c.Toast("尚未生成日志文件")
						} else if err := winapi.OpenFile(logPath); err != nil {
							c.Toast("无法打开日志: " + err.Error())
						}
					}
				})
			})

			// Card 4: Compact Open-Source Credits
			ui.Column(c).FillWidth().Padding(12, 18).Gap(6).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
				ui.Text(c, "开源致谢").FontSize(13).FontWeight(600)
				ui.Divider(c)
				aboutCreditLine(c, "Go", "BSD-3-Clause")
				aboutCreditLine(c, "egoist/mygo", "MIT")
				aboutCreditLine(c, "Lucide Icons", "ISC")
			})
		})
	})
}

func (s *Shell) buildAboutDiagnosticsText(memText, elevText, logPath string) string {
	capMode := "物理控载"
	if s.cfg.MemoryCapMode == config.MemoryCapModeHardCommit {
		capMode = "严格硬顶"
	}
	vibMode := "系统模糊 (Mica/Acrylic)"
	if s.cfg.UIVibrancyMode == config.UIVibrancySolid {
		vibMode = "高性能纯色"
	}
	lines := []string{
		fmt.Sprintf("Soide v%s (%s/%s)", config.AppVersion, runtime.GOOS, runtime.GOARCH),
		"License: MPL-2.0",
		"Repository: " + config.RepoURL,
		fmt.Sprintf("Runtime: %s", runtime.Version()),
		fmt.Sprintf("Memory: %s (Load %d%%)", memText, s.memStatus.MemoryLoad),
		fmt.Sprintf("Privilege: %s", elevText),
		fmt.Sprintf("UI: %s | ProBalance=%v | GameTimerBoost=%v", vibMode, s.cfg.EnableProBalance, s.cfg.EnableGameTimerBoost),
		fmt.Sprintf("Rules: Whitelist=%d, Blacklist=%d, MemoryCaps=%d (%s)",
			len(s.cfg.WhitelistRules), len(s.cfg.BlacklistRules), len(s.cfg.ProcessMemoryCapsMB), capMode),
		fmt.Sprintf("Config: %s", s.cfgPath),
		fmt.Sprintf("Log: %s", logPath),
	}
	return strings.Join(lines, "\n")
}

func aboutCreditLine(c *ui.Context, name, license string) {
	t := c.Theme()
	ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, name).FontSize(12.5).FontWeight(500).SingleLine()
		ui.Spacer(c)
		ui.Text(c, license).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
	})
}
