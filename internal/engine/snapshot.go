//go:build windows && amd64

package engine

import (
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
	"soide/internal/config"
	"soide/internal/winapi"
)

type ExemptionReason uint8

const (
	ExemptNone ExemptionReason = iota
	ExemptSelfOrSystem
	ExemptMicroWhitelist
	ExemptCustomWhitelist
	ExemptForegroundTree
	ExemptActiveAudio
)

func (r ExemptionReason) String() string {
	switch r {
	case ExemptSelfOrSystem:
		return "system/session0"
	case ExemptMicroWhitelist:
		return "core-whitelist"
	case ExemptCustomWhitelist:
		return "user-whitelist"
	case ExemptForegroundTree:
		return "foreground-tree"
	case ExemptActiveAudio:
		return "active-audio"
	default:
		return "none"
	}
}

type CoreWhitelistItem struct {
	Name     string
	Category string
}

type ProcEntry struct {
	Key              ProcKey
	ParentPID        uint32
	SessionID        uint32
	Name             string
	LowerName        string
	PrivateWSBytes   int64
	CommitBytes      int64
	WorkingSet       uintptr
	PageFaults       uint32
	HardFaults       uint32
	TotalCPU100ns    int64
	CPUPercent       float64
	PageFaultDelta   uint32
	HardFaultDelta   uint32
	ExemptReason     ExemptionReason
	SafeSession0Trim bool
	IsBlacklisted    bool
	MatchedRule      string
}

type SystemSnapshot struct {
	TakenAt          time.Time
	HasCPUSample     bool
	NumCPU           int
	ForegroundPID    uint32
	Procs            map[uint32]*ProcEntry
	AliveKeys        map[ProcKey]struct{}
	ChildrenByParent map[uint32][]uint32
	ForegroundTree   []ProcKey
	WSLRunning       bool
	WSLPrivateBytes  int64
}

type prevProcSample struct {
	createTime    int64
	totalCPU100ns int64
	pageFaults    uint32
	hardFaults    uint32
	lastCPUPct    float64
	lastPFDelta   uint32
	lastHFDelta   uint32
}

const minCPUSampleWindow = 250 * time.Millisecond

// Built-in low-latency OS shell, IME, proxy/VPN, peripheral, overlay, and VM micro-whitelist.
// Maps lowercase image name -> semantic category for UI inspection and optional per-item override.
var microWhitelist = map[string]string{
	// Core OS compositor, shell, input, and kernel pseudo-processes
	"dwm.exe":                     "系统桌面",
	"explorer.exe":                "系统桌面",
	"sihost.exe":                  "系统桌面",
	"taskhostw.exe":               "系统桌面",
	"ctfmon.exe":                  "系统桌面",
	"msctfmonitor.exe":            "系统桌面",
	"textinputhost.exe":           "系统桌面",
	"searchhost.exe":              "系统桌面",
	"startmenuexperiencehost.exe": "系统桌面",
	"shellexperiencehost.exe":     "系统桌面",
	"lockapp.exe":                 "系统桌面",
	"runtimebroker.exe":           "系统桌面",
	"applicationframehost.exe":    "系统桌面",
	"audiodg.exe":                 "系统音频",
	"csrss.exe":                   "系统核心",
	"wininit.exe":                 "系统核心",
	"winlogon.exe":                "系统核心",
	"lsass.exe":                   "系统核心",
	"services.exe":                "系统核心",
	"smss.exe":                    "系统核心",
	"fontdrvhost.exe":             "系统核心",
	"conhost.exe":                 "系统终端",
	"openconsole.exe":             "系统终端",
	"memcompression":              "系统核心",
	"registry":                    "系统核心",
	"system":                      "系统核心",
	// GPU & audio helper trays
	"nvcontainer.exe":         "显卡与驱动",
	"nvdisplay.container.exe": "显卡与驱动",
	"igfxem.exe":              "显卡与驱动",
	"radeonsoftware.exe":      "显卡与驱动",
	// Chinese & third-party Input Method Editors (prevent typing stutter)
	"chsime.exe":           "输入法",
	"chtime.exe":           "输入法",
	"sogoucloud.exe":       "输入法",
	"sgtool.exe":           "输入法",
	"sgsmartassistant.exe": "输入法",
	"wetype_service.exe":   "输入法",
	"wetype_renderer.exe":  "输入法",
	"wetype_update.exe":    "输入法",
	"baidupinyin.exe":      "输入法",
	"qqpinyin.exe":         "输入法",
	"rime.exe":             "输入法",
	"weaselserver.exe":     "输入法",
	// User-mode proxies / VPNs / network tunnels (prevent latency spikes)
	"clash-verge.exe":         "代理与网络",
	"clash-verge-service.exe": "代理与网络",
	"verge-mihomo.exe":        "代理与网络",
	"mihomo.exe":              "代理与网络",
	"clash.exe":               "代理与网络",
	"clash-meta.exe":          "代理与网络",
	"flclash.exe":             "代理与网络",
	"v2rayn.exe":              "代理与网络",
	"v2ray.exe":               "代理与网络",
	"xray.exe":                "代理与网络",
	"sing-box.exe":            "代理与网络",
	"hiddify.exe":             "代理与网络",
	"tailscaled.exe":          "代理与网络",
	"tailscale-ipn.exe":       "代理与网络",
	"wireguard.exe":           "代理与网络",
	"openvpn.exe":             "代理与网络",
	"zerotier-one_x64.exe":    "代理与网络",
	// Peripherals & resident desktop productivity utilities / VMs
	"logioptionsplus_agent.exe":     "外设与工具",
	"logioptionsplus_appbroker.exe": "外设与工具",
	"lghub_agent.exe":               "外设与工具",
	"razercentralservice.exe":       "外设与工具",
	"everything.exe":                "外设与工具",
	"powertoys.exe":                 "外设与工具",
	"powertoys.awake.exe":           "外设与工具",
	"powertoys.fancyzones.exe":      "外设与工具",
	"powertoys.powerlauncher.exe":   "外设与工具",
	"snipaste.exe":                  "外设与工具",
	"sharex.exe":                    "外设与工具",
	"autohotkey.exe":                "外设与工具",
	"autohotkey64.exe":              "外设与工具",
	"autohotkeyu64.exe":             "外设与工具",
	"rtss.exe":                      "外设与工具",
	"msiafterburner.exe":            "外设与工具",
	"vmware-vmx.exe":                "虚拟机",
	"virtualboxvm.exe":              "虚拟机",
	"qemu-system-x86_64.exe":        "虚拟机",
}

var (
	coreWhitelistOnce  sync.Once
	coreWhitelistCache []CoreWhitelistItem
)

func coreCategoryOrder(cat string) int {
	switch cat {
	case "系统核心":
		return 0
	case "系统桌面":
		return 1
	case "系统音频":
		return 2
	case "系统终端":
		return 3
	case "输入法":
		return 4
	case "显卡与驱动":
		return 5
	case "代理与网络":
		return 6
	case "外设与工具":
		return 7
	case "虚拟机":
		return 8
	default:
		return 9
	}
}

// CoreWhitelistItems returns all built-in protected process entries sorted by semantic category and name.
// Cached once via sync.Once to avoid per-frame allocations and sorting in UI renders.
func CoreWhitelistItems() []CoreWhitelistItem {
	coreWhitelistOnce.Do(func() {
		out := make([]CoreWhitelistItem, 0, len(microWhitelist))
		for name, cat := range microWhitelist {
			out = append(out, CoreWhitelistItem{Name: name, Category: cat})
		}
		sort.Slice(out, func(i, j int) bool {
			oi, oj := coreCategoryOrder(out[i].Category), coreCategoryOrder(out[j].Category)
			if oi != oj {
				return oi < oj
			}
			if out[i].Category != out[j].Category {
				return out[i].Category < out[j].Category
			}
			return out[i].Name < out[j].Name
		})
		coreWhitelistCache = out
	})
	return coreWhitelistCache
}

// Critical Session 0 processes whose working sets must never be trimmed directly.
// Non-critical Session 0 services (e.g. SearchIndexer, vendor updaters, background agents)
// are marked SafeSession0Trim so Quick Clean can reclaim their idle RAM without touching CPU priority.
var criticalSession0Names = map[string]struct{}{
	"system":                    {},
	"registry":                  {},
	"memcompression":            {},
	"smss.exe":                  {},
	"csrss.exe":                 {},
	"wininit.exe":               {},
	"winlogon.exe":              {},
	"services.exe":              {},
	"lsass.exe":                 {},
	"lsaiso.exe":                {},
	"svchost.exe":               {},
	"dwm.exe":                   {},
	"audiodg.exe":               {},
	"fontdrvhost.exe":           {},
	"spoolsv.exe":               {},
	"msmpeng.exe":               {},
	"nissrv.exe":                {},
	"securityhealthservice.exe": {},
	"sgrmbroker.exe":            {},
	"wudfhost.exe":              {},
	"dashost.exe":               {},
	"conhost.exe":               {},
	"taskhostw.exe":             {},
	"sihost.exe":                {},
	"werfault.exe":              {},
	"vmmem":                     {},
	"vmmemwsl":                  {},
	"vmmemwsl.exe":              {},
}

// Multi-process browsers where a single audio-playing tab should only exempt the audio process
// and its parent/root browser broker, NOT all 30+ sibling idle renderer tabs.
var multiProcBrowsers = map[string]struct{}{
	"chrome.exe":     {},
	"msedge.exe":     {},
	"brave.exe":      {},
	"opera.exe":      {},
	"vivaldi.exe":    {},
	"firefox.exe":    {},
	"browser.exe":    {},
	"360chrome.exe":  {},
	"360chromex.exe": {},
	"qqbrowser.exe":  {},
	"arc.exe":        {},
	"waterfox.exe":   {},
	"librewolf.exe":  {},
	"zen.exe":        {},
}

// OS shell, terminal, and service launchers where upward parent-chain traversal stops.
var treeRootStoppers = map[string]struct{}{
	"explorer.exe":             {},
	"sihost.exe":               {},
	"svchost.exe":              {},
	"services.exe":             {},
	"wininit.exe":              {},
	"userinit.exe":             {},
	"taskhostw.exe":            {},
	"runtimebroker.exe":        {},
	"applicationframehost.exe": {},
	"cmd.exe":                  {},
	"powershell.exe":           {},
	"pwsh.exe":                 {},
	"windowsterminal.exe":      {},
	"conhost.exe":              {},
	"openconsole.exe":          {},
}

// Snapshotter reuses a single byte buffer across calls to avoid GC churn on the fast path.
type Snapshotter struct {
	mu                    sync.Mutex
	buf                   []byte
	prev                  map[uint32]prevProcSample
	prevSample            time.Time
	hasEverDiff           bool
	selfPID               uint32
	numCPU                float64
	whitelistExact        map[string]struct{}
	whitelistWildcards    []string
	runtimeExact          map[string]struct{}
	runtimeWildcards      []string
	blacklistExact        map[string]struct{}
	blacklistWildcards    []string
	disabledCore          map[string]struct{}
	blacklistThrottleFg   bool
	querySystemProcessBuf func([]byte) ([]byte, error)
	queryAudioPIDs        func(staleAfter, maxAge time.Duration) map[uint32]struct{}
	queryForegroundPID    func() uint32

	wslMu           sync.Mutex
	lastWSLRunning  bool
	lastWSLBytes    int64
	lastWSLSampleAt time.Time
}

// LastWSLState returns the most recently observed WSL2 presence and resident byte count
// from any Snapshotter.Capture pass without blocking on Snapshotter's capture mutex.
func (s *Snapshotter) LastWSLState() (running bool, privBytes int64, takenAt time.Time) {
	s.wslMu.Lock()
	running = s.lastWSLRunning
	privBytes = s.lastWSLBytes
	takenAt = s.lastWSLSampleAt
	s.wslMu.Unlock()
	return running, privBytes, takenAt
}

func NewSnapshotter() *Snapshotter {
	nCPU := float64(runtime.NumCPU())
	if nCPU < 1 {
		nCPU = 1
	}
	return &Snapshotter{
		buf:            make([]byte, 512*1024),
		prev:           make(map[uint32]prevProcSample, 256),
		selfPID:        uint32(os.Getpid()),
		numCPU:         nCPU,
		whitelistExact: make(map[string]struct{}),
		runtimeExact:   make(map[string]struct{}),
		blacklistExact: make(map[string]struct{}),
		disabledCore:   make(map[string]struct{}),
	}
}

func splitExactAndWildcard(rules []config.ProcessRule) (map[string]struct{}, []string) {
	exact := make(map[string]struct{}, len(rules))
	var wild []string
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		pat := strings.ToLower(strings.TrimSpace(r.Pattern))
		if pat == "" {
			continue
		}
		if config.IsWildcardPattern(pat) {
			wild = append(wild, pat)
		} else {
			exact[pat] = struct{}{}
		}
	}
	return exact, wild
}

// SetRuleLists configures active Whitelist/Blacklist (with "*" and "?" wildcards),
// optional disabled built-in core whitelist items, and foreground blacklist behavior.
func (s *Snapshotter) SetRuleLists(
	whitelist []config.ProcessRule,
	blacklist []config.ProcessRule,
	disabledCore []string,
	blacklistThrottleFg bool,
) {
	wlExact, wlWild := splitExactAndWildcard(whitelist)
	blExact, blWild := splitExactAndWildcard(blacklist)
	disCore := make(map[string]struct{}, len(disabledCore))
	for _, d := range disabledCore {
		t := strings.ToLower(strings.TrimSpace(d))
		if t != "" {
			disCore[t] = struct{}{}
		}
	}

	s.mu.Lock()
	s.whitelistExact = wlExact
	s.whitelistWildcards = wlWild
	s.blacklistExact = blExact
	s.blacklistWildcards = blWild
	s.disabledCore = disCore
	s.blacklistThrottleFg = blacklistThrottleFg
	s.mu.Unlock()
}

// SetCustomExclusions preserves backward compatibility for simple string-slice callers.
func (s *Snapshotter) SetCustomExclusions(names []string) {
	rules := make([]config.ProcessRule, 0, len(names))
	for _, n := range names {
		t := strings.ToLower(strings.TrimSpace(n))
		if t != "" {
			rules = append(rules, config.ProcessRule{Pattern: t, Enabled: true})
		}
	}
	wlExact, wlWild := splitExactAndWildcard(rules)
	s.mu.Lock()
	s.whitelistExact = wlExact
	s.whitelistWildcards = wlWild
	s.mu.Unlock()
}

func (s *Snapshotter) AddCustomExclusions(names ...string) {
	s.mu.Lock()
	for _, n := range names {
		trimmed := strings.ToLower(strings.TrimSpace(n))
		if trimmed == "" {
			continue
		}
		if config.IsWildcardPattern(trimmed) {
			s.whitelistWildcards = append(s.whitelistWildcards, trimmed)
		} else {
			s.whitelistExact[trimmed] = struct{}{}
		}
	}
	s.mu.Unlock()
}

// SetRuntimeExclusions stores transient CLI whitelist exclusions separately from SetRuleLists
// so ApplyPolicy and config saves never overwrite or persist -exclude rules.
func (s *Snapshotter) SetRuntimeExclusions(names []string) {
	rules := make([]config.ProcessRule, 0, len(names))
	for _, n := range names {
		t := strings.ToLower(strings.TrimSpace(n))
		if t != "" {
			rules = append(rules, config.ProcessRule{Pattern: t, Enabled: true})
		}
	}
	rtExact, rtWild := splitExactAndWildcard(rules)
	s.mu.Lock()
	s.runtimeExact = rtExact
	s.runtimeWildcards = rtWild
	s.mu.Unlock()
}

func (s *Snapshotter) BlacklistThrottleForeground() bool {
	s.mu.Lock()
	v := s.blacklistThrottleFg
	s.mu.Unlock()
	return v
}

func (s *Snapshotter) matchWhitelistLocked(lower string) (string, bool) {
	if _, ok := s.whitelistExact[lower]; ok {
		return lower, true
	}
	for _, pat := range s.whitelistWildcards {
		if config.MatchProcessPattern(pat, lower) {
			return pat, true
		}
	}
	if _, ok := s.runtimeExact[lower]; ok {
		return lower, true
	}
	for _, pat := range s.runtimeWildcards {
		if config.MatchProcessPattern(pat, lower) {
			return pat, true
		}
	}
	return "", false
}

func (s *Snapshotter) matchBlacklistLocked(lower string) (string, bool) {
	if _, ok := s.blacklistExact[lower]; ok {
		return lower, true
	}
	for _, pat := range s.blacklistWildcards {
		if config.MatchProcessPattern(pat, lower) {
			return pat, true
		}
	}
	return "", false
}

// Capture performs a single NtQuerySystemInformation(SystemProcessInformation) syscall (~1ms),
// computes CPU/PageFault deltas over a >=250ms window (preserving cached CPU% across sub-250ms calls),
// and evaluates the multi-layer immunity shield + wildcard whitelist/blacklist rules.
func (s *Snapshotter) Capture(includeAudio bool) (*SystemSnapshot, error) {
	// Query COM CoreAudio and foreground HWND outside s.mu so slow audio drivers
	// never block Snapshotter.Capture(false) UI/focus-loop callers.
	var audioPIDs map[uint32]struct{}
	if includeAudio {
		if s.queryAudioPIDs != nil {
			audioPIDs = s.queryAudioPIDs(2*time.Second, 6*time.Second)
		} else {
			audioPIDs = winapi.QueryActiveAudioPIDsFast(2*time.Second, 6*time.Second)
		}
	}
	var fgPID uint32
	if s.queryForegroundPID != nil {
		fgPID = s.queryForegroundPID()
	} else {
		fgPID = winapi.GetForegroundPID()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var err error
	if s.querySystemProcessBuf != nil {
		s.buf, err = s.querySystemProcessBuf(s.buf)
	} else {
		s.buf, err = winapi.QuerySystemProcessBuffer(s.buf)
	}
	if err != nil {
		return nil, err
	}

	now := time.Now()
	elapsed := now.Sub(s.prevSample)
	isFirstSample := s.prevSample.IsZero()
	advanceWindow := !isFirstSample && elapsed >= minCPUSampleWindow
	wallDelta100ns := float64(elapsed.Nanoseconds()) / 100.0

	snap := &SystemSnapshot{
		TakenAt:          now,
		HasCPUSample:     s.hasEverDiff || advanceWindow,
		NumCPU:           int(s.numCPU),
		ForegroundPID:    fgPID,
		Procs:            make(map[uint32]*ProcEntry, 256),
		AliveKeys:        make(map[ProcKey]struct{}, 256),
		ChildrenByParent: make(map[uint32][]uint32, 128),
	}

	var nextPrev map[uint32]prevProcSample
	if isFirstSample || advanceWindow {
		nextPrev = make(map[uint32]prevProcSample, 256)
	}

	var hasVmmemWSL, hasVmmemGeneric, hasWSLHost bool
	var vmmemWSLBytes, vmmemGenericBytes int64

	offset := uint32(0)
	for len(s.buf) >= int(unsafe.Sizeof(winapi.SystemProcessInformation{})) {
		spi := (*winapi.SystemProcessInformation)(unsafe.Pointer(&s.buf[offset]))
		pid := uint32(spi.UniqueProcessId)
		ppid := uint32(spi.InheritedFromUniqueProcessId)
		name := utf16UnicodeStringToGo(spi.ImageName)
		lower := strings.ToLower(name)

		residentBytes := spi.WorkingSetPrivateSize
		if wsBytes := int64(spi.WorkingSetSize); wsBytes > residentBytes {
			residentBytes = wsBytes
		}

		switch lower {
		case "vmmemwsl", "vmmemwsl.exe":
			hasVmmemWSL = true
			vmmemWSLBytes += residentBytes
		case "vmmem":
			hasVmmemGeneric = true
			vmmemGenericBytes += residentBytes
		case "wslhost.exe", "wsl.exe":
			hasWSLHost = true
		}

		if pid != 0 {
			totalCPU := spi.UserTime + spi.KernelTime
			var cpuPct float64
			var pfDelta uint32
			var hfDelta uint32

			if old, ok := s.prev[pid]; ok && old.createTime == spi.CreateTime {
				if advanceWindow && wallDelta100ns > 0 {
					dCPU := float64(totalCPU - old.totalCPU100ns)
					if dCPU > 0 {
						cpuPct = (dCPU / (wallDelta100ns * s.numCPU)) * 100.0
					}
					if spi.PageFaultCount >= old.pageFaults {
						pfDelta = spi.PageFaultCount - old.pageFaults
					}
					if spi.HardFaultCount >= old.hardFaults {
						hfDelta = spi.HardFaultCount - old.hardFaults
					}
				} else {
					cpuPct = old.lastCPUPct
					pfDelta = old.lastPFDelta
					hfDelta = old.lastHFDelta
				}
			}

			if nextPrev != nil {
				nextPrev[pid] = prevProcSample{
					createTime:    spi.CreateTime,
					totalCPU100ns: totalCPU,
					pageFaults:    spi.PageFaultCount,
					hardFaults:    spi.HardFaultCount,
					lastCPUPct:    cpuPct,
					lastPFDelta:   pfDelta,
					lastHFDelta:   hfDelta,
				}
			}

			// On Windows amd64, SYSTEM_PROCESS_INFORMATION.PrivatePageCount is already in bytes.
			commitBytes := int64(spi.PrivatePageCount)
			if pfUsage := int64(spi.PagefileUsage); pfUsage > commitBytes {
				commitBytes = pfUsage
			}

			key := ProcKey{PID: pid, CreateTime: spi.CreateTime}
			entry := &ProcEntry{
				Key:            key,
				ParentPID:      ppid,
				SessionID:      spi.SessionId,
				Name:           name,
				LowerName:      lower,
				PrivateWSBytes: spi.WorkingSetPrivateSize,
				CommitBytes:    commitBytes,
				WorkingSet:     spi.WorkingSetSize,
				PageFaults:     spi.PageFaultCount,
				HardFaults:     spi.HardFaultCount,
				TotalCPU100ns:  totalCPU,
				CPUPercent:     cpuPct,
				PageFaultDelta: pfDelta,
				HardFaultDelta: hfDelta,
			}

			// Precedence:
			// 1. OS / Session 0 / Self safety floor (non-critical Session 0 services still allow safe WS-only trim)
			// 2. User Whitelist (exact or wildcard)
			// 3. User Blacklist (exact or wildcard — overrides built-in microWhitelist if user explicitly targeted it)
			// 4. Built-in microWhitelist (unless explicitly disabled by user)
			if pid == s.selfPID || pid <= 4 || spi.SessionId == 0 {
				entry.ExemptReason = ExemptSelfOrSystem
				if spi.SessionId == 0 && pid > 4 && pid != s.selfPID && lower != "" {
					_, isCrit := criticalSession0Names[lower]
					_, isCore := microWhitelist[lower]
					_, isWL := s.matchWhitelistLocked(lower)
					if !isCrit && !isCore && !isWL {
						entry.SafeSession0Trim = true
					}
				}
			} else if pat, ok := s.matchWhitelistLocked(lower); ok {
				entry.ExemptReason = ExemptCustomWhitelist
				entry.MatchedRule = pat
			} else if pat, ok := s.matchBlacklistLocked(lower); ok {
				entry.IsBlacklisted = true
				entry.MatchedRule = pat
			} else if _, inCore := microWhitelist[lower]; inCore {
				if _, disabled := s.disabledCore[lower]; !disabled {
					entry.ExemptReason = ExemptMicroWhitelist
				}
			}

			if entry.ExemptReason == ExemptNone && !entry.IsBlacklisted && audioPIDs != nil {
				if _, playing := audioPIDs[pid]; playing {
					entry.ExemptReason = ExemptActiveAudio
				}
			}

			snap.Procs[pid] = entry
			snap.AliveKeys[key] = struct{}{}
		}

		if spi.NextEntryOffset == 0 {
			break
		}
		offset += spi.NextEntryOffset
		if int(offset)+256 > len(s.buf) {
			break
		}
	}

	// Distinguish real running WSL2 from unrelated Win10 Hyper-V / Windows Sandbox vmmem instances.
	if hasVmmemWSL {
		snap.WSLRunning = true
		snap.WSLPrivateBytes = vmmemWSLBytes
	} else if hasVmmemGeneric && hasWSLHost {
		snap.WSLRunning = true
		snap.WSLPrivateBytes = vmmemGenericBytes
	}
	s.wslMu.Lock()
	s.lastWSLRunning = snap.WSLRunning
	s.lastWSLBytes = snap.WSLPrivateBytes
	s.lastWSLSampleAt = now
	s.wslMu.Unlock()

	for pid, entry := range snap.Procs {
		parent, ok := snap.Procs[entry.ParentPID]
		if !ok || entry.ParentPID == 0 || entry.ParentPID == pid {
			continue
		}
		if parent.Key.CreateTime <= entry.Key.CreateTime+10_000_000 {
			snap.ChildrenByParent[parent.Key.PID] = append(snap.ChildrenByParent[parent.Key.PID], pid)
		}
	}

	if len(audioPIDs) > 0 {
		for audPID := range audioPIDs {
			audProc, hasAud := snap.Procs[audPID]
			if hasAud {
				if _, isBrowser := multiProcBrowsers[audProc.LowerName]; isBrowser {
					// For multi-process browsers, exempt only the active audio process and its
					// upward browser broker chain so sibling idle tabs can still be reclaimed.
					for _, member := range snap.expandAncestorsOnly(audPID) {
						if p, ok := snap.Procs[member.PID]; ok && p.ExemptReason == ExemptNone && !p.IsBlacklisted {
							p.ExemptReason = ExemptActiveAudio
						}
					}
					continue
				}
			}
			for _, member := range snap.ExpandAppTree(audPID) {
				if p, ok := snap.Procs[member.PID]; ok && p.ExemptReason == ExemptNone && !p.IsBlacklisted {
					p.ExemptReason = ExemptActiveAudio
				}
			}
		}
	}

	if fgPID != 0 {
		fgTree := snap.ExpandAppTree(fgPID)
		snap.ForegroundTree = fgTree
		for _, k := range fgTree {
			if p, ok := snap.Procs[k.PID]; ok && p.ExemptReason == ExemptNone {
				if p.IsBlacklisted && s.blacklistThrottleFg {
					continue
				}
				p.ExemptReason = ExemptForegroundTree
			}
		}
	}

	if nextPrev != nil {
		s.prev = nextPrev
		s.prevSample = now
		if advanceWindow {
			s.hasEverDiff = true
		}
	}
	return snap, nil
}

func (snap *SystemSnapshot) expandAncestorsOnly(targetPID uint32) []ProcKey {
	cur, ok := snap.Procs[targetPID]
	if !ok {
		return nil
	}
	out := []ProcKey{cur.Key}
	visited := make(map[uint32]struct{}, 6)
	visited[cur.Key.PID] = struct{}{}
	for cur.ParentPID != 0 {
		if _, seen := visited[cur.ParentPID]; seen {
			break
		}
		parent, exists := snap.Procs[cur.ParentPID]
		if !exists || parent.SessionID == 0 {
			break
		}
		if parent.Key.CreateTime > cur.Key.CreateTime+10_000_000 {
			break
		}
		if _, stopHere := treeRootStoppers[parent.LowerName]; stopHere {
			break
		}
		visited[parent.Key.PID] = struct{}{}
		out = append(out, parent.Key)
		cur = parent
	}
	return out
}

func (snap *SystemSnapshot) ExpandAppTree(targetPID uint32) []ProcKey {
	start, ok := snap.Procs[targetPID]
	if !ok {
		return nil
	}
	if _, isStopper := treeRootStoppers[start.LowerName]; isStopper {
		return []ProcKey{start.Key}
	}

	root := start
	visitedUp := make(map[uint32]struct{}, 8)
	visitedUp[root.Key.PID] = struct{}{}

	for root.ParentPID != 0 {
		if _, seen := visitedUp[root.ParentPID]; seen {
			break
		}
		parent, exists := snap.Procs[root.ParentPID]
		if !exists || parent.SessionID == 0 {
			break
		}
		if parent.Key.CreateTime > root.Key.CreateTime+10_000_000 {
			break
		}
		if _, stopHere := treeRootStoppers[parent.LowerName]; stopHere {
			break
		}
		visitedUp[parent.Key.PID] = struct{}{}
		root = parent
	}

	queue := []uint32{root.Key.PID}
	visitedDown := make(map[uint32]struct{}, 16)
	visitedDown[root.Key.PID] = struct{}{}
	out := make([]ProcKey, 0, 8)

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		if p, exists := snap.Procs[curr]; exists {
			out = append(out, p.Key)
		}
		for _, childPID := range snap.ChildrenByParent[curr] {
			if _, seen := visitedDown[childPID]; !seen {
				visitedDown[childPID] = struct{}{}
				queue = append(queue, childPID)
			}
		}
	}
	return out
}

func utf16UnicodeStringToGo(us winapi.UnicodeString) string {
	if us.Length == 0 || us.Buffer == nil {
		return ""
	}
	charLen := int(us.Length / 2)
	slice := unsafe.Slice(us.Buffer, charLen)
	return winapiUTF16ToString(slice)
}

func winapiUTF16ToString(s []uint16) string {
	for i, v := range s {
		if v == 0 {
			s = s[:i]
			break
		}
		if v >= 0x80 {
			return syscall.UTF16ToString(s)
		}
	}
	if len(s) == 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, v := range s {
		b.WriteByte(byte(v))
	}
	return b.String()
}
