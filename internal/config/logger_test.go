//go:build windows && amd64

package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRotatingLogWriterRotatesAtCap(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "veilmem.log")

	w, err := NewRotatingLogWriter(p)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	defer w.Close()

	chunk := bytes.Repeat([]byte("A"), 200*1024)
	for i := 0; i < 4; i++ {
		if _, err := w.Write(chunk); err != nil {
			t.Fatalf("Write #%d failed: %v", i, err)
		}
	}

	if _, err := os.Stat(p + ".old"); err != nil {
		t.Fatalf("expected rotated .old log file: %v", err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("expected active log file: %v", err)
	}
	if info.Size() > MaxLogFileBytes {
		t.Fatalf("active log exceeded cap: %d > %d", info.Size(), MaxLogFileBytes)
	}
}

func TestRotatingLogWriterSkipsRotationWhenWrittenIsZero(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "veilmem.log")

	w, err := NewRotatingLogWriter(p)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	defer w.Close()

	oversize := bytes.Repeat([]byte("B"), MaxLogFileBytes+64)
	if n, err := w.Write(oversize); err != nil || n != len(oversize) {
		t.Fatalf("oversize Write on empty log failed: n=%d err=%v", n, err)
	}
	if _, err := os.Stat(p + ".old"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no .old file when w.written == 0, stat err=%v", err)
	}

	// Next write should rotate the oversized file into .old.
	if _, err := w.Write([]byte("next\n")); err != nil {
		t.Fatalf("second Write failed: %v", err)
	}
	oldInfo, err := os.Stat(p + ".old")
	if err != nil {
		t.Fatalf("expected .old file after second Write: %v", err)
	}
	if oldInfo.Size() != int64(len(oversize)) {
		t.Fatalf(".old size = %d, want %d", oldInfo.Size(), len(oversize))
	}
}

func TestRotatingLogWriterFallsBackToTruncateWhenOldLocked(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "veilmem.log")
	oldPath := p + ".old"

	if err := os.WriteFile(oldPath, []byte("locked old"), 0644); err != nil {
		t.Fatalf("write .old failed: %v", err)
	}
	lockHandle, err := os.Open(oldPath)
	if err != nil {
		t.Fatalf("open .old failed: %v", err)
	}
	defer lockHandle.Close()

	w, err := NewRotatingLogWriter(p)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	defer w.Close()

	chunk := bytes.Repeat([]byte("C"), 200*1024)
	for i := 0; i < 6; i++ {
		if _, err := w.Write(chunk); err != nil {
			t.Fatalf("Write #%d failed: %v", i, err)
		}
	}

	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat(%s) failed: %v", p, err)
	}
	if info.Size() > MaxLogFileBytes {
		t.Fatalf("active log grew past cap despite locked .old fallback: %d > %d", info.Size(), MaxLogFileBytes)
	}
}

func TestRotatingLogWriterFallsBackToTruncateWhenActiveLocked(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "veilmem.log")

	w, err := NewRotatingLogWriter(p)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	defer w.Close()

	// Hold an open handle on the active log without FILE_SHARE_DELETE so Rename fails on Windows.
	lockHandle, err := os.Open(p)
	if err != nil {
		t.Fatalf("open active log failed: %v", err)
	}
	defer lockHandle.Close()

	chunk := bytes.Repeat([]byte("D"), 200*1024)
	for i := 0; i < 6; i++ {
		if _, err := w.Write(chunk); err != nil {
			t.Fatalf("Write #%d failed: %v", i, err)
		}
	}

	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat(%s) failed: %v", p, err)
	}
	if info.Size() > MaxLogFileBytes {
		t.Fatalf("active log grew past cap when Rename failed: %d > %d", info.Size(), MaxLogFileBytes)
	}
}

func TestRotatingLogWriterBacksOffWhenRotateAndTruncateFail(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "veilmem.log")

	w, err := NewRotatingLogWriter(p)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	defer w.Close()

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	renameCalls := 0
	truncateCalls := 0
	failRotate := true

	w.nowFn = func() time.Time { return now }
	w.renameFile = func(oldpath, newpath string) error {
		renameCalls++
		if failRotate {
			return errors.New("sharing violation")
		}
		return os.Rename(oldpath, newpath)
	}
	w.truncateFile = func(string, int64) error {
		truncateCalls++
		return errors.New("truncate denied")
	}

	// Fill past MaxLogFileBytes.
	if _, err := w.Write(bytes.Repeat([]byte("E"), MaxLogFileBytes)); err != nil {
		t.Fatalf("initial Write failed: %v", err)
	}
	for i := 0; i < 10; i++ {
		if _, err := w.Write([]byte("line\n")); err != nil {
			t.Fatalf("Write #%d failed: %v", i, err)
		}
		now = now.Add(1 * time.Second)
	}

	if renameCalls != 1 || truncateCalls != 1 {
		t.Fatalf("expected single rotation+truncate attempt during backoff, got rename=%d truncate=%d", renameCalls, truncateCalls)
	}

	// Advance past rotateBackoffPeriod and allow rotation to succeed.
	now = now.Add(rotateBackoffPeriod)
	failRotate = false
	if _, err := w.Write([]byte("after-backoff\n")); err != nil {
		t.Fatalf("Write after backoff failed: %v", err)
	}
	if renameCalls != 2 {
		t.Fatalf("expected rotation retry after backoff expiry, got renameCalls=%d", renameCalls)
	}
	if _, err := os.Stat(p + ".old"); err != nil {
		t.Fatalf("expected .old file after backoff recovery: %v", err)
	}
}

func TestRotatingLogWriterWriteAfterCloseReturnsErrClosed(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "veilmem.log")

	w, err := NewRotatingLogWriter(p)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	if _, err := w.Write([]byte("before close\n")); err != nil {
		t.Fatalf("Write before close failed: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	// Idempotent second Close.
	if err := w.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}

	// Remove the file so we prove Write() neither writes nor recreates/reopens it.
	if err := os.Remove(p); err != nil {
		t.Fatalf("Remove(%s) failed: %v", p, err)
	}

	n, err := w.Write([]byte("after close\n"))
	if n != 0 || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("post-Close Write = (%d, %v), want (0, os.ErrClosed)", n, err)
	}
	if _, statErr := os.Stat(p); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("post-Close Write recreated log file, statErr=%v", statErr)
	}
}

func TestNewResilientLogWriterBrokenPipeAndInvalidStdout(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "veilmem.log")

	// 1. Invalid/closed stdout handle must not be mirrored, while logFile receives everything.
	closedR, closedW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	_ = closedR.Close()
	_ = closedW.Close()

	lw1, err := NewRotatingLogWriter(logPath)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter failed: %v", err)
	}
	w1 := NewResilientLogWriter(lw1, closedW)
	if _, err := w1.Write([]byte("line-one\n")); err != nil {
		t.Fatalf("Write with invalid stdout failed: %v", err)
	}
	_ = lw1.Close()

	// 2. Broken pipe on stdout after Stat() succeeded must NOT abort logFile writes.
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe #2 failed: %v", err)
	}
	defer wPipe.Close()

	lw2, err := NewRotatingLogWriter(logPath)
	if err != nil {
		t.Fatalf("NewRotatingLogWriter #2 failed: %v", err)
	}
	defer lw2.Close()

	w2 := NewResilientLogWriter(lw2, wPipe)
	// Close reader end now so wPipe.Write returns broken pipe.
	_ = rPipe.Close()

	if _, err := w2.Write([]byte("line-two-after-broken-pipe\n")); err != nil {
		t.Fatalf("Write with broken stdout pipe failed: %v", err)
	}
	_ = lw2.Close()

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile(%s) failed: %v", logPath, err)
	}
	text := string(data)
	if !strings.Contains(text, "line-one") || !strings.Contains(text, "line-two-after-broken-pipe") {
		t.Fatalf("logFile missing expected lines: %q", text)
	}

	// 3. Nil logFile + invalid stdout falls back safely to discard.
	if n, err := NewResilientLogWriter(nil, closedW).Write([]byte("discarded")); err != nil || n != 9 {
		t.Fatalf("discard fallback = (%d, %v), want (9, nil)", n, err)
	}
}
