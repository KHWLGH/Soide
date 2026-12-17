//go:build windows && amd64

package ui

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"soide/internal/config"
	"soide/internal/engine"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type runningProcCount struct {
	Name            string
	LowerName       string
	Count           int
	WSMB            float64
	MaxCommitMB     float64
	IsCoreProtected bool
}

type ruleMatchSummary struct {
	pidCount    int
	totalWSMB   float64
	sampleNames []string
}

func recommendedCapForRunning(p runningProcCount, capMode string) int {
	if capMode == config.MemoryCapModeHardCommit {
		base := math.Max(p.WSMB, p.MaxCommitMB)
		return int(math.Max(512, math.Ceil(base*1.25/64.0)*64.0))
	}
	if p.WSMB >= 256 {
		target := math.Floor(p.WSMB*0.75/64.0) * 64.0
		if target < 128 {
			target = 128
		}
		return int(target)
	}
	target := math.Ceil(p.WSMB/64.0) * 64.0
	if target < 128 {
		target = 128
	}
	return int(target)
}

func (s *Shell) refreshRuleMatchCache() {
	snap, err := s.snapshotter.Capture(false)
	if err != nil {
		return
	}
	s.applyRuleMatchCache(snap)
}

func (s *Shell) refreshRuleMatchCacheAsync() {
	if !s.ruleCacheBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.ruleCacheBusy.Store(false)
		snap, err := s.snapshotter.Capture(false)
		if err != nil || snap == nil {
			return
		}
		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			s.applyRuleMatchCache(snap)
			s.invalidateWindow()
		})
	}()
}

func (s *Shell) applyRuleMatchCache(snap *engine.SystemSnapshot) {
	if snap == nil {
		return
	}
	byName := make(map[string]*runningProcCount, 64)
	for _, p := range snap.Procs {
		if p.ExemptReason == engine.ExemptSelfOrSystem || p.LowerName == "" {
			continue
		}
		rec, ok := byName[p.LowerName]
		if !ok {
			rec = &runningProcCount{
				Name:            p.Name,
				LowerName:       p.LowerName,
				IsCoreProtected: p.ExemptReason == engine.ExemptMicroWhitelist,
			}
			byName[p.LowerName] = rec
		}
		rec.Count++
		rec.WSMB += float64(p.PrivateWSBytes) / (1024 * 1024)
		commitMB := float64(p.CommitBytes) / (1024 * 1024)
		if commitMB > rec.MaxCommitMB {
			rec.MaxCommitMB = commitMB
		}
	}
	list := make([]runningProcCount, 0, len(byName))
	for _, r := range byName {
		list = append(list, *r)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].WSMB != list[j].WSMB {
			return list[i].WSMB > list[j].WSMB
		}
		return list[i].LowerName < list[j].LowerName
	})
	s.runningProcSummary = list
	s.procSummaryVersion++
	s.ruleMatchCache = nil
}

func (s *Shell) matchRunningSummary(pattern string) ruleMatchSummary {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	if pat == "" || len(s.runningProcSummary) == 0 {
		return ruleMatchSummary{}
	}
	// Version + slice length guard handles tests that populate runningProcSummary directly.
	cacheVer := s.procSummaryVersion*1000003 + uint64(len(s.runningProcSummary))
	if s.ruleMatchCache == nil || s.ruleMatchCacheVer != cacheVer {
		s.ruleMatchCache = make(map[string]ruleMatchSummary, 64)
		s.ruleMatchCacheVer = cacheVer
	}
	if cached, ok := s.ruleMatchCache[pat]; ok {
		return cached
	}
	var sum ruleMatchSummary
	for _, item := range s.runningProcSummary {
		if config.MatchProcessPattern(pat, item.LowerName) {
			sum.pidCount += item.Count
			sum.totalWSMB += item.WSMB
			if len(sum.sampleNames) < 3 {
				sum.sampleNames = append(sum.sampleNames, item.Name)
			}
		}
	}
	s.ruleMatchCache[pat] = sum
	return sum
}

func (s *Shell) matchRunningWSMB(pattern string) float64 {
	return s.matchRunningSummary(pattern).totalWSMB
}

func (s *Shell) matchRunningCount(pattern string) (pidCount int, sampleNames []string) {
	sum := s.matchRunningSummary(pattern)
	return sum.pidCount, sum.sampleNames
}

func (s *Shell) renderRulesTab(c *ui.Context) {
	wlCount := len(s.cfg.WhitelistRules)
	blCount := len(s.cfg.BlacklistRules)
	capCount := len(s.cfg.ProcessMemoryCapsMB)
	coreItems := engine.CoreWhitelistItems()

	// Top Sub-tab Switcher & Global Search
	ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(10).Children(func() {
		prevSub := s.ruleSubTab
		ui.Segmented(c, &s.ruleSubTab,
			fmt.Sprintf("白名单 (%d)", wlCount),
			fmt.Sprintf("黑名单 (%d)", blCount),
			fmt.Sprintf("内存限额 (%d)", capCount),
			fmt.Sprintf("内置保护 (%d)", len(coreItems)),
		)
		if s.ruleSubTab != prevSub {
			s.ruleEditIndex = -1
			s.rulePatternInput = ""
			s.ruleNoteInput = ""
			s.ruleClearConfirm = false
			s.rulePickerModal = false
			s.capPickerModal = false
		}

		ui.Spacer(c)

		ui.SearchField(c, &s.ruleSearch).Placeholder("筛选规则或进程名...").Label("筛选规则").Width(160)

		if iconLabelButton(c, icoRefresh, "", false).Tooltip("刷新运行进程匹配状态").Clicked() {
			s.refreshRuleMatchCacheAsync()
		}
	})

	switch s.ruleSubTab {
	case 0:
		s.renderProcessRuleListPane(c, false)
	case 1:
		s.renderProcessRuleListPane(c, true)
	case 2:
		s.renderMemoryCapsRulePane(c)
	case 3:
		s.renderCoreWhitelistPane(c, coreItems)
	}

	// Render full Preset Center Modal when opened from Whitelist, Blacklist, or Memory Caps
	s.renderPresetCenterModal(c)
}

func (s *Shell) renderProcessRuleListPane(c *ui.Context, isBlacklist bool) {
	t := c.Theme()
	dirty := false
	toastMsg := ""

	listLabel := "白名单"
	roleHint := "永不降速与清理，支持精确名称及 * / ? 通配符"
	tone := t.Accent
	rules := &s.cfg.WhitelistRules
	presetMode := 0
	if isBlacklist {
		listLabel = "黑名单"
		roleHint = "切到后台立即强制节能，支持精确名称及 * / ? 通配符"
		tone = t.Warning
		rules = &s.cfg.BlacklistRules
		presetMode = 1
	}

	// 1. Compact Add Bar (never expands vertically — process picker opens as a centered floating Modal,
	//    presets and import/export open as crisp Popover dropdown menus!)
	ui.Column(c).Shrink(0).Padding(11, 14).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			addPlaceholder := "输入进程名或通配符，如 obs64.exe / powertoys.*"
			if isBlacklist {
				addPlaceholder = "输入进程名或通配符，如 *updater*.exe / slack.exe"
			}
			patSubmitted := ui.TextInput(c, &s.rulePatternInput).Placeholder(addPlaceholder).Grow(1).MinWidth(180).Submitted()
			noteSubmitted := ui.TextInput(c, &s.ruleNoteInput).Placeholder("备注（可选）").Width(120).Submitted()

			btnLabel := "添加规则"
			btnIcon := icoPlus
			if s.ruleEditIndex >= 0 {
				btnLabel = "保存修改"
				btnIcon = icoCheck
			}
			addClicked := primaryIconButton(c, btnIcon, btnLabel, strings.TrimSpace(s.rulePatternInput) == "").
				Padding(6, 12).Clicked()

			if (patSubmitted || noteSubmitted || addClicked) && strings.TrimSpace(s.rulePatternInput) != "" {
				if s.ruleEditIndex >= 0 && s.ruleEditIndex < len(*rules) {
					ok, msg := s.saveEditedRule(isBlacklist, s.ruleEditIndex, s.rulePatternInput, s.ruleNoteInput)
					toastMsg = msg
					if ok {
						dirty = true
					}
				} else {
					pats := config.ParseRuleLines(s.rulePatternInput)
					note := strings.TrimSpace(s.ruleNoteInput)
					if len(pats) == 0 {
						toastMsg = "请输入有效的进程名或通配符规则"
					} else {
						added := 0
						for _, p := range pats {
							if isBlacklist {
								if s.cfg.AddBlacklistRule(p, note) {
									added++
								}
							} else {
								if s.cfg.AddWhitelistRule(p, note) {
									added++
								}
							}
						}
						s.rulePatternInput = ""
						s.ruleNoteInput = ""
						dirty = true
						if added == 1 {
							toastMsg = fmt.Sprintf("已添加到%s: %s", listLabel, pats[0])
						} else {
							toastMsg = fmt.Sprintf("已批量添加 %d 条规则到%s", added, listLabel)
						}
					}
				}
			}

			if s.ruleEditIndex >= 0 {
				if iconLabelButton(c, icoRotateCcw, "取消", false).Padding(6, 9).Clicked() {
					s.ruleEditIndex = -1
					s.rulePatternInput = ""
					s.ruleNoteInput = ""
				}
			}
		})

		// Second row: Live wildcard preview when typing, otherwise hint + Modal/Dropdown triggers
		if typed := strings.TrimSpace(s.rulePatternInput); typed != "" {
			hits, samples := s.matchRunningCount(typed)
			prevCol := t.TextMuted
			prevText := "当前未命中运行中进程（进程启动后自动生效）"
			if hits > 0 {
				prevCol = t.Success
				prevText = fmt.Sprintf("实时匹配预览：命中 %d 个运行中进程（%s）", hits, strings.Join(samples, ", "))
			}
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				if config.IsWildcardPattern(typed) {
					statusPill(c, icoSparkles, "通配符", tone)
				} else {
					statusPill(c, nil, "精确匹配", t.TextMuted)
				}
				ui.Text(c, prevText).FontSize(11.5).TextColor(prevCol).SingleLine()
			})
		} else {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, roleHint).FontSize(11.5).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()

				if iconLabelButton(c, icoLayers, "选择运行进程", false).Padding(4, 10).Clicked() {
					s.refreshRuleMatchCacheAsync()
					s.rulePickerQuery = ""
					s.rulePickerModal = true
				}

				if iconLabelButton(c, icoSparkles, "预设中心", false).Padding(4, 10).
					Tooltip("打开场景预设库，按类别与本机运行状态勾选导入常用软件").Clicked() {
					s.openPresetCenter(presetMode)
				}

				ui.PopoverMenuButton(c, "导入导出", func(m *ui.Menu) {
					if m.Item("从剪贴板粘贴导入").Subtitle("支持多行、逗号分隔与 // 注释").Icon(menuIconFor(icoDownload)).Chosen() {
						raw := mygo.Clipboard.ReadText()
						pats := config.ParseRuleLines(raw)
						if len(pats) == 0 {
							toastMsg = "剪贴板中未检测到有效进程名"
						} else {
							for _, p := range pats {
								if isBlacklist {
									s.cfg.AddBlacklistRule(p, "剪贴板导入")
								} else {
									s.cfg.AddWhitelistRule(p, "剪贴板导入")
								}
							}
							s.resetRuleEditState()
							dirty = true
							toastMsg = fmt.Sprintf("已从剪贴板导入 %d 条%s规则", len(pats), listLabel)
						}
					}
					if m.Item("复制列表到剪贴板").Icon(menuIconFor(icoCopy)).Disabled(len(*rules) == 0).Chosen() {
						lines := make([]string, 0, len(*rules))
						for _, r := range *rules {
							if r.Note != "" {
								lines = append(lines, fmt.Sprintf("%s // %s", r.Pattern, r.Note))
							} else {
								lines = append(lines, r.Pattern)
							}
						}
						mygo.Clipboard.WriteText(strings.Join(lines, "\n"))
						toastMsg = fmt.Sprintf("已复制 %d 条%s规则到剪贴板", len(lines), listLabel)
					}
				}, ui.PopoverMenuButtonOptions{
					At:   ui.AnchorBottomEnd,
					Self: ui.AnchorTopEnd,
				}).Padding(4, 10)
			})
		}

		// Blacklist-specific foreground policy toggle
		if isBlacklist {
			ui.Divider(c)
			ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Icon(c, icoBan).Size(14, 14).TextColor(t.Warning)
				ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
					ui.Text(c, "黑名单进程在前台时也保持强制节能").FontSize(12.5).FontWeight(500).SingleLine()
					ui.Text(c, "关闭时切回前台自动恢复响应，切到后台立即限速；开启时全程强制限速").FontSize(11).TextColor(t.TextMuted).SingleLine()
				})
				if ui.Switch(c, &s.cfg.BlacklistThrottleForeground).Label("黑名单前台也节能").Changed() {
					dirty = true
				}
			})
		}
	})

	// 2. Main Scrollable Rule List Card (always full spacious height!)
	q := strings.ToLower(strings.TrimSpace(s.ruleSearch))
	visibleIndices := make([]int, 0, len(*rules))
	enabledCount := 0
	totalMatchedPIDs := 0
	for i, r := range *rules {
		if r.Enabled {
			enabledCount++
			if hits, _ := s.matchRunningCount(r.Pattern); hits > 0 {
				totalMatchedPIDs += hits
			}
		}
		if q != "" && !strings.Contains(r.Pattern, q) && !strings.Contains(strings.ToLower(r.Note), q) {
			continue
		}
		visibleIndices = append(visibleIndices, i)
	}

	var removePattern string
	var movePattern string
	var moveNote string

	ui.Column(c).Grow(1).MinHeight(0).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
		ui.Row(c).Shrink(0).Padding(8, 14).Background(subtleSurfaceBg(t)).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "启用").Width(42).Shrink(0).FontSize(11.5).FontWeight(600).TextColor(t.TextMuted)
			ui.Text(c, "进程名 / 通配符规则").Grow(1).MinWidth(140).FontSize(11.5).FontWeight(600).TextColor(t.TextMuted)
			ui.Text(c, "匹配状态").Width(104).Shrink(0).FontSize(11.5).FontWeight(600).TextColor(t.TextMuted)
			ui.Text(c, "操作").Width(178).Shrink(0).FontSize(11.5).FontWeight(600).TextColor(t.TextMuted)
		})
		ui.Divider(c)

		if len(visibleIndices) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Padding(24).Children(func() {
				ic := icoShieldChk
				if isBlacklist {
					ic = icoBan
				}
				ui.Icon(c, ic).Size(28, 28).TextColor(t.TextMuted.Alpha(0.6))
				if len(*rules) == 0 {
					ui.Text(c, fmt.Sprintf("%s当前为空", listLabel)).FontSize(13.5).FontWeight(600)
					ui.Text(c, "可在上方输入进程名（支持 * / ? 通配符）、点击「选择运行进程」，或在「进程」页右键直接加入").
						FontSize(12).TextColor(t.TextMuted)
				} else {
					ui.Text(c, "没有符合筛选条件的规则").FontSize(13).TextColor(t.TextMuted)
				}
			})
		} else {
			s.ruleListState.Key = func(pos int) any {
				if pos >= 0 && pos < len(visibleIndices) {
					idx := visibleIndices[pos]
					if idx >= 0 && idx < len(*rules) {
						return (*rules)[idx].Pattern
					}
				}
				return pos
			}
			ui.List(c, &s.ruleListState, len(visibleIndices), func(pos int) {
				idx := visibleIndices[pos]
				r := &(*rules)[idx]
				rPat := r.Pattern
				rNote := r.Note
				rIdx := idx
				hits, sampleNames := s.matchRunningCount(rPat)

				rowBg := ui.Transparent
				if s.ruleEditIndex == rIdx {
					rowBg = t.Accent.Alpha(0.08)
				}

				ui.Column(c).FillWidth().Children(func() {
					if pos > 0 {
						ui.Divider(c)
					}
					ui.Row(c).Padding(8, 14).Background(rowBg).AlignItems(ui.Center).Gap(10).Children(func() {
						ui.Box(c).Width(42).Shrink(0).Children(func() {
							if ui.Switch(c, &r.Enabled).Label(rPat).Changed() {
								dirty = true
							}
						})

						ui.Column(c).Grow(1).MinWidth(140).Gap(2).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								nameCol := t.Text
								if !r.Enabled {
									nameCol = t.TextMuted
								}
								ui.Text(c, rPat).FontSize(12.5).FontWeight(600).TextColor(nameCol).SingleLine()
								if config.IsWildcardPattern(rPat) {
									statusPill(c, nil, "通配符", tone)
								}
							})
							if rNote != "" {
								ui.Text(c, rNote).FontSize(11).TextColor(t.TextMuted).SingleLine()
							}
						})

						ui.Row(c).Width(104).Shrink(0).AlignItems(ui.Center).Children(func() {
							if !r.Enabled {
								statusPill(c, nil, "已停用", t.TextMuted)
							} else if hits > 0 {
								tip := strings.Join(sampleNames, ", ")
								pill := ui.Row(c).Tooltip("当前命中: " + tip)
								pill.Children(func() {
									statusPill(c, icoCheck, fmt.Sprintf("命中 %d", hits), t.Success)
								})
							} else {
								ui.Text(c, "未运行").FontSize(11.5).TextColor(t.TextMuted).SingleLine()
							}
						})

						ui.Row(c).Width(178).Shrink(0).AlignItems(ui.Center).Gap(5).Children(func() {
							swapTip := "移至黑名单"
							if isBlacklist {
								swapTip = "移至白名单"
							}
							if iconLabelButton(c, icoArrowLeftRight, "互转", false).
								Padding(3, 7).Tooltip(swapTip).Clicked() {
								movePattern = rPat
								moveNote = rNote
							}
							if iconLabelButton(c, icoEdit, "编辑", false).
								Padding(3, 7).Tooltip("编辑规则表达式或备注").Clicked() {
								s.ruleEditIndex = rIdx
								s.rulePatternInput = rPat
								s.ruleNoteInput = rNote
								s.ruleClearConfirm = false
							}
							if iconLabelButton(c, icoTrash, "", false).
								Padding(3, 7).Tooltip("删除该规则").Clicked() {
								removePattern = rPat
							}
						})
					})
				})
			}).Grow(1).MinHeight(0).FillWidth()
		}
	})

	// 3. Bottom Summary & Batch Action Bar
	ui.Row(c).Shrink(0).Padding(8, 12).Radius(10).Background(cardBg(t)).Border(1, t.Border).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, fmt.Sprintf("共 %d 条规则（已启用 %d 条，当前匹配 %d 个运行中进程）",
			len(*rules), enabledCount, totalMatchedPIDs)).
			FontSize(12).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()

		if len(*rules) > 0 {
			if iconLabelButton(c, icoCheck, "全部启用", enabledCount == len(*rules)).Padding(4, 9).Clicked() {
				for i := range *rules {
					(*rules)[i].Enabled = true
				}
				dirty = true
				toastMsg = "已启用全部" + listLabel + "规则"
			}
			if iconLabelButton(c, icoPause, "全部停用", enabledCount == 0).Padding(4, 9).Clicked() {
				for i := range *rules {
					(*rules)[i].Enabled = false
				}
				dirty = true
				toastMsg = "已停用全部" + listLabel + "规则"
			}
			clearText := "清空列表"
			if s.ruleClearConfirm {
				clearText = "确认清空?"
			}
			if iconLabelButton(c, icoTrash, clearText, false).Padding(4, 9).Clicked() {
				if !s.ruleClearConfirm {
					s.ruleClearConfirm = true
				} else {
					s.ruleClearConfirm = false
					s.resetRuleEditState()
					*rules = []config.ProcessRule{}
					if !isBlacklist {
						s.cfg.CustomExclusions = nil
					}
					dirty = true
					toastMsg = "已清空" + listLabel
				}
			}
		}
	})

	// 4. Floating Modal Dialog for picking running processes (zero crowding on main list!)
	ui.Modal(c, &s.rulePickerModal, func() {
		ui.Column(c).Width(500).Padding(16, 18).Gap(10).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Icon(c, icoLayers).Size(16, 16).TextColor(t.Accent)
				ui.Text(c, "从运行中进程添加到"+listLabel).FontSize(14).FontWeight(600)
				ui.Spacer(c)
				if iconLabelButton(c, icoRefresh, "", false).Padding(4, 7).Tooltip("刷新进程列表").Clicked() {
					s.refreshRuleMatchCacheAsync()
				}
			})

			ui.SearchField(c, &s.rulePickerQuery).Placeholder("输入进程名筛选...").Label("筛选运行进程").FillWidth()

			pq := strings.ToLower(strings.TrimSpace(s.rulePickerQuery))
			existingSet := make(map[string]bool, len(*rules))
			for _, r := range *rules {
				existingSet[r.Pattern] = true
			}
			pickerProcs := make([]runningProcCount, 0, len(s.runningProcSummary))
			for _, proc := range s.runningProcSummary {
				if pq != "" && !strings.Contains(proc.LowerName, pq) {
					continue
				}
				pickerProcs = append(pickerProcs, proc)
			}
			s.rulePickerListState.Key = func(i int) any {
				if i >= 0 && i < len(pickerProcs) {
					return pickerProcs[i].LowerName
				}
				return i
			}
			ui.Column(c).Height(310).FillWidth().Radius(8).Border(1, t.Border).Background(subtleSurfaceBg(t)).Children(func() {
				if len(pickerProcs) == 0 {
					ui.Column(c).Grow(1).FillWidth().Padding(32).Center().Children(func() {
						ui.Text(c, "没有匹配的运行中进程").FontSize(12.5).TextColor(t.TextMuted)
					})
				} else {
					ui.List(c, &s.rulePickerListState, len(pickerProcs), func(i int) {
						proc := pickerProcs[i]
						pName := proc.LowerName
						dispName := proc.Name
						pCnt := proc.Count
						pMB := proc.WSMB
						alreadyIn := existingSet[pName]
						ui.Column(c).FillWidth().Children(func() {
							if i > 0 {
								ui.Divider(c)
							}
							ui.Row(c).Padding(8, 12).AlignItems(ui.Center).Gap(8).Children(func() {
								ui.Icon(c, icoCpu).Size(14, 14).TextColor(t.TextMuted)
								ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
									ui.Text(c, dispName).FontSize(12.5).FontWeight(500).SingleLine()
									ui.Text(c, fmt.Sprintf("%d 个实例，当前占用 %.0f MB", pCnt, pMB)).FontSize(11).TextColor(t.TextMuted).SingleLine()
								})
								if alreadyIn {
									statusPill(c, icoCheck, "已添加", t.Success)
								} else {
									if iconLabelButton(c, icoPlus, "加入", false).Padding(4, 10).Clicked() {
										if isBlacklist {
											s.cfg.AddBlacklistRule(pName, "")
										} else {
											s.cfg.AddWhitelistRule(pName, "")
										}
										s.resetRuleEditState()
										dirty = true
										toastMsg = fmt.Sprintf("已将 %s 加入%s", dispName, listLabel)
									}
								}
							})
						})
					}).Grow(1).MinHeight(0).FillWidth()
				}
			})

			ui.Row(c).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "支持连续点选多个进程，点击空白处或按 Esc 关闭").FontSize(11.5).TextColor(t.TextMuted)
				ui.Spacer(c)
				if primaryIconButton(c, icoCheck, "完成", false).Padding(5, 14).Clicked() {
					s.rulePickerModal = false
				}
			})
		})
	})

	if removePattern != "" {
		if isBlacklist {
			s.cfg.RemoveBlacklistRule(removePattern)
		} else {
			s.cfg.RemoveWhitelistRule(removePattern)
		}
		s.resetRuleEditState()
		dirty = true
		toastMsg = fmt.Sprintf("已从%s移除 %s", listLabel, removePattern)
	}

	if movePattern != "" {
		if isBlacklist {
			s.cfg.AddWhitelistRule(movePattern, moveNote)
			toastMsg = fmt.Sprintf("已将 %s 移至白名单", movePattern)
		} else {
			s.cfg.AddBlacklistRule(movePattern, moveNote)
			toastMsg = fmt.Sprintf("已将 %s 移至黑名单", movePattern)
		}
		s.resetRuleEditState()
		dirty = true
	}

	if dirty {
		s.cfg.Normalize()
		s.exclusionsEdit = s.cfg.ExclusionsCSV()
		if s.commitConfig(0, false, func(msg string) { c.Toast(msg) }) && toastMsg != "" {
			c.Toast(toastMsg)
		}
		s.refreshRuleMatchCacheAsync()
	} else if toastMsg != "" {
		c.Toast(toastMsg)
	}
}

func (s *Shell) resetRuleEditState() {
	if s.ruleEditIndex >= 0 {
		s.ruleEditIndex = -1
		s.rulePatternInput = ""
		s.ruleNoteInput = ""
	}
}

func (s *Shell) saveEditedRule(isBlacklist bool, editIdx int, rawPattern, rawNote string) (bool, string) {
	listLabel := "白名单"
	rules := &s.cfg.WhitelistRules
	if isBlacklist {
		listLabel = "黑名单"
		rules = &s.cfg.BlacklistRules
	}
	if editIdx < 0 || editIdx >= len(*rules) {
		return false, ""
	}
	pats := config.ParseRuleLines(rawPattern)
	if len(pats) == 0 {
		return false, "请输入有效的进程名或通配符规则"
	}
	for _, p := range pats {
		for i, existing := range *rules {
			if i != editIdx && strings.EqualFold(existing.Pattern, p) {
				return false, fmt.Sprintf("%s中已存在规则: %s", listLabel, p)
			}
		}
	}

	wasEnabled := (*rules)[editIdx].Enabled
	note := strings.TrimSpace(rawNote)
	replacements := make([]config.ProcessRule, 0, len(pats))
	for _, p := range pats {
		replacements = append(replacements, config.ProcessRule{
			Pattern: p,
			Enabled: wasEnabled,
			Note:    note,
		})
	}

	updated := make([]config.ProcessRule, 0, len(*rules)-1+len(replacements))
	updated = append(updated, (*rules)[:editIdx]...)
	updated = append(updated, replacements...)
	updated = append(updated, (*rules)[editIdx+1:]...)
	*rules = updated

	// Keep Whitelist and Blacklist mutually exclusive across edited targets.
	opposite := &s.cfg.BlacklistRules
	if isBlacklist {
		opposite = &s.cfg.WhitelistRules
	}
	if len(*opposite) > 0 {
		patSet := make(map[string]struct{}, len(pats))
		for _, p := range pats {
			patSet[strings.ToLower(p)] = struct{}{}
		}
		kept := make([]config.ProcessRule, 0, len(*opposite))
		for _, r := range *opposite {
			if _, conflict := patSet[strings.ToLower(r.Pattern)]; !conflict {
				kept = append(kept, r)
			}
		}
		*opposite = kept
	}
	s.cfg.CustomExclusions = nil

	s.ruleEditIndex = -1
	s.rulePatternInput = ""
	s.ruleNoteInput = ""
	if len(pats) == 1 {
		return true, fmt.Sprintf("已更新%s规则: %s", listLabel, pats[0])
	}
	return true, fmt.Sprintf("已更新并拆分为 %d 条%s规则", len(pats), listLabel)
}

func (s *Shell) renderMemoryCapsRulePane(c *ui.Context) {
	t := c.Theme()
	dirty := false
	toastMsg := ""

	isHardCommit := s.cfg.MemoryCapMode == config.MemoryCapModeHardCommit

	// Strategy + Quick Add Memory Cap Rule Card
	ui.Column(c).Shrink(0).Padding(11, 14).Gap(8).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
		// Strategy Row: Physical Working Set vs Strict Hard Commit + Multi-Process Aggregation
		ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "限额模式").FontSize(12).TextColor(t.TextMuted).SingleLine()
			modeIdx := 0
			if isHardCommit {
				modeIdx = 1
			}
			prevMode := modeIdx
			ui.Segmented(c, &modeIdx, "物理控载", "严格硬顶")
			if modeIdx != prevMode {
				if modeIdx == 1 {
					s.cfg.MemoryCapMode = config.MemoryCapModeHardCommit
					toastMsg = "已切换为严格硬顶模式（物理工作集 + 虚拟提交双限制）"
				} else {
					s.cfg.MemoryCapMode = config.MemoryCapModeWorkingSet
					toastMsg = "已切换为物理控载模式（压低物理内存，不导致程序闪退）"
				}
				isHardCommit = modeIdx == 1
				dirty = true
			}

			ui.Spacer(c)

			ui.Text(c, "同名多进程合计限额").FontSize(12).TextColor(t.TextMuted).SingleLine().
				Tooltip("开启后，浏览器或 VS Code 等多进程软件将按总物理内存合计控制")
			if ui.Switch(c, &s.cfg.MemoryCapAggregateMultiProc).Label("同名多进程合计限额").Changed() {
				dirty = true
				if s.cfg.MemoryCapAggregateMultiProc {
					toastMsg = "已开启同名多进程合计限额"
				} else {
					toastMsg = "已切换为按单个进程实例分别限额"
				}
			}
		})

		ui.Divider(c)

		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			nameSub := ui.TextInput(c, &s.capRuleNameInput).Placeholder("输入进程名（支持 * 通配符），或点下方选择进程").Grow(1).MinWidth(150).Submitted()
			mbSub := ui.TextInput(c, &s.capRuleMBInput).Placeholder("上限 MB").Width(92).Submitted()

			ui.PopoverMenuButton(c, "常用容量", func(m *ui.Menu) {
				for _, mb := range []int{128, 256, 512, 1024, 1536, 2048, 4096, 8192} {
					v := mb
					lbl := fmt.Sprintf("%d MB", v)
					if v >= 1024 && v%1024 == 0 {
						lbl = fmt.Sprintf("%d GB (%d MB)", v/1024, v)
					}
					if m.Item(lbl).Chosen() {
						s.capRuleMBInput = strconv.Itoa(v)
					}
				}
			}, ui.PopoverMenuButtonOptions{
				At:   ui.AnchorBottomEnd,
				Self: ui.AnchorTopEnd,
			}).Padding(5, 9)

			addClicked := primaryIconButton(c, icoPlus, "添加限额", strings.TrimSpace(s.capRuleNameInput) == "").Padding(6, 12).Clicked()

			if (nameSub || mbSub || addClicked) && strings.TrimSpace(s.capRuleNameInput) != "" {
				name := strings.ToLower(strings.TrimSpace(s.capRuleNameInput))
				mb, err := strconv.Atoi(strings.TrimSpace(s.capRuleMBInput))
				if err != nil || mb < 64 || mb > 65536 {
					toastMsg = "请输入 64 ~ 65536 之间的整数 MB"
				} else {
					if s.cfg.ProcessMemoryCapsMB == nil {
						s.cfg.ProcessMemoryCapsMB = make(map[string]int)
					}
					s.cfg.ProcessMemoryCapsMB[name] = mb
					s.capRuleNameInput = ""
					s.capRuleMBInput = ""
					dirty = true
					if isHardCommit {
						toastMsg = fmt.Sprintf("已为 %s 设置 %d MB 严格内存上限", name, mb)
					} else {
						toastMsg = fmt.Sprintf("已为 %s 启用 %d MB 物理内存控载", name, mb)
					}
				}
			}
		})

		modeHint := "限制程序物理内存（工作集）占用，超标时立刻自动压回限额以内，程序稳定不闪退"
		if isHardCommit {
			modeHint = "同时施加物理内存上限与虚拟提交硬顶，严防内存泄漏（超限可能导致目标程序退出）"
		}
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, modeHint).FontSize(11.5).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()

			if iconLabelButton(c, icoLayers, "选择运行进程", false).Padding(4, 10).Clicked() {
				s.refreshRuleMatchCacheAsync()
				s.capPickerQuery = ""
				s.capPickerModal = true
			}
			if iconLabelButton(c, icoSparkles, "预设中心", false).Padding(4, 10).
				Tooltip("打开预设中心，一键为常见内存大户设置内存限额").Clicked() {
				s.openPresetCenter(2)
			}
		})
	})

	// Build sorted saved cap list directly from s.cfg so edits appear instantaneously.
	savedCaps := make([]engine.SavedCapRule, 0, len(s.cfg.ProcessMemoryCapsMB))
	for name, mb := range s.cfg.ProcessMemoryCapsMB {
		if mb >= 64 {
			savedCaps = append(savedCaps, engine.SavedCapRule{ProcName: name, CapMB: mb})
		}
	}
	sort.Slice(savedCaps, func(i, j int) bool {
		return savedCaps[i].ProcName < savedCaps[j].ProcName
	})

	q := strings.ToLower(strings.TrimSpace(s.ruleSearch))
	visibleCaps := make([]engine.SavedCapRule, 0, len(savedCaps))
	for _, rule := range savedCaps {
		if q != "" && !strings.Contains(rule.ProcName, q) {
			continue
		}
		visibleCaps = append(visibleCaps, rule)
	}
	var removeName string

	ui.Column(c).Grow(1).MinHeight(0).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
		if len(visibleCaps) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Gap(8).Padding(24).Children(func() {
				ui.Icon(c, icoLock).Size(28, 28).TextColor(t.TextMuted.Alpha(0.6))
				if len(savedCaps) == 0 {
					ui.Text(c, "暂未配置进程内存限额").FontSize(13.5).FontWeight(600)
					ui.Text(c, "点击上方「选择运行进程」挑选软件即可立即控载物理内存，也可在「进程」页右键设置").FontSize(12).TextColor(t.TextMuted)
				} else {
					ui.Text(c, "没有符合筛选条件的限额规则").FontSize(13).TextColor(t.TextMuted)
				}
			})
		} else {
			s.capListState.Key = func(i int) any {
				if i >= 0 && i < len(visibleCaps) {
					return visibleCaps[i].ProcName
				}
				return i
			}
			ui.List(c, &s.capListState, len(visibleCaps), func(i int) {
				rule := visibleCaps[i]
				rName := rule.ProcName
				rMB := rule.CapMB
				st := s.extGuard.RuleStatus(rName)
				hits := st.MatchedCount
				liveWSMB := st.TotalWSMB
				if hits == 0 {
					hits, _ = s.matchRunningCount(rName)
					if liveWSMB <= 0 {
						liveWSMB = s.matchRunningWSMB(rName)
					}
				}

				ui.Column(c).FillWidth().Children(func() {
					if i > 0 {
						ui.Divider(c)
					}
					ui.Row(c).Padding(9, 14).AlignItems(ui.Center).Gap(10).Children(func() {
						ui.Icon(c, icoLock).Size(14, 14).TextColor(t.Warning)
						ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
								ui.Text(c, rName).FontSize(12.5).FontWeight(600).SingleLine()
								if config.IsWildcardPattern(rName) {
									statusPill(c, nil, "通配符", t.Accent)
								}
							})
							if hits > 0 {
								usageCol := t.TextMuted
								if liveWSMB > float64(rMB)*1.05 {
									usageCol = t.Warning
								}
								subText := fmt.Sprintf("当前占用 %.0f MB（共 %d 个实例）", liveWSMB, hits)
								if st.TrimCount > 0 {
									subText = fmt.Sprintf("当前占用 %.0f MB（共 %d 个实例，已超标压回 %d 次）", liveWSMB, hits, st.TrimCount)
								}
								ui.Text(c, subText).FontSize(11).TextColor(usageCol).SingleLine()
							}
						})

						if st.ActiveCount > 0 && st.FailedCount == 0 {
							statusPill(c, icoCheck, fmt.Sprintf("已控载 %d 实例", st.ActiveCount), t.Success)
						} else if st.ActiveCount > 0 && st.FailedCount > 0 {
							ui.Box(c).Tooltip(st.LastError).Children(func() {
								statusPill(c, icoAlert, fmt.Sprintf("控载 %d/%d", st.ActiveCount, st.ActiveCount+st.FailedCount), t.Warning)
							})
						} else if st.FailedCount > 0 {
							ui.Box(c).Tooltip(st.LastError).Children(func() {
								statusPill(c, icoAlert, "权限受限", t.Danger)
							})
						} else if hits > 0 {
							statusPill(c, icoClock, fmt.Sprintf("匹配 %d 实例", hits), t.TextMuted)
						} else {
							ui.Text(c, "等待进程启动").FontSize(11.5).TextColor(t.TextMuted).SingleLine()
						}

						ui.PopoverMenuButton(c, fmt.Sprintf("≤ %d MB", rMB), func(m *ui.Menu) {
							for _, mb := range []int{128, 256, 512, 1024, 1536, 2048, 4096, 8192} {
								v := mb
								lbl := fmt.Sprintf("%d MB", v)
								if v >= 1024 && v%1024 == 0 {
									lbl = fmt.Sprintf("%d GB", v/1024)
								}
								if m.Item(lbl).Radio(rMB == v).Chosen() {
									if s.cfg.ProcessMemoryCapsMB == nil {
										s.cfg.ProcessMemoryCapsMB = make(map[string]int)
									}
									s.cfg.ProcessMemoryCapsMB[rName] = v
									dirty = true
									toastMsg = fmt.Sprintf("已将 %s 限额调整为 %d MB", rName, v)
								}
							}
						}, ui.PopoverMenuButtonOptions{
							At:   ui.AnchorBottomEnd,
							Self: ui.AnchorTopEnd,
						}).Padding(3, 8)

						if iconLabelButton(c, icoTrash, "移除", false).Padding(3, 9).Clicked() {
							removeName = rName
						}
					})
				})
			}).Grow(1).MinHeight(0).FillWidth()
		}
	})

	// Floating Modal Dialog: Pick Running Process for Memory Cap
	ui.Modal(c, &s.capPickerModal, func() {
		ui.Column(c).Width(560).Padding(16, 18).Gap(10).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Icon(c, icoLock).Size(16, 16).TextColor(t.Warning)
				ui.Text(c, "选择运行中进程设置内存限额").FontSize(14).FontWeight(600)
				ui.Spacer(c)
				if iconLabelButton(c, icoRefresh, "", false).Padding(4, 7).Tooltip("刷新进程列表").Clicked() {
					s.refreshRuleMatchCacheAsync()
				}
			})

			ui.SearchField(c, &s.capPickerQuery).Placeholder("输入进程名筛选（已自动排除系统核心进程）...").Label("筛选限额进程").FillWidth()

			pq := strings.ToLower(strings.TrimSpace(s.capPickerQuery))
			// Sort copy by total physical working set descending so actual RAM hogs appear at top.
			candidates := make([]runningProcCount, 0, len(s.runningProcSummary))
			for _, proc := range s.runningProcSummary {
				if proc.IsCoreProtected {
					continue
				}
				if pq != "" && !strings.Contains(proc.LowerName, pq) {
					continue
				}
				candidates = append(candidates, proc)
			}
			sort.Slice(candidates, func(i, j int) bool {
				if candidates[i].WSMB != candidates[j].WSMB {
					return candidates[i].WSMB > candidates[j].WSMB
				}
				return candidates[i].MaxCommitMB > candidates[j].MaxCommitMB
			})

			s.capPickerListState.Key = func(i int) any {
				if i >= 0 && i < len(candidates) {
					return candidates[i].LowerName
				}
				return i
			}
			ui.Column(c).Height(320).FillWidth().Radius(8).Border(1, t.Border).Background(subtleSurfaceBg(t)).Children(func() {
				if len(candidates) == 0 {
					ui.Column(c).Grow(1).FillWidth().Padding(32).Center().Children(func() {
						ui.Text(c, "没有可限额的运行中用户进程").FontSize(12.5).TextColor(t.TextMuted)
					})
				} else {
					ui.List(c, &s.capPickerListState, len(candidates), func(i int) {
						p := candidates[i]
						recMB := recommendedCapForRunning(p, s.cfg.MemoryCapMode)
						existingCap := s.cfg.ProcessMemoryCapsMB[p.LowerName]

						ui.Column(c).FillWidth().Children(func() {
							if i > 0 {
								ui.Divider(c)
							}
							ui.Row(c).Padding(8, 12).AlignItems(ui.Center).Gap(8).Children(func() {
								ui.Icon(c, icoCpu).Size(14, 14).TextColor(t.TextMuted)
								ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
									ui.Text(c, p.Name).FontSize(12.5).FontWeight(500).SingleLine()
									ui.Text(c, fmt.Sprintf("%d 个实例，总物理内存 %.0f MB，峰值提交 %.0f MB", p.Count, p.WSMB, p.MaxCommitMB)).
										FontSize(11).TextColor(t.TextMuted).SingleLine()
								})

								if existingCap > 0 {
									statusPill(c, icoLock, fmt.Sprintf("已设 %dM", existingCap), t.Warning)
								} else {
									recTip := "设为推荐物理控载限额，超标部分将立即压回"
									if isHardCommit {
										recTip = "按当前峰值提交的 125% 设置防泄漏硬上限"
									}
									if iconLabelButton(c, icoLock, fmt.Sprintf("推荐 %dM", recMB), false).
										Padding(4, 9).Tooltip(recTip).Clicked() {
										if s.cfg.ProcessMemoryCapsMB == nil {
											s.cfg.ProcessMemoryCapsMB = make(map[string]int)
										}
										s.cfg.ProcessMemoryCapsMB[p.LowerName] = recMB
										dirty = true
										toastMsg = fmt.Sprintf("已对 %s 启用 %d MB 内存限额", p.Name, recMB)
									}
								}

								if iconLabelButton(c, icoEdit, "自定义", false).
									Padding(4, 8).Tooltip("填入上方输入框手动指定上限").Clicked() {
									s.capRuleNameInput = p.LowerName
									s.capRuleMBInput = strconv.Itoa(recMB)
									s.capPickerModal = false
								}
							})
						})
					}).Grow(1).MinHeight(0).FillWidth()
				}
			})

			pickerFoot := "物理控载模式下推荐值约为当前物理占用的 75%，如需指定数值可点「自定义」"
			if isHardCommit {
				pickerFoot = "严格硬顶模式下推荐值为当前峰值提交的 125%，如需指定数值可点「自定义」"
			}
			ui.Row(c).AlignItems(ui.Center).Children(func() {
				ui.Text(c, pickerFoot).FontSize(11.5).TextColor(t.TextMuted)
				ui.Spacer(c)
				if primaryIconButton(c, icoCheck, "完成", false).Padding(5, 14).Clicked() {
					s.capPickerModal = false
				}
			})
		})
	})

	if removeName != "" {
		if s.asyncConfigCommit {
			rn := removeName
			go s.extGuard.LiftCapsByName(rn)
		} else {
			s.extGuard.LiftCapsByName(removeName)
		}
		delete(s.cfg.ProcessMemoryCapsMB, removeName)
		dirty = true
		toastMsg = fmt.Sprintf("已移除 %s 的内存限额并恢复原工作集配额", removeName)
	}

	if dirty {
		if s.commitConfig(0, false, func(msg string) { c.Toast(msg) }) && toastMsg != "" {
			c.Toast(toastMsg)
		}
		s.refreshRuleMatchCacheAsync()
		s.cappedCount = s.extGuard.ActiveCapCount()
	} else if toastMsg != "" {
		c.Toast(toastMsg)
	}
}

func (s *Shell) renderCoreWhitelistPane(c *ui.Context, items []engine.CoreWhitelistItem) {
	t := c.Theme()
	dirty := false
	toastMsg := ""

	disabledSet := make(map[string]bool, len(s.cfg.DisabledCoreWhitelist))
	for _, d := range s.cfg.DisabledCoreWhitelist {
		disabledSet[d] = true
	}

	q := strings.ToLower(strings.TrimSpace(s.ruleSearch))

	ui.Row(c).Shrink(0).Padding(10, 14).Radius(10).Background(cardBg(t)).Border(1, t.Border).AlignItems(ui.Center).Gap(10).Children(func() {
		ui.Icon(c, icoShield).Size(15, 15).TextColor(t.Accent)
		ui.Text(c, "内置保护防止桌面、输入法、代理与外设驱动卡顿；除系统核心外，其余项可按需关闭保护").
			FontSize(12).TextColor(t.TextMuted).Grow(1).Shrink(1).SingleLine()
		if len(s.cfg.DisabledCoreWhitelist) > 0 {
			if iconLabelButton(c, icoRotateCcw, fmt.Sprintf("全部恢复 (%d 项已关)", len(s.cfg.DisabledCoreWhitelist)), false).
				Padding(4, 9).Clicked() {
				s.cfg.DisabledCoreWhitelist = []string{}
				dirty = true
				toastMsg = "已恢复全部内置保护项"
			}
		}
	})

	visibleCore := items
	if q != "" {
		filteredCore := make([]engine.CoreWhitelistItem, 0, len(items))
		for _, item := range items {
			if strings.Contains(item.Name, q) || strings.Contains(strings.ToLower(item.Category), q) {
				filteredCore = append(filteredCore, item)
			}
		}
		visibleCore = filteredCore
	}
	s.coreListState.Key = func(i int) any {
		if i >= 0 && i < len(visibleCore) {
			return visibleCore[i].Name
		}
		return i
	}

	ui.Column(c).Grow(1).MinHeight(0).Radius(10).Background(cardBg(t)).Border(1, t.Border).Children(func() {
		if len(visibleCore) == 0 {
			ui.Column(c).Grow(1).FillWidth().Center().Padding(24).Children(func() {
				ui.Text(c, "没有符合筛选条件的内置保护项").FontSize(13).TextColor(t.TextMuted)
			})
		} else {
			ui.List(c, &s.coreListState, len(visibleCore), func(i int) {
				item := visibleCore[i]
				name := item.Name
				cat := item.Category
				isKernelLocked := cat == "系统核心" || name == "dwm.exe" || name == "explorer.exe" || name == "audiodg.exe"
				enabled := !disabledSet[name]
				hits, _ := s.matchRunningCount(name)

				ui.Column(c).FillWidth().Children(func() {
					if i > 0 {
						ui.Divider(c)
					}
					ui.Row(c).Padding(7, 14).AlignItems(ui.Center).Gap(10).Children(func() {
						ui.Text(c, name).FontSize(12.5).FontWeight(500).Grow(1).SingleLine()
						statusPill(c, nil, cat, t.TextMuted)
						if hits > 0 {
							statusPill(c, nil, fmt.Sprintf("运行中 (%d)", hits), t.Success)
						}
						if isKernelLocked {
							ui.Row(c).Width(74).Shrink(0).Justify(ui.End).Children(func() {
								statusPill(c, icoLock, "锁定", t.TextMuted)
							})
						} else {
							ui.Row(c).Width(74).Shrink(0).Justify(ui.End).Children(func() {
								if ui.Switch(c, &enabled).Label(name).Changed() {
									if enabled {
										delete(disabledSet, name)
									} else {
										disabledSet[name] = true
									}
									next := make([]string, 0, len(disabledSet))
									for k, v := range disabledSet {
										if v {
											next = append(next, k)
										}
									}
									sort.Strings(next)
									s.cfg.DisabledCoreWhitelist = next
									dirty = true
								}
							})
						}
					})
				})
			}).Grow(1).MinHeight(0).FillWidth()
		}
	})

	if dirty {
		if s.commitConfig(0, false, func(msg string) { c.Toast(msg) }) && toastMsg != "" {
			c.Toast(toastMsg)
		}
	}
}
