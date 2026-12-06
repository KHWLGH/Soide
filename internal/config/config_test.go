//go:build windows && amd64

package config

import (
	"path/filepath"
	"reflect"
	"testing"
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
	if loaded.GlobalHotkey != "Ctrl+Alt+M" {
		t.Fatalf("GlobalHotkey = %q, want Ctrl+Alt+M", loaded.GlobalHotkey)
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
