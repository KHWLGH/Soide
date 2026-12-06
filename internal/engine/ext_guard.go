//go:build windows && amd64

package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"veilmem/internal/winapi"
)

const (
	createNoWindowFlag  uint32        = 0x08000000
	softReliefWaterPct                = 0.88 // High-watermark warning & physical WS trim threshold
	assignRetryCooldown time.Duration = 5 * time.Minute
)

var ErrWSLNotRunning = errors.New("WSL2 当前未运行")

type activeJobCap struct {
	jobHandle      uintptr
	capMB          int
	procName       string
	lastSoftRelief time.Time
}

type SavedCapRule struct {
	ProcName string
	CapMB    int
}

type ExtGuard struct {
	mu            sync.Mutex
	activeCaps    map[ProcKey]activeJobCap
	failedAssign  map[ProcKey]time.Time
	persistentMB  map[string]int
	lastWSLRelief time.Time
}

func NewExtGuard(initialRules map[string]int) *ExtGuard {
	g := &ExtGuard{
		activeCaps:   make(map[ProcKey]activeJobCap, 16),
		failedAssign: make(map[ProcKey]time.Time, 16),
		persistentMB: make(map[string]int, len(initialRules)),
	}
	g.SetPersistentCapRules(initialRules)
	return g
}

func (g *ExtGuard) HasCapRules() bool {
	g.mu.Lock()
	has := len(g.persistentMB) > 0 || len(g.activeCaps) > 0
	g.mu.Unlock()
	return has
}

// IsNearCap reports whether commitBytes has reached the 88% high-watermark of capMB.
func IsNearCap(commitBytes int64, capMB int) bool {
	if capMB <= 0 || commitBytes <= 0 {
		return false
	}
	return float64(commitBytes) >= float64(capMB)*1024*1024*softReliefWaterPct
}

func (g *ExtGuard) SetPersistentCapRules(rules map[string]int) {
	g.mu.Lock()
	next := make(map[string]int, len(rules))
	for k, mb := range rules {
		name := strings.ToLower(strings.TrimSpace(k))
		if name != "" && mb >= 64 {
			next[name] = mb
		}
	}
	g.persistentMB = next
	g.mu.Unlock()
}

func (g *ExtGuard) PersistentCapForName(lowerName string) int {
	g.mu.Lock()
	mb := g.persistentMB[strings.ToLower(strings.TrimSpace(lowerName))]
	g.mu.Unlock()
	return mb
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

func (g *ExtGuard) ActiveCapMB(key ProcKey) int {
	g.mu.Lock()
	entry, ok := g.activeCaps[key]
	g.mu.Unlock()
	if !ok {
		return 0
	}
	return entry.capMB
}

func (g *ExtGuard) ActiveCapCount() int {
	g.mu.Lock()
	n := len(g.activeCaps)
	g.mu.Unlock()
	return n
}

func (g *ExtGuard) ApplyProcessMemoryCap(key ProcKey, procName string, capMB int) error {
	if capMB < 64 {
		return fmt.Errorf("内存硬上限不能低于 64 MB")
	}
	limitBytes := uintptr(capMB) * 1024 * 1024

	g.mu.Lock()
	existing, hasExisting := g.activeCaps[key]
	g.mu.Unlock()

	if hasExisting && existing.jobHandle != 0 {
		if err := winapi.SetJobProcessMemoryLimit(existing.jobHandle, limitBytes); err != nil {
			return err
		}
		g.mu.Lock()
		if cur, stillThere := g.activeCaps[key]; stillThere && cur.jobHandle == existing.jobHandle {
			cur.capMB = capMB
			g.activeCaps[key] = cur
		}
		g.mu.Unlock()
		return nil
	}

	hJob, err := winapi.CreateAnonymousJobObject()
	if err != nil {
		return err
	}
	if err := winapi.SetJobProcessMemoryLimit(hJob, limitBytes); err != nil {
		winapi.CloseHandle(hJob)
		return err
	}
	if err := winapi.AssignVerifiedPIDToJobObject(hJob, key.PID, key.CreateTime); err != nil {
		winapi.CloseHandle(hJob)
		return err
	}

	g.mu.Lock()
	if prev, raced := g.activeCaps[key]; raced && prev.jobHandle != 0 {
		_ = winapi.SetJobProcessMemoryLimit(prev.jobHandle, 0)
		winapi.CloseHandle(prev.jobHandle)
	}
	g.activeCaps[key] = activeJobCap{
		jobHandle: hJob,
		capMB:     capMB,
		procName:  strings.ToLower(procName),
	}
	g.mu.Unlock()
	return nil
}

func (g *ExtGuard) LiftProcessMemoryCap(key ProcKey) bool {
	g.mu.Lock()
	entry, ok := g.activeCaps[key]
	if ok {
		delete(g.activeCaps, key)
	}
	g.mu.Unlock()

	if !ok || entry.jobHandle == 0 {
		return false
	}
	_ = winapi.SetJobProcessMemoryLimit(entry.jobHandle, 0)
	winapi.CloseHandle(entry.jobHandle)
	return true
}

func (g *ExtGuard) LiftCapsByName(lowerName string) int {
	target := strings.ToLower(strings.TrimSpace(lowerName))
	g.mu.Lock()
	var keys []ProcKey
	for k, v := range g.activeCaps {
		if v.procName == target {
			keys = append(keys, k)
		}
	}
	g.mu.Unlock()

	lifted := 0
	for _, k := range keys {
		if g.LiftProcessMemoryCap(k) {
			lifted++
		}
	}
	return lifted
}

// EnforcePersistentCaps binds newly spawned processes matching saved cap rules (with backoff on
// sandboxed/PPL processes that deny Job assignment) and trims resident WS at 88% commit watermark
// to relieve host RAM pressure (note: Job Object enforces private Commit, not Working Set).
func (g *ExtGuard) EnforcePersistentCaps(snap *SystemSnapshot) int {
	if snap == nil {
		return 0
	}

	now := time.Now()
	g.mu.Lock()
	var dead []uintptr
	for k, v := range g.activeCaps {
		if _, alive := snap.AliveKeys[k]; !alive {
			dead = append(dead, v.jobHandle)
			delete(g.activeCaps, k)
		}
	}
	for k, until := range g.failedAssign {
		if _, alive := snap.AliveKeys[k]; !alive || now.After(until) {
			delete(g.failedAssign, k)
		}
	}
	rules := make(map[string]int, len(g.persistentMB))
	for k, v := range g.persistentMB {
		rules[k] = v
	}
	g.mu.Unlock()

	for _, h := range dead {
		winapi.CloseHandle(h)
	}

	if len(rules) == 0 {
		return 0
	}

	applied := 0
	for _, p := range snap.Procs {
		if p.ExemptReason == ExemptSelfOrSystem || p.ExemptReason == ExemptMicroWhitelist {
			continue
		}
		capMB, wanted := rules[p.LowerName]
		if !wanted {
			continue
		}
		if g.ActiveCapMB(p.Key) != capMB {
			g.mu.Lock()
			retryUntil, blocked := g.failedAssign[p.Key]
			g.mu.Unlock()
			if blocked && now.Before(retryUntil) {
				continue
			}
			if err := g.ApplyProcessMemoryCap(p.Key, p.LowerName, capMB); err == nil {
				applied++
			} else {
				g.mu.Lock()
				g.failedAssign[p.Key] = now.Add(assignRetryCooldown)
				g.mu.Unlock()
				continue
			}
		}

		// At 88% Commit watermark, trim physical working set at most once per 30s to relieve host RAM pressure.
		if IsNearCap(p.CommitBytes, capMB) {
			g.mu.Lock()
			entry, ok := g.activeCaps[p.Key]
			due := ok && now.Sub(entry.lastSoftRelief) >= 30*time.Second
			if due {
				entry.lastSoftRelief = now
				g.activeCaps[p.Key] = entry
			}
			g.mu.Unlock()

			if due {
				if h, err := winapi.OpenVerifiedProcess(p.Key.PID, p.Key.CreateTime); err == nil && h != 0 {
					_ = winapi.EmptyProcessWorkingSet(h)
					winapi.CloseHandle(h)
				}
			}
		}
	}
	return applied
}

func (g *ExtGuard) ReleaseAll() int {
	g.mu.Lock()
	all := g.activeCaps
	g.activeCaps = make(map[ProcKey]activeJobCap)
	g.mu.Unlock()

	count := 0
	for _, v := range all {
		if v.jobHandle != 0 {
			_ = winapi.SetJobProcessMemoryLimit(v.jobHandle, 0)
			winapi.CloseHandle(v.jobHandle)
			count++
		}
	}
	return count
}

// ReliefWSL2Cache drops Linux guest page caches + triggers buddy-allocator memory compaction
// so Hyper-V's dynamic memory balloon immediately returns contiguous free pages to Windows.
func (g *ExtGuard) ReliefWSL2Cache(snapter *Snapshotter, snap *SystemSnapshot, manual bool, onBattery bool, thresholdMB float64) (freedMB float64, executed bool, err error) {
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
		if time.Since(g.lastWSLRelief) < 10*time.Minute {
			g.mu.Unlock()
			return 0, false, nil
		}
		g.lastWSLRelief = time.Now()
		g.mu.Unlock()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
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
		detail := strings.TrimSpace(decodeWSLText(out))
		if detail != "" {
			return 0, true, fmt.Errorf("wsl(%s) drop_caches 执行失败: %s (%w)", distro, detail, runErr)
		}
		return 0, true, fmt.Errorf("wsl(%s) drop_caches 执行失败: %w", distro, runErr)
	}

	// Adaptive Hyper-V balloon settle poll (up to 900ms, exits early once host sees pages returned)
	if snapter != nil {
		for attempt := 0; attempt < 6; attempt++ {
			time.Sleep(150 * time.Millisecond)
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
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindowFlag,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		// wsl.exe returns non-zero when no running distros exist in current user context.
		txt := strings.ToLower(decodeWSLText(out))
		if strings.Contains(txt, "no running") || strings.Contains(txt, "没有正在运行") || strings.TrimSpace(txt) == "" {
			return "", nil
		}
		return "", fmt.Errorf("查询运行中的 WSL2 发行版失败: %s", strings.TrimSpace(decodeWSLText(out)))
	}
	distros := parseWSLRunningDistros(out)
	return selectBestWSLDistro(distros), nil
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
