//go:build windows && amd64

package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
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
