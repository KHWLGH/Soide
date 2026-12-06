//go:build windows && amd64

package config

import (
	"os"
	"path/filepath"
	"sync"
)

const MaxLogFileBytes = 512 * 1024 // 512 KB per file, keeps veilmem.log + veilmem.log.old (<= 1 MB total)

// RotatingLogWriter persists diagnostic logs safely without unbounded disk growth.
type RotatingLogWriter struct {
	mu      sync.Mutex
	path    string
	file    *os.File
	written int64
}

func NewRotatingLogWriter(path string) (*RotatingLogWriter, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
	}
	w := &RotatingLogWriter{path: path}
	if err := w.openLocked(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotatingLogWriter) openLocked() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	var sz int64
	if info, errStat := f.Stat(); errStat == nil {
		sz = info.Size()
	}
	w.file = f
	w.written = sz
	return nil
}

func (w *RotatingLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		if err := w.openLocked(); err != nil {
			return 0, err
		}
	}
	if w.written+int64(len(p)) > MaxLogFileBytes {
		_ = w.file.Close()
		w.file = nil
		oldPath := w.path + ".old"
		_ = os.Remove(oldPath)
		_ = os.Rename(w.path, oldPath)
		if err := w.openLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

func (w *RotatingLogWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		return err
	}
	return nil
}
