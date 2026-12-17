//go:build windows && amd64

package engine

import (
	"sync"
	"time"
)

type ActivityKind uint8

const (
	ActivityEco ActivityKind = iota
	ActivityClean
	ActivityPower
	ActivityRule
)

func (k ActivityKind) Label() string {
	switch k {
	case ActivityEco:
		return "节能"
	case ActivityClean:
		return "清理"
	case ActivityPower:
		return "电源"
	case ActivityRule:
		return "规则"
	default:
		return "系统"
	}
}

type ActivityEntry struct {
	ID     uint64
	Time   time.Time
	Kind   ActivityKind
	Title  string
	Detail string
}

const defaultActivityCapacity = 300

// ActivityLog maintains a bounded, thread-safe in-memory ring of recent EcoQoS,
// memory clean, power transition, and rule enforcement events for live UI inspection.
type ActivityLog struct {
	mu      sync.RWMutex
	entries []ActivityEntry
	cap     int
	nextID  uint64
	version uint64
}

func NewActivityLog(capacity int) *ActivityLog {
	if capacity <= 0 {
		capacity = defaultActivityCapacity
	}
	return &ActivityLog{
		entries: make([]ActivityEntry, 0, capacity),
		cap:     capacity,
	}
}

func (a *ActivityLog) Add(kind ActivityKind, title, detail string) {
	if a == nil || title == "" {
		return
	}
	a.mu.Lock()
	a.nextID++
	a.version++
	entry := ActivityEntry{
		ID:     a.nextID,
		Time:   time.Now(),
		Kind:   kind,
		Title:  title,
		Detail: detail,
	}
	if len(a.entries) < a.cap {
		a.entries = append(a.entries, entry)
	} else {
		copy(a.entries, a.entries[1:])
		a.entries[len(a.entries)-1] = entry
	}
	a.mu.Unlock()
}

// EntriesNewestFirst returns a copy of all logged entries ordered from newest to oldest.
func (a *ActivityLog) EntriesNewestFirst() []ActivityEntry {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	n := len(a.entries)
	out := make([]ActivityEntry, n)
	for i := 0; i < n; i++ {
		out[i] = a.entries[n-1-i]
	}
	a.mu.RUnlock()
	return out
}

func (a *ActivityLog) Count() int {
	if a == nil {
		return 0
	}
	a.mu.RLock()
	n := len(a.entries)
	a.mu.RUnlock()
	return n
}

// Version returns a monotonically increasing mutation counter for UI cache invalidation.
func (a *ActivityLog) Version() uint64 {
	if a == nil {
		return 0
	}
	a.mu.RLock()
	v := a.version
	a.mu.RUnlock()
	return v
}

func (a *ActivityLog) Clear() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.entries = a.entries[:0]
	a.version++
	a.mu.Unlock()
}
