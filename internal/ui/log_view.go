//go:build windows && amd64

package ui

import (
	"fmt"
	"path/filepath"
	"strings"
	"veilmem/internal/engine"
	"veilmem/internal/winapi"

	"github.com/egoist/mygo/ui"
)

func (s *Shell) renderLogTab(c *ui.Context) {
	t := c.Theme()

	// Top Filter & Action Bar
	ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(10).Children(func() {
		ui.Segmented(c, &s.logFilterKind, "全部", "节能", "清理", "电源", "规则")

		ui.Spacer(c)

		ui.SearchField(c, &s.logSearch).Placeholder("搜索日志内容...").Label("搜索日志").Width(175)

		if iconLabelButton(c, icoFolder, "日志目录", false).Tooltip("打开 veilmem.log 所在目录").Clicked() {
			if err := winapi.OpenFolderInExplorer(filepath.Dir(s.cfgPath)); err != nil {
				c.Toast(fmt.Sprintf("打开失败: %v", err))
			}
		}

		if iconLabelButton(c, icoTrash, "清空", s.gov.ActivityLog().Count() == 0).Clicked() {
			s.gov.ActivityLog().Clear()
			c.Toast("已清空界面活动日志")
		}
	})

	entries := s.gov.ActivityLog().EntriesNewestFirst()
	q := strings.ToLower(strings.TrimSpace(s.logSearch))
	filtered := make([]engine.ActivityEntry, 0, len(entries))
	for _, e := range entries {
		if s.logFilterKind > 0 && int(e.Kind)+1 != s.logFilterKind {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Title), q) && !strings.Contains(strings.ToLower(e.Detail), q) {
			continue
		}
		filtered = append(filtered, e)
	}

	ui.Column(c).Grow(1).MinHeight(0).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
		if len(filtered) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Padding(24).Children(func() {
				ui.Icon(c, icoFileText).Size(28, 28).TextColor(t.TextMuted.Alpha(0.6))
				ui.Text(c, "暂无实时活动记录").FontSize(13.5).FontWeight(600)
				ui.Text(c, "后台进程节能、前台恢复、内存清理、黑白名单命中与电源切换都会在此实时记录").
					FontSize(12).TextColor(t.TextMuted)
			})
		} else {
			ui.Scroll(c).Grow(1).MinHeight(0).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Children(func() {
					for i, e := range filtered {
						if i > 0 {
							ui.Divider(c)
						}
						ic := icoLeaf
						tone := t.Success
						switch e.Kind {
						case engine.ActivityClean:
							ic = icoZap
							tone = t.Accent
						case engine.ActivityPower:
							ic = icoBattery
							tone = t.Warning
						case engine.ActivityRule:
							ic = icoShieldChk
							tone = t.Accent
						}

						ui.Row(c).Padding(8, 14).AlignItems(ui.Center).Gap(10).Children(func() {
							ui.Text(c, e.Time.Format("15:04:05")).Width(60).Shrink(0).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
							statusPill(c, ic, e.Kind.Label(), tone)
							ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
								ui.Text(c, e.Title).FontSize(12.5).FontWeight(500).SingleLine()
								if e.Detail != "" {
									ui.Text(c, e.Detail).FontSize(11).TextColor(t.TextMuted).SingleLine()
								}
							})
						})
					}
				})
			})
		}
	})

	ui.Row(c).Shrink(0).Padding(8, 12).Radius(10).Background(cardBg(t)).Border(1, t.Border).AlignItems(ui.Center).Children(func() {
		ui.Text(c, fmt.Sprintf("显示 %d / 共 %d 条内存活动日志（保留最近 300 条）", len(filtered), len(entries))).
			FontSize(11.5).TextColor(t.TextMuted).SingleLine()
	})
}
