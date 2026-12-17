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

	"github.com/egoist/mygo/ui"
)

func safeDynamicCapMB(row procRowView, capMode string) int {
	if capMode == config.MemoryCapModeHardCommit {
		baseMB := math.Max(row.PrivWSMB, row.CommitMB)
		return int(math.Max(512, math.Ceil(baseMB*1.25/64.0)*64.0))
	}
	if row.PrivWSMB >= 256 {
		target := math.Floor(row.PrivWSMB*0.75/64.0) * 64.0
		if target < 128 {
			target = 128
		}
		return int(target)
	}
	target := math.Ceil(row.PrivWSMB/64.0) * 64.0
	if target < 128 {
		target = 128
	}
	return int(target)
}

func (s *Shell) renderProcessTab(c *ui.Context) {
	t := c.Theme()

	// Single spacious Top Toolbar: Search + Status Dropdown + Sort + Refresh
	filterNames := []string{"全部状态", "已节能", "白名单", "黑名单", "已设限额", "可优化"}
	curFilterName := filterNames[0]
	if s.procFilterMode >= 0 && s.procFilterMode < len(filterNames) {
		curFilterName = filterNames[s.procFilterMode]
	}

	ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(8).Children(func() {
		if ui.SearchField(c, &s.filterQuery).Placeholder("搜索进程名或 PID...").Label("搜索进程").Width(195).Changed() {
			s.applyProcessFilter()
		}

		ui.PopoverMenuButton(c, curFilterName, func(m *ui.Menu) {
			for idx, lbl := range filterNames {
				i := idx
				if m.Item(lbl).Radio(s.procFilterMode == i).Chosen() {
					s.procFilterMode = i
					s.applyProcessFilter()
				}
			}
		}).Padding(5, 10)

		prevSort := s.sortMode
		ui.Segmented(c, &s.sortMode, "内存", "提交", "CPU", "名称")
		if s.sortMode != prevSort {
			s.sortProcessRows(s.allProcs)
			s.applyProcessFilter()
		}

		ui.Spacer(c)

		if iconLabelButton(c, icoRefresh, "刷新", false).Clicked() {
			s.rebuildProcessRowsAsync()
		}
	})

	cols := []ui.TableColumn{
		{Title: "进程"},
		{Title: "PID", Width: 64, Align: ui.End},
		{Title: "内存", Width: 90, Align: ui.End},
		{Title: "提交", Width: 90, Align: ui.End},
		{Title: "CPU", Width: 58, Align: ui.End},
		{Title: "状态", Width: 196},
	}

	// Process Table Card
	ui.Column(c).Grow(1).MinHeight(0).Radius(10).Background(cardBg(t)).Border(1, t.Border).Padding(6).Children(func() {
		tbl := ui.Table(c, &s.procTableState, cols, len(s.filteredProcs), func(row, col int) {
			if row < 0 || row >= len(s.filteredProcs) {
				return
			}
			item := s.filteredProcs[row]
			switch col {
			case 0:
				ui.Text(c, item.Name).FontSize(12.5).SingleLine()
			case 1:
				ui.Text(c, item.PIDStr).FontSize(12).TextColor(t.TextMuted).SingleLine()
			case 2:
				ui.Text(c, item.PrivWSStr).FontSize(12.5).SingleLine()
			case 3:
				ui.Text(c, item.CommitStr).FontSize(12).TextColor(t.TextMuted).SingleLine()
			case 4:
				ui.Text(c, item.CPUStr).FontSize(12).TextColor(t.TextMuted).SingleLine()
			case 5:
				s.renderProcessStatusCell(c, item)
			}
		}).Grow(1)

		s.syncSelectedProcess()

		// Double-click or press Enter on a row to toggle efficiency mode directly.
		if tbl.Submitted() && s.selectedProc >= 0 && s.selectedProc < len(s.filteredProcs) {
			row := s.filteredProcs[s.selectedProc]
			if row.IsDyed {
				s.queuedRowAction = pendingRowAction{kind: rowActionRestore, key: row.Key, row: row}
			} else if !row.IsCoreProtected && !row.InCustomWhitelist && !row.IsDynamicExempt {
				s.queuedRowAction = pendingRowAction{kind: rowActionDye, key: row.Key, row: row}
			}
		}
	})

	// Bottom Contextual Action Bar
	hasSel := s.selectedProc >= 0 && s.selectedProc < len(s.filteredProcs)
	var selRow procRowView
	if hasSel {
		selRow = s.filteredProcs[s.selectedProc]
	}
	canMutateWorkingSet := hasSel && !selRow.IsCoreProtected && !selRow.InCustomWhitelist && !selRow.IsDynamicExempt

	ui.Row(c).Shrink(0).Padding(9, 12).Radius(10).Background(cardBg(t)).Border(1, t.Border).AlignItems(ui.Center).Gap(8).Children(func() {
		if hasSel {
			ui.Icon(c, icoCpu).Size(15, 15).TextColor(t.Accent)
			ui.Column(c).MinWidth(0).Shrink(1).Gap(1).Children(func() {
				ui.Text(c, selRow.Name).FontSize(12.5).FontWeight(600).SingleLine()
				ui.Text(c, fmt.Sprintf("PID %s，已提交 %s", selRow.PIDStr, selRow.CommitStr)).FontSize(11).TextColor(t.TextMuted).SingleLine()
			})
		} else {
			ui.Text(c, fmt.Sprintf("共 %d 个进程，正在节能 %d 个，已设限额 %d 项",
				len(s.filteredProcs), s.dyedCount, s.cappedCount)).
				FontSize(12).TextColor(t.TextMuted).SingleLine().Shrink(1)
		}

		ui.Spacer(c)

		if hasSel {
			if iconLabelButton(c, icoScissors, "释放", !canMutateWorkingSet).
				Tooltip("释放选中进程的闲置内存").
				Clicked() && canMutateWorkingSet {
				s.queuedRowAction = pendingRowAction{kind: rowActionStripWS, key: selRow.Key, row: selRow}
			}

			if selRow.IsDyed {
				if iconLabelButton(c, icoRotateCcw, "恢复", false).
					Tooltip("恢复默认优先级").
					Clicked() {
					s.queuedRowAction = pendingRowAction{kind: rowActionRestore, key: selRow.Key, row: selRow}
				}
			} else {
				if iconLabelButton(c, icoLeaf, "节能", !canMutateWorkingSet).
					Tooltip("降低后台内存与 CPU 优先级").
					Clicked() && canMutateWorkingSet {
					s.queuedRowAction = pendingRowAction{kind: rowActionDye, key: selRow.Key, row: selRow}
				}
			}

			capSubmitted := ui.TextInput(c, &s.customCapEdit).
				Placeholder("上限MB").
				Width(72).
				Disabled(selRow.IsCoreProtected).
				Submitted()
			if capSubmitted && !selRow.IsCoreProtected {
				s.applyCustomCapInput(selRow)
			}

			if selRow.CapMB > 0 && strings.TrimSpace(s.customCapEdit) == "" {
				if iconLabelButton(c, icoUnlock, "取消限额", false).Clicked() {
					s.queuedRowAction = pendingRowAction{kind: rowActionLiftCap, key: selRow.Key, row: selRow}
				}
			} else {
				btnText := "限制内存"
				if strings.TrimSpace(s.customCapEdit) != "" {
					btnText = "应用限额"
				}
				capTip := "物理控载模式下限制物理内存占用，超标自动压回且不闪退"
				if s.cfg.MemoryCapMode == config.MemoryCapModeHardCommit {
					capTip = "严格硬顶模式：超过提交上限可能导致该程序退出"
				}
				if iconLabelButton(c, icoLock, btnText, selRow.IsCoreProtected).
					Tooltip(capTip).
					Clicked() && !selRow.IsCoreProtected {
					if strings.TrimSpace(s.customCapEdit) != "" {
						s.applyCustomCapInput(selRow)
					} else {
						s.queuedRowAction = pendingRowAction{kind: rowActionSetCap, key: selRow.Key, row: selRow, capMB: safeDynamicCapMB(selRow, s.cfg.MemoryCapMode)}
					}
				}
			}

			if selRow.InCustomWhitelist {
				if iconLabelButton(c, icoShield, "移出白名单", false).Clicked() {
					s.queuedRowAction = pendingRowAction{kind: rowActionRemoveWhitelist, key: selRow.Key, row: selRow}
				}
			} else {
				if iconLabelButton(c, icoShieldChk, "白名单", selRow.IsCoreProtected).Clicked() && !selRow.IsCoreProtected {
					s.queuedRowAction = pendingRowAction{kind: rowActionAddWhitelist, key: selRow.Key, row: selRow}
				}
			}

			if selRow.InBlacklist {
				if iconLabelButton(c, icoRotateCcw, "移出黑名单", false).Clicked() {
					s.queuedRowAction = pendingRowAction{kind: rowActionRemoveBlacklist, key: selRow.Key, row: selRow}
				}
			} else {
				if iconLabelButton(c, icoBan, "黑名单", selRow.IsSystemCore).
					Tooltip("加入黑名单后无视宽限期，强制节能").
					Clicked() && !selRow.IsSystemCore {
					s.queuedRowAction = pendingRowAction{kind: rowActionAddBlacklist, key: selRow.Key, row: selRow}
				}
			}
		}
	})
}

func (s *Shell) renderProcessStatusCell(c *ui.Context, item procRowView) {
	t := c.Theme()

	var ic *ui.SVG
	col := t.TextMuted

	switch item.StatusKind {
	case statusForeground:
		ic = icoShield
		col = t.Accent
	case statusAudio:
		ic = icoVolume
		col = t.Success
	case statusCustomWL:
		ic = icoShieldChk
		col = t.Accent
	case statusCoreWL:
		ic = icoLock
		col = t.TextMuted
	case statusSystem:
		ic = icoLock
		col = t.TextMuted
	case statusDyed:
		ic = icoLeaf
		col = t.Success
	case statusBlacklisted:
		ic = icoBan
		col = t.Warning
	case statusCooldown:
		ic = icoClock
		col = t.Warning
	}

	ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
		if ic != nil {
			ui.Icon(c, ic).Size(13, 13).TextColor(col)
		}
		ui.Text(c, item.StatusText).FontSize(12).TextColor(col).SingleLine()

		if item.CapMB > 0 {
			capCol := t.Warning
			if item.NearCap {
				capCol = t.Danger
			}
			ui.Row(c).Padding(1, 5).Radius(4).Background(capCol.Alpha(0.14)).AlignItems(ui.Center).Gap(3).Children(func() {
				if item.NearCap {
					ui.Icon(c, icoAlert).Size(11, 11).TextColor(capCol)
				} else {
					ui.Icon(c, icoLock).Size(11, 11).TextColor(capCol)
				}
				ui.Text(c, fmt.Sprintf("%dM %d%%", item.CapMB, item.CapPct)).FontSize(11).FontWeight(500).TextColor(capCol).SingleLine()
			})
		}
	})
}

func (s *Shell) applyCustomCapInput(selRow procRowView) {
	raw := strings.TrimSpace(s.customCapEdit)
	mb, err := strconv.Atoi(raw)
	if err != nil || mb < 64 || mb > 65536 {
		s.pendingToast = "请输入 64 ~ 65536 之间的整数 MB"
		return
	}
	if s.cfg.MemoryCapMode == config.MemoryCapModeHardCommit {
		minSafe := int(math.Ceil(selRow.CommitMB * 1.05))
		if mb < minSafe {
			s.pendingToast = fmt.Sprintf("严格硬顶上限 %d MB 低于当前提交量 (%.0f MB)", mb, selRow.CommitMB)
			return
		}
	}
	s.customCapEdit = ""
	s.queuedRowAction = pendingRowAction{kind: rowActionSetCap, key: selRow.Key, row: selRow, capMB: mb}
}

func procMenuItemID(key engine.ProcKey, action string) string {
	return fmt.Sprintf("proc:%d:%d:%s", key.PID, key.CreateTime, action)
}

func (s *Shell) queueMenuAction(kind pendingRowActionKind, targetKey engine.ProcKey, latchedRow procRowView, capMB int) {
	if idx, liveRow, ok := s.findFilteredProc(targetKey); ok {
		if s.selectedKey != targetKey {
			s.customCapEdit = ""
		}
		s.selectedProc = idx
		s.selectedKey = targetKey
		s.queuedRowAction = pendingRowAction{kind: kind, key: targetKey, row: liveRow, capMB: capMB}
	} else {
		s.selectedProc = -1
		s.selectedKey = engine.ProcKey{}
		s.customCapEdit = ""
		s.queuedRowAction = pendingRowAction{kind: kind, key: targetKey, row: latchedRow, capMB: capMB}
	}
	s.menuTargetKey = engine.ProcKey{}
	s.menuTargetRow = procRowView{}
}

func (s *Shell) buildProcessCellMenu(m *ui.Menu, row, col int) {
	if row < 0 || row >= len(s.filteredProcs) {
		return
	}
	item := s.filteredProcs[row]
	targetKey := item.Key
	s.menuTargetKey = targetKey
	s.menuTargetRow = item
	blockActiveTrim := item.IsCoreProtected || item.InCustomWhitelist || item.IsDynamicExempt

	if m.Item(fmt.Sprintf("释放内存 (%s)", item.Name)).
		ID(procMenuItemID(targetKey, "strip")).
		Icon(menuIconFor(icoScissors)).
		Disabled(blockActiveTrim).
		Chosen() {
		s.queueMenuAction(rowActionStripWS, targetKey, item, 0)
	}

	if item.IsDyed {
		if m.Item("恢复默认优先级").
			ID(procMenuItemID(targetKey, "restore")).
			Icon(menuIconFor(icoRotateCcw)).
			Chosen() {
			s.queueMenuAction(rowActionRestore, targetKey, item, 0)
		}
	} else {
		if m.Item("设为节能模式").
			ID(procMenuItemID(targetKey, "dye")).
			Icon(menuIconFor(icoLeaf)).
			Disabled(blockActiveTrim).
			Chosen() {
			s.queueMenuAction(rowActionDye, targetKey, item, 0)
		}
	}

	m.Separator()

	m.Submenu("限制最大内存", func(sub *ui.Menu) {
		savedCap := s.extGuard.PersistentCapForName(item.LowerName)
		effectiveCap := savedCap
		if effectiveCap == 0 {
			effectiveCap = item.CapMB
		}
		isHardCommit := s.cfg.MemoryCapMode == config.MemoryCapModeHardCommit
		minSafeCapMB := int(math.Ceil(item.CommitMB * 1.05))

		if sub.Item("不限制").
			ID(procMenuItemID(targetKey, "cap:0")).
			Checked(effectiveCap == 0).
			Chosen() {
			s.queueMenuAction(rowActionLiftCap, targetKey, item, 0)
		}
		sub.Separator()

		presets := []int{128, 256, 512, 1024, 1536, 2048, 4096, 8192}
		for _, mb := range presets {
			capVal := mb
			label := fmt.Sprintf("%d MB", capVal)
			if capVal >= 1024 && capVal%1024 == 0 {
				label = fmt.Sprintf("%d GB", capVal/1024)
			}
			belowCommit := isHardCommit && capVal < minSafeCapMB
			if belowCommit {
				label = fmt.Sprintf("%s（低于当前 %.0f MB）", label, item.CommitMB)
			}
			if sub.Item(label).
				ID(procMenuItemID(targetKey, fmt.Sprintf("cap:%d", capVal))).
				Disabled(item.IsCoreProtected || belowCommit).
				Checked(effectiveCap == capVal).
				Chosen() {
				s.queueMenuAction(rowActionSetCap, targetKey, item, capVal)
			}
		}

		dynCap := safeDynamicCapMB(item, s.cfg.MemoryCapMode)
		dynLabel := fmt.Sprintf("推荐物理控载 (%d MB)", dynCap)
		if isHardCommit {
			dynLabel = fmt.Sprintf("当前 125%% (%d MB)", dynCap)
		}
		if sub.Item(dynLabel).
			ID(procMenuItemID(targetKey, "cap:dyn")).
			Disabled(item.IsCoreProtected).
			Chosen() {
			s.queueMenuAction(rowActionSetCap, targetKey, item, dynCap)
		}
	}).Icon(menuIconFor(icoLock))

	if item.IsWSL {
		m.Separator()
		if m.Item("释放 WSL2 内存").
			ID(procMenuItemID(targetKey, "wsl")).
			Icon(menuIconFor(icoTerminal)).
			Disabled(s.wslBusy.Load()).
			Chosen() {
			s.queueMenuAction(rowActionReliefWSL, targetKey, item, 0)
		}
	}

	m.Separator()

	if item.InCustomWhitelist {
		rmLabel := "移出白名单"
		if item.MatchedRule != "" && item.MatchedRule != item.LowerName {
			rmLabel = fmt.Sprintf("移出白名单 (%s)", item.MatchedRule)
		}
		if m.Item(rmLabel).
			ID(procMenuItemID(targetKey, "wl:remove")).
			Icon(menuIconFor(icoShield)).
			Chosen() {
			s.queueMenuAction(rowActionRemoveWhitelist, targetKey, item, 0)
		}
	} else {
		if m.Item("加入白名单").
			ID(procMenuItemID(targetKey, "wl:add")).
			Icon(menuIconFor(icoShieldChk)).
			Disabled(item.IsCoreProtected).
			Chosen() {
			s.queueMenuAction(rowActionAddWhitelist, targetKey, item, 0)
		}
	}

	if item.InBlacklist {
		rmLabel := "移出黑名单"
		if item.MatchedRule != "" && item.MatchedRule != item.LowerName {
			rmLabel = fmt.Sprintf("移出黑名单 (%s)", item.MatchedRule)
		}
		if m.Item(rmLabel).
			ID(procMenuItemID(targetKey, "bl:remove")).
			Icon(menuIconFor(icoRotateCcw)).
			Chosen() {
			s.queueMenuAction(rowActionRemoveBlacklist, targetKey, item, 0)
		}
	} else {
		if m.Item("加入黑名单（强制节能）").
			ID(procMenuItemID(targetKey, "bl:add")).
			Icon(menuIconFor(icoBan)).
			Disabled(item.IsSystemCore).
			Chosen() {
			s.queueMenuAction(rowActionAddBlacklist, targetKey, item, 0)
		}
	}
}

func (s *Shell) stripProcessWSAsync(key engine.ProcKey, name string, fromFlyout bool) {
	go func() {
		err := s.trimProcessWS(key)
		sample := s.collectTelemetrySample(s.hasOpenWindow() && s.activeTabAtomic.Load() == 1)
		s.runOnUI(func() {
			if s.explicitQuit.Load() {
				return
			}
			winOpen := s.hasOpenWindow()
			flyOpen := s.hasFlyout()
			s.applyTelemetrySample(sample, winOpen && s.activeTab == 1, flyOpen)
			if err != nil {
				msg := fmt.Sprintf("无法释放 %s 内存（权限不足或已退出）", name)
				if fromFlyout {
					s.flyoutErrMsg = msg
					if flyOpen {
						s.pendingFlyoutToast = msg
					} else {
						s.notifyUser("Soide · 释放失败", msg, false)
					}
				}
				if !fromFlyout || winOpen {
					s.pendingToast = msg
				}
			} else {
				msg := fmt.Sprintf("已释放 %s 闲置内存", name)
				if fromFlyout {
					s.flyoutErrMsg = ""
					if flyOpen {
						s.pendingFlyoutToast = msg
					} else if !winOpen {
						s.notifyUser("Soide", msg, false)
					}
				}
				if !fromFlyout || winOpen {
					s.pendingToast = msg
				}
			}
			s.updateTrayAppearance(false)
			if winOpen {
				s.invalidateWindow()
			}
			if flyOpen {
				s.invalidateFlyout()
			}
		})
	}()
}

func (s *Shell) executeRowAction(act pendingRowAction) {
	targetKey := act.key
	if targetKey.PID == 0 {
		targetKey = act.row.Key
	}
	row := act.row
	if idx, liveRow, ok := s.findFilteredProc(targetKey); ok {
		row = liveRow
		if s.selectedKey != targetKey {
			s.customCapEdit = ""
		}
		s.selectedProc = idx
		s.selectedKey = targetKey
	} else if allRow, okAll := s.findAllProc(targetKey); okAll {
		row = allRow
	}
	switch act.kind {
	case rowActionStripWS:
		s.stripProcessWSAsync(row.Key, row.Name, false)

	case rowActionDye:
		s.mutateProcessDyeAsync(row.Key, row.Name, true, false)

	case rowActionRestore:
		s.mutateProcessDyeAsync(row.Key, row.Name, false, false)

	case rowActionSetCap:
		if s.cfg.ProcessMemoryCapsMB == nil {
			s.cfg.ProcessMemoryCapsMB = make(map[string]int)
		}
		s.cfg.ProcessMemoryCapsMB[row.LowerName] = act.capMB
		savedOK := s.commitConfig(0, false, nil)
		if savedOK {
			if s.asyncConfigCommit {
				s.pendingToast = fmt.Sprintf("已限制 %s 最大内存为 %d MB", row.Name, act.capMB)
			} else {
				st := s.extGuard.RuleStatus(row.LowerName)
				if st.ActiveCount > 0 {
					s.pendingToast = fmt.Sprintf("已对 %s（%d 个实例）启用 %d MB 内存限额", row.Name, st.ActiveCount, act.capMB)
				} else if st.FailedCount > 0 {
					s.pendingToast = fmt.Sprintf("已保存 %s 限额，但当前实例受保护：%s", row.Name, st.LastError)
				} else {
					s.pendingToast = fmt.Sprintf("已限制 %s 最大内存为 %d MB", row.Name, act.capMB)
				}
			}
		}
		s.rebuildProcessRowsAsync()

	case rowActionLiftCap:
		var matchedPats []string
		for pat := range s.cfg.ProcessMemoryCapsMB {
			if config.MatchProcessPattern(pat, row.LowerName) {
				matchedPats = append(matchedPats, pat)
			}
		}
		sort.Strings(matchedPats)
		if len(matchedPats) == 0 {
			if s.asyncConfigCommit {
				name := row.LowerName
				go s.extGuard.LiftCapsByName(name)
			} else {
				s.extGuard.LiftCapsByName(row.LowerName)
			}
		} else {
			for _, pat := range matchedPats {
				delete(s.cfg.ProcessMemoryCapsMB, pat)
			}
			if s.asyncConfigCommit {
				patsCopy := append([]string(nil), matchedPats...)
				go func() {
					for _, pat := range patsCopy {
						s.extGuard.LiftCapsByName(pat)
					}
				}()
			} else {
				for _, pat := range matchedPats {
					s.extGuard.LiftCapsByName(pat)
				}
			}
		}
		if s.commitConfig(0, false, nil) {
			if len(matchedPats) == 1 && matchedPats[0] != row.LowerName {
				s.pendingToast = fmt.Sprintf("已取消 %s 的内存限额（规则 %s）", row.Name, matchedPats[0])
			} else {
				s.pendingToast = fmt.Sprintf("已取消 %s 的内存限额", row.Name)
			}
		}
		s.rebuildProcessRowsAsync()

	case rowActionAddWhitelist:
		s.cfg.AddWhitelistRule(row.LowerName, "")
		s.exclusionsEdit = s.cfg.ExclusionsCSV()
		if s.asyncConfigCommit {
			k := row.Key
			go s.ledger.RestoreProcess(k)
		} else {
			s.ledger.RestoreProcess(row.Key)
		}
		if s.commitConfig(0, false, nil) {
			s.pendingToast = fmt.Sprintf("已将 %s 加入白名单", row.Name)
		}
		s.rebuildProcessRowsAsync()

	case rowActionRemoveWhitelist:
		targetPat := row.LowerName
		if row.MatchedRule != "" {
			targetPat = row.MatchedRule
		}
		s.cfg.RemoveWhitelistRule(targetPat)
		s.exclusionsEdit = s.cfg.ExclusionsCSV()
		if s.commitConfig(0, false, nil) {
			s.pendingToast = fmt.Sprintf("已将 %s 移出白名单", targetPat)
		}
		s.rebuildProcessRowsAsync()

	case rowActionAddBlacklist:
		s.cfg.AddBlacklistRule(row.LowerName, "")
		s.exclusionsEdit = s.cfg.ExclusionsCSV()
		if s.commitConfig(0, false, nil) {
			s.pendingToast = fmt.Sprintf("已将 %s 加入黑名单（强制节能）", row.Name)
		}
		s.rebuildProcessRowsAsync()

	case rowActionRemoveBlacklist:
		targetPat := row.LowerName
		if row.MatchedRule != "" {
			targetPat = row.MatchedRule
		}
		s.cfg.RemoveBlacklistRule(targetPat)
		if s.asyncConfigCommit {
			k := row.Key
			go s.ledger.RestoreProcess(k)
		} else {
			s.ledger.RestoreProcess(row.Key)
		}
		if s.commitConfig(0, false, nil) {
			s.pendingToast = fmt.Sprintf("已将 %s 移出黑名单", targetPat)
		}
		s.rebuildProcessRowsAsync()

	case rowActionReliefWSL:
		s.TriggerWSLReliefAsync()
	}
}
