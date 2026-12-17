//go:build windows && amd64

package config

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestConfigNormalizeAndSaveRoundtrip(t *testing.T) {
	cfg := Config{
		EcoPriorityClass:        "invalid",
		EcoCPUCeilingPct:        80,  // clamped to 50
		HouseKeepingIntervalSec: 3,   // clamped to 10
		ACGraceSeconds:          1,   // below min -> 60
		DCGraceSeconds:          90,  // clamped to AC (60)
		DCLowBatGraceSeconds:    99,  // clamped to DC (60)
		DCConservativeAvailPct:  2,   // out of range -> 18
		WSLThresholdMB:          100, // out of range -> 1536
		AutoCleanIntervalMin:    2000, // clamped to 1440
		TrayLeftClickAction:     "bogus",
		TrayMiddleClickAction:   TrayActionDeepClean,
		TrayRefreshSeconds:      99, // clamped to 30
		TrayWarnPct:             88,
		TrayDangerPct:           85, // bumped to Warn+5 = 93
		GlobalHotkey:            "   ",
		CustomExclusions:        []string{" OBS64.exe ", "obs64.exe", "", "Blender.exe"},
		BlacklistRules:          []ProcessRule{{Pattern: " Updater*.exe ", Enabled: true, Note: "后台更新"}, {Pattern: "updater*.exe", Enabled: false}},
		ProcessMemoryCapsMB: map[string]int{
			" Chrome.exe ": 2048,
			"bad.exe":      32, // below 64 MB -> dropped
			"":             512,
		},
		MemoryCapMode:               "bogus_mode",
		MemoryCapAggregateMultiProc: true,
	}

	tmp := filepath.Join(t.TempDir(), "sub", "config.json")
	if err := cfg.Save(tmp); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded := Load(tmp)
	if loaded.EcoPriorityClass != EcoPriorityBelowNormal {
		t.Fatalf("EcoPriorityClass = %q, want %q", loaded.EcoPriorityClass, EcoPriorityBelowNormal)
	}
	if loaded.EcoCPUCeilingPct != 50 {
		t.Fatalf("EcoCPUCeilingPct = %v, want 50", loaded.EcoCPUCeilingPct)
	}
	if loaded.HouseKeepingIntervalSec != 10 {
		t.Fatalf("HouseKeepingIntervalSec = %d, want 10", loaded.HouseKeepingIntervalSec)
	}
	if loaded.ACGraceSeconds != 60 {
		t.Fatalf("ACGraceSeconds = %v, want 60", loaded.ACGraceSeconds)
	}
	if loaded.DCGraceSeconds != 60 {
		t.Fatalf("DCGraceSeconds = %v, want 60", loaded.DCGraceSeconds)
	}
	if loaded.DCLowBatGraceSeconds != 60 {
		t.Fatalf("DCLowBatGraceSeconds = %v, want 60", loaded.DCLowBatGraceSeconds)
	}
	if loaded.DCConservativeAvailPct != 18 {
		t.Fatalf("DCConservativeAvailPct = %v, want 18", loaded.DCConservativeAvailPct)
	}
	if loaded.WSLThresholdMB != 1536 {
		t.Fatalf("WSLThresholdMB = %v, want 1536", loaded.WSLThresholdMB)
	}
	if loaded.GlobalHotkey != "" {
		t.Fatalf("GlobalHotkey = %q, want empty (disabled)", loaded.GlobalHotkey)
	}
	if Default().GlobalHotkey != "Ctrl+Alt+M" {
		t.Fatalf("Default().GlobalHotkey = %q, want Ctrl+Alt+M", Default().GlobalHotkey)
	}
	omittedHotkeyPath := filepath.Join(t.TempDir(), "omitted_hotkey.json")
	if err := os.WriteFile(omittedHotkeyPath, []byte(`{"ac_background_eco": false}`), 0644); err != nil {
		t.Fatalf("WriteFile omitted_hotkey.json failed: %v", err)
	}
	if omittedLoaded := Load(omittedHotkeyPath); omittedLoaded.GlobalHotkey != "Ctrl+Alt+M" {
		t.Fatalf("omitted global_hotkey loaded as %q, want default Ctrl+Alt+M", omittedLoaded.GlobalHotkey)
	}
	if loaded.AutoCleanIntervalMin != 1440 {
		t.Fatalf("AutoCleanIntervalMin = %d, want 1440", loaded.AutoCleanIntervalMin)
	}
	if loaded.TrayLeftClickAction != TrayActionFlyout {
		t.Fatalf("TrayLeftClickAction = %q, want %q", loaded.TrayLeftClickAction, TrayActionFlyout)
	}
	if loaded.TrayMiddleClickAction != TrayActionDeepClean {
		t.Fatalf("TrayMiddleClickAction = %q, want %q", loaded.TrayMiddleClickAction, TrayActionDeepClean)
	}
	if loaded.TrayRefreshSeconds != 30 {
		t.Fatalf("TrayRefreshSeconds = %d, want 30", loaded.TrayRefreshSeconds)
	}
	if loaded.TrayWarnPct != 88 || loaded.TrayDangerPct != 93 {
		t.Fatalf("Tray thresholds = (%d, %d), want (88, 93)", loaded.TrayWarnPct, loaded.TrayDangerPct)
	}
	if loaded.ACBackgroundEco {
		t.Fatal("expected ACBackgroundEco=false to persist across Save/Load")
	}
	if !Default().ACBackgroundEco {
		t.Fatal("expected Default().ACBackgroundEco == true")
	}
	wantExcl := []string{"obs64.exe", "blender.exe"}
	if !reflect.DeepEqual(loaded.CustomExclusions, wantExcl) {
		t.Fatalf("CustomExclusions = %v, want %v", loaded.CustomExclusions, wantExcl)
	}
	if len(loaded.WhitelistRules) != 2 || !loaded.WhitelistRules[0].Enabled {
		t.Fatalf("migrated WhitelistRules = %+v, want 2 enabled entries", loaded.WhitelistRules)
	}
	if len(loaded.BlacklistRules) != 1 || loaded.BlacklistRules[0].Pattern != "updater*.exe" || loaded.BlacklistRules[0].Note != "后台更新" {
		t.Fatalf("BlacklistRules = %+v", loaded.BlacklistRules)
	}
	wantCaps := map[string]int{"chrome.exe": 2048}
	if !reflect.DeepEqual(loaded.ProcessMemoryCapsMB, wantCaps) {
		t.Fatalf("ProcessMemoryCapsMB = %v, want %v", loaded.ProcessMemoryCapsMB, wantCaps)
	}
	if loaded.MemoryCapMode != MemoryCapModeWorkingSet {
		t.Fatalf("MemoryCapMode = %q, want %q", loaded.MemoryCapMode, MemoryCapModeWorkingSet)
	}
	if !loaded.MemoryCapAggregateMultiProc {
		t.Fatal("expected MemoryCapAggregateMultiProc == true to persist")
	}
}

func TestConfigExclusionsCSVAndRuleMutation(t *testing.T) {
	cfg := Default()
	cfg.SetExclusionsCSV("  Foo.exe, bar.exe, FOO.EXE, , ")
	if got := cfg.ExclusionsCSV(); got != "foo.exe, bar.exe" {
		t.Fatalf("ExclusionsCSV = %q, want %q", got, "foo.exe, bar.exe")
	}

	// Moving foo.exe to Blacklist must remove it from Whitelist automatically.
	cfg.AddBlacklistRule("foo.exe", "强制省电")
	if got := cfg.ExclusionsCSV(); got != "bar.exe" {
		t.Fatalf("after AddBlacklistRule, whitelist = %q, want bar.exe", got)
	}
	if bl := cfg.EnabledBlacklistPatterns(); !reflect.DeepEqual(bl, []string{"foo.exe"}) {
		t.Fatalf("blacklist = %v, want [foo.exe]", bl)
	}

	// Removing last whitelist entry must stay empty (never resurrected from CustomExclusions).
	cfg.RemoveWhitelistRule("bar.exe")
	if len(cfg.WhitelistRules) != 0 || len(cfg.CustomExclusions) != 0 {
		t.Fatalf("expected empty whitelist after removing last rule, got rules=%v excl=%v", cfg.WhitelistRules, cfg.CustomExclusions)
	}
}

func TestMatchProcessPatternWildcards(t *testing.T) {
	cases := []struct {
		pat  string
		name string
		want bool
	}{
		{"obs64.exe", "OBS64.EXE", true},
		{"obs64.exe", "obs32.exe", false},
		{"powertoys.*.exe", "PowerToys.FancyZones.exe", true},
		{"powertoys.*.exe", "powertoys.exe", false},
		{"powertoys*.exe", "powertoys.exe", true},
		{"*updater*", "GoogleUpdaterService.exe", true},
		{"app?.exe", "app1.exe", true},
		{"app?.exe", "app12.exe", false},
		{"*", "anything.exe", true},
		{"", "chrome.exe", false},
	}
	for _, tc := range cases {
		if got := MatchProcessPattern(tc.pat, tc.name); got != tc.want {
			t.Errorf("MatchProcessPattern(%q, %q) = %v, want %v", tc.pat, tc.name, got, tc.want)
		}
	}

	parsed := ParseRuleLines("# comment\nChrome.exe // browser\nedge.exe, powertoys.*.exe; \nchrome.exe")
	want := []string{"chrome.exe", "edge.exe", "powertoys.*.exe"}
	if !reflect.DeepEqual(parsed, want) {
		t.Fatalf("ParseRuleLines = %v, want %v", parsed, want)
	}
}

func resetDataDirCacheForTest(t *testing.T, fn func() string) {
	t.Helper()
	orig := resolveDataDir
	dataDirOnce = sync.Once{}
	dataDirCached = ""
	if fn != nil {
		resolveDataDir = fn
	}
	t.Cleanup(func() {
		resolveDataDir = orig
		dataDirOnce = sync.Once{}
		dataDirCached = ""
	})
}

func TestDataDirCachedWithSyncOnce(t *testing.T) {
	calls := 0
	resetDataDirCacheForTest(t, func() string {
		calls++
		return `C:\Temp\SoideTestCache`
	})

	const workers = 16
	var wg sync.WaitGroup
	results := make([]string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = DataDir()
		}(i)
	}
	wg.Wait()

	if calls != 1 {
		t.Fatalf("resolveDataDir called %d times, want exactly 1", calls)
	}
	for i, got := range results {
		if got != `C:\Temp\SoideTestCache` {
			t.Fatalf("worker %d got %q, want cached path", i, got)
		}
	}
}

func TestConfigLoadUTF8BOMAndCorruptBackup(t *testing.T) {
	dir := t.TempDir()

	// 1. Valid UTF-8 BOM config must load cleanly without backing up.
	bomPath := filepath.Join(dir, "bom.json")
	bomPayload := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"ac_background_eco": false, "whitelist_rules": [{"pattern": "obs64.exe", "enabled": true}]}`)...)
	if err := os.WriteFile(bomPath, bomPayload, 0644); err != nil {
		t.Fatalf("WriteFile BOM failed: %v", err)
	}
	loadedBOM := Load(bomPath)
	if loadedBOM.ACBackgroundEco {
		t.Fatal("expected ACBackgroundEco=false from UTF-8 BOM config")
	}
	if len(loadedBOM.WhitelistRules) != 1 || loadedBOM.WhitelistRules[0].Pattern != "obs64.exe" {
		t.Fatalf("expected obs64.exe rule from UTF-8 BOM config, got %+v", loadedBOM.WhitelistRules)
	}
	if _, err := os.Stat(bomPath + ".corrupt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("did not expect .corrupt backup for valid BOM config, stat err=%v", err)
	}

	// 2. Mid-file corrupt JSON must not leave hybrid Default() state and must back up cleanly.
	corruptPath := filepath.Join(dir, "corrupt.json")
	corruptJSON := []byte(`{"ac_background_eco": false, "auto_60hz_on_dc": true, "broken": `)
	if err := os.WriteFile(corruptPath, corruptJSON, 0644); err != nil {
		t.Fatalf("WriteFile corrupt failed: %v", err)
	}
	loadedCorrupt := Load(corruptPath)
	def := Default()
	if !loadedCorrupt.ACBackgroundEco || loadedCorrupt.Auto60HzOnDC != def.Auto60HzOnDC {
		t.Fatalf("expected clean Default() on corrupt JSON, got ACBackgroundEco=%v Auto60HzOnDC=%v",
			loadedCorrupt.ACBackgroundEco, loadedCorrupt.Auto60HzOnDC)
	}
	if backup, err := os.ReadFile(corruptPath + ".corrupt"); err != nil || !reflect.DeepEqual(backup, corruptJSON) {
		t.Fatalf("expected corrupt backup preserved, err=%v data=%q", err, string(backup))
	}

	// 3. Type error mid-object must not leave partially unmarshaled fields (clean Default() copy).
	typeErrPath := filepath.Join(dir, "typeerr.json")
	if err := os.WriteFile(typeErrPath, []byte(`{"ac_background_eco": false, "tray_warn_pct": "bad"}`), 0644); err != nil {
		t.Fatalf("WriteFile typeerr failed: %v", err)
	}
	loadedTypeErr := Load(typeErrPath)
	if !loadedTypeErr.ACBackgroundEco || loadedTypeErr.TrayWarnPct != def.TrayWarnPct {
		t.Fatalf("expected clean Default() on mid-file type error, got ACBackgroundEco=%v TrayWarnPct=%d",
			loadedTypeErr.ACBackgroundEco, loadedTypeErr.TrayWarnPct)
	}
	if _, err := os.Stat(typeErrPath + ".corrupt"); err != nil {
		t.Fatalf("expected .corrupt backup for typeerr JSON: %v", err)
	}

	// 4. Root non-object JSON ("null" / array) also treated as corrupt cleanly.
	nullPath := filepath.Join(dir, "null.json")
	if err := os.WriteFile(nullPath, []byte("null"), 0644); err != nil {
		t.Fatalf("WriteFile null failed: %v", err)
	}
	loadedNull := Load(nullPath)
	if !loadedNull.ACBackgroundEco {
		t.Fatal("expected clean Default() for null root JSON")
	}
	if _, err := os.Stat(nullPath + ".corrupt"); err != nil {
		t.Fatalf("expected .corrupt backup for null JSON: %v", err)
	}
}

func TestConfigLoadLegacyEnableMemoryCombineMigration(t *testing.T) {
	dir := t.TempDir()

	// Legacy config omits "clean_areas" and sets "enable_memory_combine": false.
	legacyPath := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(legacyPath, []byte(`{"enable_memory_combine": false}`), 0644); err != nil {
		t.Fatalf("WriteFile legacy failed: %v", err)
	}
	legacyCfg := Load(legacyPath)
	if legacyCfg.CleanAreas.CombinePages || legacyCfg.EnableMemoryCombine {
		t.Fatalf("expected legacy enable_memory_combine=false migrated to CleanAreas.CombinePages=false, got CleanAreas=%v EnableMemoryCombine=%v",
			legacyCfg.CleanAreas.CombinePages, legacyCfg.EnableMemoryCombine)
	}

	// Modern config with explicit "clean_areas" keeps CleanAreas.CombinePages authoritative.
	modernPath := filepath.Join(dir, "modern.json")
	if err := os.WriteFile(modernPath, []byte(`{"enable_memory_combine": true, "clean_areas": {"working_sets": true, "combine_pages": false}}`), 0644); err != nil {
		t.Fatalf("WriteFile modern failed: %v", err)
	}
	modernCfg := Load(modernPath)
	if modernCfg.CleanAreas.CombinePages || modernCfg.EnableMemoryCombine {
		t.Fatalf("expected CleanAreas.CombinePages=false authoritative, got CleanAreas=%v EnableMemoryCombine=%v",
			modernCfg.CleanAreas.CombinePages, modernCfg.EnableMemoryCombine)
	}
}

func TestConfigSaveAtomicRetryAndNoInPlaceTruncate(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	original := []byte(`{"ac_background_eco": false}`)
	if err := os.WriteFile(cfgPath, original, 0644); err != nil {
		t.Fatalf("WriteFile initial failed: %v", err)
	}

	origRename := renameConfigFile
	origSleep := saveRetrySleep
	t.Cleanup(func() {
		renameConfigFile = origRename
		saveRetrySleep = origSleep
	})
	saveRetrySleep = func(time.Duration) {}

	// 1. Transient Windows sharing errors recover on retry and clean up temp files.
	attempts := 0
	renameConfigFile = func(oldpath, newpath string) error {
		attempts++
		if attempts <= 2 {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: winErrSharingViolation}
		}
		return os.Rename(oldpath, newpath)
	}
	cfg := Default()
	cfg.ACBackgroundEco = true
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatalf("Save with transient sharing violation failed: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("rename attempts = %d, want 3", attempts)
	}
	if loaded := Load(cfgPath); !loaded.ACBackgroundEco {
		t.Fatal("expected updated config persisted after retry")
	}

	// 2. Permanent rename failure must preserve existing file (NEVER truncate in-place) and delete temp file.
	if err := os.WriteFile(cfgPath, original, 0644); err != nil {
		t.Fatalf("WriteFile restore failed: %v", err)
	}
	renameConfigFile = func(oldpath, newpath string) error {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.ERROR_ACCESS_DENIED}
	}
	if err := cfg.Save(cfgPath); err == nil {
		t.Fatal("expected Save error when rename permanently fails")
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile after failed Save failed: %v", err)
	}
	if !reflect.DeepEqual(after, original) {
		t.Fatalf("existing config.json was modified/truncated on failed Save: got %q want %q", string(after), string(original))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	for _, e := range entries {
		if e.Name() != "config.json" {
			t.Fatalf("unexpected leftover temp file %q after failed Save", e.Name())
		}
	}
}

func TestConfigNormalizeGraceUpperBoundsAndNaN(t *testing.T) {
	cfg := Default()
	cfg.ACGraceSeconds = 1e15
	cfg.DCGraceSeconds = 1e14
	cfg.DCLowBatGraceSeconds = 1e13
	cfg.Normalize()

	if cfg.ACGraceSeconds != maxGraceSeconds || cfg.DCGraceSeconds != maxGraceSeconds || cfg.DCLowBatGraceSeconds != maxGraceSeconds {
		t.Fatalf("expected grace seconds clamped to %v, got ac=%v dc=%v lowbat=%v",
			maxGraceSeconds, cfg.ACGraceSeconds, cfg.DCGraceSeconds, cfg.DCLowBatGraceSeconds)
	}

	// Verify NaN on every float64 field is sanitized cleanly.
	nanCfg := Default()
	nan := math.NaN()
	nanCfg.EcoCPUCeilingPct = nan
	nanCfg.ACGraceSeconds = nan
	nanCfg.DCGraceSeconds = nan
	nanCfg.DCLowBatGraceSeconds = nan
	nanCfg.DCConservativeAvailPct = nan
	nanCfg.WSLThresholdMB = nan
	nanCfg.ISLCStandbyMB = nan
	nanCfg.ISLCFreeBelowMB = nan
	nanCfg.Normalize()

	if nanCfg.EcoCPUCeilingPct != 0 ||
		nanCfg.ACGraceSeconds != 60 ||
		nanCfg.DCGraceSeconds != 8 ||
		nanCfg.DCLowBatGraceSeconds != 3 ||
		nanCfg.DCConservativeAvailPct != 18 ||
		nanCfg.WSLThresholdMB != 1536 ||
		nanCfg.ISLCStandbyMB != 4096 ||
		nanCfg.ISLCFreeBelowMB != 1024 {
		t.Fatalf("NaN float fields were not sanitized cleanly: %+v", nanCfg)
	}
}

func TestConfigDeterministicCapsAndAddWhitelistPreservesLegacy(t *testing.T) {
	// Colliding keys in ProcessMemoryCapsMB must normalize deterministically across repeated calls.
	for i := 0; i < 30; i++ {
		cfg := Default()
		cfg.ProcessMemoryCapsMB = map[string]int{
			"Chrome.exe":   1024,
			"chrome.exe":   2048,
			" chrome.exe ": 4096,
		}
		cfg.Normalize()
		if got := cfg.ProcessMemoryCapsMB["chrome.exe"]; got != 2048 {
			t.Fatalf("iteration %d: non-deterministic normalized cap=%d, want 2048 (lexicographically last key \"chrome.exe\")", i, got)
		}
	}

	// AddWhitelistRule on unnormalized Config with CustomExclusions must not drop legacy entries.
	legacy := Config{
		CustomExclusions: []string{"obs64.exe", "blender.exe"},
	}
	if !legacy.AddWhitelistRule("ffmpeg.exe", "CLI") {
		t.Fatal("AddWhitelistRule returned false")
	}
	want := []string{"obs64.exe", "blender.exe", "ffmpeg.exe"}
	if got := legacy.EnabledWhitelistPatterns(); !reflect.DeepEqual(got, want) {
		t.Fatalf("EnabledWhitelistPatterns = %v, want %v", got, want)
	}
}

func TestConfigSmoothnessAndVibrancyDefaultsNormalize(t *testing.T) {
	def := Default()
	if !def.EnableProBalance || def.EnableGameTimerBoost || def.UIVibrancyMode != UIVibrancyAuto {
		t.Fatalf("unexpected defaults: ProBalance=%v GameTimer=%v Vibrancy=%q",
			def.EnableProBalance, def.EnableGameTimerBoost, def.UIVibrancyMode)
	}

	// Legacy JSON omitting new keys must receive safe defaults (ProBalance=true, Vibrancy=auto).
	p := filepath.Join(t.TempDir(), "legacy.json")
	if err := os.WriteFile(p, []byte(`{"ac_background_eco": false}`), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	loaded := Load(p)
	if !loaded.EnableProBalance || loaded.EnableGameTimerBoost || loaded.UIVibrancyMode != UIVibrancyAuto {
		t.Fatalf("legacy load mismatch: ProBalance=%v GameTimer=%v Vibrancy=%q",
			loaded.EnableProBalance, loaded.EnableGameTimerBoost, loaded.UIVibrancyMode)
	}

	loaded.UIVibrancyMode = "invalid_backdrop"
	loaded.Normalize()
	if loaded.UIVibrancyMode != UIVibrancyAuto {
		t.Fatalf("invalid vibrancy mode normalized to %q, want %q", loaded.UIVibrancyMode, UIVibrancyAuto)
	}

	loaded.UIVibrancyMode = UIVibrancySolid
	loaded.EnableProBalance = false
	loaded.EnableGameTimerBoost = true
	if err := loaded.Save(p); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	reloaded := Load(p)
	if reloaded.UIVibrancyMode != UIVibrancySolid || reloaded.EnableProBalance || !reloaded.EnableGameTimerBoost {
		t.Fatalf("roundtrip mismatch: Vibrancy=%q ProBalance=%v GameTimer=%v",
			reloaded.UIVibrancyMode, reloaded.EnableProBalance, reloaded.EnableGameTimerBoost)
	}
}
