//go:build windows && amd64

package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CleanAreas configures which Windows kernel memory subsystems are cleaned during standard/auto reaps
// (aligned with Mem Reduct v3.5.2+ & WinMemoryCleaner). Deep Clean always executes all 9 areas.
type CleanAreas struct {
	WorkingSets       bool `json:"working_sets"`
	SystemWorkingSet  bool `json:"system_working_set"`
	SystemFileCache   bool `json:"system_file_cache"`
	ModifiedFileCache bool `json:"modified_file_cache"`
	StandbyLow        bool `json:"standby_low"`
	StandbyAll        bool `json:"standby_all"`
	ModifiedList      bool `json:"modified_list"`
	RegistryCache     bool `json:"registry_cache"`
	CombinePages      bool `json:"combine_pages"`
}

func DefaultCleanAreas() CleanAreas {
	return CleanAreas{
		WorkingSets:       true,
		SystemWorkingSet:  false,
		SystemFileCache:   true,
		ModifiedFileCache: false,
		StandbyLow:        true,
		StandbyAll:        false,
		ModifiedList:      false,
		RegistryCache:     true,
		CombinePages:      true,
	}
}

func AllCleanAreas() CleanAreas {
	return CleanAreas{
		WorkingSets:       true,
		SystemWorkingSet:  true,
		SystemFileCache:   true,
		ModifiedFileCache: true,
		StandbyLow:        true,
		StandbyAll:        true,
		ModifiedList:      true,
		RegistryCache:     true,
		CombinePages:      true,
	}
}

// ProcessRule represents a single entry in the Whitelist or Blacklist.
// Pattern supports exact image names (e.g. "obs64.exe") and "*" / "?" wildcards (e.g. "powertoys.*").
type ProcessRule struct {
	Pattern string `json:"pattern"`
	Enabled bool   `json:"enabled"`
	Note    string `json:"note,omitempty"`
}

// IsWildcardPattern reports whether pattern contains "*" or "?" wildcard tokens.
func IsWildcardPattern(pattern string) bool {
	return strings.ContainsAny(pattern, "*?")
}

// MatchProcessPattern matches a process image name against a rule pattern case-insensitively.
// Supports "*" (0 or more characters) and "?" (any single character), without regex overhead or syntax errors.
func MatchProcessPattern(pattern, procName string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	s := strings.ToLower(strings.TrimSpace(procName))
	if p == "" || s == "" {
		return false
	}
	if !IsWildcardPattern(p) {
		return p == s
	}

	pr := []rune(p)
	sr := []rune(s)
	pi, si := 0, 0
	starIdx := -1
	matchIdx := 0

	for si < len(sr) {
		if pi < len(pr) && (pr[pi] == '?' || pr[pi] == sr[si]) {
			pi++
			si++
		} else if pi < len(pr) && pr[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pr) && pr[pi] == '*' {
		pi++
	}
	return pi == len(pr)
}

// Eco background priority classes persisted in config.json.
const (
	EcoPriorityBelowNormal = "below_normal"
	EcoPriorityIdle        = "idle"
)

func IsValidEcoPriority(p string) bool {
	return p == EcoPriorityBelowNormal || p == EcoPriorityIdle
}

// Memory cap enforcement strategies persisted in config.json.
const (
	MemoryCapModeWorkingSet = "working_set" // Default: cap physical RAM (Working Set) + active trim, zero OOM crash
	MemoryCapModeHardCommit = "hard_commit" // Strict: Working Set cap + Job Object virtual Commit hard limit
)

func IsValidMemoryCapMode(m string) bool {
	return m == MemoryCapModeWorkingSet || m == MemoryCapModeHardCommit
}

// Tray click action identifiers persisted in config.json.
const (
	TrayActionFlyout      = "flyout"
	TrayActionWindow      = "window"
	TrayActionQuickClean  = "quick_clean"
	TrayActionDeepClean   = "deep_clean"
	TrayActionTogglePause = "toggle_pause"
	TrayActionNone        = "none"
)

func IsValidTrayAction(a string) bool {
	switch a {
	case TrayActionFlyout, TrayActionWindow, TrayActionQuickClean, TrayActionDeepClean, TrayActionTogglePause, TrayActionNone:
		return true
	default:
		return false
	}
}

// UI backdrop vibrancy modes persisted in config.json.
const (
	UIVibrancyAuto  = "auto"  // Default: Windows 11 Mica / Acrylic vibrancy
	UIVibrancySolid = "solid" // High-FPS opaque solid surface (disables DWM blur overhead)
)

func IsValidUIVibrancyMode(m string) bool {
	return m == UIVibrancyAuto || m == UIVibrancySolid
}

// Config holds user-tunable AC/DC policies, EcoQoS/EnergyStarX controls, cleaning areas,
// auto-clean triggers, tray telemetry & notifications, Whitelist/Blacklist rule lists,
// Job Object caps, and WSL2 thresholds.
type Config struct {
	ACBackgroundEco             bool           `json:"ac_background_eco"`
	EnableProBalance            bool           `json:"enable_probalance"`             // Dynamic CPU contention guardian (restrains background CPU spikes immediately)
	EnableGameTimerBoost        bool           `json:"enable_game_timer_boost"`       // Fullscreen AC 1ms high-precision timer resolution (auto-restored on exit)
	UIVibrancyMode              string         `json:"ui_vibrancy_mode"`              // "auto" (Mica/Acrylic) or "solid" (high-FPS opaque)
	EcoPriorityClass            string         `json:"eco_priority_class"`            // "below_normal" or "idle" (Energy Star X style)
	EcoCPUCeilingPct            float64        `json:"eco_cpu_ceiling_pct"`           // 0 = unlimited (throttle active background hogs too), 1..50 = protect busy jobs
	HouseKeepingIntervalSec     int            `json:"housekeeping_interval_sec"`     // 0 = disabled, 10..300 = periodic sweep for newly spawned background processes
	BlacklistThrottleForeground bool           `json:"blacklist_throttle_foreground"` // true = keep blacklisted apps throttled even in foreground
	ACGraceSeconds              float64        `json:"ac_grace_seconds"`
	DCGraceSeconds              float64        `json:"dc_grace_seconds"`
	DCLowBatGraceSeconds        float64        `json:"dc_low_bat_grace_seconds"`
	DCConservativeAvailPct      float64        `json:"dc_conservative_avail_pct"`
	AutoBatteryOverlay          bool           `json:"auto_battery_overlay"`
	DisableCPUBoostOnDC         bool           `json:"disable_cpu_boost_on_dc"`
	DCMaxCPUStatePct            int            `json:"dc_max_cpu_state_pct"` // 50..100 (100 = unlimited)
	Auto60HzOnDC                bool           `json:"auto_60hz_on_dc"`
	ScreenOffHibernate          bool           `json:"screen_off_hibernate"`
	StartMinimized              bool           `json:"start_minimized"`
	TrayLeftClickAction         string         `json:"tray_left_click_action"`
	TrayMiddleClickAction       string         `json:"tray_middle_click_action"`
	TrayRefreshSeconds          int            `json:"tray_refresh_seconds"` // 1..30 seconds (freezes when display is off)
	TrayWarnPct                 int            `json:"tray_warn_pct"`        // 50..90
	TrayDangerPct               int            `json:"tray_danger_pct"`      // 60..98 (always >= TrayWarnPct+5)
	NotifyOnManualClean         bool           `json:"notify_on_manual_clean"`
	NotifyOnAutoClean           bool           `json:"notify_on_auto_clean"`
	NotifySilent                bool           `json:"notify_silent"`
	EnableMemoryCombine         bool           `json:"enable_memory_combine"`
	CleanAreas                  CleanAreas     `json:"clean_areas"`
	AutoCleanAbovePct           int            `json:"auto_clean_above_pct"`    // 0 = disabled, 60..95 = trigger %
	AutoCleanIntervalMin        int            `json:"auto_clean_interval_min"` // 0 = disabled, or 1..1440 min (custom)
	EnableISLCGuard             bool           `json:"enable_islc_guard"`       // Auto-purge Standby when bloated & Free is low
	ISLCStandbyMB               float64        `json:"islc_standby_mb"`         // Default 4096 MB
	ISLCFreeBelowMB             float64        `json:"islc_free_below_mb"`      // Default 1024 MB
	AutoCleanWSL                bool           `json:"auto_clean_wsl"`
	WSLThresholdMB              float64        `json:"wsl_threshold_mb"`
	GlobalHotkey                string         `json:"global_hotkey"`
	LastRegisteredExePath       string         `json:"last_registered_exe_path,omitempty"`
	WhitelistRules              []ProcessRule  `json:"whitelist_rules"`
	BlacklistRules              []ProcessRule  `json:"blacklist_rules"`
	DisabledCoreWhitelist       []string       `json:"disabled_core_whitelist,omitempty"`
	CustomExclusions            []string       `json:"custom_exclusions"`
	ProcessMemoryCapsMB         map[string]int `json:"process_memory_caps_mb"`
	MemoryCapMode               string         `json:"memory_cap_mode"`                 // "working_set" (default) or "hard_commit"
	MemoryCapAggregateMultiProc bool           `json:"memory_cap_aggregate_multi_proc"` // true (default): enforce cap across combined RAM of multi-process apps
}

func Default() Config {
	return Config{
		ACBackgroundEco:             true,
		EnableProBalance:            true,
		EnableGameTimerBoost:        false,
		UIVibrancyMode:              UIVibrancyAuto,
		EcoPriorityClass:            EcoPriorityBelowNormal,
		EcoCPUCeilingPct:            0, // 0 = unlimited (aligned with Energy Star X; relies on whitelist & audio guard)
		HouseKeepingIntervalSec:     30,
		BlacklistThrottleForeground: false,
		ACGraceSeconds:              60,
		DCGraceSeconds:              8,
		DCLowBatGraceSeconds:        3,
		DCConservativeAvailPct:      18,
		AutoBatteryOverlay:          true,
		DisableCPUBoostOnDC:         false,
		DCMaxCPUStatePct:            100,
		Auto60HzOnDC:                false,
		ScreenOffHibernate:          true,
		StartMinimized:              false,
		TrayLeftClickAction:         TrayActionFlyout,
		TrayMiddleClickAction:       TrayActionQuickClean,
		TrayRefreshSeconds:          2,
		TrayWarnPct:                 70,
		TrayDangerPct:               85,
		NotifyOnManualClean:         true,
		NotifyOnAutoClean:           false,
		NotifySilent:                true,
		EnableMemoryCombine:         true,
		CleanAreas:                  DefaultCleanAreas(),
		AutoCleanAbovePct:           82,
		AutoCleanIntervalMin:        0,
		EnableISLCGuard:             false,
		ISLCStandbyMB:               4096,
		ISLCFreeBelowMB:             1024,
		AutoCleanWSL:                true,
		WSLThresholdMB:              1536,
		GlobalHotkey:                "Ctrl+Alt+M",
		WhitelistRules:              []ProcessRule{},
		BlacklistRules:              []ProcessRule{},
		DisabledCoreWhitelist:       []string{},
		CustomExclusions:            []string{},
		ProcessMemoryCapsMB:         map[string]int{},
		MemoryCapMode:               MemoryCapModeWorkingSet,
		MemoryCapAggregateMultiProc: true,
	}
}

func PortablePath() string {
	dir := DataDir()
	return filepath.Join(dir, "config.json")
}

// LogPath returns the rolling diagnostic log file path beside config.json.
func LogPath() string {
	return filepath.Join(DataDir(), "soide.log")
}

// PowerRollbackPath returns the crash-recovery journal path for persistent OS power modifications.
func PowerRollbackPath() string {
	return filepath.Join(DataDir(), "power_rollback.json")
}

const maxGraceSeconds = 86400.0

const (
	winErrSharingViolation = syscall.Errno(32)
	winErrLockViolation    = syscall.Errno(33)
	maxSaveRenameAttempts  = 6
)

var (
	dataDirOnce      sync.Once
	dataDirCached    string
	resolveDataDir   = computeDataDir
	renameConfigFile = os.Rename
	saveRetrySleep   = time.Sleep
)

// DataDir prefers the portable executable directory when writable, and automatically falls back
// to %APPDATA%\Soide when installed in a read-only folder (e.g. Program Files without elevation).
// Resolution is cached after the first call so repeated callers never probe the filesystem.
func DataDir() string {
	dataDirOnce.Do(func() {
		dataDirCached = resolveDataDir()
	})
	return dataDirCached
}

func computeDataDir() string {
	exe, err := os.Executable()
	if err == nil {
		exeDir := filepath.Dir(exe)
		if isDirWritable(exeDir) {
			return exeDir
		}
	}
	if appData, err := os.UserConfigDir(); err == nil && appData != "" {
		dir := filepath.Join(appData, "Soide")
		if os.MkdirAll(dir, 0755) == nil {
			return dir
		}
	}
	return "."
}

func isDirWritable(dir string) bool {
	if dir == "" {
		return false
	}
	f, err := os.CreateTemp(dir, ".soide_write_probe_*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func backupCorruptConfig(path string, data []byte, parseErr error) {
	backupPath := path + ".corrupt"
	if err := os.Rename(path, backupPath); err != nil {
		if writeErr := os.WriteFile(backupPath, data, 0644); writeErr != nil {
			log.Printf("[Config] Failed to parse %s (%v) and failed to write backup %s: %v", path, parseErr, backupPath, writeErr)
			return
		}
	}
	log.Printf("[Config] Failed to parse %s (%v); backed up corrupt file to %s and reverted to defaults", path, parseErr, backupPath)
}

func Load(path string) Config {
	data, err := os.ReadFile(path)
	if err != nil {
		cfg := Default()
		cfg.Normalize()
		return cfg
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		if err == nil {
			err = errors.New("config root must be a JSON object")
		}
		backupCorruptConfig(path, data, err)
		cfg := Default()
		cfg.Normalize()
		return cfg
	}

	candidate := Default()
	if err := json.Unmarshal(data, &candidate); err != nil {
		backupCorruptConfig(path, data, err)
		cfg := Default()
		cfg.Normalize()
		return cfg
	}

	// Migrate legacy EnableMemoryCombine when CleanAreas was absent (or null) in config.json.
	cleanAreasRaw, hasCleanAreas := raw["clean_areas"]
	_, hasLegacyCombine := raw["enable_memory_combine"]
	if (!hasCleanAreas || bytes.Equal(bytes.TrimSpace(cleanAreasRaw), []byte("null"))) && hasLegacyCombine {
		candidate.CleanAreas.CombinePages = candidate.EnableMemoryCombine
	}

	candidate.Normalize()
	return candidate
}

func isTransientSaveRenameErr(err error) bool {
	return errors.Is(err, winErrSharingViolation) ||
		errors.Is(err, winErrLockViolation) ||
		errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}

// WriteFileAtomic writes data to a sibling temp file, fsyncs it, and atomically replaces path
// with exponential backoff retries for transient Windows sharing/AV-scanner lock violations.
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	if dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	tmpFile, err := os.CreateTemp(dir, ".soide-atomic-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	var lastErr error
	backoff := 10 * time.Millisecond
	for attempt := 0; attempt < maxSaveRenameAttempts; attempt++ {
		if attempt > 0 {
			saveRetrySleep(backoff)
			backoff *= 2
		}
		if err := renameConfigFile(tmpPath, path); err != nil {
			lastErr = err
			if isTransientSaveRenameErr(err) && attempt+1 < maxSaveRenameAttempts {
				continue
			}
			return err
		}
		committed = true
		return nil
	}
	return lastErr
}

func (c *Config) Save(path string) error {
	c.Normalize()
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, data)
}

func normalizeRules(rules []ProcessRule) []ProcessRule {
	out := make([]ProcessRule, 0, len(rules))
	seen := make(map[string]struct{}, len(rules))
	for _, r := range rules {
		pat := strings.ToLower(strings.TrimSpace(r.Pattern))
		if pat == "" {
			continue
		}
		if _, dup := seen[pat]; dup {
			continue
		}
		seen[pat] = struct{}{}
		out = append(out, ProcessRule{
			Pattern: pat,
			Enabled: r.Enabled,
			Note:    strings.TrimSpace(r.Note),
		})
	}
	return out
}

func (c *Config) Normalize() {
	if !IsValidUIVibrancyMode(c.UIVibrancyMode) {
		c.UIVibrancyMode = UIVibrancyAuto
	}
	if !IsValidEcoPriority(c.EcoPriorityClass) {
		c.EcoPriorityClass = EcoPriorityBelowNormal
	}
	if !(c.EcoCPUCeilingPct >= 0 && c.EcoCPUCeilingPct <= 50) {
		if c.EcoCPUCeilingPct > 50 {
			c.EcoCPUCeilingPct = 50
		} else {
			c.EcoCPUCeilingPct = 0
		}
	}
	if c.HouseKeepingIntervalSec < 0 {
		c.HouseKeepingIntervalSec = 0
	} else if c.HouseKeepingIntervalSec > 0 && c.HouseKeepingIntervalSec < 10 {
		c.HouseKeepingIntervalSec = 10
	} else if c.HouseKeepingIntervalSec > 300 {
		c.HouseKeepingIntervalSec = 300
	}
	if !(c.ACGraceSeconds >= 5 && c.ACGraceSeconds <= maxGraceSeconds) {
		if c.ACGraceSeconds > maxGraceSeconds {
			c.ACGraceSeconds = maxGraceSeconds
		} else {
			c.ACGraceSeconds = 60
		}
	}
	if !(c.DCGraceSeconds >= 2 && c.DCGraceSeconds <= maxGraceSeconds) {
		if c.DCGraceSeconds > maxGraceSeconds {
			c.DCGraceSeconds = maxGraceSeconds
		} else {
			c.DCGraceSeconds = 8
		}
	}
	if c.DCGraceSeconds > c.ACGraceSeconds {
		c.DCGraceSeconds = c.ACGraceSeconds
	}
	if !(c.DCLowBatGraceSeconds >= 1 && c.DCLowBatGraceSeconds <= maxGraceSeconds) {
		if c.DCLowBatGraceSeconds > maxGraceSeconds {
			c.DCLowBatGraceSeconds = maxGraceSeconds
		} else {
			c.DCLowBatGraceSeconds = 3
		}
	}
	if c.DCLowBatGraceSeconds > c.DCGraceSeconds {
		c.DCLowBatGraceSeconds = c.DCGraceSeconds
	}
	if !(c.DCConservativeAvailPct >= 5 && c.DCConservativeAvailPct <= 60) {
		c.DCConservativeAvailPct = 18
	}
	if c.DCMaxCPUStatePct < 50 || c.DCMaxCPUStatePct > 100 {
		c.DCMaxCPUStatePct = 100
	}
	if !(c.WSLThresholdMB >= 512 && c.WSLThresholdMB <= 32768) {
		c.WSLThresholdMB = 1536
	}
	if c.AutoCleanAbovePct != 0 && (c.AutoCleanAbovePct < 60 || c.AutoCleanAbovePct > 95) {
		c.AutoCleanAbovePct = 82
	}
	if c.AutoCleanIntervalMin < 0 {
		c.AutoCleanIntervalMin = 0
	} else if c.AutoCleanIntervalMin > 1440 {
		c.AutoCleanIntervalMin = 1440
	}
	if !IsValidTrayAction(c.TrayLeftClickAction) {
		c.TrayLeftClickAction = TrayActionFlyout
	}
	if !IsValidTrayAction(c.TrayMiddleClickAction) {
		c.TrayMiddleClickAction = TrayActionQuickClean
	}
	if c.TrayRefreshSeconds < 1 {
		c.TrayRefreshSeconds = 2
	} else if c.TrayRefreshSeconds > 30 {
		c.TrayRefreshSeconds = 30
	}
	if c.TrayWarnPct < 50 || c.TrayWarnPct > 90 {
		c.TrayWarnPct = 70
	}
	if c.TrayDangerPct < 60 || c.TrayDangerPct > 98 {
		c.TrayDangerPct = 85
	}
	if c.TrayDangerPct < c.TrayWarnPct+5 {
		c.TrayDangerPct = c.TrayWarnPct + 5
		if c.TrayDangerPct > 98 {
			c.TrayDangerPct = 98
			c.TrayWarnPct = 90
		}
	}
	if !(c.ISLCStandbyMB >= 512 && c.ISLCStandbyMB <= 65536) {
		c.ISLCStandbyMB = 4096
	}
	if !(c.ISLCFreeBelowMB >= 256 && c.ISLCFreeBelowMB <= 32768) {
		c.ISLCFreeBelowMB = 1024
	}
	// Keep legacy EnableMemoryCombine synchronized with CleanAreas.CombinePages
	c.EnableMemoryCombine = c.CleanAreas.CombinePages
	// Preserve empty string so users can explicitly disable the global hotkey (Default() provides "Ctrl+Alt+M").
	c.GlobalHotkey = strings.TrimSpace(c.GlobalHotkey)

	// Backward-compatible migration: legacy configs populated CustomExclusions without WhitelistRules.
	if len(c.WhitelistRules) == 0 && len(c.CustomExclusions) > 0 {
		migrated := make([]ProcessRule, 0, len(c.CustomExclusions))
		for _, item := range c.CustomExclusions {
			t := strings.ToLower(strings.TrimSpace(item))
			if t != "" {
				migrated = append(migrated, ProcessRule{Pattern: t, Enabled: true})
			}
		}
		c.WhitelistRules = migrated
	}
	c.WhitelistRules = normalizeRules(c.WhitelistRules)
	c.BlacklistRules = normalizeRules(c.BlacklistRules)

	// Keep CustomExclusions mirrored from enabled WhitelistRules for legacy tooling & CLI callers.
	syncedExcl := make([]string, 0, len(c.WhitelistRules))
	for _, r := range c.WhitelistRules {
		if r.Enabled {
			syncedExcl = append(syncedExcl, r.Pattern)
		}
	}
	c.CustomExclusions = syncedExcl

	disabledCore := make([]string, 0, len(c.DisabledCoreWhitelist))
	seenCore := make(map[string]struct{}, len(c.DisabledCoreWhitelist))
	for _, item := range c.DisabledCoreWhitelist {
		t := strings.ToLower(strings.TrimSpace(item))
		if t == "" {
			continue
		}
		if _, dup := seenCore[t]; !dup {
			seenCore[t] = struct{}{}
			disabledCore = append(disabledCore, t)
		}
	}
	c.DisabledCoreWhitelist = disabledCore

	capKeys := make([]string, 0, len(c.ProcessMemoryCapsMB))
	for k := range c.ProcessMemoryCapsMB {
		capKeys = append(capKeys, k)
	}
	sort.Strings(capKeys)
	normCaps := make(map[string]int, len(c.ProcessMemoryCapsMB))
	for _, k := range capKeys {
		mb := c.ProcessMemoryCapsMB[k]
		name := strings.ToLower(strings.TrimSpace(k))
		if name != "" && mb >= 64 {
			if mb > 65536 {
				mb = 65536
			}
			normCaps[name] = mb
		}
	}
	c.ProcessMemoryCapsMB = normCaps
	if !IsValidMemoryCapMode(c.MemoryCapMode) {
		c.MemoryCapMode = MemoryCapModeWorkingSet
	}
}

// AddWhitelistRule inserts or enables a pattern in WhitelistRules and removes any conflicting Blacklist entry.
func (c *Config) AddWhitelistRule(pattern, note string) bool {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	if pat == "" {
		return false
	}
	c.Normalize()
	c.removeBlacklistRaw(pat)
	for i := range c.WhitelistRules {
		if strings.EqualFold(c.WhitelistRules[i].Pattern, pat) {
			c.WhitelistRules[i].Enabled = true
			if strings.TrimSpace(note) != "" {
				c.WhitelistRules[i].Note = strings.TrimSpace(note)
			}
			c.Normalize()
			return true
		}
	}
	c.WhitelistRules = append(c.WhitelistRules, ProcessRule{
		Pattern: pat,
		Enabled: true,
		Note:    strings.TrimSpace(note),
	})
	c.Normalize()
	return true
}

// RemoveWhitelistRule removes an exact pattern from WhitelistRules.
func (c *Config) RemoveWhitelistRule(pattern string) bool {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	if pat == "" {
		return false
	}
	c.Normalize()
	found := c.removeWhitelistRaw(pat)
	c.CustomExclusions = nil // prevent legacy migration from resurrecting the last deleted rule
	c.Normalize()
	return found
}

// AddBlacklistRule inserts or enables a pattern in BlacklistRules and removes any conflicting Whitelist entry.
func (c *Config) AddBlacklistRule(pattern, note string) bool {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	if pat == "" {
		return false
	}
	c.Normalize()
	c.removeWhitelistRaw(pat)
	c.CustomExclusions = nil
	for i := range c.BlacklistRules {
		if strings.EqualFold(c.BlacklistRules[i].Pattern, pat) {
			c.BlacklistRules[i].Enabled = true
			if strings.TrimSpace(note) != "" {
				c.BlacklistRules[i].Note = strings.TrimSpace(note)
			}
			c.Normalize()
			return true
		}
	}
	c.BlacklistRules = append(c.BlacklistRules, ProcessRule{
		Pattern: pat,
		Enabled: true,
		Note:    strings.TrimSpace(note),
	})
	c.Normalize()
	return true
}

// RemoveBlacklistRule removes an exact pattern from BlacklistRules.
func (c *Config) RemoveBlacklistRule(pattern string) bool {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	if pat == "" {
		return false
	}
	c.Normalize()
	found := c.removeBlacklistRaw(pat)
	c.Normalize()
	return found
}

func (c *Config) removeWhitelistRaw(pat string) bool {
	found := false
	out := make([]ProcessRule, 0, len(c.WhitelistRules))
	for _, r := range c.WhitelistRules {
		if strings.EqualFold(r.Pattern, pat) {
			found = true
			continue
		}
		out = append(out, r)
	}
	c.WhitelistRules = out
	return found
}

func (c *Config) removeBlacklistRaw(pat string) bool {
	found := false
	out := make([]ProcessRule, 0, len(c.BlacklistRules))
	for _, r := range c.BlacklistRules {
		if strings.EqualFold(r.Pattern, pat) {
			found = true
			continue
		}
		out = append(out, r)
	}
	c.BlacklistRules = out
	return found
}

// EnabledWhitelistPatterns returns the list of active whitelist patterns.
func (c *Config) EnabledWhitelistPatterns() []string {
	out := make([]string, 0, len(c.WhitelistRules))
	for _, r := range c.WhitelistRules {
		if r.Enabled && r.Pattern != "" {
			out = append(out, r.Pattern)
		}
	}
	return out
}

// EnabledBlacklistPatterns returns the list of active blacklist patterns.
func (c *Config) EnabledBlacklistPatterns() []string {
	out := make([]string, 0, len(c.BlacklistRules))
	for _, r := range c.BlacklistRules {
		if r.Enabled && r.Pattern != "" {
			out = append(out, r.Pattern)
		}
	}
	return out
}

// ParseRuleLines splits multiline, comma-, or semicolon-separated process patterns (ignoring // or # comments).
func ParseRuleLines(raw string) []string {
	var out []string
	seen := make(map[string]struct{})
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		// Strip inline comments
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		if idx := strings.Index(line, "#"); idx >= 0 {
			line = line[:idx]
		}
		parts := strings.FieldsFunc(line, func(r rune) bool {
			return r == ',' || r == ';' || r == '，' || r == '；'
		})
		for _, p := range parts {
			pat := strings.ToLower(strings.TrimSpace(p))
			if pat == "" {
				continue
			}
			if _, dup := seen[pat]; !dup {
				seen[pat] = struct{}{}
				out = append(out, pat)
			}
		}
	}
	return out
}

func (c *Config) ExclusionsCSV() string {
	return strings.Join(c.EnabledWhitelistPatterns(), ", ")
}

func (c *Config) SetExclusionsCSV(csv string) {
	pats := ParseRuleLines(csv)
	rules := make([]ProcessRule, 0, len(pats))
	for _, p := range pats {
		rules = append(rules, ProcessRule{Pattern: p, Enabled: true})
	}
	c.WhitelistRules = rules
	c.CustomExclusions = nil
	c.Normalize()
}
