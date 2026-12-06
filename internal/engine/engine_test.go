//go:build windows && amd64

package engine

import (
	"encoding/binary"
	"testing"
	"time"
	"unicode/utf16"
	"veilmem/internal/config"
)

func TestComputeEarliestDuePreventsStarvation(t *testing.T) {
	now := time.Now()
	grace := 60 * time.Second

	if _, ok := computeEarliestDue(nil, now, grace); ok {
		t.Fatal("expected false for empty queue")
	}

	queue := map[uint32]time.Time{
		100: now.Add(-50 * time.Second), // 10s left
		200: now.Add(-5 * time.Second),  // 55s left (freshly unfocused)
	}
	rem, ok := computeEarliestDue(queue, now, grace)
	if !ok {
		t.Fatal("expected pending entry")
	}
	if rem < 9*time.Second || rem > 11*time.Second {
		t.Fatalf("earliest due = %v, want ~10s (must not reset to 60s)", rem)
	}

	// Already overdue item clamps to 50ms floor
	queue[300] = now.Add(-120 * time.Second)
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
	gov.unfocusedSince[999999] = time.Now().Add(-5 * time.Minute)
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
