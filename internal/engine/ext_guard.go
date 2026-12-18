//go:build windows && amd64

package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"soide/internal/config"
	"soide/internal/winapi"
)

const (
	createNoWindowFlag  uint32        = 0x08000000
	softReliefWaterPct                = 0.88 // Commit high-watermark warning & WS trim threshold
	assignRetryCooldown time.Duration = 2 * time.Minute
	activeTrimCooldown  time.Duration = 12 * time.Second
	minMultiProcFloorMB               = 24
	absMinPerPIDFloorMB               = 8
)

var ErrWSLNotRunning = errors.New("WSL2 当前未运行")

type activeCapEntry struct {
	rulePattern    string
	ruleCapMB      int
	effectivePIDMB int
	mode           string
	procName       string

	wsCapped    bool
	origWSMin   uintptr
	origWSMax   uintptr
	origWSFlags uint32

	jobHandle uintptr
	jobCapMB  int

	lastTrim time.Time
}

type failedCapEntry struct {
	until  time.Time
	reason string
}

type SavedCapRule struct {
	ProcName string
	CapMB    int
}

// RuleCapStatus holds truthful live enforcement telemetry for a single saved memory cap rule.
type RuleCapStatus struct {
	Pattern        string
	CapMB          int
	MatchedCount   int
	ActiveCount    int
	FailedCount    int
	LastError      string
	TotalWSMB      float64
	TotalCommitMB  float64
	MaxPIDWSMB     float64
	MaxPIDCommitMB float64
	TrimCount      int
	LastTrimAt     time.Time
}

// CapEnforcementSummary summarizes what a single EnforcePersistentCaps pass performed.
type CapEnforcementSummary struct {
	NewlyCapped  int
	Trimmed      int
	Failed       int
	TrimmedNames []string
}

type capWinAPIOps struct {
	openQuota      func(pid uint32, createTime int64) (uintptr, error)
	closeHandle    func(h uintptr)
	getWSQuota     func(h uintptr) (uintptr, uintptr, uint32, error)
	queryWSBytes   func(h uintptr) (uintptr, error)
	hardCapWS      func(h uintptr, maxBytes uintptr) error
	restoreWSQuota func(h uintptr, origMin, origMax uintptr, origFlags uint32) error
	emptyWS        func(h uintptr) error
	createJob      func() (uintptr, error)
	setJobMemLimit func(hJob uintptr, maxBytes uintptr) error
	assignPIDToJob func(hJob uintptr, pid uint32, createTime int64) error
}

type ExtGuard struct {
	enforceMu      sync.Mutex
	mu             sync.Mutex
	closed         bool
	activeCaps     map[ProcKey]activeCapEntry
	failedAssign   map[ProcKey]failedCapEntry
	persistentMB   map[string]int
	capMode        string
	aggregateMulti bool
	ruleStatuses   map[string]RuleCapStatus
	ruleTrimTotals map[string]int
	ruleLastTrim   map[string]time.Time
	lastWSLRelief  time.Time
	capOps         *capWinAPIOps
	wslReliefFn    func(ctx context.Context, snapter *Snapshotter, snap *SystemSnapshot, manual bool, onBattery bool, thresholdMB float64) (float64, bool, error)
}

func (g *ExtGuard) ops() capWinAPIOps {
	if g.capOps != nil {
		return *g.capOps
	}
	return capWinAPIOps{
		openQuota:      winapi.OpenVerifiedQuotaProcess,
		closeHandle:    winapi.CloseHandle,
		getWSQuota:     winapi.GetProcessWorkingSetQuota,
		queryWSBytes:   winapi.QueryProcessWorkingSetBytes,
		hardCapWS:      winapi.HardCapProcessWorkingSet,
		restoreWSQuota: winapi.RestoreProcessWorkingSetQuota,
		emptyWS:        winapi.EmptyProcessWorkingSet,
		createJob:      winapi.CreateAnonymousJobObject,
		setJobMemLimit: winapi.SetJobProcessMemoryLimit,
		assignPIDToJob: winapi.AssignVerifiedPIDToJobObject,
	}
}

func NewExtGuard(initialRules map[string]int) *ExtGuard {
	g := &ExtGuard{
		activeCaps:     make(map[ProcKey]activeCapEntry, 16),
		failedAssign:   make(map[ProcKey]failedCapEntry, 16),
		persistentMB:   make(map[string]int, len(initialRules)),
		capMode:        config.MemoryCapModeWorkingSet,
		aggregateMulti: true,
		ruleStatuses:   make(map[string]RuleCapStatus, len(initialRules)),
		ruleTrimTotals: make(map[string]int, len(initialRules)),
		ruleLastTrim:   make(map[string]time.Time, len(initialRules)),
	}
	g.SetPersistentCapRules(initialRules)
	return g
}

func (g *ExtGuard) HasCapRules() bool {
	g.mu.Lock()
	has := !g.closed && (len(g.persistentMB) > 0 || len(g.activeCaps) > 0)
	g.mu.Unlock()
	return has
}

// IsNearCap reports whether usedBytes has reached the 88% high-watermark of capMB.
func IsNearCap(usedBytes int64, capMB int) bool {
	if capMB <= 0 || usedBytes <= 0 {
		return false
	}
	return float64(usedBytes) >= float64(capMB)*1024*1024*softReliefWaterPct
}

// SetPolicy synchronizes saved memory cap rules together with enforcement mode and multi-process strategy.
func (g *ExtGuard) SetPolicy(rules map[string]int, mode string, aggregateMultiProc bool) {
	g.enforceMu.Lock()
	defer g.enforceMu.Unlock()

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.setPolicyLocked(rules, mode, aggregateMultiProc)
	g.mu.Unlock()
}

func (g *ExtGuard) setPolicyLocked(rules map[string]int, mode string, aggregateMultiProc bool) {
	if !config.IsValidMemoryCapMode(mode) {
		mode = config.MemoryCapModeWorkingSet
	}
	next := make(map[string]int, len(rules))
	for k, mb := range rules {
		name := strings.ToLower(strings.TrimSpace(k))
		if name != "" && mb >= 64 {
			if mb > 65536 {
				mb = 65536
			}
			next[name] = mb
		}
	}

	g.persistentMB = next
	g.capMode = mode
	g.aggregateMulti = aggregateMultiProc
	for pat := range g.ruleStatuses {
		if _, exists := next[pat]; !exists {
			delete(g.ruleStatuses, pat)
			delete(g.ruleTrimTotals, pat)
			delete(g.ruleLastTrim, pat)
		}
	}
	// Clear retry backoffs when policy changes so newly edited rules apply immediately.
	clear(g.failedAssign)
}

func (g *ExtGuard) SetPersistentCapRules(rules map[string]int) {
	g.enforceMu.Lock()
	defer g.enforceMu.Unlock()

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.setPolicyLocked(rules, g.capMode, g.aggregateMulti)
	g.mu.Unlock()
}

func (g *ExtGuard) CapMode() string {
	g.mu.Lock()
	m := g.capMode
	g.mu.Unlock()
	return m
}

func (g *ExtGuard) AggregateMultiProc() bool {
	g.mu.Lock()
	a := g.aggregateMulti
	g.mu.Unlock()
	return a
}

func (g *ExtGuard) PersistentCapForName(lowerName string) int {
	name := strings.ToLower(strings.TrimSpace(lowerName))
	g.mu.Lock()
	defer g.mu.Unlock()
	if mb, ok := g.persistentMB[name]; ok {
		return mb
	}
	for pat, mb := range g.persistentMB {
		if config.IsWildcardPattern(pat) && config.MatchProcessPattern(pat, name) {
			return mb
		}
	}
	return 0
}

func (g *ExtGuard) ListSavedCapRules() []SavedCapRule {
	g.mu.Lock()
	out := make([]SavedCapRule, 0, len(g.persistentMB))
	for name, mb := range g.persistentMB {
		out = append(out, SavedCapRule{ProcName: name, CapMB: mb})
	}
	g.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].ProcName < out[j].ProcName
	})
	return out
}

// RuleStatus returns the latest live enforcement telemetry for a saved cap rule pattern.
func (g *ExtGuard) RuleStatus(pattern string) RuleCapStatus {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	g.mu.Lock()
	st, ok := g.ruleStatuses[pat]
	if !ok {
		st = RuleCapStatus{
			Pattern:   pat,
			CapMB:     g.persistentMB[pat],
			TrimCount: g.ruleTrimTotals[pat],
		}
		if t, has := g.ruleLastTrim[pat]; has {
			st.LastTrimAt = t
		}
	}
	g.mu.Unlock()
	return st
}

// ActiveCapMB returns the effective per-PID cap (MB) currently armed for key, or 0 if uncapped.
func (g *ExtGuard) ActiveCapMB(key ProcKey) int {
	g.mu.Lock()
	entry, ok := g.activeCaps[key]
	g.mu.Unlock()
	if !ok {
		return 0
	}
	if entry.effectivePIDMB > 0 {
		return entry.effectivePIDMB
	}
	return entry.ruleCapMB
}

// ActiveRuleCapMB returns both the PID's effective working-set budget and the rule's configured limit.
func (g *ExtGuard) ActiveRuleCapMB(key ProcKey) (effectiveMB int, ruleCapMB int) {
	g.mu.Lock()
	entry, ok := g.activeCaps[key]
	g.mu.Unlock()
	if !ok {
		return 0, 0
	}
	return entry.effectivePIDMB, entry.ruleCapMB
}

func (g *ExtGuard) ActiveCapCount() int {
	g.mu.Lock()
	n := len(g.activeCaps)
	g.mu.Unlock()
	return n
}

// ComputePerPIDBudgets distributes a rule's MB limit across matched live processes.
// When aggregate is true and multiple instances exist (e.g. Edge/Chrome/VS Code), budgets are
// allocated proportionally so total resident RAM across all instances stays within ruleCapMB
// without starving tiny helper processes.
func ComputePerPIDBudgets(procs []ProcEntry, ruleCapMB int, aggregate bool) map[ProcKey]int {
	budgets := make(map[ProcKey]int, len(procs))
	if len(procs) == 0 || ruleCapMB <= 0 {
		return budgets
	}
	if !aggregate || len(procs) == 1 {
		for _, p := range procs {
			budgets[p.Key] = ruleCapMB
		}
		return budgets
	}

	wsOf := func(p ProcEntry) float64 {
		b := p.PrivateWSBytes
		if b <= 0 {
			b = int64(p.WorkingSet)
		}
		if b <= 0 {
			return 0
		}
		return float64(b) / (1024 * 1024)
	}

	minFloor := minMultiProcFloorMB
	if len(procs)*minFloor > ruleCapMB {
		minFloor = ruleCapMB / len(procs)
		if minFloor < absMinPerPIDFloorMB {
			minFloor = absMinPerPIDFloorMB
		}
	}

	totalWS := 0.0
	for _, p := range procs {
		totalWS += wsOf(p)
	}

	// Under aggregate budget: share spare headroom across instances so each PID stays bounded
	// without triggering unnecessary page eviction while total usage is already safe.
	if totalWS <= float64(ruleCapMB) {
		spareEach := (float64(ruleCapMB) - totalWS) / float64(len(procs))
		for _, p := range procs {
			target := int(math.Ceil(wsOf(p) + spareEach))
			if target < minFloor {
				target = minFloor
			}
			if target > ruleCapMB {
				target = ruleCapMB
			}
			budgets[p.Key] = target
		}
		return budgets
	}

	// Over aggregate budget: keep tiny helpers at minFloor and shrink oversized instances
	// proportionally so combined physical RAM drops right back below ruleCapMB.
	var large []ProcEntry
	largeTotalWS := 0.0
	smallBudgetSum := 0
	for _, p := range procs {
		ws := wsOf(p)
		if ws <= float64(minFloor) {
			budgets[p.Key] = minFloor
			smallBudgetSum += minFloor
		} else {
			large = append(large, p)
			largeTotalWS += ws
		}
	}

	if len(large) == 0 {
		return budgets
	}

	remBudget := float64(ruleCapMB - smallBudgetSum)
	for len(large) > 0 {
		if remBudget < float64(len(large)*absMinPerPIDFloorMB) {
			perLarge := int(math.Floor(float64(ruleCapMB) / float64(len(procs))))
			if perLarge < absMinPerPIDFloorMB {
				perLarge = absMinPerPIDFloorMB
			}
			for _, p := range large {
				budgets[p.Key] = perLarge
			}
			return budgets
		}

		var nextLarge []ProcEntry
		nextTotalWS := 0.0
		lockedAny := false
		for _, p := range large {
			ws := wsOf(p)
			var share float64
			if largeTotalWS > 0 {
				share = remBudget * (ws / largeTotalWS)
			}
			if share <= float64(minFloor) {
				budgets[p.Key] = minFloor
				remBudget -= float64(minFloor)
				lockedAny = true
			} else {
				nextLarge = append(nextLarge, p)
				nextTotalWS += ws
			}
		}
		if !lockedAny {
			break
		}
		large = nextLarge
		largeTotalWS = nextTotalWS
	}

	if len(large) == 0 {
		return budgets
	}

	for _, p := range large {
		share := remBudget * (wsOf(p) / largeTotalWS)
		target := int(math.Floor(share))
		if target < minFloor {
			target = minFloor
		}
		if target > ruleCapMB {
			target = ruleCapMB
		}
		budgets[p.Key] = target
	}
	return budgets
}

// ApplyProcessMemoryCap immediately applies a memory cap to a single live process.
// In working_set mode (default) it arms a kernel hard Working Set ceiling; in hard_commit mode
// it additionally attaches a Windows Job Object virtual Commit limit.
func (g *ExtGuard) ApplyProcessMemoryCap(key ProcKey, procName string, capMB int) error {
	if capMB < 64 {
		return fmt.Errorf("内存限额不能低于 64 MB")
	}
	g.enforceMu.Lock()
	defer g.enforceMu.Unlock()

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return fmt.Errorf("内存守护已关闭")
	}
	mode := g.capMode
	g.mu.Unlock()

	_, err := g.applyPIDCapLocked(key, strings.ToLower(procName), strings.ToLower(procName), capMB, capMB, mode, 0, true)
	return err
}

func (g *ExtGuard) applyPIDCapLocked(
	key ProcKey,
	procName string,
	rulePattern string,
	ruleCapMB int,
	pidCapMB int,
	mode string,
	currentPrivWSMB float64,
	forceTrimIfOver bool,
) (trimmed bool, err error) {
	if pidCapMB < absMinPerPIDFloorMB {
		pidCapMB = absMinPerPIDFloorMB
	}
	wsLimitBytes := uintptr(pidCapMB) * 1024 * 1024
	now := time.Now()
	ops := g.ops()

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return false, fmt.Errorf("内存守护已关闭")
	}
	existing, hasExisting := g.activeCaps[key]
	g.mu.Unlock()

	hProc, errOpen := ops.openQuota(key.PID, key.CreateTime)
	if errOpen != nil || hProc == 0 {
		return false, fmt.Errorf("%s", humanizeCapError(errOpen))
	}
	defer ops.closeHandle(hProc)

	origMin := existing.origWSMin
	origMax := existing.origWSMax
	origFlags := existing.origWSFlags
	if !hasExisting || !existing.wsCapped {
		if qMin, qMax, qFlags, qErr := ops.getWSQuota(hProc); qErr == nil {
			origMin, origMax, origFlags = qMin, qMax, qFlags
		}
	}

	if errCap := ops.hardCapWS(hProc, wsLimitBytes); errCap != nil {
		return false, fmt.Errorf("%s", humanizeCapError(errCap))
	}

	lastTrim := existing.lastTrim
	if currentPrivWSMB <= 0 && forceTrimIfOver && ops.queryWSBytes != nil {
		if wsBytes, wsErr := ops.queryWSBytes(hProc); wsErr == nil && wsBytes > 0 {
			currentPrivWSMB = float64(wsBytes) / (1024 * 1024)
		}
	}
	overBudget := currentPrivWSMB > float64(pidCapMB)*1.05
	if overBudget && (forceTrimIfOver || lastTrim.IsZero() || now.Sub(lastTrim) >= activeTrimCooldown) {
		// Trim only the excess pages down to 90% of pidCapMB via a brief hard-cap dip instead of
		// calling EmptyProcessWorkingSet (which wipes 100% to 0 MB and triggers hard-fault storms).
		trimCapBytes := wsLimitBytes * 90 / 100
		if trimCapBytes < 4*1024*1024 {
			trimCapBytes = 4 * 1024 * 1024
		}
		if ops.hardCapWS(hProc, trimCapBytes) != nil {
			_ = ops.emptyWS(hProc)
		}
		_ = ops.hardCapWS(hProc, wsLimitBytes)
		lastTrim = now
		trimmed = true
	}

	// Manage optional Job Object Commit limit in hard_commit mode.
	jobHandle := existing.jobHandle
	jobCapMB := existing.jobCapMB
	var jobErr error
	if mode == config.MemoryCapModeHardCommit {
		commitLimitBytes := uintptr(ruleCapMB) * 1024 * 1024
		if jobHandle != 0 {
			if jobCapMB != ruleCapMB {
				if errSet := ops.setJobMemLimit(jobHandle, commitLimitBytes); errSet == nil {
					jobCapMB = ruleCapMB
				} else {
					jobErr = errSet
				}
			}
		} else {
			if hJob, errJob := ops.createJob(); errJob == nil {
				if errSet := ops.setJobMemLimit(hJob, commitLimitBytes); errSet == nil {
					if errAssign := ops.assignPIDToJob(hJob, key.PID, key.CreateTime); errAssign == nil {
						jobHandle = hJob
						jobCapMB = ruleCapMB
					} else {
						jobErr = errAssign
						ops.closeHandle(hJob)
					}
				} else {
					jobErr = errSet
					ops.closeHandle(hJob)
				}
			} else {
				jobErr = errJob
			}
		}
	} else if jobHandle != 0 {
		_ = ops.setJobMemLimit(jobHandle, 0)
		ops.closeHandle(jobHandle)
		jobHandle = 0
		jobCapMB = 0
	}

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		if !hasExisting {
			_ = ops.restoreWSQuota(hProc, origMin, origMax, origFlags)
		}
		if jobHandle != 0 && jobHandle != existing.jobHandle {
			_ = ops.setJobMemLimit(jobHandle, 0)
			ops.closeHandle(jobHandle)
		}
		return false, fmt.Errorf("内存守护已关闭")
	}
	if prev, raced := g.activeCaps[key]; raced && prev.jobHandle != 0 && prev.jobHandle != jobHandle {
		_ = ops.setJobMemLimit(prev.jobHandle, 0)
		ops.closeHandle(prev.jobHandle)
	}
	g.activeCaps[key] = activeCapEntry{
		rulePattern:    rulePattern,
		ruleCapMB:      ruleCapMB,
		effectivePIDMB: pidCapMB,
		mode:           mode,
		procName:       strings.ToLower(procName),
		wsCapped:       true,
		origWSMin:      origMin,
		origWSMax:      origMax,
		origWSFlags:    origFlags,
		jobHandle:      jobHandle,
		jobCapMB:       jobCapMB,
		lastTrim:       lastTrim,
	}
	if jobErr == nil {
		delete(g.failedAssign, key)
		g.mu.Unlock()
		return trimmed, nil
	}
	g.mu.Unlock()
	return trimmed, fmt.Errorf("%s", humanizeCapError(jobErr))
}

func restoreActiveCapEntry(ops capWinAPIOps, key ProcKey, entry activeCapEntry) {
	if entry.wsCapped {
		if hProc, err := ops.openQuota(key.PID, key.CreateTime); err == nil && hProc != 0 {
			_ = ops.restoreWSQuota(hProc, entry.origWSMin, entry.origWSMax, entry.origWSFlags)
			ops.closeHandle(hProc)
		}
	}
	if entry.jobHandle != 0 {
		_ = ops.setJobMemLimit(entry.jobHandle, 0)
		ops.closeHandle(entry.jobHandle)
	}
}

func (g *ExtGuard) LiftProcessMemoryCap(key ProcKey) bool {
	g.enforceMu.Lock()
	defer g.enforceMu.Unlock()
	return g.liftProcessMemoryCapLocked(key)
}

func (g *ExtGuard) liftProcessMemoryCapLocked(key ProcKey) bool {
	g.mu.Lock()
	entry, ok := g.activeCaps[key]
	if ok {
		delete(g.activeCaps, key)
	}
	delete(g.failedAssign, key)
	g.mu.Unlock()

	if !ok {
		return false
	}
	restoreActiveCapEntry(g.ops(), key, entry)
	return true
}

func (g *ExtGuard) LiftCapsByName(patternOrName string) int {
	target := strings.ToLower(strings.TrimSpace(patternOrName))
	g.enforceMu.Lock()
	defer g.enforceMu.Unlock()

	g.mu.Lock()
	var keys []ProcKey
	for k, v := range g.activeCaps {
		if v.rulePattern == target || v.procName == target || config.MatchProcessPattern(target, v.procName) {
			keys = append(keys, k)
		}
	}
	delete(g.ruleStatuses, target)
	delete(g.ruleTrimTotals, target)
	delete(g.ruleLastTrim, target)
	g.mu.Unlock()

	lifted := 0
	for _, k := range keys {
		if g.liftProcessMemoryCapLocked(k) {
			lifted++
		}
	}
	return lifted
}

// EnforcePersistentCaps reconciles all saved memory cap rules against live processes:
//   - Prunes exited PIDs and lifts caps for removed rules
//   - Computes per-PID Working Set budgets (optionally aggregated across multi-process apps)
//   - Arms kernel hard Working Set limits and actively trims oversized processes
//   - Optionally attaches Job Object Commit limits in hard_commit mode
//   - Updates truthful per-rule telemetry (ActiveCount, FailedCount, TotalWSMB, TrimCount)
func (g *ExtGuard) EnforcePersistentCaps(snap *SystemSnapshot) CapEnforcementSummary {
	var summary CapEnforcementSummary
	if snap == nil {
		return summary
	}

	g.enforceMu.Lock()
	defer g.enforceMu.Unlock()

	ops := g.ops()
	now := time.Now()
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return summary
	}
	var deadJobs []uintptr
	for k, v := range g.activeCaps {
		if _, alive := snap.AliveKeys[k]; !alive {
			if v.jobHandle != 0 {
				deadJobs = append(deadJobs, v.jobHandle)
			}
			delete(g.activeCaps, k)
		}
	}
	for k, f := range g.failedAssign {
		if _, alive := snap.AliveKeys[k]; !alive || now.After(f.until) {
			delete(g.failedAssign, k)
		}
	}
	rules := make(map[string]int, len(g.persistentMB))
	for k, v := range g.persistentMB {
		rules[k] = v
	}
	mode := g.capMode
	agg := g.aggregateMulti
	g.mu.Unlock()

	for _, h := range deadJobs {
		ops.closeHandle(h)
	}

	// Build deterministic rule matching order: exact names first, then wildcards alphabetically.
	exactRules := make([]string, 0, len(rules))
	wildRules := make([]string, 0, len(rules))
	for pat := range rules {
		if config.IsWildcardPattern(pat) {
			wildRules = append(wildRules, pat)
		} else {
			exactRules = append(exactRules, pat)
		}
	}
	sort.Strings(exactRules)
	sort.Strings(wildRules)

	matchedByRule := make(map[string][]ProcEntry, len(rules))
	matchedKeys := make(map[ProcKey]string, 32)
	for _, p := range snap.Procs {
		if p.ExemptReason == ExemptSelfOrSystem || p.ExemptReason == ExemptMicroWhitelist {
			continue
		}
		rulePat := ""
		if _, ok := rules[p.LowerName]; ok {
			// Exact per-process cap rules remain active even if the process is CPU-whitelisted.
			rulePat = p.LowerName
		} else if p.ExemptReason != ExemptCustomWhitelist {
			// User-whitelisted processes are exempt from broad wildcard memory cap rules.
			for _, wp := range wildRules {
				if config.MatchProcessPattern(wp, p.LowerName) {
					rulePat = wp
					break
				}
			}
		}
		if rulePat != "" {
			matchedByRule[rulePat] = append(matchedByRule[rulePat], *p)
			matchedKeys[p.Key] = rulePat
		}
	}

	// Lift caps on any live processes whose rule was deleted or changed to no longer match.
	g.mu.Lock()
	var staleKeys []ProcKey
	for k := range g.activeCaps {
		if _, stillMatched := matchedKeys[k]; !stillMatched {
			staleKeys = append(staleKeys, k)
		}
	}
	g.mu.Unlock()
	for _, k := range staleKeys {
		g.liftProcessMemoryCapLocked(k)
	}

	if len(rules) == 0 {
		g.mu.Lock()
		clear(g.ruleStatuses)
		g.mu.Unlock()
		return summary
	}

	allPatterns := append(exactRules, wildRules...)
	trimmedNameSet := make(map[string]struct{}, 4)

	for _, pat := range allPatterns {
		ruleCapMB := rules[pat]
		group := matchedByRule[pat]
		budgets := ComputePerPIDBudgets(group, ruleCapMB, agg)

		st := RuleCapStatus{
			Pattern:      pat,
			CapMB:        ruleCapMB,
			MatchedCount: len(group),
		}

		for _, p := range group {
			privWSMB := float64(p.PrivateWSBytes) / (1024 * 1024)
			if privWSMB <= 0 {
				privWSMB = float64(p.WorkingSet) / (1024 * 1024)
			}
			commitMB := float64(p.CommitBytes) / (1024 * 1024)
			st.TotalWSMB += privWSMB
			st.TotalCommitMB += commitMB
			if privWSMB > st.MaxPIDWSMB {
				st.MaxPIDWSMB = privWSMB
			}
			if commitMB > st.MaxPIDCommitMB {
				st.MaxPIDCommitMB = commitMB
			}

			pidCapMB := budgets[p.Key]

			g.mu.Lock()
			cur, isActive := g.activeCaps[p.Key]
			failEntry, isBlocked := g.failedAssign[p.Key]
			g.mu.Unlock()

			needsApply := !isActive ||
				cur.rulePattern != pat ||
				cur.ruleCapMB != ruleCapMB ||
				cur.effectivePIDMB != pidCapMB ||
				cur.mode != mode ||
				(mode == config.MemoryCapModeHardCommit && (cur.jobHandle == 0 || cur.jobCapMB != ruleCapMB))

			if needsApply {
				if isBlocked && now.Before(failEntry.until) {
					st.FailedCount++
					if st.LastError == "" {
						st.LastError = failEntry.reason
					}
					continue
				}
				didTrim, errApply := g.applyPIDCapLocked(p.Key, p.LowerName, pat, ruleCapMB, pidCapMB, mode, privWSMB, !isActive || pidCapMB < cur.effectivePIDMB)
				if didTrim {
					summary.Trimmed++
					g.recordRuleTrim(pat, now)
					if _, seen := trimmedNameSet[p.Name]; !seen {
						trimmedNameSet[p.Name] = struct{}{}
						summary.TrimmedNames = append(summary.TrimmedNames, p.Name)
					}
				}
				if errApply != nil {
					reason := errApply.Error()
					g.mu.Lock()
					g.failedAssign[p.Key] = failedCapEntry{until: now.Add(assignRetryCooldown), reason: reason}
					g.mu.Unlock()
					st.FailedCount++
					if st.LastError == "" {
						st.LastError = reason
					}
					summary.Failed++
					continue
				}
				if !isActive {
					summary.NewlyCapped++
				}
				st.ActiveCount++
				continue
			}

			st.ActiveCount++

			// Active over-budget guard: if resident RAM drifted above the PID's budget (or Commit
			// reached 88% in hard_commit mode), trim resident pages and re-arm the hard WS cap.
			overWS := privWSMB > float64(pidCapMB)*1.08
			nearCommit := mode == config.MemoryCapModeHardCommit && IsNearCap(p.CommitBytes, ruleCapMB)
			if overWS || nearCommit {
				g.mu.Lock()
				entry, ok := g.activeCaps[p.Key]
				due := ok && now.Sub(entry.lastTrim) >= activeTrimCooldown
				if due {
					entry.lastTrim = now
					g.activeCaps[p.Key] = entry
				}
				g.mu.Unlock()

				if due {
					if h, err := ops.openQuota(p.Key.PID, p.Key.CreateTime); err == nil && h != 0 {
						wsLimitBytes := uintptr(pidCapMB) * 1024 * 1024
						if nearCommit {
							// Near hard_commit OOM ceiling: aggressive emptyWS flush + re-arm hard cap.
							_ = ops.emptyWS(h)
							_ = ops.hardCapWS(h, wsLimitBytes)
						} else {
							// Working-set drift only: gently trim excess down to 90% of budget so hot pages stay warm.
							trimCapBytes := wsLimitBytes * 90 / 100
							if trimCapBytes < 4*1024*1024 {
								trimCapBytes = 4 * 1024 * 1024
							}
							if ops.hardCapWS(h, trimCapBytes) != nil {
								_ = ops.emptyWS(h)
							}
							_ = ops.hardCapWS(h, wsLimitBytes)
						}
						ops.closeHandle(h)
						summary.Trimmed++
						g.recordRuleTrim(pat, now)
						if _, seen := trimmedNameSet[p.Name]; !seen {
							trimmedNameSet[p.Name] = struct{}{}
							summary.TrimmedNames = append(summary.TrimmedNames, p.Name)
						}
					}
				}
			}
		}

		g.mu.Lock()
		st.TrimCount = g.ruleTrimTotals[pat]
		st.LastTrimAt = g.ruleLastTrim[pat]
		if !g.closed {
			g.ruleStatuses[pat] = st
		}
		g.mu.Unlock()
	}

	return summary
}

func (g *ExtGuard) recordRuleTrim(pat string, at time.Time) {
	g.mu.Lock()
	g.ruleTrimTotals[pat]++
	g.ruleLastTrim[pat] = at
	g.mu.Unlock()
}

func humanizeCapError(err error) string {
	if err == nil {
		return "未知错误"
	}
	if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
		return "拒绝访问（系统保护、反作弊或权限不足）"
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "access is denied") || strings.Contains(msg, "拒绝访问") {
		return "拒绝访问（系统保护、反作弊或权限不足）"
	}
	if strings.Contains(msg, "reused") || strings.Contains(msg, "exited") {
		return "进程已退出"
	}
	return err.Error()
}

func (g *ExtGuard) ReleaseAll() int {
	g.enforceMu.Lock()
	defer g.enforceMu.Unlock()

	g.mu.Lock()
	g.closed = true
	all := g.activeCaps
	g.activeCaps = make(map[ProcKey]activeCapEntry)
	clear(g.failedAssign)
	clear(g.ruleStatuses)
	g.mu.Unlock()

	ops := g.ops()
	count := 0
	for k, v := range all {
		restoreActiveCapEntry(ops, k, v)
		count++
	}
	return count
}

// ReliefWSL2Cache drops Linux guest page caches + triggers buddy-allocator memory compaction
// so Hyper-V's dynamic memory balloon immediately returns contiguous free pages to Windows.
func (g *ExtGuard) ReliefWSL2Cache(snapter *Snapshotter, snap *SystemSnapshot, manual bool, onBattery bool, thresholdMB float64) (freedMB float64, executed bool, err error) {
	return g.ReliefWSL2CacheContext(context.Background(), snapter, snap, manual, onBattery, thresholdMB)
}

// ReliefWSL2CacheContext drops Linux guest page caches + triggers buddy-allocator memory compaction
// so Hyper-V's dynamic memory balloon immediately returns contiguous free pages to Windows,
// honoring parentCtx cancellation and ExtGuard closure.
func (g *ExtGuard) ReliefWSL2CacheContext(parentCtx context.Context, snapter *Snapshotter, snap *SystemSnapshot, manual bool, onBattery bool, thresholdMB float64) (freedMB float64, executed bool, err error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if g.wslReliefFn != nil {
		return g.wslReliefFn(parentCtx, snapter, snap, manual, onBattery, thresholdMB)
	}
	if err := parentCtx.Err(); err != nil {
		return 0, false, err
	}

	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return 0, false, nil
	}

	if snap == nil && snapter != nil {
		snap, err = snapter.Capture(false)
		if err != nil {
			return 0, false, err
		}
	}
	if snap == nil || !snap.WSLRunning {
		return 0, false, ErrWSLNotRunning
	}

	beforeMB := float64(snap.WSLPrivateBytes) / (1024 * 1024)
	if !manual {
		if beforeMB < thresholdMB {
			return 0, false, nil
		}
		g.mu.Lock()
		if g.closed || time.Since(g.lastWSLRelief) < 10*time.Minute {
			g.mu.Unlock()
			return 0, false, nil
		}
		g.lastWSLRelief = time.Now()
		g.mu.Unlock()
	}

	ctx, cancel := context.WithTimeout(parentCtx, 6*time.Second)
	defer cancel()

	// Discover an actually running distro first so we never cold-start a stopped default distro
	// or target docker-desktop-data.
	distro, errList := findRunningWSLDistro(ctx)
	if errList != nil {
		return 0, false, errList
	}
	if distro == "" {
		return 0, false, ErrWSLNotRunning
	}

	shellCmd := "sync; echo 3 > /proc/sys/vm/drop_caches; echo 1 > /proc/sys/vm/compact_memory 2>/dev/null || true"
	if onBattery {
		shellCmd = "echo 3 > /proc/sys/vm/drop_caches"
	}

	cmd := exec.CommandContext(ctx, "wsl.exe", "-d", distro, "-u", "root", "-e", "sh", "-c", shellCmd)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindowFlag,
	}
	if out, runErr := cmd.CombinedOutput(); runErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, false, ctxErr
		}
		detail := strings.TrimSpace(decodeWSLText(out))
		if detail != "" {
			return 0, true, fmt.Errorf("wsl(%s) drop_caches 执行失败: %s (%w)", distro, detail, runErr)
		}
		return 0, true, fmt.Errorf("wsl(%s) drop_caches 执行失败: %w", distro, runErr)
	}

	// Adaptive Hyper-V balloon settle poll (up to 900ms, exits early once host sees pages returned)
	if snapter != nil {
		for attempt := 0; attempt < 6; attempt++ {
			tm := time.NewTimer(150 * time.Millisecond)
			select {
			case <-ctx.Done():
				tm.Stop()
				return freedMB, true, nil
			case <-tm.C:
			}
			if afterSnap, errAfter := snapter.Capture(false); errAfter == nil && afterSnap.WSLRunning {
				afterMB := float64(afterSnap.WSLPrivateBytes) / (1024 * 1024)
				if beforeMB > afterMB {
					freedMB = beforeMB - afterMB
					if freedMB >= 32.0 {
						break
					}
				}
			}
		}
	}
	return freedMB, true, nil
}

func findRunningWSLDistro(parentCtx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "wsl.exe", "--list", "--running", "--quiet")
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindowFlag,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if clsErr := classifyWSLListError(parentCtx.Err(), ctx.Err(), out, err); clsErr != nil {
			return "", clsErr
		}
		return "", nil
	}
	distros := parseWSLRunningDistros(out)
	return selectBestWSLDistro(distros), nil
}

func hasExplicitWSLErrorCode(detail string) bool {
	low := strings.ToLower(detail)
	if strings.Contains(low, "wsl/") {
		return true
	}
	for i := 0; i+10 <= len(low); i++ {
		if low[i:i+3] == "0x8" {
			allHex := true
			for j := i + 3; j < i+10; j++ {
				c := low[j]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
					allHex = false
					break
				}
			}
			if allHex {
				return true
			}
		}
	}
	return false
}

func classifyWSLListError(parentErr, ctxErr error, out []byte, err error) error {
	if parentErr != nil {
		return parentErr
	}
	if ctxErr != nil {
		return ctxErr
	}
	if err == nil || errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	detail := strings.TrimSpace(decodeWSLText(out))
	if detail == "" {
		return nil
	}
	if hasExplicitWSLErrorCode(detail) {
		return fmt.Errorf("查询运行中的 WSL2 发行版失败: %s", detail)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		if code == 1 || int32(code) == -1 {
			return nil
		}
	}
	low := strings.ToLower(detail)
	if strings.Contains(low, "no running") ||
		strings.Contains(low, "no installed") ||
		strings.Contains(low, "没有正在运行") ||
		strings.Contains(low, "没有已安装") ||
		strings.Contains(low, "aka.ms/wslinstall") {
		return nil
	}
	return fmt.Errorf("查询运行中的 WSL2 发行版失败: %s (%w)", detail, err)
}

// decodeWSLText decodes UTF-16LE (default wsl.exe output on Windows) or UTF-8 cleanly.
func decodeWSLText(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	// UTF-16LE BOM or interleaved NUL bytes
	hasBOM := len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE
	hasNulls := bytes.IndexByte(raw, 0) >= 0
	if hasBOM || (hasNulls && len(raw)%2 == 0) {
		b := raw
		if hasBOM {
			b = b[2:]
		}
		u16 := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			v := binary.LittleEndian.Uint16(b[i : i+2])
			if v != 0 {
				u16 = append(u16, v)
			}
		}
		return string(utf16.Decode(u16))
	}
	return strings.TrimPrefix(string(raw), "\xEF\xBB\xBF")
}

func parseWSLRunningDistros(raw []byte) []string {
	text := decodeWSLText(raw)
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		name := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

func selectBestWSLDistro(distros []string) string {
	fallback := ""
	for _, d := range distros {
		lower := strings.ToLower(d)
		if lower == "docker-desktop-data" {
			continue
		}
		if lower == "docker-desktop" {
			if fallback == "" {
				fallback = d
			}
			continue
		}
		return d
	}
	return fallback
}
