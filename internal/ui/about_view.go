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
	elevText := "标准权限"
	if s.isElevated {
		elevText = "管理员模式"
	}
	logPath := config.LogPath()
	cfgDir := filepath.Dir(s.cfgPath)
	if cfgDir == "" || cfgDir == "." {
		cfgDir = config.DataDir()
	}

	ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
		ui.Column(c).FillWidth().Gap(12).Children(func() {
			// Card 1: Clean Brand Header
			ui.Row(c).FillWidth().Padding(16, 18).Gap(14).AlignItems(ui.Center).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
				ui.Box(c).Size(48, 48).Shrink(0).Radius(12).
					Background(t.Accent.Alpha(0.14)).Border(1, t.Accent.Alpha(0.28)).Center().Children(func() {
					ui.Icon(c, icoBrand).Size(26, 26).TextColor(t.Accent)
				})

				ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
						ui.Text(c, "VeilMem").FontSize(18).Bold().SingleLine()
						statusPill(c, nil, "v"+AppVersion, t.Accent)
						if s.isElevated {
							statusPill(c, icoShieldChk, elevText, t.Success)
						} else {
							statusPill(c, icoAlert, elevText, t.Warning)
						}
					})
					ui.Text(c, "Windows 原生内存治理与后台节能工具").
						FontSize(12.5).TextColor(t.TextMuted).SingleLine()
				})

				if iconLabelButton(c, icoCopy, "复制信息", false).Padding(6, 12).
					Tooltip("复制版本与运行环境信息到剪贴板").Clicked() {
					mygo.Clipboard.WriteText(s.buildAboutDiagnosticsText(memText, elevText, logPath))
					c.Toast("已复制环境信息")
				}
			})

			// Card 2: Runtime & Paths (compact key-value rows)
			ui.Column(c).FillWidth().Padding(14, 18).Gap(9).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
				metricRow(c, "版本与架构", fmt.Sprintf("v%s (Windows %s)", AppVersion, runtime.GOARCH))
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
						} else if err := winapi.OpenFolderInExplorer(logPath); err != nil {
							c.Toast("无法打开日志: " + err.Error())
						}
					}
				})
			})

			// Card 3: Compact Open-Source Credits
			ui.Column(c).FillWidth().Padding(14, 18).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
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
	lines := []string{
		fmt.Sprintf("VeilMem v%s (%s/%s)", AppVersion, runtime.GOOS, runtime.GOARCH),
		fmt.Sprintf("Runtime: %s", runtime.Version()),
		fmt.Sprintf("Memory: %s (Load %d%%)", memText, s.memStatus.MemoryLoad),
		fmt.Sprintf("Privilege: %s", elevText),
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
