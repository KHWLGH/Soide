//go:build windows && amd64

package engine

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"syscall"
	"soide/internal/config"
	"soide/internal/winapi"
)

const powerRollbackJournalVersion = 1

type powerPolicyOps struct {
	getDCPowerMode func() (winapi.GUID, error)
	setDCPowerMode func(winapi.GUID) error
	readProcDC     func(setting winapi.GUID) (winapi.GUID, uint32, error)
	writeProcDC    func(scheme, setting winapi.GUID, val uint32) error
	getRefreshHz   func() uint32
	setRefreshHz   func(targetHz uint32) (uint32, error)
}

type powerRollbackRecord struct {
	Version         int    `json:"version"`
	OverlayModified bool   `json:"overlay_modified,omitempty"`
	OriginalOverlay string `json:"original_overlay,omitempty"`

	BoostModified bool   `json:"boost_modified,omitempty"`
	BoostScheme   string `json:"boost_scheme,omitempty"`
	OriginalBoost uint32 `json:"original_boost,omitempty"`

	CPUCapModified bool   `json:"cpu_cap_modified,omitempty"`
	CPUCapScheme   string `json:"cpu_cap_scheme,omitempty"`
	OriginalCPUCap uint32 `json:"original_cpu_cap,omitempty"`
}

func (r powerRollbackRecord) isEmpty() bool {
	return !r.OverlayModified && !r.BoostModified && !r.CPUCapModified
}

func formatGUID(g winapi.GUID) string {
	return fmt.Sprintf("%08x-%04x-%04x-%02x%02x-%02x%02x%02x%02x%02x%02x",
		g.Data1, g.Data2, g.Data3,
		g.Data4[0], g.Data4[1],
		g.Data4[2], g.Data4[3], g.Data4[4], g.Data4[5], g.Data4[6], g.Data4[7],
	)
}

func parseGUID(s string) (winapi.GUID, error) {
	var g winapi.GUID
	clean := strings.TrimSpace(s)
	clean = strings.TrimPrefix(clean, "{")
	clean = strings.TrimSuffix(clean, "}")
	parts := strings.Split(clean, "-")
	if len(parts) != 5 || len(parts[0]) != 8 || len(parts[1]) != 4 || len(parts[2]) != 4 || len(parts[3]) != 4 || len(parts[4]) != 12 {
		return g, fmt.Errorf("invalid GUID format %q", s)
	}
	hexStr := parts[0] + parts[1] + parts[2] + parts[3] + parts[4]
	raw, err := hex.DecodeString(hexStr)
	if err != nil || len(raw) != 16 {
		return g, fmt.Errorf("invalid GUID hex %q: %w", s, err)
	}
	g.Data1 = uint32(raw[0])<<24 | uint32(raw[1])<<16 | uint32(raw[2])<<8 | uint32(raw[3])
	g.Data2 = uint16(raw[4])<<8 | uint16(raw[5])
	g.Data3 = uint16(raw[6])<<8 | uint16(raw[7])
	copy(g.Data4[:], raw[8:16])
	return g, nil
}

func isAccessDeniedPowerErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "returned 0x5") ||
		strings.Contains(low, "0x80070005") ||
		strings.Contains(low, "access is denied")
}

func writeOrRemovePowerJournal(path string, rec powerRollbackRecord) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if rec.isEmpty() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	rec.Version = powerRollbackJournalVersion
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(path, data)
}

func backupCorruptPowerJournal(path string, data []byte, logger *log.Logger, parseErr error) {
	backupPath := path + ".corrupt"
	if err := os.Rename(path, backupPath); err != nil {
		_ = os.WriteFile(backupPath, data, 0644)
		_ = os.Remove(path)
	}
	if logger != nil {
		logger.Printf("[Ledger] Failed to parse power rollback journal %s (%v); backed up to %s", path, parseErr, backupPath)
	}
}

func (l *Ledger) powerOpsOrDefault() powerPolicyOps {
	if l.powerOps != nil {
		return *l.powerOps
	}
	return powerPolicyOps{
		getDCPowerMode: winapi.GetDCPowerMode,
		setDCPowerMode: winapi.SetDCPowerMode,
		readProcDC:     winapi.ReadProcessorDCSetting,
		writeProcDC:    winapi.WriteProcessorDCSetting,
		getRefreshHz:   winapi.GetCurrentRefreshRateHz,
		setRefreshHz:   winapi.SetPrimaryRefreshRateHz,
	}
}

// SetPowerRollbackPath enables durable crash-recovery journaling for persistent Windows power
// settings (DC power mode, CPU boost mode, and DC max processor state).
func (l *Ledger) SetPowerRollbackPath(path string) {
	l.mu.Lock()
	l.powerRollbackPath = strings.TrimSpace(path)
	l.mu.Unlock()
}

func (l *Ledger) snapshotPowerJournalLocked() powerRollbackRecord {
	var rec powerRollbackRecord
	if l.overlayModified {
		rec.OverlayModified = true
		rec.OriginalOverlay = formatGUID(l.originalOverlay)
	}
	if l.boostModified {
		rec.BoostModified = true
		rec.BoostScheme = formatGUID(l.boostScheme)
		rec.OriginalBoost = l.originalBoost
	}
	if l.cpuCapModified {
		rec.CPUCapModified = true
		rec.CPUCapScheme = formatGUID(l.cpuCapScheme)
		rec.OriginalCPUCap = l.originalCPUCap
	}
	return rec
}

func (l *Ledger) persistPowerJournalLocked() {
	if l.powerRollbackPath == "" {
		return
	}
	_ = writeOrRemovePowerJournal(l.powerRollbackPath, l.snapshotPowerJournalLocked())
}

// RecoverOrphanedPowerState restores any persistent Windows power settings left behind by a
// previous crash, power loss, or forced termination recorded in power_rollback.json.
// Entries that fail with ERROR_ACCESS_DENIED (e.g. non-elevated launch) are preserved in the
// journal so the next elevated startup can complete rollback.
func (l *Ledger) RecoverOrphanedPowerState(logger *log.Logger) (recovered int, remaining int) {
	l.mu.Lock()
	path := l.powerRollbackPath
	pOps := l.powerOpsOrDefault()
	l.mu.Unlock()

	if path == "" {
		return 0, 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})

	var rec powerRollbackRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		backupCorruptPowerJournal(path, data, logger, err)
		return 0, 0
	}
	if rec.isEmpty() {
		_ = os.Remove(path)
		return 0, 0
	}

	var keepOverlay, keepBoost, keepCPUCap bool
	var keepOverlayGUID, keepBoostScheme, keepCPUCapScheme winapi.GUID
	var keepBoostVal, keepCPUCapVal uint32

	if rec.OverlayModified {
		if orig, err := parseGUID(rec.OriginalOverlay); err != nil {
			if logger != nil {
				logger.Printf("[Ledger] Skipping malformed orphaned overlay GUID (%v)", err)
			}
		} else if err := pOps.setDCPowerMode(orig); err != nil {
			if isAccessDeniedPowerErr(err) {
				keepOverlay = true
				keepOverlayGUID = orig
				remaining++
				if logger != nil {
					logger.Printf("[Ledger] Deferred orphaned DC power mode rollback (access denied): %v", err)
				}
			} else if logger != nil {
				logger.Printf("[Ledger] Warning: failed to restore orphaned DC power mode: %v", err)
			}
		} else {
			recovered++
			if logger != nil {
				logger.Printf("[Ledger] Recovered orphaned DC power mode -> %s", formatGUID(orig))
			}
		}
	}

	if rec.BoostModified {
		if scheme, err := parseGUID(rec.BoostScheme); err != nil {
			if logger != nil {
				logger.Printf("[Ledger] Skipping malformed orphaned CPU boost scheme GUID (%v)", err)
			}
		} else if err := pOps.writeProcDC(scheme, winapi.GuidProcessorPerfBoostMode, rec.OriginalBoost); err != nil {
			if isAccessDeniedPowerErr(err) {
				keepBoost = true
				keepBoostScheme = scheme
				keepBoostVal = rec.OriginalBoost
				remaining++
				if logger != nil {
					logger.Printf("[Ledger] Deferred orphaned CPU boost rollback (access denied): %v", err)
				}
			} else if logger != nil {
				logger.Printf("[Ledger] Warning: failed to restore orphaned CPU boost setting: %v", err)
			}
		} else {
			recovered++
			if logger != nil {
				logger.Printf("[Ledger] Recovered orphaned DC CPU boost mode -> %d", rec.OriginalBoost)
			}
		}
	}

	if rec.CPUCapModified {
		if scheme, err := parseGUID(rec.CPUCapScheme); err != nil {
			if logger != nil {
				logger.Printf("[Ledger] Skipping malformed orphaned CPU cap scheme GUID (%v)", err)
			}
		} else if err := pOps.writeProcDC(scheme, winapi.GuidProcessorThrottleMax, rec.OriginalCPUCap); err != nil {
			if isAccessDeniedPowerErr(err) {
				keepCPUCap = true
				keepCPUCapScheme = scheme
				keepCPUCapVal = rec.OriginalCPUCap
				remaining++
				if logger != nil {
					logger.Printf("[Ledger] Deferred orphaned CPU max-state rollback (access denied): %v", err)
				}
			} else if logger != nil {
				logger.Printf("[Ledger] Warning: failed to restore orphaned CPU max-state setting: %v", err)
			}
		} else {
			recovered++
			if logger != nil {
				logger.Printf("[Ledger] Recovered orphaned DC CPU max state -> %d%%", rec.OriginalCPUCap)
			}
		}
	}

	// Retain any access-denied entries inside the live Ledger so later journal writes never overwrite them.
	l.mu.Lock()
	if keepOverlay && !l.overlayModified {
		l.overlayModified = true
		l.originalOverlay = keepOverlayGUID
	}
	if keepBoost && !l.boostModified {
		l.boostModified = true
		l.boostScheme = keepBoostScheme
		l.originalBoost = keepBoostVal
	}
	if keepCPUCap && !l.cpuCapModified {
		l.cpuCapModified = true
		l.cpuCapScheme = keepCPUCapScheme
		l.originalCPUCap = keepCPUCapVal
	}
	_ = writeOrRemovePowerJournal(path, l.snapshotPowerJournalLocked())
	l.mu.Unlock()
	return recovered, remaining
}
