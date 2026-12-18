//go:build windows && amd64

package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
	"soide/internal/config"
	"soide/internal/winapi"
)

func TestComputeEarliestDuePreventsStarvation(t *testing.T) {
	now := time.Now()
	grace := 60 * time.Second

	if _, ok := computeEarliestDue(nil, now, grace); ok {
		t.Fatal("expected false for empty queue")
	}

	queue := map[ProcKey]time.Time{
		{PID: 100, CreateTime: 10}: now.Add(-50 * time.Second), // 10s left
		{PID: 200, CreateTime: 20}: now.Add(-5 * time.Second),  // 55s left (freshly unfocused)
	}
	rem, ok := computeEarliestDue(queue, now, grace)
	if !ok {
		t.Fatal("expected pending entry")
	}
	if rem < 9*time.Second || rem > 11*time.Second {
		t.Fatalf("earliest due = %v, want ~10s (must not reset to 60s)", rem)
	}

	// Already overdue item clamps to 50ms floor
	queue[ProcKey{PID: 300, CreateTime: 30}] = now.Add(-120 * time.Second)
	rem, ok = computeEarliestDue(queue, now, grace)
	if !ok || rem != 50*time.Millisecond {
		t.Fatalf("overdue due = (%v, %v), want (50ms, true)", rem, ok)
	}
}

func TestGovernorStopWithoutStartDoesNotDeadlock(t *testing.T) {
	snap := NewSnapshotter()
	led := NewLedger()
	reap := NewReaper(snap, led)
	ext := NewExtGuard(nil)
	gov := NewGovernor(snap, led, reap, ext, config.Default(), nil)

	done := make(chan struct{})
	go func() {
		gov.Stop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Governor.Stop() deadlocked when Start() was never called")
	}
}

func TestGovernorPauseToggle(t *testing.T) {
	snap := NewSnapshotter()
	led := NewLedger()
	reap := NewReaper(snap, led)
	gov := NewGovernor(snap, led, reap, nil, config.Default(), nil)

	if paused, _ := gov.IsPaused(); paused {
		t.Fatal("expected not paused initially")
	}
	if !gov.TogglePauseFor(30 * time.Minute) {
		t.Fatal("expected first toggle to pause")
	}
	if paused, rem := gov.IsPaused(); !paused || rem <= 0 {
		t.Fatalf("expected paused with positive remaining, got (%v, %v)", paused, rem)
	}
	if gov.TogglePauseFor(30 * time.Minute) {
		t.Fatal("expected second toggle to resume")
	}
	if paused, _ := gov.IsPaused(); paused {
		t.Fatal("expected unpaused after resume")
	}
}

func TestExpandAppTreeRespectsStoppersAndCreateTime(t *testing.T) {
	snap := &SystemSnapshot{
		Procs: map[uint32]*ProcEntry{
			10: {Key: ProcKey{PID: 10, CreateTime: 100}, ParentPID: 1, SessionID: 1, LowerName: "explorer.exe"},
			20: {Key: ProcKey{PID: 20, CreateTime: 200}, ParentPID: 10, SessionID: 1, LowerName: "chrome.exe"},
			21: {Key: ProcKey{PID: 21, CreateTime: 210}, ParentPID: 20, SessionID: 1, LowerName: "chrome.exe"},
			22: {Key: ProcKey{PID: 22, CreateTime: 220}, ParentPID: 21, SessionID: 1, LowerName: "chrome.exe"},
			// Launched via Windows Terminal stopper -> must not pull in unrelated terminal siblings
			30: {Key: ProcKey{PID: 30, CreateTime: 150}, ParentPID: 10, SessionID: 1, LowerName: "windowsterminal.exe"},
			31: {Key: ProcKey{PID: 31, CreateTime: 300}, ParentPID: 30, SessionID: 1, LowerName: "app_a.exe"},
			32: {Key: ProcKey{PID: 32, CreateTime: 310}, ParentPID: 30, SessionID: 1, LowerName: "app_b.exe"},
		},
		ChildrenByParent: map[uint32][]uint32{
			10: {20, 30},
			20: {21},
			21: {22},
			30: {31, 32},
		},
	}

	// Expanding leaf 22 should walk up to chrome root 20 (stopping before explorer.exe) and include 20, 21, 22.
	tree := snap.ExpandAppTree(22)
	if len(tree) != 3 {
		t.Fatalf("chrome tree size = %d, want 3 (%v)", len(tree), tree)
	}

	// Expanding app_a (31) should stop before windowsterminal.exe and NOT include app_b (32).
	termTree := snap.ExpandAppTree(31)
	if len(termTree) != 1 || termTree[0].PID != 31 {
		t.Fatalf("terminal child tree = %v, want only PID 31", termTree)
	}
}

func TestMicroWhitelistProtectsIMEsAndProxies(t *testing.T) {
	mustProtect := []string{
		"dwm.exe",
		"chsime.exe",
		"sogoucloud.exe",
		"mihomo.exe",
		"clash-verge.exe",
		"v2rayn.exe",
		"sing-box.exe",
		"everything.exe",
		"vmware-vmx.exe",
	}
	for _, name := range mustProtect {
		if _, ok := microWhitelist[name]; !ok {
			t.Errorf("expected %q in microWhitelist", name)
		}
	}
}

func TestParseWSLRunningDistrosUTF16AndSelection(t *testing.T) {
	encodeUTF16LE := func(s string) []byte {
		u := utf16.Encode([]rune(s))
		b := make([]byte, 2+len(u)*2)
		b[0], b[1] = 0xFF, 0xFE // UTF-16LE BOM
		for i, v := range u {
			binary.LittleEndian.PutUint16(b[2+i*2:], v)
		}
		return b
	}

	raw := encodeUTF16LE("docker-desktop-data\r\ndocker-desktop\r\nUbuntu-24.04\r\n\r\n")
	distros := parseWSLRunningDistros(raw)
	if len(distros) != 3 {
		t.Fatalf("parsed distros = %v, want 3", distros)
	}
	if best := selectBestWSLDistro(distros); best != "Ubuntu-24.04" {
		t.Fatalf("selectBestWSLDistro = %q, want Ubuntu-24.04", best)
	}

	// Only docker-desktop-data -> must return empty so we don't try to run sh inside data distro
	if best := selectBestWSLDistro([]string{"docker-desktop-data"}); best != "" {
		t.Fatalf("selectBestWSLDistro(data-only) = %q, want empty", best)
	}
	// Only docker-desktop -> acceptable fallback
	if best := selectBestWSLDistro([]string{"docker-desktop-data", "docker-desktop"}); best != "docker-desktop" {
		t.Fatalf("selectBestWSLDistro(docker-desktop) = %q, want docker-desktop", best)
	}
}

func TestExtGuardNearCapAndRules(t *testing.T) {
	if IsNearCap(800*1024*1024, 1000) {
		t.Fatal("80% should not trigger 88% near-cap warning")
	}
	if !IsNearCap(880*1024*1024, 1000) {
		t.Fatal("88% should trigger near-cap warning")
	}
	if IsNearCap(100*1024*1024, 0) {
		t.Fatal("zero cap must not trigger near-cap")
	}

	eg := NewExtGuard(map[string]int{"App.exe": 1024, "tiny.exe": 32})
	if !eg.HasCapRules() {
		t.Fatal("expected HasCapRules == true")
	}
	if got := eg.PersistentCapForName("app.exe"); got != 1024 {
		t.Fatalf("PersistentCapForName = %d, want 1024", got)
	}
	if got := eg.PersistentCapForName("tiny.exe"); got != 0 {
		t.Fatalf("tiny cap (<64MB) should be ignored, got %d", got)
	}
}

func TestLedgerPruneAndReaperClose(t *testing.T) {
	led := NewLedger()
	k1 := ProcKey{PID: 1111, CreateTime: 100}
	k2 := ProcKey{PID: 2222, CreateTime: 200}
	led.mu.Lock()
	led.procs[k1] = SavedProcState{MemoryPriority: 5}
	led.procs[k2] = SavedProcState{MemoryPriority: 5}
	led.mu.Unlock()

	led.PruneDead(map[ProcKey]struct{}{k1: {}})
	if !led.IsDyed(k1) || led.IsDyed(k2) || led.DyedCount() != 1 {
		t.Fatalf("unexpected ledger state after prune: k1=%v k2=%v count=%d", led.IsDyed(k1), led.IsDyed(k2), led.DyedCount())
	}

	reap := NewReaper(NewSnapshotter(), led)
	reap.scheduleReboundCheck(map[ProcKey]reboundRecord{k1: {preWS: 100}})
	reap.Close()
	reap.timerMu.Lock()
	nTimers := len(reap.reboundTimers)
	reap.timerMu.Unlock()
	if nTimers != 0 {
		t.Fatalf("expected all rebound timers cleared on Close(), got %d", nTimers)
	}
}

func TestACBackgroundEcoDisabledSkipsAndRestores(t *testing.T) {
	snap := NewSnapshotter()
	led := NewLedger()
	reap := NewReaper(snap, led)
	cfg := config.Default()
	cfg.ACBackgroundEco = false
	gov := NewGovernor(snap, led, reap, nil, cfg, nil)

	// Simulate AC power with a queued unfocused PID and a tracked dyed entry.
	gov.mu.Lock()
	gov.powerState.OnBattery = false
	gov.powerState.BatterySaverOn = false
	gov.unfocusedSince[ProcKey{PID: 999999, CreateTime: 1}] = time.Now().Add(-5 * time.Minute)
	gov.mu.Unlock()

	led.mu.Lock()
	led.procs[ProcKey{PID: 999999, CreateTime: 1}] = SavedProcState{MemoryPriority: 5}
	led.mu.Unlock()

	if next := gov.processPendingGraceQueue(); next != 0 {
		t.Fatalf("processPendingGraceQueue on AC with ACBackgroundEco=false returned %v, want 0", next)
	}
	gov.mu.Lock()
	pending := len(gov.unfocusedSince)
	gov.mu.Unlock()
	if pending != 0 {
		t.Fatalf("expected unfocusedSince cleared when ACBackgroundEco=false, got %d", pending)
	}

	// ApplyPolicy with ACBackgroundEco=false on AC must clear dyed entries immediately.
	gov.ApplyPolicy(cfg)
	if led.DyedCount() != 0 {
		t.Fatalf("expected ledger dyed entries cleared after disabling ACBackgroundEco on AC, got %d", led.DyedCount())
	}
}

func TestActivityLogRingAndOrder(t *testing.T) {
	al := NewActivityLog(3)
	al.Add(ActivityEco, "e1", "d1")
	al.Add(ActivityClean, "e2", "d2")
	al.Add(ActivityPower, "e3", "d3")
	al.Add(ActivityRule, "e4", "d4")

	entries := al.EntriesNewestFirst()
	if len(entries) != 3 {
		t.Fatalf("entries len = %d, want 3", len(entries))
	}
	if entries[0].Title != "e4" || entries[1].Title != "e3" || entries[2].Title != "e2" {
		t.Fatalf("unexpected order: %+v", entries)
	}
	al.Clear()
	if al.Count() != 0 {
		t.Fatalf("expected 0 after Clear, got %d", al.Count())
	}
}

func TestRuleMatchingAndEcoPolicyHelpers(t *testing.T) {
	s := NewSnapshotter()
	s.SetRuleLists(
		[]config.ProcessRule{
			{Pattern: "obs*.exe", Enabled: true},
			{Pattern: "disabled.exe", Enabled: false},
		},
		[]config.ProcessRule{
			{Pattern: "powertoys.*", Enabled: true},
		},
		[]string{"snipaste.exe"},
		true,
	)

	s.mu.Lock()
	if pat, ok := s.matchWhitelistLocked("obs64.exe"); !ok || pat != "obs*.exe" {
		t.Fatalf("expected obs64.exe to match obs*.exe, got (%q, %v)", pat, ok)
	}
	if _, ok := s.matchWhitelistLocked("disabled.exe"); ok {
		t.Fatal("disabled whitelist rule must not match")
	}
	if pat, ok := s.matchBlacklistLocked("powertoys.awake.exe"); !ok || pat != "powertoys.*" {
		t.Fatalf("expected powertoys.awake.exe to match powertoys.*, got (%q, %v)", pat, ok)
	}
	if _, dis := s.disabledCore["snipaste.exe"]; !dis {
		t.Fatal("expected snipaste.exe in disabledCore")
	}
	s.mu.Unlock()

	if items := CoreWhitelistItems(); len(items) < 20 {
		t.Fatalf("CoreWhitelistItems unexpectedly small: %d", len(items))
	}

	// CPU ceiling helper: 0 = unlimited, >0 protects busy non-blacklisted jobs, blacklist always allowed.
	snap := &SystemSnapshot{HasCPUSample: true}
	busy := &ProcEntry{CPUPercent: 12.0}
	blacklistedBusy := &ProcEntry{CPUPercent: 12.0, IsBlacklisted: true}
	if !canDyeProcessByCPU(snap, busy, 0) {
		t.Fatal("ceiling=0 must allow dyeing regardless of CPU%")
	}
	if canDyeProcessByCPU(snap, busy, 5.0) {
		t.Fatal("ceiling=5% must skip non-blacklisted process at 12% CPU")
	}
	if !canDyeProcessByCPU(snap, blacklistedBusy, 5.0) {
		t.Fatal("blacklisted process must bypass CPU ceiling")
	}

	// Ledger EcoPriorityClass switch
	led := NewLedger()
	if !led.SetEcoPriorityClass(config.EcoPriorityIdle) {
		t.Fatal("expected priority class change to idle")
	}
	if led.SetEcoPriorityClass(config.EcoPriorityIdle) {
		t.Fatal("repeated identical priority class should report unchanged")
	}

	// Foreground filter respects BlacklistThrottleForeground
	k1 := ProcKey{PID: 10, CreateTime: 1}
	k2 := ProcKey{PID: 20, CreateTime: 2}
	fgSnap := &SystemSnapshot{
		Procs: map[uint32]*ProcEntry{
			10: {Key: k1, IsBlacklisted: false},
			20: {Key: k2, IsBlacklisted: true},
		},
	}
	kept := filterRestorableForeground(fgSnap, []ProcKey{k1, k2}, true)
	if len(kept) != 1 || kept[0] != k1 {
		t.Fatalf("filterRestorableForeground(true) = %v, want [%v]", kept, k1)
	}
	keptAll := filterRestorableForeground(fgSnap, []ProcKey{k1, k2}, false)
	if len(keptAll) != 2 {
		t.Fatalf("filterRestorableForeground(false) = %v, want both", keptAll)
	}

	// Process FILETIME age calculation
	now := time.Now()
	tenSecAgoFT := (now.Add(-10*time.Second).UnixNano() / 100) + winEpochDiff100ns
	age := processAgeFromFiletime(tenSecAgoFT, now)
	if age < 9*time.Second || age > 11*time.Second {
		t.Fatalf("processAgeFromFiletime = %v, want ~10s", age)
	}
}

func TestComputePerPIDBudgetsAndGovernorPolicySync(t *testing.T) {
	// Multi-process app over aggregate 512 MB budget:
	// 3 big processes (700 + 300 + 200 = 1200 MB) + 2 tiny helpers (16 + 16 = 32 MB)
	procs := []ProcEntry{
		{Key: ProcKey{PID: 1, CreateTime: 1}, LowerName: "msedge.exe", PrivateWSBytes: 700 << 20},
		{Key: ProcKey{PID: 2, CreateTime: 1}, LowerName: "msedge.exe", PrivateWSBytes: 300 << 20},
		{Key: ProcKey{PID: 3, CreateTime: 1}, LowerName: "msedge.exe", PrivateWSBytes: 200 << 20},
		{Key: ProcKey{PID: 4, CreateTime: 1}, LowerName: "msedge.exe", PrivateWSBytes: 16 << 20},
		{Key: ProcKey{PID: 5, CreateTime: 1}, LowerName: "msedge.exe", PrivateWSBytes: 16 << 20},
	}

	aggBudgets := ComputePerPIDBudgets(procs, 512, true)
	sumAgg := 0
	for _, p := range procs {
		b := aggBudgets[p.Key]
		if b < absMinPerPIDFloorMB {
			t.Fatalf("PID %d budget %d below floor", p.Key.PID, b)
		}
		sumAgg += b
	}
	if sumAgg > 520 {
		t.Fatalf("aggregated budgets sum = %d MB, expected ~<=512 MB (map=%v)", sumAgg, aggBudgets)
	}
	if !(aggBudgets[procs[0].Key] > aggBudgets[procs[1].Key] && aggBudgets[procs[1].Key] > aggBudgets[procs[2].Key]) {
		t.Fatalf("expected proportional budget ordering for big instances, got %v", aggBudgets)
	}

	// Non-aggregate mode gives every instance the full 512 MB cap.
	perBudgets := ComputePerPIDBudgets(procs, 512, false)
	for _, p := range procs {
		if perBudgets[p.Key] != 512 {
			t.Fatalf("non-aggregate PID %d budget = %d, want 512", p.Key.PID, perBudgets[p.Key])
		}
	}

	// Under-budget aggregate mode keeps every PID's budget >= current WS (no unnecessary trim).
	smallProcs := []ProcEntry{
		{Key: ProcKey{PID: 10, CreateTime: 1}, PrivateWSBytes: 200 << 20},
		{Key: ProcKey{PID: 11, CreateTime: 1}, PrivateWSBytes: 100 << 20},
	}
	underBudgets := ComputePerPIDBudgets(smallProcs, 512, true)
	if underBudgets[smallProcs[0].Key] < 200 || underBudgets[smallProcs[1].Key] < 100 {
		t.Fatalf("under-budget caps should stay above current WS, got %v", underBudgets)
	}

	// Regression test: Governor.ApplyPolicy MUST hot-sync ProcessMemoryCapsMB + mode into ExtGuard.
	snap := NewSnapshotter()
	led := NewLedger()
	reap := NewReaper(snap, led)
	ext := NewExtGuard(nil)
	cfg := config.Default()
	gov := NewGovernor(snap, led, reap, ext, cfg, nil)

	if ext.HasCapRules() {
		t.Fatal("expected no initial cap rules")
	}
	cfg.ProcessMemoryCapsMB = map[string]int{"*edge*.exe": 512}
	cfg.MemoryCapMode = config.MemoryCapModeHardCommit
	cfg.MemoryCapAggregateMultiProc = false
	gov.ApplyPolicy(cfg)

	if !ext.HasCapRules() {
		t.Fatal("ApplyPolicy failed to sync ProcessMemoryCapsMB into ExtGuard")
	}
	if got := ext.PersistentCapForName("msedge.exe"); got != 512 {
		t.Fatalf("PersistentCapForName(msedge.exe) via wildcard = %d, want 512", got)
	}
	if ext.CapMode() != config.MemoryCapModeHardCommit {
		t.Fatalf("ExtGuard.CapMode() = %q, want %q", ext.CapMode(), config.MemoryCapModeHardCommit)
	}
	if ext.AggregateMultiProc() {
		t.Fatal("expected ExtGuard.AggregateMultiProc() == false after ApplyPolicy")
	}
}

type synthProcSpec struct {
	pid        uint32
	ppid       uint32
	sessionID  uint32
	createTime int64
	cpu100ns   int64
	name       string
	privWS     int64
	ws         uintptr
	privPages  uintptr
	pagefile   uintptr
	pageFaults uint32
	hardFaults uint32
}

func buildSynthSysProcBuf(specs []synthProcSpec) ([]byte, [][]uint16) {
	const hdrSize = int(unsafe.Sizeof(winapi.SystemProcessInformation{}))
	buf := make([]byte, len(specs)*hdrSize)
	names := make([][]uint16, len(specs))
	for i, sp := range specs {
		off := i * hdrSize
		spi := (*winapi.SystemProcessInformation)(unsafe.Pointer(&buf[off]))
		if i+1 < len(specs) {
			spi.NextEntryOffset = uint32(hdrSize)
		}
		spi.UniqueProcessId = uintptr(sp.pid)
		spi.InheritedFromUniqueProcessId = uintptr(sp.ppid)
		spi.SessionId = sp.sessionID
		spi.CreateTime = sp.createTime
		spi.UserTime = sp.cpu100ns
		spi.PageFaultCount = sp.pageFaults
		spi.HardFaultCount = sp.hardFaults
		spi.WorkingSetPrivateSize = sp.privWS
		spi.WorkingSetSize = sp.ws
		spi.PrivatePageCount = sp.privPages
		spi.PagefileUsage = sp.pagefile
		if sp.name != "" {
			u := utf16.Encode([]rune(sp.name))
			names[i] = u
			spi.ImageName = winapi.UnicodeString{
				Length:        uint16(len(u) * 2),
				MaximumLength: uint16(len(u) * 2),
				Buffer:        &u[0],
			}
		}
	}
	return buf, names
}

func TestSnapshotCommitBytesNo4096InflationAndRuntimeExclusions(t *testing.T) {
	s := NewSnapshotter()
	s.SetRuntimeExclusions([]string{"cli_ex*.exe", "keepme.exe"})
	s.SetRuleLists(
		[]config.ProcessRule{{Pattern: "user_wl.exe", Enabled: true}},
		[]config.ProcessRule{{Pattern: "keepme.exe", Enabled: true}, {Pattern: "bad.exe", Enabled: true}},
		nil,
		false,
	)

	specs := []synthProcSpec{
		{pid: 1001, sessionID: 1, createTime: 1000, name: "cli_ex_worker.exe", privPages: 64 << 20, pagefile: 32 << 20, privWS: 40 << 20},
		{pid: 1002, sessionID: 1, createTime: 1000, name: "keepme.exe", privPages: 16 << 20, pagefile: 48 << 20, privWS: 20 << 20},
		{pid: 1003, sessionID: 1, createTime: 1000, name: "user_wl.exe", privPages: 10 << 20, pagefile: 10 << 20, privWS: 10 << 20},
		{pid: 1004, sessionID: 1, createTime: 1000, name: "bad.exe", privPages: 12 << 20, pagefile: 8 << 20, privWS: 10 << 20},
	}
	s.queryForegroundPID = func() uint32 { return 0 }
	s.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		raw, names := buildSynthSysProcBuf(specs)
		s.buf = raw
		runtime.KeepAlive(names)
		return raw, nil
	}

	snap, err := s.Capture(false)
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}

	if got := snap.Procs[1001].CommitBytes; got != 64<<20 {
		t.Fatalf("PID 1001 CommitBytes = %d, want %d (must not multiply PrivatePageCount by 4096)", got, int64(64<<20))
	}
	if got := snap.Procs[1002].CommitBytes; got != 48<<20 {
		t.Fatalf("PID 1002 CommitBytes = %d, want max(PrivatePageCount, PagefileUsage) = %d", got, int64(48<<20))
	}
	if snap.Procs[1001].ExemptReason != ExemptCustomWhitelist {
		t.Fatalf("runtime wildcard exclusion failed: ExemptReason=%v", snap.Procs[1001].ExemptReason)
	}
	if snap.Procs[1002].ExemptReason != ExemptCustomWhitelist || snap.Procs[1002].IsBlacklisted {
		t.Fatalf("runtime exclusion must survive SetRuleLists and take whitelist precedence over blacklist: %+v", snap.Procs[1002])
	}
	if snap.Procs[1003].ExemptReason != ExemptCustomWhitelist {
		t.Fatalf("user whitelist rule failed: %+v", snap.Procs[1003])
	}
	if !snap.Procs[1004].IsBlacklisted {
		t.Fatalf("expected bad.exe blacklisted: %+v", snap.Procs[1004])
	}

	// Clearing runtime exclusions keeps SetRuleLists whitelist intact and allows keepme.exe blacklist.
	s.SetRuntimeExclusions(nil)
	snap2, err := s.Capture(false)
	if err != nil {
		t.Fatalf("Capture #2 failed: %v", err)
	}
	if snap2.Procs[1001].ExemptReason != ExemptNone {
		t.Fatalf("expected cli_ex_worker.exe unexempted after SetRuntimeExclusions(nil), got %v", snap2.Procs[1001].ExemptReason)
	}
	if !snap2.Procs[1002].IsBlacklisted || snap2.Procs[1002].ExemptReason != ExemptNone {
		t.Fatalf("expected keepme.exe blacklisted after clearing runtime exclusions, got %+v", snap2.Procs[1002])
	}
	if snap2.Procs[1003].ExemptReason != ExemptCustomWhitelist {
		t.Fatalf("user_wl.exe should remain protected after clearing runtime exclusions: %+v", snap2.Procs[1003])
	}

	// Live self-process CommitBytes sanity check (must not be inflated 4096x into multi-TB).
	liveSnap, err := NewSnapshotter().Capture(false)
	if err != nil {
		t.Fatalf("live Capture(false) failed: %v", err)
	}
	self, ok := liveSnap.Procs[uint32(os.Getpid())]
	if !ok {
		t.Fatal("self PID missing from live snapshot")
	}
	if self.CommitBytes <= 0 || self.CommitBytes >= 8<<30 {
		t.Fatalf("live self CommitBytes looks inflated/invalid: %d", self.CommitBytes)
	}
}

func TestSnapshotCaptureDoesNotHoldLockAcrossAudioOrForeground(t *testing.T) {
	s := NewSnapshotter()
	audioEntered := make(chan struct{})
	audioRelease := make(chan struct{})

	s.queryAudioPIDs = func(_, _ time.Duration) map[uint32]struct{} {
		close(audioEntered)
		<-audioRelease
		return map[uint32]struct{}{}
	}
	s.queryForegroundPID = func() uint32 { return 0 }
	s.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		raw, names := buildSynthSysProcBuf([]synthProcSpec{
			{pid: 2001, sessionID: 1, createTime: 500, name: "app.exe", privWS: 16 << 20},
		})
		runtime.KeepAlive(names)
		return raw, nil
	}

	capDone := make(chan error, 1)
	go func() {
		_, err := s.Capture(true)
		capDone <- err
	}()

	<-audioEntered

	// While Capture(true) is blocked inside CoreAudio, Capture(false) and SetRuleLists must NOT block.
	fastDone := make(chan struct{})
	go func() {
		defer close(fastDone)
		s.SetRuleLists([]config.ProcessRule{{Pattern: "app.exe", Enabled: true}}, nil, nil, false)
		s.SetRuntimeExclusions([]string{"cli.exe"})
		if _, err := s.Capture(false); err != nil {
			t.Errorf("Capture(false) failed while audio blocked: %v", err)
		}
	}()

	select {
	case <-fastDone:
	case <-time.After(1 * time.Second):
		close(audioRelease)
		t.Fatal("Capture(false)/SetRuleLists blocked on s.mu while Capture(true) was waiting on CoreAudio")
	}

	close(audioRelease)
	if err := <-capDone; err != nil {
		t.Fatalf("Capture(true) failed: %v", err)
	}
}

func TestComputePerPIDBudgetsIterativeClamping(t *testing.T) {
	// Bug #9.10 example: ruleCapMB = 256, 1 proc at 1000 MB + 9 procs at 25 MB.
	// 10*24 = 240 <= 256, so the nine 25 MB procs must be iteratively locked at 24 MB
	// and deducted from remBudget so the 1000 MB proc receives 40 MB (total = 256 MB).
	procs := []ProcEntry{{Key: ProcKey{PID: 1, CreateTime: 1}, PrivateWSBytes: 1000 << 20}}
	for i := uint32(2); i <= 10; i++ {
		procs = append(procs, ProcEntry{Key: ProcKey{PID: i, CreateTime: 1}, PrivateWSBytes: 25 << 20})
	}
	budgets := ComputePerPIDBudgets(procs, 256, true)
	sum := 0
	for _, p := range procs {
		b := budgets[p.Key]
		if b < minMultiProcFloorMB {
			t.Fatalf("PID %d budget %d < minFloor %d", p.Key.PID, b, minMultiProcFloorMB)
		}
		sum += b
	}
	if sum > 256 {
		t.Fatalf("allocated sum = %d MB exceeds ruleCapMB=256 (budgets=%v)", sum, budgets)
	}
	if budgets[procs[0].Key] != 40 {
		t.Fatalf("large PID 1 budget = %d, want 40", budgets[procs[0].Key])
	}

	// Cascading multi-round clamping: 2000 MB + two 120 MB + five 30 MB under 300 MB cap.
	cascade := []ProcEntry{
		{Key: ProcKey{PID: 10, CreateTime: 1}, PrivateWSBytes: 2000 << 20},
		{Key: ProcKey{PID: 11, CreateTime: 1}, PrivateWSBytes: 120 << 20},
		{Key: ProcKey{PID: 12, CreateTime: 1}, PrivateWSBytes: 120 << 20},
		{Key: ProcKey{PID: 13, CreateTime: 1}, PrivateWSBytes: 30 << 20},
		{Key: ProcKey{PID: 14, CreateTime: 1}, PrivateWSBytes: 30 << 20},
		{Key: ProcKey{PID: 15, CreateTime: 1}, PrivateWSBytes: 30 << 20},
		{Key: ProcKey{PID: 16, CreateTime: 1}, PrivateWSBytes: 30 << 20},
		{Key: ProcKey{PID: 17, CreateTime: 1}, PrivateWSBytes: 30 << 20},
	}
	cb := ComputePerPIDBudgets(cascade, 300, true)
	cSum := 0
	for _, p := range cascade {
		if cb[p.Key] < minMultiProcFloorMB {
			t.Fatalf("cascade PID %d budget %d < minFloor", p.Key.PID, cb[p.Key])
		}
		cSum += cb[p.Key]
	}
	if cSum > 300 {
		t.Fatalf("cascade sum = %d MB exceeds 300 MB (budgets=%v)", cSum, cb)
	}
	if cb[cascade[0].Key] <= cb[cascade[1].Key] {
		t.Fatalf("expected 2000 MB proc budget > 120 MB proc budget, got %v", cb)
	}

	// Tight cap where len*24 > cap >= len*8 (128 MB across 10 procs -> minFloor = 12).
	tight := []ProcEntry{{Key: ProcKey{PID: 1, CreateTime: 1}, PrivateWSBytes: 500 << 20}}
	for i := uint32(2); i <= 10; i++ {
		tight = append(tight, ProcEntry{Key: ProcKey{PID: i, CreateTime: 1}, PrivateWSBytes: 15 << 20})
	}
	tb := ComputePerPIDBudgets(tight, 128, true)
	tSum := 0
	for _, p := range tight {
		if tb[p.Key] < 12 {
			t.Fatalf("tight PID %d budget %d < 12", p.Key.PID, tb[p.Key])
		}
		tSum += tb[p.Key]
	}
	if tSum > 128 {
		t.Fatalf("tight sum = %d MB exceeds 128 MB (budgets=%v)", tSum, tb)
	}
}

func TestExtGuardHardCommitJobFailureRetryAndReleaseAll(t *testing.T) {
	eg := NewExtGuard(map[string]int{"app.exe": 512})

	var mu sync.Mutex
	nextHandle := uintptr(0x1000)
	openProcHandles := make(map[uintptr]bool)
	openJobHandles := make(map[uintptr]bool)
	var restoredQuotas []uint32
	var failJobAssign atomic.Bool
	failJobAssign.Store(true)

	eg.capOps = &capWinAPIOps{
		openQuota: func(pid uint32, ct int64) (uintptr, error) {
			mu.Lock()
			defer mu.Unlock()
			nextHandle++
			openProcHandles[nextHandle] = true
			return nextHandle, nil
		},
		closeHandle: func(h uintptr) {
			mu.Lock()
			defer mu.Unlock()
			if openProcHandles[h] {
				delete(openProcHandles, h)
				return
			}
			if openJobHandles[h] {
				delete(openJobHandles, h)
				return
			}
			t.Errorf("closed unknown/already-closed handle 0x%x", h)
		},
		getWSQuota: func(h uintptr) (uintptr, uintptr, uint32, error) {
			return 200 * 1024, 1400 * 1024, winapi.SoftWorkingSetFlags, nil
		},
		hardCapWS: func(h uintptr, maxBytes uintptr) error { return nil },
		restoreWSQuota: func(h uintptr, origMin, origMax uintptr, origFlags uint32) error {
			mu.Lock()
			restoredQuotas = append(restoredQuotas, origFlags)
			mu.Unlock()
			return nil
		},
		emptyWS: func(h uintptr) error { return nil },
		createJob: func() (uintptr, error) {
			mu.Lock()
			defer mu.Unlock()
			nextHandle++
			openJobHandles[nextHandle] = true
			return nextHandle, nil
		},
		setJobMemLimit: func(hJob uintptr, maxBytes uintptr) error {
			mu.Lock()
			defer mu.Unlock()
			if !openJobHandles[hJob] {
				return errors.New("use of closed job handle")
			}
			return nil
		},
		assignPIDToJob: func(hJob uintptr, pid uint32, ct int64) error {
			mu.Lock()
			ok := openJobHandles[hJob]
			mu.Unlock()
			if !ok {
				return errors.New("use of closed job handle")
			}
			if failJobAssign.Load() {
				return syscall.ERROR_ACCESS_DENIED
			}
			return nil
		},
	}

	k1 := ProcKey{PID: 4001, CreateTime: 777}
	snap := &SystemSnapshot{
		AliveKeys: map[ProcKey]struct{}{k1: {}},
		Procs: map[uint32]*ProcEntry{
			4001: {Key: k1, Name: "app.exe", LowerName: "app.exe", PrivateWSBytes: 100 << 20, CommitBytes: 120 << 20},
		},
	}

	eg.SetPolicy(map[string]int{"app.exe": 512}, config.MemoryCapModeHardCommit, true)
	sum1 := eg.EnforcePersistentCaps(snap)
	st1 := eg.RuleStatus("app.exe")
	if sum1.Failed != 1 || st1.FailedCount != 1 || st1.ActiveCount != 0 || st1.LastError == "" {
		t.Fatalf("expected hard_commit failure accounting, got sum=%+v st=%+v", sum1, st1)
	}

	// Subsequent pass during cooldown must keep reporting FailedCount=1 (not ActiveCount=1) because jobHandle == 0.
	sum2 := eg.EnforcePersistentCaps(snap)
	st2 := eg.RuleStatus("app.exe")
	if sum2.Failed != 0 || st2.FailedCount != 1 || st2.ActiveCount != 0 {
		t.Fatalf("expected blocked retry to remain failed without counting ActiveCount++, got sum=%+v st=%+v", sum2, st2)
	}

	// Clearing cooldown via SetPolicy and allowing job assign must retry and succeed while preserving origWS*.
	failJobAssign.Store(false)
	eg.SetPolicy(map[string]int{"app.exe": 512}, config.MemoryCapModeHardCommit, true)
	sum3 := eg.EnforcePersistentCaps(snap)
	st3 := eg.RuleStatus("app.exe")
	if sum3.Failed != 0 || st3.FailedCount != 0 || st3.ActiveCount != 1 || st3.LastError != "" {
		t.Fatalf("expected hard_commit retry success, got sum=%+v st=%+v", sum3, st3)
	}

	// Concurrent EnforcePersistentCaps / SetPolicy / LiftCapsByName must remain serialized and safe.
	var raceWG sync.WaitGroup
	for i := 0; i < 6; i++ {
		raceWG.Add(1)
		go func(idx int) {
			defer raceWG.Done()
			for j := 0; j < 20; j++ {
				switch (idx + j) % 3 {
				case 0:
					eg.EnforcePersistentCaps(snap)
				case 1:
					eg.SetPolicy(map[string]int{"app.exe": 512}, config.MemoryCapModeHardCommit, true)
				case 2:
					eg.LiftCapsByName("app.exe")
				}
			}
		}(i)
	}
	raceWG.Wait()

	// Ensure cap is active before testing ReleaseAll.
	eg.EnforcePersistentCaps(snap)
	released := eg.ReleaseAll()
	if released == 0 {
		t.Fatal("expected ReleaseAll to release active cap")
	}
	if eg.ActiveCapCount() != 0 || eg.HasCapRules() {
		t.Fatalf("expected empty activeCaps & HasCapRules==false after ReleaseAll, count=%d", eg.ActiveCapCount())
	}

	// Post-ReleaseAll calls must not re-insert activeCaps or ruleStatuses.
	eg.SetPolicy(map[string]int{"app.exe": 512}, config.MemoryCapModeHardCommit, true)
	eg.EnforcePersistentCaps(snap)
	if err := eg.ApplyProcessMemoryCap(k1, "app.exe", 512); err == nil {
		t.Fatal("expected error from ApplyProcessMemoryCap after ReleaseAll")
	}
	if eg.ActiveCapCount() != 0 {
		t.Fatalf("caps re-inserted after ReleaseAll: %d", eg.ActiveCapCount())
	}
	if st := eg.RuleStatus("app.exe"); st.ActiveCount != 0 || st.MatchedCount != 0 {
		t.Fatalf("ruleStatuses re-inserted after ReleaseAll: %+v", st)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(openProcHandles) != 0 || len(openJobHandles) != 0 {
		t.Fatalf("handle leak after ReleaseAll: proc=%d job=%d", len(openProcHandles), len(openJobHandles))
	}
	if len(restoredQuotas) == 0 || restoredQuotas[0] != winapi.SoftWorkingSetFlags {
		t.Fatalf("expected original WS flags preserved across retry and restore, got %v", restoredQuotas)
	}
}

func TestLedgerConcurrencyAndPartialThrottleMask(t *testing.T) {
	// 1. Partial PowerThrottling ControlMask restoration (#9.14).
	type throtCall struct{ ctrl, state uint32 }
	var mu sync.Mutex
	curMemPrio := winapi.MemoryPriorityNormal
	curCPU := winapi.NormalPriorityClass
	curThrot := winapi.ProcessPowerThrottlingState{
		Version:     winapi.ProcessPowerThrottlingCurrentVersion,
		ControlMask: winapi.ProcessPowerThrottlingExecutionSpeed, // 0x1 only; 0x4 OS-managed
		StateMask:   0,
	}
	var throtRestoreLog []throtCall
	recordingRestore := false

	dyeBarrierEntered := make(chan struct{})
	dyeBarrierRelease := make(chan struct{})
	var barrierOnce sync.Once

	led := NewLedger()
	led.procOps = &procPolicyOps{
		openVerified: func(pid uint32, ct int64) (uintptr, error) { return 0xBEEF, nil },
		closeHandle:  func(h uintptr) {},
		getMemPrio: func(h uintptr) (uint32, error) {
			barrierOnce.Do(func() {
				close(dyeBarrierEntered)
				<-dyeBarrierRelease
			})
			mu.Lock()
			defer mu.Unlock()
			return curMemPrio, nil
		},
		setMemPrio: func(h uintptr, prio uint32) error {
			mu.Lock()
			curMemPrio = prio
			mu.Unlock()
			return nil
		},
		getPrioClass: func(h uintptr) uint32 {
			mu.Lock()
			defer mu.Unlock()
			return curCPU
		},
		setPrioClass: func(h uintptr, prio uint32) error {
			mu.Lock()
			curCPU = prio
			mu.Unlock()
			return nil
		},
		getPowerThrot: func(h uintptr) (winapi.ProcessPowerThrottlingState, error) {
			mu.Lock()
			defer mu.Unlock()
			return curThrot, nil
		},
		setPowerThrot: func(h uintptr, ctrl, state uint32) error {
			mu.Lock()
			if recordingRestore {
				throtRestoreLog = append(throtRestoreLog, throtCall{ctrl: ctrl, state: state})
			}
			if ctrl == 0 && state == 0 {
				curThrot.ControlMask = 0
				curThrot.StateMask = 0
			} else {
				curThrot.ControlMask |= ctrl
				curThrot.StateMask = (curThrot.StateMask &^ ctrl) | (state & ctrl)
			}
			mu.Unlock()
			return nil
		},
	}

	k := ProcKey{PID: 3001, CreateTime: 42}

	// Concurrent dye + dye + RestoreProcess on same key (#9.4).
	done1 := make(chan bool, 1)
	done2 := make(chan bool, 1)
	restoredCh := make(chan bool, 1)
	go func() { done1 <- led.ApplyBackgroundDyeWithHandle(k, 0xBEEF) }()
	<-dyeBarrierEntered
	go func() { done2 <- led.ApplyBackgroundDyeWithHandle(k, 0xBEEF) }()
	go func() { restoredCh <- led.RestoreProcess(k) }()

	// Give concurrent callers a moment to queue on keyBusy, then release barrier.
	time.Sleep(25 * time.Millisecond)
	close(dyeBarrierRelease)

	if !<-done1 {
		t.Fatal("first dye failed")
	}
	<-done2
	<-restoredCh

	// Depending on whether done2 ran before or after RestoreProcess, restore explicitly if still dyed.
	if led.IsDyed(k) {
		if !led.RestoreProcess(k) {
			t.Fatal("expected RestoreProcess to succeed")
		}
	}

	mu.Lock()
	if curMemPrio != winapi.MemoryPriorityNormal || curCPU != winapi.NormalPriorityClass {
		mu.Unlock()
		t.Fatalf("baseline corrupted by concurrent dye: mem=%d cpu=0x%x", curMemPrio, curCPU)
	}
	if curThrot.ControlMask != winapi.ProcessPowerThrottlingExecutionSpeed || curThrot.StateMask != 0 {
		mu.Unlock()
		t.Fatalf("partial throttle mask not preserved: %+v", curThrot)
	}
	mu.Unlock()

	// Verify exact restore sequence for partial ThrottleCtrlMask (#9.14).
	if !led.ApplyBackgroundDyeWithHandle(k, 0xBEEF) {
		t.Fatal("re-dye failed")
	}
	mu.Lock()
	throtRestoreLog = nil
	recordingRestore = true
	mu.Unlock()
	if !led.RestoreProcess(k) {
		t.Fatal("RestoreProcess failed")
	}
	mu.Lock()
	recordingRestore = false
	if len(throtRestoreLog) != 3 ||
		throtRestoreLog[0] != (throtCall{winapi.EcoQoSAndTimerMask, 0}) ||
		throtRestoreLog[1] != (throtCall{0, 0}) ||
		throtRestoreLog[2] != (throtCall{winapi.ProcessPowerThrottlingExecutionSpeed, 0}) {
		mu.Unlock()
		t.Fatalf("unexpected power throttling restore sequence: %+v", throtRestoreLog)
	}
	mu.Unlock()

	// Concurrent in-flight dye vs RestoreAll must never leave process dyed or allow post-RestoreAll dye.
	k2 := ProcKey{PID: 3002, CreateTime: 43}
	inFlightEntered := make(chan struct{})
	inFlightRelease := make(chan struct{})
	var flightOnce sync.Once
	led2 := NewLedger()
	mu.Lock()
	curMemPrio = winapi.MemoryPriorityNormal
	curCPU = winapi.NormalPriorityClass
	curThrot = winapi.ProcessPowerThrottlingState{Version: winapi.ProcessPowerThrottlingCurrentVersion}
	mu.Unlock()
	led2.procOps = &procPolicyOps{
		openVerified: led.procOps.openVerified,
		closeHandle:  led.procOps.closeHandle,
		getMemPrio: func(h uintptr) (uint32, error) {
			flightOnce.Do(func() {
				close(inFlightEntered)
				<-inFlightRelease
			})
			mu.Lock()
			defer mu.Unlock()
			return curMemPrio, nil
		},
		setMemPrio:    led.procOps.setMemPrio,
		getPrioClass:  led.procOps.getPrioClass,
		setPrioClass:  led.procOps.setPrioClass,
		getPowerThrot: led.procOps.getPowerThrot,
		setPowerThrot: led.procOps.setPowerThrot,
	}

	dyeCh := make(chan bool, 1)
	go func() { dyeCh <- led2.ApplyBackgroundDyeWithHandle(k2, 0xBEEF) }()
	<-inFlightEntered

	restoreAllDone := make(chan struct{})
	go func() {
		led2.RestoreAll()
		close(restoreAllDone)
	}()
	time.Sleep(25 * time.Millisecond)
	close(inFlightRelease)
	<-restoreAllDone
	if <-dyeCh {
		t.Fatal("in-flight dye should abort/roll back when RestoreAll runs concurrently")
	}

	mu.Lock()
	if curMemPrio != winapi.MemoryPriorityNormal || curCPU != winapi.NormalPriorityClass || curThrot.ControlMask != 0 {
		t.Fatalf("in-flight process left throttled after RestoreAll: mem=%d cpu=0x%x throt=%+v", curMemPrio, curCPU, curThrot)
	}
	mu.Unlock()
	if led2.ApplyBackgroundDyeWithHandle(k2, 0xBEEF) {
		t.Fatal("expected ApplyBackgroundDyeWithHandle rejected after RestoreAll closed ledger")
	}
}

func TestReaperRespectsExtGuardAndLiveForegroundSwitch(t *testing.T) {
	// 1. Verify on live Windows process that EmptyProcessWorkingSet preserves HARDWS_MAX_ENABLE (or test SoftTrim skip).
	snap := NewSnapshotter()
	led := NewLedger()
	ext := NewExtGuard(map[string]int{"capped.exe": 256})
	reap := NewReaper(snap, led)
	reap.SetExtGuard(ext)

	kCapped := ProcKey{PID: 5001, CreateTime: 100}
	kUncapped := ProcKey{PID: 5002, CreateTime: 100}
	kSwitchedFgParent := ProcKey{PID: 5003, CreateTime: 100}
	kSwitchedFgChild := ProcKey{PID: 5004, CreateTime: 101}

	// Pre-populate snapshot CPU samples so softOnly=true (3.0% CPU) triggers.
	snap.mu.Lock()
	snap.prevSample = time.Now().Add(-1 * time.Second)
	snap.hasEverDiff = true
	snap.prev[5001] = prevProcSample{createTime: 100, totalCPU100ns: 0}
	snap.prev[5002] = prevProcSample{createTime: 100, totalCPU100ns: 0}
	snap.mu.Unlock()

	snap.queryForegroundPID = func() uint32 { return 0 }
	snap.queryAudioPIDs = func(_, _ time.Duration) map[uint32]struct{} { return nil }
	// 3.0% total system CPU over 1s requires 300_000 * numCPU 100ns units (triggers softOnly: 1.5% <= CPU < 8.0%).
	cpu3Pct1s := int64(300_000) * int64(snap.numCPU)
	snap.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		raw, names := buildSynthSysProcBuf([]synthProcSpec{
			{pid: 5001, sessionID: 1, createTime: 100, cpu100ns: cpu3Pct1s, name: "capped.exe", privWS: 32 << 20, ws: 32 << 20},
			{pid: 5002, sessionID: 1, createTime: 100, cpu100ns: cpu3Pct1s, name: "uncapped.exe", privWS: 16 << 20, ws: 16 << 20},
			{pid: 5003, sessionID: 1, createTime: 100, cpu100ns: 0, name: "switched.exe", privWS: 12 << 20, ws: 12 << 20},
			{pid: 5004, ppid: 5003, sessionID: 1, createTime: 101, cpu100ns: 0, name: "switched_child.exe", privWS: 8 << 20, ws: 8 << 20},
		})
		runtime.KeepAlive(names)
		return raw, nil
	}

	// Arm cap on kCapped via mock capOps.
	ext.capOps = &capWinAPIOps{
		openQuota:      func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:    func(h uintptr) {},
		getWSQuota:     func(h uintptr) (uintptr, uintptr, uint32, error) { return 200 * 1024, 1400 * 1024, 0, nil },
		hardCapWS:      func(h uintptr, maxBytes uintptr) error { return nil },
		restoreWSQuota: func(h uintptr, origMin, origMax uintptr, origFlags uint32) error { return nil },
		emptyWS:        func(h uintptr) error { return nil },
		createJob:      func() (uintptr, error) { return 1, nil },
		setJobMemLimit: func(hJob uintptr, maxBytes uintptr) error { return nil },
		assignPIDToJob: func(hJob uintptr, pid uint32, ct int64) error { return nil },
	}
	if err := ext.ApplyProcessMemoryCap(kCapped, "capped.exe", 256); err != nil {
		t.Fatalf("ApplyProcessMemoryCap failed: %v", err)
	}

	// Ledger mock ops so Reaper never tries to OpenProcess fake PIDs.
	led.procOps = &procPolicyOps{
		openVerified: func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:  func(h uintptr) {},
		getMemPrio:   func(h uintptr) (uint32, error) { return winapi.MemoryPriorityNormal, nil },
		setMemPrio:   func(h uintptr, prio uint32) error { return nil },
		getPrioClass: func(h uintptr) uint32 { return winapi.NormalPriorityClass },
		setPrioClass: func(h uintptr, prio uint32) error { return nil },
		getPowerThrot: func(h uintptr) (winapi.ProcessPowerThrottlingState, error) {
			return winapi.ProcessPowerThrottlingState{}, nil
		},
		setPowerThrot: func(h uintptr, ctrl, state uint32) error { return nil },
	}

	var mu sync.Mutex
	softTrimmed := make(map[uint32]bool)
	emptied := make(map[uint32]bool)
	var liveFg atomic.Uint32

	combineStarted := make(chan struct{})
	combineRelease := make(chan struct{})

	reap.winOps = &reaperWinAPIOps{
		openVerified: func(pid uint32, ct int64) (uintptr, error) {
			// Simulate user switching focus to kSwitchedFgParent (5003) mid-reap,
			// which must protect both 5003 and its child 5004 from dyeing and trimming!
			liveFg.Store(5003)
			return uintptr(pid), nil
		},
		closeHandle: func(h uintptr) {},
		emptyWS: func(h uintptr) error {
			mu.Lock()
			emptied[uint32(h)] = true
			mu.Unlock()
			return nil
		},
		softTrimWS: func(h uintptr, targetMaxBytes uintptr) error {
			mu.Lock()
			softTrimmed[uint32(h)] = true
			mu.Unlock()
			return nil
		},
		getForegroundPID: func() uint32 { return liveFg.Load() },
		queryGlobalMem: func() (winapi.MemoryStatusEx, error) {
			return winapi.MemoryStatusEx{TotalPhys: 16 << 30, AvailPhys: 8 << 30}, nil
		},
		queryMemList:      func() (winapi.SystemMemoryListInformation, error) { return winapi.SystemMemoryListInformation{}, nil },
		execMemList:       func(cmd uint32) error { return nil },
		trimSysFileCache:  func() error { return nil },
		flushModFileCache: func() (int, error) { return 0, nil },
		flushRegCache:     func() error { return nil },
		combinePages: func() (uintptr, error) {
			close(combineStarted)
			<-combineRelease
			return 1024, nil
		},
	}

	// Idle WaitAsyncPostClean must return immediately.
	t0 := time.Now()
	reap.WaitAsyncPostClean(time.Second)
	if time.Since(t0) > 100*time.Millisecond {
		t.Fatalf("idle WaitAsyncPostClean took %v", time.Since(t0))
	}

	rep, err := reap.Reap(TriggerManual, false)
	if err != nil || rep == nil {
		t.Fatalf("Reap failed: rep=%+v err=%v", rep, err)
	}

	mu.Lock()
	if softTrimmed[kCapped.PID] {
		t.Fatal("SoftTrimProcessWorkingSet must NOT be called on ExtGuard-capped PID 5001")
	}
	if !emptied[kCapped.PID] {
		t.Fatalf("expected EmptyProcessWorkingSet for capped softOnly PID 5001: emptied=%v", emptied[kCapped.PID])
	}
	if !softTrimmed[kUncapped.PID] {
		t.Fatal("expected SoftTrimProcessWorkingSet on uncapped softOnly PID 5002")
	}
	if emptied[kSwitchedFgParent.PID] || softTrimmed[kSwitchedFgParent.PID] || emptied[kSwitchedFgChild.PID] || softTrimmed[kSwitchedFgChild.PID] {
		t.Fatalf("mid-reap focus switch to 5003 must protect 5003 & child 5004 from trimming: emptied=%v soft=%v", emptied, softTrimmed)
	}
	mu.Unlock()

	if led.IsDyed(kSwitchedFgParent) || led.IsDyed(kSwitchedFgChild) {
		t.Fatal("mid-reap focus switch to 5003 must protect 5003 & child 5004 from dyeing")
	}

	<-combineStarted
	// WaitAsyncPostClean with short timeout must return cleanly while combine is blocked.
	tWait := time.Now()
	reap.WaitAsyncPostClean(35 * time.Millisecond)
	if time.Since(tWait) > 500*time.Millisecond {
		t.Fatalf("WaitAsyncPostClean(35ms) blocked too long: %v", time.Since(tWait))
	}

	close(combineRelease)
	reap.WaitAsyncPostClean(2 * time.Second)
	if reap.combining.Load() {
		t.Fatal("expected combining == false after WaitAsyncPostClean completed")
	}
	reap.Close()
}

func TestGovernorLowMemNoSpinStopLifecycleGraceAndBlacklist(t *testing.T) {
	// 1. LowMemoryWatcher does NOT spin on level-triggered hLowMem during pause or cooldown (#9.2).
	snap := NewSnapshotter()
	led := NewLedger()
	reap := NewReaper(snap, led)
	ext := NewExtGuard(nil)
	cfg := config.Default()
	gov := NewGovernor(snap, led, reap, ext, cfg, nil)

	// Verify #9.6 wiring in NewGovernor.
	reap.cfgMu.RLock()
	wiredExt := reap.extGuard
	reap.cfgMu.RUnlock()
	if wiredExt != ext {
		t.Fatal("NewGovernor must wire reap.SetExtGuard(extGuard)")
	}

	var pollCalls atomic.Int32
	var reapCalls atomic.Int32
	hEvt, err := winapi.CreateManualResetEvent()
	if err != nil {
		t.Fatalf("CreateManualResetEvent: %v", err)
	}
	gov.lowMemStopEvt = hEvt
	gov.lowMemOps = &lowMemWatcherOps{
		createLowMemNotif: func() (uintptr, error) { return 0x1111, nil },
		closeHandle:       func(h uintptr) {},
		waitTwoHandles: func(h0, h1 uintptr, timeoutMs uint32) uint32 {
			pollCalls.Add(1)
			select {
			case <-gov.stopCh:
				return winapi.WaitObject0
			default:
				return winapi.WaitObject1 // level-triggered continuously signaled
			}
		},
		waitHandleTimeout: func(h uintptr, timeoutMs uint32) uint32 { return winapi.WaitObject0 },
		isFullscreen:      func() bool { return false },
		reap: func(trigger ReapTrigger, onBattery bool) (*ReapReport, error) {
			reapCalls.Add(1)
			return &ReapReport{Trigger: trigger}, nil
		},
		queryGlobalMemory: func() (winapi.MemoryStatusEx, error) { return winapi.MemoryStatusEx{}, nil },
	}

	gov.TogglePauseFor(10 * time.Minute)
	gov.wg.Add(1)
	go gov.runLowMemoryWatcher()

	time.Sleep(120 * time.Millisecond)
	if calls := pollCalls.Load(); calls != 0 {
		t.Fatalf("runLowMemoryWatcher polled hLowMem %d times while paused (CPU spin bug)", calls)
	}

	// Unpause -> triggers 1 reap, then enters 3-min cooldown and must NOT keep polling hLowMem.
	gov.TogglePauseFor(10 * time.Minute)
	time.Sleep(120 * time.Millisecond)
	if rc := reapCalls.Load(); rc != 1 {
		t.Fatalf("reapCalls = %d, want 1", rc)
	}
	if pc := pollCalls.Load(); pc != 1 {
		t.Fatalf("pollCalls during cooldown = %d, want 1 (must not spin during 3-min cooldown)", pc)
	}

	stopDone := make(chan struct{})
	go func() {
		gov.Stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Governor.Stop() timed out stopping runLowMemoryWatcher")
	}

	// 2. Full Start() + Stop() with real WinEventHook thread (#9.13) & post-Stop gating (#9.5).
	snap2 := NewSnapshotter()
	snap2.queryForegroundPID = func() uint32 { return 0 }
	snap2.queryAudioPIDs = func(_, _ time.Duration) map[uint32]struct{} { return nil }
	snap2.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		raw, names := buildSynthSysProcBuf(nil)
		runtime.KeepAlive(names)
		return raw, nil
	}
	gov2 := NewGovernor(snap2, NewLedger(), NewReaper(snap2, NewLedger()), NewExtGuard(nil), config.Default(), nil)
	if err := gov2.Start(); err != nil {
		t.Fatalf("gov2.Start() failed: %v", err)
	}
	// Schedule a screen-off timer and verify Stop() cancels it without hanging.
	gov2.mu.Lock()
	gov2.powerState.OnBattery = true
	gov2.powerState.DisplayState = winapi.DisplayStateOff
	gov2.mu.Unlock()
	gov2.handleDisplayTransition(false)

	done2 := make(chan struct{})
	go func() {
		gov2.Stop()
		close(done2)
	}()
	select {
	case <-done2:
	case <-time.After(3 * time.Second):
		t.Fatal("gov2.Stop() timed out after Start()")
	}
	// Post-Stop ApplyPolicy & handlePowerBroadcast must be no-ops.
	gov2.ApplyPolicy(config.Default())
	gov2.handlePowerBroadcast(winapi.GuidConsoleDisplayState, winapi.DisplayStateOff)
	gov2.mu.Lock()
	if gov2.screenOffTimer != nil {
		gov2.mu.Unlock()
		t.Fatal("handlePowerBroadcast recreated screenOffTimer after Stop()")
	}
	gov2.mu.Unlock()

	// 3. initialBatSwept once per AC->DC transition (#9.8), ProcKey PID reuse + paused pruning (#9.9), and Blacklist pause guard (#9.15).
	snap3 := NewSnapshotter()
	led3 := NewLedger()
	led3.procOps = &procPolicyOps{
		openVerified: func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:  func(h uintptr) {},
		getMemPrio:   func(h uintptr) (uint32, error) { return winapi.MemoryPriorityNormal, nil },
		setMemPrio:   func(h uintptr, prio uint32) error { return nil },
		getPrioClass: func(h uintptr) uint32 { return winapi.NormalPriorityClass },
		setPrioClass: func(h uintptr, prio uint32) error { return nil },
		getPowerThrot: func(h uintptr) (winapi.ProcessPowerThrottlingState, error) {
			return winapi.ProcessPowerThrottlingState{}, nil
		},
		setPowerThrot: func(h uintptr, ctrl, state uint32) error { return nil },
	}
	cfg3 := config.Default()
	cfg3.DCGraceSeconds = 30
	cfg3.BlacklistThrottleForeground = true
	cfg3.BlacklistRules = []config.ProcessRule{{Pattern: "evil.exe", Enabled: true}}
	gov3 := NewGovernor(snap3, led3, NewReaper(snap3, led3), nil, cfg3, nil)

	kDead := ProcKey{PID: 5555, CreateTime: 100}
	kReused := ProcKey{PID: 5555, CreateTime: 999}
	kNewBG := ProcKey{PID: 6001, CreateTime: 500}
	kEvilFG := ProcKey{PID: 7001, CreateTime: 600}

	liveSpecs := []synthProcSpec{
		{pid: kReused.PID, sessionID: 1, createTime: kReused.CreateTime, name: "reused.exe"},
		{pid: kEvilFG.PID, sessionID: 1, createTime: kEvilFG.CreateTime, name: "evil.exe"},
	}
	snap3.queryForegroundPID = func() uint32 { return kEvilFG.PID }
	snap3.queryAudioPIDs = func(_, _ time.Duration) map[uint32]struct{} { return nil }
	snap3.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		raw, names := buildSynthSysProcBuf(liveSpecs)
		runtime.KeepAlive(names)
		return raw, nil
	}

	// (#9.15) While paused, BlacklistThrottleForeground must NOT dye evil.exe on focus.
	gov3.TogglePauseFor(10 * time.Minute)
	gov3.handleForegroundFocusEvent(kEvilFG.PID)
	if led3.IsDyed(kEvilFG) {
		t.Fatal("BlacklistThrottleForeground must not dye foreground blacklisted process while paused")
	}

	// (#9.9) While paused, dead unfocusedSince entries must still be pruned.
	gov3.mu.Lock()
	gov3.unfocusedSince[kDead] = time.Now().Add(-5 * time.Minute)
	gov3.mu.Unlock()
	_ = gov3.processPendingGraceQueue()
	gov3.mu.Lock()
	if _, still := gov3.unfocusedSince[kDead]; still {
		gov3.mu.Unlock()
		t.Fatal("expected dead unfocusedSince entry pruned even while IsPaused() is true")
	}
	gov3.mu.Unlock()

	// Unpause -> focus dyes evil.exe when BlacklistThrottleForeground=true.
	gov3.TogglePauseFor(10 * time.Minute)
	gov3.handleForegroundFocusEvent(kEvilFG.PID)
	if !led3.IsDyed(kEvilFG) {
		t.Fatal("expected evil.exe dyed on focus once resumed")
	}

	// (#9.8 + #9.9) On battery: first pass sweeps kReused (once!), second pass must NOT stamp kNewBG with now-grace.
	gov3.mu.Lock()
	gov3.powerState.OnBattery = true
	gov3.appliedBatMode = true
	gov3.unfocusedSince[kDead] = time.Now().Add(-5 * time.Minute) // stale PID=5555 CreateTime=100
	gov3.mu.Unlock()

	// First battery pass: initialBatSwept sweeps kReused, prunes kDead (CreateTime mismatch).
	_ = gov3.processPendingGraceQueue()
	if !led3.IsDyed(kReused) {
		t.Fatal("expected initial battery sweep to dye kReused on first pass")
	}

	// Second pass with new background process kNewBG: must NOT immediately dye kNewBG with 0s grace!
	liveSpecs = append(liveSpecs, synthProcSpec{pid: kNewBG.PID, sessionID: 1, createTime: kNewBG.CreateTime, name: "newbg.exe"})
	_ = gov3.processPendingGraceQueue()
	if led3.IsDyed(kNewBG) {
		t.Fatal("second battery pass must NOT stamp untracked process with now.Add(-grace)")
	}

	// Transition DC -> AC -> DC resets initialBatSwept so next battery pass sweeps once again.
	gov3.mu.Lock()
	gov3.powerState.OnBattery = false
	gov3.mu.Unlock()
	gov3.reconcilePowerMode(false)
	gov3.mu.Lock()
	gov3.powerState.OnBattery = true
	gov3.mu.Unlock()
	gov3.reconcilePowerMode(false)
	gov3.mu.Lock()
	sweptReset := !gov3.initialBatSwept
	gov3.mu.Unlock()
	if !sweptReset {
		t.Fatal("expected initialBatSwept reset on AC->DC transition")
	}
	_ = gov3.processPendingGraceQueue()
	if !led3.IsDyed(kNewBG) {
		t.Fatal("expected AC->DC transition to allow one initial battery sweep")
	}

	// (#9.5) Display wake while hibernateIdleForegroundOnScreenOff is running must not leave foreground dyed.
	hibSnap := NewSnapshotter()
	hibLed := NewLedger()
	hibLed.procOps = led3.procOps
	hibGov := NewGovernor(hibSnap, hibLed, NewReaper(hibSnap, hibLed), nil, config.Default(), nil)
	kHibFG := ProcKey{PID: 8001, CreateTime: 1}
	capEnter := make(chan struct{})
	capRel := make(chan struct{})
	hibSnap.queryForegroundPID = func() uint32 { return kHibFG.PID }
	hibSnap.queryAudioPIDs = func(_, _ time.Duration) map[uint32]struct{} { return nil }
	hibSnap.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		close(capEnter)
		<-capRel
		raw, names := buildSynthSysProcBuf([]synthProcSpec{
			{pid: kHibFG.PID, sessionID: 1, createTime: kHibFG.CreateTime, name: "fgapp.exe"},
		})
		runtime.KeepAlive(names)
		return raw, nil
	}
	hibGov.mu.Lock()
	hibGov.powerState.OnBattery = true
	hibGov.powerState.DisplayState = winapi.DisplayStateOff
	hibGov.mu.Unlock()

	hibDone := make(chan struct{})
	go func() {
		hibGov.hibernateIdleForegroundOnScreenOff()
		close(hibDone)
	}()
	<-capEnter
	// Display wakes up before Capture finishes!
	hibGov.mu.Lock()
	hibGov.powerState.DisplayState = winapi.DisplayStateOn
	hibGov.mu.Unlock()
	close(capRel)
	<-hibDone
	if hibLed.IsDyed(kHibFG) {
		t.Fatal("hibernateIdleForegroundOnScreenOff must not dye foreground when display already woke up")
	}
}

func TestHelperSleepProcess(t *testing.T) {
	if codeStr := os.Getenv("SOIDE_TEST_EXIT_CODE"); codeStr != "" {
		code, err := strconv.Atoi(codeStr)
		if err != nil {
			code = 2
		}
		os.Exit(code)
	}
	if os.Getenv("SOIDE_TEST_SLEEPER") != "1" {
		return
	}
	time.Sleep(15 * time.Second)
}

func TestRealOSProcessPartialMaskAndHardCapPreserve(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperSleepProcess$")
	cmd.Env = append(os.Environ(), "SOIDE_TEST_SLEEPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("failed to start sleeper subprocess: %v", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	pid := uint32(cmd.Process.Pid)
	var key ProcKey
	snap := NewSnapshotter()
	for i := 0; i < 20; i++ {
		st, err := snap.Capture(false)
		if err == nil {
			if p, ok := st.Procs[pid]; ok && p.Key.CreateTime > 0 {
				key = p.Key
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if key.PID == 0 {
		t.Fatalf("helper PID %d did not appear in snapshot", pid)
	}

	h, err := winapi.OpenVerifiedProcess(key.PID, key.CreateTime)
	if err != nil || h == 0 {
		t.Fatalf("OpenVerifiedProcess failed: %v", err)
	}
	defer winapi.CloseHandle(h)

	// 1. Real Windows kernel verification of #9.14 partial PowerThrottling mask preservation.
	if err := winapi.SetProcessPowerThrottling(h, winapi.ProcessPowerThrottlingExecutionSpeed, 0); err != nil {
		t.Fatalf("SetProcessPowerThrottling(0x1, 0) failed: %v", err)
	}
	beforeThrot, err := winapi.GetProcessPowerThrottling(h)
	if err != nil {
		t.Fatalf("GetProcessPowerThrottling before dye failed: %v", err)
	}
	if beforeThrot.ControlMask != winapi.ProcessPowerThrottlingExecutionSpeed {
		t.Fatalf("unexpected initial ControlMask on Windows: 0x%X", beforeThrot.ControlMask)
	}

	led := NewLedger()
	if !led.ApplyBackgroundDyeWithHandle(key, h) {
		t.Fatal("ApplyBackgroundDyeWithHandle failed")
	}
	if !led.RestoreProcess(key) {
		t.Fatal("RestoreProcess failed")
	}
	afterThrot, err := winapi.GetProcessPowerThrottling(h)
	if err != nil {
		t.Fatalf("GetProcessPowerThrottling after restore failed: %v", err)
	}
	if afterThrot.ControlMask != beforeThrot.ControlMask || afterThrot.StateMask != beforeThrot.StateMask {
		t.Fatalf("real OS partial throttle mask mismatch: got %+v, want %+v", afterThrot, beforeThrot)
	}

	// 2. Real Windows kernel verification of #9.6: HardCap + EmptyProcessWorkingSet vs SoftTrimProcessWorkingSet.
	eg := NewExtGuard(nil)
	if err := eg.ApplyProcessMemoryCap(key, "sleeper.exe", 128); err != nil {
		t.Fatalf("ApplyProcessMemoryCap failed: %v", err)
	}
	defer eg.ReleaseAll()

	if err := winapi.EmptyProcessWorkingSet(h); err != nil {
		t.Fatalf("EmptyProcessWorkingSet failed: %v", err)
	}
	_, _, flagsAfterEmpty, err := winapi.GetProcessWorkingSetQuota(h)
	if err != nil {
		t.Fatalf("GetProcessWorkingSetQuota failed: %v", err)
	}
	if flagsAfterEmpty&winapi.QuotaLimitsHardWSMaxEnable == 0 {
		t.Fatalf("EmptyProcessWorkingSet cleared HARDWS_MAX_ENABLE: 0x%X", flagsAfterEmpty)
	}

	// Verify LiftProcessMemoryCap cleanly removes the hard cap on the real process.
	if !eg.LiftProcessMemoryCap(key) {
		t.Fatal("LiftProcessMemoryCap returned false")
	}
	_, _, flagsAfterLift, err := winapi.GetProcessWorkingSetQuota(h)
	if err != nil {
		t.Fatalf("GetProcessWorkingSetQuota after lift failed: %v", err)
	}
	if flagsAfterLift&winapi.QuotaLimitsHardWSMaxEnable != 0 {
		t.Fatalf("LiftProcessMemoryCap did not clear HARDWS_MAX_ENABLE: 0x%X", flagsAfterLift)
	}
}

func TestWinapiUTF16ToStringSurrogatesAndASCII(t *testing.T) {
	if got := winapiUTF16ToString(nil); got != "" {
		t.Fatalf("winapiUTF16ToString(nil) = %q, want empty", got)
	}
	if got := winapiUTF16ToString([]uint16{0, 'a'}); got != "" {
		t.Fatalf("winapiUTF16ToString(leading NUL) = %q, want empty", got)
	}
	if got := winapiUTF16ToString([]uint16{'c', 'm', 'd', '.', 'e', 'x', 'e', 0, 'x'}); got != "cmd.exe" {
		t.Fatalf("winapiUTF16ToString(ASCII+NUL) = %q, want cmd.exe", got)
	}

	cjk := utf16.Encode([]rune("测试.exe"))
	cjk = append(cjk, 0, 'z')
	if got := winapiUTF16ToString(cjk); got != "测试.exe" {
		t.Fatalf("winapiUTF16ToString(CJK) = %q, want 测试.exe", got)
	}

	const nonBMP = "测试🚀app.exe"
	sur := utf16.Encode([]rune(nonBMP))
	surWithTrailing := append(append([]uint16(nil), sur...), 0, 'x')
	if got := winapiUTF16ToString(surWithTrailing); got != nonBMP {
		t.Fatalf("winapiUTF16ToString(surrogate) = %q, want %q", got, nonBMP)
	}
}

func TestClassifyWSLListErrorAllLocalesAndFailures(t *testing.T) {
	makeExitErr := func(code int) error {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperSleepProcess$")
		cmd.Env = append(os.Environ(), "SOIDE_TEST_EXIT_CODE="+strconv.Itoa(code))
		err := cmd.Run()
		if err == nil {
			t.Fatalf("expected helper subprocess with exit code %d to fail", code)
		}
		return err
	}

	exit1Err := makeExitErr(1)
	exitNeg1Err := makeExitErr(-1)
	exit2Err := makeExitErr(2)

	encodeUTF16LE := func(s string) []byte {
		u := utf16.Encode([]rune(s))
		b := make([]byte, 2+len(u)*2)
		b[0], b[1] = 0xFF, 0xFE
		for i, v := range u {
			binary.LittleEndian.PutUint16(b[2+i*2:], v)
		}
		return b
	}

	// Empty / nil / ErrNotFound / no-running across multiple Windows locales must return nil.
	if err := classifyWSLListError(nil, nil, nil, nil); err != nil {
		t.Fatalf("nil err -> %v, want nil", err)
	}
	if err := classifyWSLListError(nil, nil, []byte("wsl.exe not found"), exec.ErrNotFound); err != nil {
		t.Fatalf("ErrNotFound -> %v, want nil", err)
	}
	if err := classifyWSLListError(nil, nil, nil, exit1Err); err != nil {
		t.Fatalf("empty output + exit 1 -> %v, want nil", err)
	}

	localeOutputs := []struct {
		name string
		out  []byte
		err  error
	}{
		{"en", []byte("There are no running distributions.\r\n"), exit1Err},
		{"zh-CN-no-running", encodeUTF16LE("没有正在运行的发行版。\r\n"), exit1Err},
		{"zh-CN-no-installed", encodeUTF16LE("适用于 Linux 的 Windows 子系统没有已安装的分发。https://aka.ms/wslinstall\r\n"), exit1Err},
		{"zh-TW", encodeUTF16LE("沒有正在執行的發佈。\r\n"), exitNeg1Err},
		{"ja-JP", encodeUTF16LE("実行中のディストリビューションはありません。\r\n"), exit1Err},
		{"de-DE", encodeUTF16LE("Es werden keine Verteilungen ausgeführt.\r\n"), exitNeg1Err},
	}
	for _, tc := range localeOutputs {
		if err := classifyWSLListError(nil, nil, tc.out, tc.err); err != nil {
			t.Fatalf("%s locale unexpectedly returned error: %v", tc.name, err)
		}
	}

	// Explicit WSL error codes & HRESULTs, context cancellation/timeouts, and non-1/-1 exit codes must return errors.
	if err := classifyWSLListError(context.Canceled, nil, nil, exit1Err); !errors.Is(err, context.Canceled) {
		t.Fatalf("parent Canceled = %v, want context.Canceled", err)
	}
	if err := classifyWSLListError(nil, context.DeadlineExceeded, nil, exit1Err); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ctx DeadlineExceeded = %v, want context.DeadlineExceeded", err)
	}
	if err := classifyWSLListError(nil, nil, []byte("Error code: Wsl/Service/E_UNEXPECTED"), exit1Err); err == nil {
		t.Fatal("expected error for Wsl/Service/E_UNEXPECTED even on exit 1")
	}
	if err := classifyWSLListError(nil, nil, []byte("Catastrophic failure (0x8007019e)"), exitNeg1Err); err == nil {
		t.Fatal("expected error for 0x8007019e HRESULT even on exit -1")
	}
	if err := classifyWSLListError(nil, nil, []byte("未知错误"), exit2Err); err == nil {
		t.Fatal("expected error for exit code 2 with unrecognized output")
	}

	// ReliefWSL2CacheContext honors pre-canceled context and closed ExtGuard cleanly.
	eg := NewExtGuard(nil)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, execd, err := eg.ReliefWSL2CacheContext(canceledCtx, nil, &SystemSnapshot{WSLRunning: true, WSLPrivateBytes: 2 << 30}, true, false, 1024); !errors.Is(err, context.Canceled) || execd {
		t.Fatalf("canceled context returned (exec=%v, err=%v), want (false, context.Canceled)", execd, err)
	}

	eg.ReleaseAll()
	if freed, execd, err := eg.ReliefWSL2CacheContext(context.Background(), nil, &SystemSnapshot{WSLRunning: true, WSLPrivateBytes: 2 << 30}, true, false, 1024); err != nil || execd || freed != 0 {
		t.Fatalf("closed ExtGuard returned (freed=%v, exec=%v, err=%v), want (0, false, nil)", freed, execd, err)
	}
}

func TestGovernorStopCancelsAndWaitsForAsyncWSLRelief(t *testing.T) {
	snap := NewSnapshotter()
	led := NewLedger()
	reap := NewReaper(snap, led)
	ext := NewExtGuard(nil)

	started := make(chan struct{})
	finished := make(chan struct{})
	var calls atomic.Int32
	var ctxCanceled atomic.Bool

	ext.wslReliefFn = func(ctx context.Context, _ *Snapshotter, _ *SystemSnapshot, _ bool, _ bool, _ float64) (float64, bool, error) {
		calls.Add(1)
		close(started)
		<-ctx.Done()
		ctxCanceled.Store(true)
		time.Sleep(25 * time.Millisecond)
		close(finished)
		return 0, false, ctx.Err()
	}

	gov := NewGovernor(snap, led, reap, ext, config.Default(), nil)
	gov.launchAsyncWSLRelief(false, 1024)

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("launchAsyncWSLRelief did not start in time")
	}

	stopDone := make(chan struct{})
	go func() {
		gov.Stop()
		close(stopDone)
	}()

	select {
	case <-stopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Governor.Stop() timed out waiting for async WSL relief")
	}

	if !ctxCanceled.Load() {
		t.Fatal("expected Governor.Stop() to cancel async WSL relief context")
	}
	select {
	case <-finished:
	default:
		t.Fatal("Governor.Stop() returned before async WSL relief goroutine finished")
	}

	// Launching after Stop() must be a no-op.
	gov.launchAsyncWSLRelief(false, 1024)
	time.Sleep(30 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("async WSL relief calls = %d, want 1 (post-Stop call must be ignored)", got)
	}
}

func TestPowerRollbackJournalCrashRecoveryAndAccessDenied(t *testing.T) {
	journalPath := filepath.Join(t.TempDir(), "power_rollback.json")
	scheme := winapi.GUID{Data1: 0x381B4222, Data2: 0xF694, Data3: 0x41F0, Data4: [8]byte{0x96, 0x85, 0xFF, 0x5B, 0xB2, 0x60, 0xDF, 0x2E}}

	if parsed, err := parseGUID(formatGUID(scheme)); err != nil || parsed != scheme {
		t.Fatalf("GUID roundtrip failed: parsed=%+v err=%v", parsed, err)
	}

	var mu sync.Mutex
	curOverlay := winapi.GuidOverlayBestPerformance
	curBoost := uint32(2)
	curCPUCap := uint32(100)
	var denyProcWrites atomic.Bool
	var failNextBoostWrite atomic.Bool
	var sawJournalBeforeWrite atomic.Bool

	makePowerOps := func() *powerPolicyOps {
		return &powerPolicyOps{
			getDCPowerMode: func() (winapi.GUID, error) {
				mu.Lock()
				defer mu.Unlock()
				return curOverlay, nil
			},
			setDCPowerMode: func(g winapi.GUID) error {
				mu.Lock()
				curOverlay = g
				mu.Unlock()
				return nil
			},
			readProcDC: func(setting winapi.GUID) (winapi.GUID, uint32, error) {
				mu.Lock()
				defer mu.Unlock()
				if setting == winapi.GuidProcessorPerfBoostMode {
					return scheme, curBoost, nil
				}
				return scheme, curCPUCap, nil
			},
			writeProcDC: func(s, setting winapi.GUID, val uint32) error {
				if setting == winapi.GuidProcessorPerfBoostMode && val == 0 {
					if _, err := os.Stat(journalPath); err == nil {
						sawJournalBeforeWrite.Store(true)
					}
					if failNextBoostWrite.Swap(false) {
						return fmt.Errorf("PowerWriteDCValueIndex returned 0x5")
					}
				}
				if denyProcWrites.Load() {
					return fmt.Errorf("PowerWriteDCValueIndex returned 0x5")
				}
				mu.Lock()
				if setting == winapi.GuidProcessorPerfBoostMode {
					curBoost = val
				} else if setting == winapi.GuidProcessorThrottleMax {
					curCPUCap = val
				}
				mu.Unlock()
				return nil
			},
			getRefreshHz: func() uint32 { return 60 },
			setRefreshHz: func(targetHz uint32) (uint32, error) { return 60, nil },
		}
	}

	// 1. Failed OS write must revert journal cleanly (no orphaned file left behind).
	ledFail := NewLedger()
	ledFail.SetPowerRollbackPath(journalPath)
	ledFail.powerOps = makePowerOps()
	failNextBoostWrite.Store(true)
	if ledFail.DisableCPUBoostOnBattery() {
		t.Fatal("expected DisableCPUBoostOnBattery to fail when writeProcDC fails")
	}
	if !sawJournalBeforeWrite.Load() {
		t.Fatal("expected journal written BEFORE OS writeProcDC call")
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected journal removed after failed OS write, stat err=%v", err)
	}

	// 2. Apply all 3 persistent DC power settings, then simulate hard crash (no RestoreAll).
	led1 := NewLedger()
	led1.SetPowerRollbackPath(journalPath)
	led1.powerOps = makePowerOps()
	if !led1.SwitchToBatteryOverlay() || !led1.DisableCPUBoostOnBattery() || !led1.ApplyCPUMaxStateOnBattery(80) {
		t.Fatal("failed to apply DC power profile in led1")
	}
	if curOverlay != winapi.GuidOverlayBestPowerEfficiency || curBoost != 0 || curCPUCap != 80 {
		t.Fatalf("unexpected mutated OS state: overlay=%v boost=%d cap=%d", curOverlay, curBoost, curCPUCap)
	}
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("expected power_rollback.json persisted after DC profile applied: %v", err)
	}

	// 3. Restart non-elevated: overlay recovers, boost/cpuCap hit ACCESS_DENIED and must remain preserved
	// even if led2 modifies overlay again and exits cleanly!
	var logBuf bytes.Buffer
	logger := log.New(&logBuf, "", 0)
	denyProcWrites.Store(true)

	led2 := NewLedger()
	led2.SetPowerRollbackPath(journalPath)
	led2.powerOps = makePowerOps()
	rec, rem := led2.RecoverOrphanedPowerState(logger)
	if rec != 1 || rem != 2 {
		t.Fatalf("non-elevated recovery = (rec=%d, rem=%d), want (1, 2); log=%s", rec, rem, logBuf.String())
	}
	if curOverlay != winapi.GuidOverlayBestPerformance {
		t.Fatalf("overlay not recovered on non-elevated startup: %v", curOverlay)
	}
	// Mutating overlay during non-elevated session must NOT wipe retained boost/cpuCap entries from journal.
	if !led2.SwitchToBatteryOverlay() {
		t.Fatal("led2 SwitchToBatteryOverlay failed")
	}
	led2.RestoreAll()
	if _, err := os.Stat(journalPath); err != nil {
		t.Fatalf("expected journal preserved with deferred access-denied entries after led2 RestoreAll: %v", err)
	}

	// 4. Restart elevated: recovers remaining boost (2) + cpuCap (100) and deletes journal!
	denyProcWrites.Store(false)
	led3 := NewLedger()
	led3.SetPowerRollbackPath(journalPath)
	led3.powerOps = makePowerOps()
	rec, rem = led3.RecoverOrphanedPowerState(logger)
	if rec != 2 || rem != 0 {
		t.Fatalf("elevated recovery = (rec=%d, rem=%d), want (2, 0); log=%s", rec, rem, logBuf.String())
	}
	if curBoost != 2 || curCPUCap != 100 {
		t.Fatalf("boost/cpuCap not restored to originals: boost=%d cap=%d", curBoost, curCPUCap)
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected power_rollback.json deleted after full recovery, stat err=%v", err)
	}

	// 5. Normal RestoreAll deletes journal cleanly.
	led4 := NewLedger()
	led4.SetPowerRollbackPath(journalPath)
	led4.powerOps = makePowerOps()
	if !led4.DisableCPUBoostOnBattery() {
		t.Fatal("led4 DisableCPUBoostOnBattery failed")
	}
	led4.RestoreAll()
	if curBoost != 2 {
		t.Fatalf("led4 RestoreAll did not restore boost=2, got %d", curBoost)
	}
	if _, err := os.Stat(journalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected power_rollback.json deleted after clean RestoreAll, stat err=%v", err)
	}

	// 6. Corrupt journal backed up to .corrupt without panicking.
	if err := os.WriteFile(journalPath, []byte("{corrupt"), 0644); err != nil {
		t.Fatalf("WriteFile corrupt journal: %v", err)
	}
	led5 := NewLedger()
	led5.SetPowerRollbackPath(journalPath)
	led5.powerOps = makePowerOps()
	rec, rem = led5.RecoverOrphanedPowerState(logger)
	if rec != 0 || rem != 0 {
		t.Fatalf("corrupt journal returned (%d, %d), want (0, 0)", rec, rem)
	}
	if _, err := os.Stat(journalPath + ".corrupt"); err != nil {
		t.Fatalf("expected .corrupt backup for invalid power journal: %v", err)
	}
}

func TestGovernorPowerBroadcastNonBlockingAndDecoupled(t *testing.T) {
	snap := NewSnapshotter()
	capEntered := make(chan struct{})
	capRelease := make(chan struct{})
	var capOnce sync.Once

	snap.queryForegroundPID = func() uint32 { return 0 }
	snap.queryAudioPIDs = func(_, _ time.Duration) map[uint32]struct{} { return nil }
	snap.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		capOnce.Do(func() {
			close(capEntered)
			<-capRelease
		})
		raw, names := buildSynthSysProcBuf(nil)
		runtime.KeepAlive(names)
		return raw, nil
	}

	led := NewLedger()
	led.powerOps = &powerPolicyOps{
		getDCPowerMode: func() (winapi.GUID, error) { return winapi.GuidOverlayBalanced, nil },
		setDCPowerMode: func(winapi.GUID) error { return nil },
		readProcDC:     func(winapi.GUID) (winapi.GUID, uint32, error) { return winapi.GUID{}, 0, nil },
		writeProcDC:    func(winapi.GUID, winapi.GUID, uint32) error { return nil },
		getRefreshHz:   func() uint32 { return 60 },
		setRefreshHz:   func(uint32) (uint32, error) { return 60, nil },
	}
	cfg := config.Default()
	cfg.ACBackgroundEco = false
	cfg.ScreenOffHibernate = true
	gov := NewGovernor(snap, led, NewReaper(snap, led), nil, cfg, nil)

	// Start in battery mode so switching to AC (with ACBackgroundEco=false) invokes snapshotter.Capture inside reconcilePowerMode.
	gov.mu.Lock()
	gov.powerState.OnBattery = true
	gov.powerState.DisplayState = winapi.DisplayStateOn
	gov.appliedBatMode = true
	gov.mu.Unlock()

	var stateChanges atomic.Int32
	gov.SetOnStateChange(func() { stateChanges.Add(1) })

	gov.wg.Add(1)
	go gov.runPowerEventLoop()

	// handlePowerBroadcast MUST return immediately even when PowerEventLoop blocks inside snapshotter.Capture.
	t0 := time.Now()
	gov.handlePowerBroadcast(winapi.GuidACDCPowerSource, winapi.PowerSourceAC)
	if elapsed := time.Since(t0); elapsed > 100*time.Millisecond {
		close(capRelease)
		gov.Stop()
		t.Fatalf("handlePowerBroadcast blocked for %v (must be non-blocking)", elapsed)
	}

	select {
	case <-capEntered:
	case <-time.After(2 * time.Second):
		close(capRelease)
		gov.Stop()
		t.Fatal("PowerEventLoop did not pick up AC power transition")
	}

	// Queue a display transition while PowerEventLoop is blocked in Capture: callback must STILL return immediately.
	t1 := time.Now()
	gov.handlePowerBroadcast(winapi.GuidConsoleDisplayState, winapi.DisplayStateOff)
	if elapsed := time.Since(t1); elapsed > 100*time.Millisecond {
		close(capRelease)
		gov.Stop()
		t.Fatalf("second handlePowerBroadcast blocked for %v", elapsed)
	}

	close(capRelease)

	deadline := time.Now().Add(2 * time.Second)
	for stateChanges.Load() < 2 {
		if time.Now().After(deadline) {
			gov.Stop()
			t.Fatalf("expected >= 2 state change notifications after power + display events, got %d", stateChanges.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}

	stopDone := make(chan struct{})
	go func() {
		gov.Stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Governor.Stop() timed out waiting for PowerEventLoop")
	}
}

func TestTwoStageQuickCleanBrowserAudioSafeSession0CooldownAndColdHot(t *testing.T) {
	snap := NewSnapshotter()
	led := NewLedger()
	reap := NewReaper(snap, led)
	cfg := config.Default()
	gov := NewGovernor(snap, led, reap, nil, cfg, nil)
	defer reap.Close()

	// Process topology:
	// - 6001: chrome.exe (root browser)
	// - 6002: chrome.exe (child audio renderer — playing audio!)
	// - 6003: chrome.exe (sibling idle renderer — MUST NOT be audio-exempt!)
	// - 6004: searchindexer.exe (Session 0 non-critical service — safe WS trim, NO dye!)
	// - 6005: csrss.exe (Session 0 critical — MUST NOT be trimmed!)
	// - 6006: sandboxed.exe (openVerified denied -> openQuota fallback trims WS without dyeing!)
	// - 6007: hot_alttab.exe (unfocused 3s ago -> softTrimWS 40% on TriggerManual, skipped on TriggerAuto!)
	// - 6008: cooled_app.exe (in rebound cooldown -> trimmed on TriggerManual, skipped on TriggerAuto!)
	kHot := ProcKey{PID: 6007, CreateTime: 100}
	kCool := ProcKey{PID: 6008, CreateTime: 100}

	reap.reboundMu.Lock()
	reap.backoff[kCool] = backoffState{strikes: 1, until: time.Now().Add(15 * time.Minute)}
	reap.reboundMu.Unlock()

	gov.mu.Lock()
	gov.recentUnfocused[kHot] = time.Now().Add(-3 * time.Second)
	gov.mu.Unlock()

	snap.queryForegroundPID = func() uint32 { return 0 }
	snap.queryAudioPIDs = func(_, _ time.Duration) map[uint32]struct{} {
		return map[uint32]struct{}{6002: {}}
	}
	snap.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		raw, names := buildSynthSysProcBuf([]synthProcSpec{
			{pid: 6001, sessionID: 1, createTime: 100, name: "chrome.exe", privWS: 120 << 20, ws: 120 << 20},
			{pid: 6002, ppid: 6001, sessionID: 1, createTime: 101, name: "chrome.exe", privWS: 80 << 20, ws: 80 << 20},
			{pid: 6003, ppid: 6001, sessionID: 1, createTime: 102, name: "chrome.exe", privWS: 200 << 20, ws: 200 << 20},
			{pid: 6004, sessionID: 0, createTime: 100, name: "SearchIndexer.exe", privWS: 150 << 20, ws: 150 << 20},
			{pid: 6005, sessionID: 0, createTime: 100, name: "csrss.exe", privWS: 64 << 20, ws: 64 << 20},
			{pid: 6006, sessionID: 1, createTime: 100, name: "sandboxed.exe", privWS: 96 << 20, ws: 96 << 20},
			{pid: 6007, sessionID: 1, createTime: 100, name: "hot_alttab.exe", privWS: 100 << 20, ws: 100 << 20},
			{pid: 6008, sessionID: 1, createTime: 100, name: "cooled_app.exe", privWS: 100 << 20, ws: 100 << 20},
		})
		runtime.KeepAlive(names)
		return raw, nil
	}

	led.procOps = &procPolicyOps{
		openVerified:  func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:   func(h uintptr) {},
		getMemPrio:    func(h uintptr) (uint32, error) { return winapi.MemoryPriorityNormal, nil },
		setMemPrio:    func(h uintptr, prio uint32) error { return nil },
		getPrioClass:  func(h uintptr) uint32 { return winapi.NormalPriorityClass },
		setPrioClass:  func(h uintptr, prio uint32) error { return nil },
		getIoPrio:     func(h uintptr) (uint32, error) { return winapi.IoPriorityNormal, nil },
		setIoPrio:     func(h uintptr, ioPrio uint32) error { return nil },
		getPowerThrot: func(h uintptr) (winapi.ProcessPowerThrottlingState, error) { return winapi.ProcessPowerThrottlingState{}, nil },
		setPowerThrot: func(h uintptr, ctrl, state uint32) error { return nil },
	}

	var mu sync.Mutex
	emptied := make(map[uint32]bool)
	softTrimmed := make(map[uint32]uintptr)
	var memListCmds []uint32
	memQueryCall := 0

	reap.winOps = &reaperWinAPIOps{
		openVerified: func(pid uint32, ct int64) (uintptr, error) {
			if pid == 6006 {
				return 0, syscall.ERROR_ACCESS_DENIED
			}
			return uintptr(pid), nil
		},
		openQuota: func(pid uint32, ct int64) (uintptr, error) {
			return uintptr(pid), nil
		},
		closeHandle: func(h uintptr) {},
		emptyWS: func(h uintptr) error {
			mu.Lock()
			emptied[uint32(h)] = true
			mu.Unlock()
			return nil
		},
		softTrimWS: func(h uintptr, targetMaxBytes uintptr) error {
			mu.Lock()
			softTrimmed[uint32(h)] = targetMaxBytes
			mu.Unlock()
			return nil
		},
		getForegroundPID: func() uint32 { return 0 },
		queryGlobalMem: func() (winapi.MemoryStatusEx, error) {
			mu.Lock()
			memQueryCall++
			c := memQueryCall
			mu.Unlock()
			switch c {
			case 1: // before
				return winapi.MemoryStatusEx{MemoryLoad: 80, TotalPhys: 16 << 30, AvailPhys: 3200 << 20}, nil
			case 2: // after stage 1
				return winapi.MemoryStatusEx{MemoryLoad: 72, TotalPhys: 16 << 30, AvailPhys: 4480 << 20}, nil
			default: // after stage 2 async modified+combine
				return winapi.MemoryStatusEx{MemoryLoad: 64, TotalPhys: 16 << 30, AvailPhys: 5760 << 20}, nil
			}
		},
		queryMemList: func() (winapi.SystemMemoryListInformation, error) {
			return winapi.SystemMemoryListInformation{FreePageCount: 100000}, nil
		},
		execMemList: func(cmd uint32) error {
			mu.Lock()
			memListCmds = append(memListCmds, cmd)
			mu.Unlock()
			return nil
		},
		trimSysFileCache:  func() error { return nil },
		flushModFileCache: func() (int, error) { return 0, nil },
		flushRegCache:     func() error { return nil },
		combinePages:      func() (uintptr, error) { return 16384, nil }, // 64 MB combined
	}

	// Execute Manual Quick Clean ON BATTERY to verify Stage 2 async still runs on explicit user click.
	rep, err := reap.Reap(TriggerManual, true)
	if err != nil || rep == nil {
		t.Fatalf("TriggerManual on battery failed: rep=%+v err=%v", rep, err)
	}
	gov.recordReport(rep)
	reap.WaitAsyncPostClean(2 * time.Second)

	mu.Lock()
	if emptied[6001] || emptied[6002] || softTrimmed[6001] > 0 || softTrimmed[6002] > 0 {
		t.Fatalf("active browser audio tab (6002) and root broker (6001) must be exempt: emptied=%v soft=%v", emptied, softTrimmed)
	}
	if !emptied[6003] {
		t.Fatalf("sibling idle browser tab (6003) should have been trimmed despite audio on 6002")
	}
	if !emptied[6004] {
		t.Fatalf("non-critical Session 0 service SearchIndexer.exe (6004) should be safely WS-trimmed")
	}
	if emptied[6005] || softTrimmed[6005] > 0 {
		t.Fatalf("critical Session 0 process csrss.exe (6005) must never be trimmed")
	}
	if !emptied[6006] {
		t.Fatalf("sandboxed process (6006) should fall back to openQuota for WS trim")
	}
	if softTrimmed[6007] != (100<<20)*40/100 || emptied[6007] {
		t.Fatalf("recently unfocused hot app (6007) should soft-trim to 40%% on manual quick clean: soft=%d emptied=%v", softTrimmed[6007], emptied[6007])
	}
	if !emptied[6008] {
		t.Fatalf("manual quick clean must ignore auto-clean rebound cooldown on 6008")
	}
	sawModifiedFlush := false
	for _, cmd := range memListCmds {
		if cmd == winapi.MemoryFlushModifiedList {
			sawModifiedFlush = true
		}
	}
	mu.Unlock()

	if !sawModifiedFlush {
		t.Fatalf("Stage 2 async post-clean did not execute MemoryFlushModifiedList: cmds=%v", memListCmds)
	}
	if led.IsDyed(ProcKey{PID: 6004, CreateTime: 100}) || led.IsDyed(ProcKey{PID: 6006, CreateTime: 100}) {
		t.Fatal("Session 0 safe-trim (6004) and quota-only fallback (6006) must NOT be EcoQoS-dyed")
	}
	finalRep := gov.LastReapReport()
	if finalRep == nil || finalRep.MemLoadAfter != 64 || !finalRep.ModifiedFlushed || finalRep.CombinedMB < 63.9 {
		t.Fatalf("Governor LastReapReport not updated by Stage 2 post-clean: %+v", finalRep)
	}

	// Verify TriggerAutoThreshold skips both cooled_app (6008) and recently-unfocused hot app (6007).
	mu.Lock()
	clear(emptied)
	clear(softTrimmed)
	mu.Unlock()
	autoRep, err := reap.Reap(TriggerAutoThreshold, false)
	if err != nil || autoRep == nil {
		t.Fatalf("TriggerAutoThreshold failed: %v", err)
	}
	reap.WaitAsyncPostClean(2 * time.Second)
	mu.Lock()
	if emptied[6007] || softTrimmed[6007] > 0 {
		t.Fatal("TriggerAutoThreshold must skip recently-unfocused (<30s) hot app 6007")
	}
	if emptied[6008] || softTrimmed[6008] > 0 {
		t.Fatal("TriggerAutoThreshold must respect rebound cooldown on 6008")
	}
	mu.Unlock()

	// Verify evaluateRebound requires genuine HardFaults (>= 256) rather than harmless soft faults (e.g. 5000).
	kSoftOnly := ProcKey{PID: 6010, CreateTime: 100}
	kHardStorm := ProcKey{PID: 6011, CreateTime: 100}
	snap.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		raw, names := buildSynthSysProcBuf([]synthProcSpec{
			{pid: 6010, sessionID: 1, createTime: 100, name: "browser.exe", privWS: 90 << 20, pageFaults: 6000, hardFaults: 12},
			{pid: 6011, sessionID: 1, createTime: 100, name: "db.exe", privWS: 90 << 20, pageFaults: 6000, hardFaults: 400},
		})
		runtime.KeepAlive(names)
		return raw, nil
	}
	reap.evaluateRebound(map[ProcKey]reboundRecord{
		kSoftOnly:  {preWS: 100 << 20, preFaults: 1000, preHardFaults: 10},
		kHardStorm: {preWS: 100 << 20, preFaults: 1000, preHardFaults: 10},
	})
	if reap.IsInCooldown(kSoftOnly) {
		t.Fatal("harmless soft faults (5000 soft, 2 hard) must NOT trigger rebound cooldown")
	}
	if !reap.IsInCooldown(kHardStorm) {
		t.Fatal("real hard-fault storm (390 hard faults + 90% WS rebound) MUST trigger rebound cooldown")
	}
}

func TestLedgerIOPriorityAndZeroLatencyForegroundRestore(t *testing.T) {
	var mu sync.Mutex
	ioByHandle := map[uintptr]uint32{
		100: winapi.IoPriorityNormal,
		200: winapi.IoPriorityVeryLow, // verifies original value 0 is preserved via HasIOPriority!
	}
	cpuByHandle := map[uintptr]uint32{
		100: winapi.NormalPriorityClass,
		200: winapi.NormalPriorityClass,
	}

	led := NewLedger()
	led.procOps = &procPolicyOps{
		openVerified:  func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:   func(h uintptr) {},
		getMemPrio:    func(h uintptr) (uint32, error) { return winapi.MemoryPriorityNormal, nil },
		setMemPrio:    func(h uintptr, prio uint32) error { return nil },
		getPrioClass:  func(h uintptr) uint32 { mu.Lock(); defer mu.Unlock(); return cpuByHandle[h] },
		setPrioClass:  func(h uintptr, prio uint32) error { mu.Lock(); cpuByHandle[h] = prio; mu.Unlock(); return nil },
		getIoPrio:     func(h uintptr) (uint32, error) { mu.Lock(); defer mu.Unlock(); return ioByHandle[h], nil },
		setIoPrio:     func(h uintptr, ioPrio uint32) error { mu.Lock(); ioByHandle[h] = ioPrio; mu.Unlock(); return nil },
		getPowerThrot: func(h uintptr) (winapi.ProcessPowerThrottlingState, error) { return winapi.ProcessPowerThrottlingState{}, nil },
		setPowerThrot: func(h uintptr, ctrl, state uint32) error { return nil },
	}

	k1 := ProcKey{PID: 100, CreateTime: 1}
	k2 := ProcKey{PID: 200, CreateTime: 2}
	if !led.ApplyBackgroundDye(k1) || !led.ApplyBackgroundDye(k2) {
		t.Fatal("ApplyBackgroundDye failed")
	}
	mu.Lock()
	if ioByHandle[100] != winapi.IoPriorityLow {
		t.Fatalf("BelowNormal dye should set IoPriorityLow (1), got %d", ioByHandle[100])
	}
	if ioByHandle[200] != winapi.IoPriorityVeryLow {
		t.Fatalf("originally VeryLow (0) process should stay 0, got %d", ioByHandle[200])
	}
	mu.Unlock()

	// Switching to Strong (Idle) updates existing dyed processes to IoPriorityVeryLow.
	led.SetEcoPriorityClass(config.EcoPriorityIdle)
	led.ApplyEcoPriorityToExisting()
	mu.Lock()
	if ioByHandle[100] != winapi.IoPriorityVeryLow {
		t.Fatalf("ApplyEcoPriorityToExisting(Idle) should set IoPriorityVeryLow (0), got %d", ioByHandle[100])
	}
	mu.Unlock()

	// Zero-latency foreground restore must un-throttle PID 100 BEFORE snapshotter.Capture returns.
	snap := NewSnapshotter()
	captureSawRestored := false
	snap.queryForegroundPID = func() uint32 { return 100 }
	snap.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		captureSawRestored = !led.IsDyed(k1)
		raw, names := buildSynthSysProcBuf([]synthProcSpec{
			{pid: 100, sessionID: 1, createTime: 1, name: "editor.exe", privWS: 64 << 20},
		})
		runtime.KeepAlive(names)
		return raw, nil
	}
	reap := NewReaper(snap, led)
	gov := NewGovernor(snap, led, reap, nil, config.Default(), nil)
	gov.handleForegroundFocusEvent(100)

	if !captureSawRestored {
		t.Fatal("handleForegroundFocusEvent did not restore PID 100 BEFORE snapshotter.Capture")
	}
	mu.Lock()
	if ioByHandle[100] != winapi.IoPriorityNormal {
		t.Fatalf("foreground restore failed to restore IoPriorityNormal, got %d", ioByHandle[100])
	}
	mu.Unlock()

	if led.RestoreByPID(200) != 1 {
		t.Fatal("RestoreByPID(200) did not restore dyed entry")
	}
	mu.Lock()
	if ioByHandle[200] != winapi.IoPriorityVeryLow {
		t.Fatalf("RestoreByPID(200) failed to preserve original IoPriorityVeryLow (0), got %d", ioByHandle[200])
	}
	mu.Unlock()
}

func TestProBalanceDynamicRestraintAndAutoRelease(t *testing.T) {
	snap := NewSnapshotter()
	led := NewLedger()
	led.procOps = &procPolicyOps{
		openVerified:  func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:   func(h uintptr) {},
		getMemPrio:    func(h uintptr) (uint32, error) { return winapi.MemoryPriorityNormal, nil },
		setMemPrio:    func(h uintptr, prio uint32) error { return nil },
		getPrioClass:  func(h uintptr) uint32 { return winapi.NormalPriorityClass },
		setPrioClass:  func(h uintptr, prio uint32) error { return nil },
		getIoPrio:     func(h uintptr) (uint32, error) { return winapi.IoPriorityNormal, nil },
		setIoPrio:     func(h uintptr, ioPrio uint32) error { return nil },
		getPowerThrot: func(h uintptr) (winapi.ProcessPowerThrottlingState, error) { return winapi.ProcessPowerThrottlingState{}, nil },
		setPowerThrot: func(h uintptr, ctrl, state uint32) error { return nil },
	}

	cfg := config.Default()
	cfg.ACBackgroundEco = false // ProBalance must STILL restrain spikes on AC even when static AC eco is off!
	cfg.EnableProBalance = true
	reap := NewReaper(snap, led)
	gov := NewGovernor(snap, led, reap, nil, cfg, nil)
	gov.mu.Lock()
	gov.powerState.OnBattery = false
	gov.powerState.BatterySaverOn = false
	gov.mu.Unlock()

	kFg := ProcKey{PID: 7001, CreateTime: 10}
	kHog := ProcKey{PID: 7002, CreateTime: 10}
	kIdle := ProcKey{PID: 7003, CreateTime: 10}

	t0 := time.Now()
	busySnap := &SystemSnapshot{
		HasCPUSample:  true,
		ForegroundPID: 7001,
		AliveKeys:     map[ProcKey]struct{}{kFg: {}, kHog: {}, kIdle: {}},
		Procs: map[uint32]*ProcEntry{
			7001: {Key: kFg, Name: "game.exe", CPUPercent: 45, ExemptReason: ExemptForegroundTree},
			7002: {Key: kHog, Name: "indexer.exe", CPUPercent: 22, ExemptReason: ExemptNone},
			7003: {Key: kIdle, Name: "notepad.exe", CPUPercent: 1, ExemptReason: ExemptNone},
		},
	}

	gov.runProBalanceTick(busySnap, t0)
	if !led.IsDyed(kHog) {
		t.Fatal("ProBalance should immediately restrain background CPU hog (22% at 68% total CPU)")
	}
	if led.IsDyed(kFg) || led.IsDyed(kIdle) {
		t.Fatalf("ProBalance must not dye foreground (fg=%v) or idle (idle=%v) processes", led.IsDyed(kFg), led.IsDyed(kIdle))
	}

	// CPU settles below 6%: first tick marks quietSince, 7s later automatically restores since ACBackgroundEco=false.
	calmSnap := &SystemSnapshot{
		HasCPUSample:  true,
		ForegroundPID: 7001,
		AliveKeys:     map[ProcKey]struct{}{kFg: {}, kHog: {}, kIdle: {}},
		Procs: map[uint32]*ProcEntry{
			7001: {Key: kFg, Name: "game.exe", CPUPercent: 20, ExemptReason: ExemptForegroundTree},
			7002: {Key: kHog, Name: "indexer.exe", CPUPercent: 2, ExemptReason: ExemptNone},
			7003: {Key: kIdle, Name: "notepad.exe", CPUPercent: 1, ExemptReason: ExemptNone},
		},
	}
	gov.runProBalanceTick(calmSnap, t0.Add(2*time.Second))
	if !led.IsDyed(kHog) {
		t.Fatal("ProBalance released too early before quiet hysteresis window elapsed")
	}
	gov.runProBalanceTick(calmSnap, t0.Add(9*time.Second))
	if led.IsDyed(kHog) {
		t.Fatal("ProBalance failed to auto-release background hog after CPU settled")
	}
}

func TestExtGuardSmartTrimAvoidsZeroWipeAndGameTimerBoostRollback(t *testing.T) {
	// 1. ExtGuard working_set drift uses targeted 90% hard-cap dip instead of 0 MB emptyWS wipeout.
	ext := NewExtGuard(map[string]int{"browser.exe": 512})
	var hardCaps []uintptr
	emptyCalls := 0
	ext.capOps = &capWinAPIOps{
		openQuota:      func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:    func(h uintptr) {},
		getWSQuota:     func(h uintptr) (uintptr, uintptr, uint32, error) { return 200 * 1024, 1400 * 1024, 0, nil },
		hardCapWS:      func(h uintptr, maxBytes uintptr) error { hardCaps = append(hardCaps, maxBytes); return nil },
		restoreWSQuota: func(h uintptr, origMin, origMax uintptr, origFlags uint32) error { return nil },
		emptyWS:        func(h uintptr) error { emptyCalls++; return nil },
		createJob:      func() (uintptr, error) { return 1, nil },
		setJobMemLimit: func(hJob uintptr, maxBytes uintptr) error { return nil },
		assignPIDToJob: func(hJob uintptr, pid uint32, ct int64) error { return nil },
	}
	k := ProcKey{PID: 8001, CreateTime: 50}
	snap := &SystemSnapshot{
		AliveKeys: map[ProcKey]struct{}{k: {}},
		Procs: map[uint32]*ProcEntry{
			8001: {Key: k, Name: "browser.exe", LowerName: "browser.exe", PrivateWSBytes: 700 << 20},
		},
	}
	res := ext.EnforcePersistentCaps(snap)
	if res.Trimmed != 1 || emptyCalls != 0 {
		t.Fatalf("working_set smart trim should trim via 90%% hardCapWS dip without emptyWS: trimmed=%d emptyCalls=%d hardCaps=%v",
			res.Trimmed, emptyCalls, hardCaps)
	}
	if len(hardCaps) < 3 || hardCaps[1] >= hardCaps[2] {
		t.Fatalf("expected [cap, 90%% dip, re-arm cap] hardCapWS sequence, got %v", hardCaps)
	}

	// 2. Game Timer Boost activates strictly on AC fullscreen and rolls back on exit/DC/Stop.
	snap2 := NewSnapshotter()
	led2 := NewLedger()
	reap2 := NewReaper(snap2, led2)
	cfg := config.Default()
	cfg.EnableGameTimerBoost = true
	gov := NewGovernor(snap2, led2, reap2, nil, cfg, nil)

	isFull := true
	var setCalls []bool
	gov.timerOps = &timerBoostOps{
		isFullscreen: func() bool { return isFull },
		setTimerRes: func(desired100ns uint32, set bool) (uint32, error) {
			setCalls = append(setCalls, set)
			return desired100ns, nil
		},
	}

	gov.reconcileGameTimerBoost(false, false, false, true)
	if len(setCalls) != 1 || !setCalls[0] {
		t.Fatalf("expected timer boost enabled on AC fullscreen, calls=%v", setCalls)
	}
	// Switching to battery releases immediately.
	gov.reconcileGameTimerBoost(true, false, false, true)
	if len(setCalls) != 2 || setCalls[1] {
		t.Fatalf("expected timer boost released on battery, calls=%v", setCalls)
	}
	// Re-enable on AC fullscreen, then verify Governor.Stop() guarantees release.
	gov.reconcileGameTimerBoost(false, false, false, true)
	gov.Stop()
	if len(setCalls) != 4 || setCalls[3] {
		t.Fatalf("expected Governor.Stop() to release active timer boost, calls=%v", setCalls)
	}
}

func TestTwoStagePostCleanRunIDOrderingCoalescingAndModifiedListFlag(t *testing.T) {
	snap := NewSnapshotter()
	snap.queryForegroundPID = func() uint32 { return 0 }
	snap.queryAudioPIDs = func(staleAfter, maxAge time.Duration) map[uint32]struct{} { return nil }
	snap.querySystemProcessBuf = func(buf []byte) ([]byte, error) {
		raw, names := buildSynthSysProcBuf([]synthProcSpec{
			{pid: 9101, sessionID: 1, createTime: 100, name: "app.exe", privWS: 80 << 20},
		})
		runtime.KeepAlive(names)
		return raw, nil
	}
	led := NewLedger()
	reap := NewReaper(snap, led)
	cfg := config.Default()
	gov := NewGovernor(snap, led, reap, nil, cfg, nil)

	// 1. Out-of-order Stage 2 completion BEFORE recordReport(rep) must stash by RunID and merge cleanly;
	//    stale Stage 2 from RunID=1 arriving after RunID=2 must NOT overwrite RunID=2.
	gov.handleAsyncPostCleanDone(PostCleanUpdate{
		RunID:           10,
		ModifiedFlushed: true,
		CombinedMB:      48,
		MemLoadAfter:    58,
		UsedAfterMB:     6000,
		FreedUsedMB:     500,
	})
	rep10 := &ReapReport{
		RunID:                 10,
		Trigger:               TriggerManual,
		AsyncPostCleanPending: true,
		MemLoadBefore:         70,
		MemLoadAfter:          66,
		UsedBeforeMB:          6500,
		UsedAfterMB:           6300,
		FreedUsedMB:           200,
	}
	gov.recordReport(rep10)
	got10 := gov.LastReapReport()
	if got10 == nil || got10.RunID != 10 || got10.MemLoadAfter != 58 || got10.CombinedMB != 48 || !got10.ModifiedFlushed || got10.AsyncPostCleanPending {
		t.Fatalf("stashed Stage 2 did not merge into recordReport(RunID=10): %+v", got10)
	}
	_, sessFreed := gov.SessionStats()
	if sessFreed != 500 {
		t.Fatalf("sessionFreedMB after merged Stage 2 = %.1f, want 500", sessFreed)
	}

	rep11 := &ReapReport{
		RunID:         11,
		Trigger:       TriggerManual,
		MemLoadBefore: 60,
		MemLoadAfter:  56,
		UsedBeforeMB:  6000,
		UsedAfterMB:   5800,
		FreedUsedMB:   200,
	}
	gov.recordReport(rep11)
	// Stale Stage 2 from RunID=10 arrives late -> must be ignored so RunID=11 is untouched.
	gov.handleAsyncPostCleanDone(PostCleanUpdate{
		RunID:        10,
		MemLoadAfter: 99,
		UsedAfterMB:  9999,
		FreedUsedMB:  999,
	})
	got11 := gov.LastReapReport()
	if got11 == nil || got11.RunID != 11 || got11.MemLoadAfter != 56 {
		t.Fatalf("stale Stage 2 corrupted newer RunID=11 report: %+v", got11)
	}

	// 2. ModifiedList == false MUST be respected on TriggerManual (no surprise MemoryFlushModifiedList).
	var mu sync.Mutex
	var memCmds []uint32
	var activeCombine atomic.Int32
	var maxConcurrentCombine atomic.Int32
	var combineCount atomic.Int32
	gate := make(chan struct{})
	gateEntered := make(chan struct{}, 1)

	reap.winOps = &reaperWinAPIOps{
		openVerified:     func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:      func(h uintptr) {},
		emptyWS:          func(h uintptr) error { return nil },
		softTrimWS:       func(h uintptr, targetMaxBytes uintptr) error { return nil },
		getForegroundPID: func() uint32 { return 0 },
		queryGlobalMem: func() (winapi.MemoryStatusEx, error) {
			return winapi.MemoryStatusEx{MemoryLoad: 65, TotalPhys: 16 << 30, AvailPhys: 5600 << 20}, nil
		},
		queryMemList: func() (winapi.SystemMemoryListInformation, error) {
			return winapi.SystemMemoryListInformation{FreePageCount: 100000}, nil
		},
		execMemList: func(cmd uint32) error {
			mu.Lock()
			memCmds = append(memCmds, cmd)
			mu.Unlock()
			return nil
		},
		trimSysFileCache:  func() error { return nil },
		flushModFileCache: func() (int, error) { return 0, nil },
		flushRegCache:     func() error { return nil },
		combinePages: func() (uintptr, error) {
			cur := activeCombine.Add(1)
			for {
				prev := maxConcurrentCombine.Load()
				if cur <= prev || maxConcurrentCombine.CompareAndSwap(prev, cur) {
					break
				}
			}
			n := combineCount.Add(1)
			if n == 1 {
				select {
				case gateEntered <- struct{}{}:
				default:
				}
				<-gate
			}
			activeCombine.Add(-1)
			return 4096, nil
		},
	}

	noModAreas := config.DefaultCleanAreas()
	noModAreas.ModifiedList = false
	reap.SetCleanAreas(noModAreas)

	r1, err := reap.Reap(TriggerManual, false)
	if err != nil || r1 == nil || !r1.AsyncPostCleanPending {
		t.Fatalf("first manual reap failed: rep=%+v err=%v", r1, err)
	}
	<-gateEntered

	// Back-to-back manual reap while Stage 2 #1 is blocked in combinePages -> must coalesce, NOT drop!
	r2, err := reap.Reap(TriggerManual, false)
	if err != nil || r2 == nil || !r2.AsyncPostCleanPending {
		t.Fatalf("second manual reap failed: rep=%+v err=%v", r2, err)
	}
	close(gate)
	reap.WaitAsyncPostClean(3 * time.Second)

	if combineCount.Load() != 2 {
		t.Fatalf("coalesced back-to-back Stage 2 combinePages count = %d, want 2", combineCount.Load())
	}
	if maxConcurrentCombine.Load() > 1 {
		t.Fatalf("combinePages overlapped concurrently: max=%d", maxConcurrentCombine.Load())
	}
	mu.Lock()
	for _, cmd := range memCmds {
		if cmd == winapi.MemoryFlushModifiedList {
			t.Fatalf("TriggerManual flushed ModifiedList despite areas.ModifiedList=false: cmds=%v", memCmds)
		}
	}
	mu.Unlock()

	// 3. Deep Clean while Stage 2 is running must serialize and never overlap combinePages.
	gate2 := make(chan struct{})
	gate2Entered := make(chan struct{}, 1)
	combineCount.Store(0)
	maxConcurrentCombine.Store(0)
	reap.winOps.combinePages = func() (uintptr, error) {
		cur := activeCombine.Add(1)
		for {
			prev := maxConcurrentCombine.Load()
			if cur <= prev || maxConcurrentCombine.CompareAndSwap(prev, cur) {
				break
			}
		}
		n := combineCount.Add(1)
		if n == 1 {
			select {
			case gate2Entered <- struct{}{}:
			default:
			}
			<-gate2
		}
		activeCombine.Add(-1)
		return 4096, nil
	}
	if _, err := reap.Reap(TriggerManual, false); err != nil {
		t.Fatalf("manual reap before deep clean failed: %v", err)
	}
	<-gate2Entered
	deepDone := make(chan error, 1)
	go func() {
		_, err := reap.Reap(TriggerDeepClean, false)
		deepDone <- err
	}()
	time.Sleep(40 * time.Millisecond)
	close(gate2)
	if err := <-deepDone; err != nil {
		t.Fatalf("deep clean failed: %v", err)
	}
	if maxConcurrentCombine.Load() > 1 {
		t.Fatalf("DeepClean overlapped with Stage 2 combinePages: max=%d", maxConcurrentCombine.Load())
	}
}

func TestMaintenanceDelayDecoupledFromTrayRefreshSeconds(t *testing.T) {
	now := time.Now()
	pol := config.Default()
	pol.TrayRefreshSeconds = 30
	pol.EnableProBalance = true
	pol.EnableISLCGuard = false
	pol.EnableGameTimerBoost = false
	pol.HouseKeepingIntervalSec = 60

	// Even with TrayRefreshSeconds=30s, ProBalance (2s) must wake every 2s.
	d := computeNextMaintenanceDelay(now, false, false, false, false, false, pol, now, now, now, now, now, now, now)
	if d != proBalanceInterval {
		t.Fatalf("with ProBalance enabled & TrayRefreshSeconds=30, delay=%v, want %v", d, proBalanceInterval)
	}

	// With ProBalance off and ISLC on, ISLC (2s) must wake every 2s.
	pol.EnableProBalance = false
	pol.EnableISLCGuard = true
	d = computeNextMaintenanceDelay(now, false, false, false, false, false, pol, now, now, now, now, now, now, now)
	if d != islcFastCheckInterval {
		t.Fatalf("with ISLC enabled & TrayRefreshSeconds=30, delay=%v, want %v", d, islcFastCheckInterval)
	}

	// With all fast guards off and TrayRefreshSeconds=10s (AC slow=10s), sleep full 10s for low power.
	pol.EnableISLCGuard = false
	pol.TrayRefreshSeconds = 10
	d = computeNextMaintenanceDelay(now, false, false, false, false, false, pol, now, now, now, now, now, now, now)
	if d != 10*time.Second {
		t.Fatalf("with fast guards off & TrayRefreshSeconds=10, delay=%v, want 10s", d)
	}

	// Display off always freezes to 15s regardless of fast guards.
	pol.EnableProBalance = true
	d = computeNextMaintenanceDelay(now, true, false, false, true, false, pol, now, now, now, now, now, now, now)
	if d != 15*time.Second {
		t.Fatalf("with display off, delay=%v, want 15s", d)
	}
}

func TestProBalanceScalingCeilingBusyReleaseAndGraceRestore(t *testing.T) {
	snap := NewSnapshotter()
	led := NewLedger()
	led.procOps = &procPolicyOps{
		openVerified:  func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:   func(h uintptr) {},
		getMemPrio:    func(h uintptr) (uint32, error) { return winapi.MemoryPriorityNormal, nil },
		setMemPrio:    func(h uintptr, prio uint32) error { return nil },
		getPrioClass:  func(h uintptr) uint32 { return winapi.NormalPriorityClass },
		setPrioClass:  func(h uintptr, prio uint32) error { return nil },
		getIoPrio:     func(h uintptr) (uint32, error) { return winapi.IoPriorityNormal, nil },
		setIoPrio:     func(h uintptr, ioPrio uint32) error { return nil },
		getPowerThrot: func(h uintptr) (winapi.ProcessPowerThrottlingState, error) { return winapi.ProcessPowerThrottlingState{}, nil },
		setPowerThrot: func(h uintptr, ctrl, state uint32) error { return nil },
	}
	reap := NewReaper(snap, led)

	// 1. Respect EcoCPUCeilingPct > 0 (e.g. "后台保护" = 5% protects a 30% background compiler).
	cfg := config.Default()
	cfg.ACBackgroundEco = true
	cfg.ACGraceSeconds = 60
	cfg.EnableProBalance = true
	cfg.EcoCPUCeilingPct = 5
	gov := NewGovernor(snap, led, reap, nil, cfg, nil)
	gov.mu.Lock()
	gov.powerState.OnBattery = false
	gov.powerState.BatterySaverOn = false
	gov.mu.Unlock()

	kFg := ProcKey{PID: 9201, CreateTime: 10}
	kBuild := ProcKey{PID: 9202, CreateTime: 10}
	t0 := time.Now()
	buildSnap := &SystemSnapshot{
		HasCPUSample:  true,
		NumCPU:        16,
		ForegroundPID: 9201,
		AliveKeys:     map[ProcKey]struct{}{kFg: {}, kBuild: {}},
		Procs: map[uint32]*ProcEntry{
			9201: {Key: kFg, Name: "editor.exe", CPUPercent: 35, ExemptReason: ExemptForegroundTree},
			9202: {Key: kBuild, Name: "clang.exe", CPUPercent: 30, ExemptReason: ExemptNone},
		},
	}
	gov.runProBalanceTick(buildSnap, t0)
	if led.IsDyed(kBuild) {
		t.Fatal("ProBalance must respect EcoCPUCeilingPct=5 and spare 30% background build")
	}

	// 2. Multi-core scaling: on 32T CPU with EcoCPUCeilingPct=0, a 10% hog (~3.2 threads) at 65% total CPU IS caught.
	gov.mu.Lock()
	gov.policy.EcoCPUCeilingPct = 0
	gov.mu.Unlock()
	snap32 := &SystemSnapshot{
		HasCPUSample:  true,
		NumCPU:        32,
		ForegroundPID: 9201,
		AliveKeys:     map[ProcKey]struct{}{kFg: {}, kBuild: {}},
		Procs: map[uint32]*ProcEntry{
			9201: {Key: kFg, Name: "game.exe", CPUPercent: 55, ExemptReason: ExemptForegroundTree},
			9202: {Key: kBuild, Name: "updater.exe", CPUPercent: 10, ExemptReason: ExemptNone},
		},
	}
	gov.runProBalanceTick(snap32, t0)
	if !led.IsDyed(kBuild) {
		t.Fatal("ProBalance on 32-thread CPU should catch 10% (~3.2-thread) background hog at 65% total CPU")
	}

	// 3. Busy-idle release + grace-aware restore under ACBackgroundEco=true (60s grace):
	//    Even while game keeps totalCPU=62%, when updater drops to 0.1% for 12s and grace (60s) hasn't elapsed,
	//    ProBalance must RESTORE it instead of abandoning it permanently in EcoQoS.
	idleWhileGaming := &SystemSnapshot{
		HasCPUSample:  true,
		NumCPU:        32,
		ForegroundPID: 9201,
		AliveKeys:     map[ProcKey]struct{}{kFg: {}, kBuild: {}},
		Procs: map[uint32]*ProcEntry{
			9201: {Key: kFg, Name: "game.exe", CPUPercent: 62, ExemptReason: ExemptForegroundTree},
			9202: {Key: kBuild, Name: "updater.exe", CPUPercent: 0.1, ExemptReason: ExemptNone},
		},
	}
	gov.runProBalanceTick(idleWhileGaming, t0.Add(2*time.Second))
	if !led.IsDyed(kBuild) {
		t.Fatal("ProBalance released busy-idle process before 12s hysteresis window")
	}
	gov.runProBalanceTick(idleWhileGaming, t0.Add(15*time.Second))
	if led.IsDyed(kBuild) {
		t.Fatal("ProBalance failed to restore quiet process under ACBackgroundEco=true before ACGraceSeconds elapsed")
	}

	// 4. On 4-thread CPU, a solo 25% process on an otherwise idle machine (totalCPU=25%) must NOT false-trigger.
	kSolo := ProcKey{PID: 9203, CreateTime: 10}
	snap4Idle := &SystemSnapshot{
		HasCPUSample:  true,
		NumCPU:        4,
		ForegroundPID: 9201,
		AliveKeys:     map[ProcKey]struct{}{kFg: {}, kSolo: {}},
		Procs: map[uint32]*ProcEntry{
			9201: {Key: kFg, Name: "editor.exe", CPUPercent: 1, ExemptReason: ExemptForegroundTree},
			9203: {Key: kSolo, Name: "sync.exe", CPUPercent: 25, ExemptReason: ExemptNone},
		},
	}
	gov.runProBalanceTick(snap4Idle, t0.Add(20*time.Second))
	if led.IsDyed(kSolo) {
		t.Fatal("ProBalance on 4T CPU falsely restrained 1-core (25%) background process while system was 74% idle")
	}

	// 5. Disabling ProBalance via ApplyPolicy restores ProBalance-dyed process even when ACBackgroundEco=true.
	gov.runProBalanceTick(snap32, t0.Add(25*time.Second))
	if !led.IsDyed(kBuild) {
		t.Fatal("expected kBuild restrained before disable test")
	}
	offCfg := cfg
	offCfg.EcoCPUCeilingPct = 0
	offCfg.ACBackgroundEco = true
	offCfg.EnableProBalance = false
	gov.ApplyPolicy(offCfg)
	if led.IsDyed(kBuild) {
		t.Fatal("disabling EnableProBalance failed to restore ProBalance-restrained process under ACBackgroundEco=true")
	}
}

func TestExtGuardDirectCapQueriesLiveWSAndCustomWhitelistExemptsWildcardCaps(t *testing.T) {
	// 1. ApplyProcessMemoryCap queries live WS via queryWSBytes and triggers 90% hard-cap dip when over budget.
	ext := NewExtGuard(nil)
	var hardCaps []uintptr
	ext.capOps = &capWinAPIOps{
		openQuota:      func(pid uint32, ct int64) (uintptr, error) { return uintptr(pid), nil },
		closeHandle:    func(h uintptr) {},
		getWSQuota:     func(h uintptr) (uintptr, uintptr, uint32, error) { return 200 * 1024, 1400 * 1024, 0, nil },
		queryWSBytes:   func(h uintptr) (uintptr, error) { return 400 << 20, nil }, // 400 MB live WS > 256 MB cap
		hardCapWS:      func(h uintptr, maxBytes uintptr) error { hardCaps = append(hardCaps, maxBytes); return nil },
		restoreWSQuota: func(h uintptr, origMin, origMax uintptr, origFlags uint32) error { return nil },
		emptyWS:        func(h uintptr) error { return nil },
		createJob:      func() (uintptr, error) { return 1, nil },
		setJobMemLimit: func(hJob uintptr, maxBytes uintptr) error { return nil },
		assignPIDToJob: func(hJob uintptr, pid uint32, ct int64) error { return nil },
	}
	kDirect := ProcKey{PID: 9301, CreateTime: 10}
	if err := ext.ApplyProcessMemoryCap(kDirect, "heavy.exe", 256); err != nil {
		t.Fatalf("ApplyProcessMemoryCap failed: %v", err)
	}
	if len(hardCaps) < 3 || hardCaps[1] >= hardCaps[2] {
		t.Fatalf("ApplyProcessMemoryCap did not trigger 90%% over-budget dip using live WS: hardCaps=%v", hardCaps)
	}

	// 2. EnforcePersistentCaps exempts ExemptCustomWhitelist from wildcard caps, while keeping explicit exact caps.
	ext2 := NewExtGuard(map[string]int{
		"*electron*.exe": 512,
		"chrome.exe":     1024,
	})
	ext2.capOps = ext.capOps
	kWLWild := ProcKey{PID: 9302, CreateTime: 10}
	kWLExact := ProcKey{PID: 9303, CreateTime: 10}
	kNormalWild := ProcKey{PID: 9304, CreateTime: 10}
	snap := &SystemSnapshot{
		AliveKeys: map[ProcKey]struct{}{kWLWild: {}, kWLExact: {}, kNormalWild: {}},
		Procs: map[uint32]*ProcEntry{
			9302: {Key: kWLWild, Name: "my-electron.exe", LowerName: "my-electron.exe", PrivateWSBytes: 200 << 20, ExemptReason: ExemptCustomWhitelist},
			9303: {Key: kWLExact, Name: "chrome.exe", LowerName: "chrome.exe", PrivateWSBytes: 200 << 20, ExemptReason: ExemptCustomWhitelist},
			9304: {Key: kNormalWild, Name: "other-electron.exe", LowerName: "other-electron.exe", PrivateWSBytes: 200 << 20, ExemptReason: ExemptNone},
		},
	}
	ext2.EnforcePersistentCaps(snap)
	if ext2.ActiveCapMB(kWLWild) != 0 {
		t.Fatalf("custom-whitelisted process must be exempt from wildcard cap, got %d MB", ext2.ActiveCapMB(kWLWild))
	}
	if ext2.ActiveCapMB(kWLExact) != 1024 {
		t.Fatalf("explicit exact cap on custom-whitelisted chrome.exe should still apply, got %d MB", ext2.ActiveCapMB(kWLExact))
	}
	if ext2.ActiveCapMB(kNormalWild) != 512 {
		t.Fatalf("non-whitelisted wildcard match should be capped at 512 MB, got %d MB", ext2.ActiveCapMB(kNormalWild))
	}
}
