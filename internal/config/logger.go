//go:build windows && amd64

package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	MaxLogFileBytes     = 512 * 1024 // 512 KB per file, keeps veilmem.log + veilmem.log.old (<= 1 MB total)
	rotateBackoffPeriod = 30 * time.Second
)

// RotatingLogWriter persists diagnostic logs safely without unbounded disk growth.
type RotatingLogWriter struct {
	mu                 sync.Mutex
	path               string
	file               *os.File
	written            int64
	closed             bool
	rotateBackoffUntil time.Time

	removeFile   func(string) error
	renameFile   func(string, string) error
	truncateFile func(string, int64) error
	nowFn        func() time.Time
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

func (w *RotatingLogWriter) now() time.Time {
	if w.nowFn != nil {
		return w.nowFn()
	}
	return time.Now()
}

func (w *RotatingLogWriter) remove(path string) error {
	if w.removeFile != nil {
		return w.removeFile(path)
	}
	return os.Remove(path)
}

func (w *RotatingLogWriter) rename(oldpath, newpath string) error {
	if w.renameFile != nil {
		return w.renameFile(oldpath, newpath)
	}
	return os.Rename(oldpath, newpath)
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

func (w *RotatingLogWriter) truncate(path string, size int64) error {
	if w.truncateFile != nil {
		return w.truncateFile(path, size)
	}
	return os.Truncate(path, size)
}

func (w *RotatingLogWriter) fallbackTruncateOrBackoffLocked(now time.Time) error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	if err := w.truncate(w.path, 0); err == nil {
		w.rotateBackoffUntil = time.Time{}
		return w.openLocked()
	}
	// Both rotation and truncation failed; back off future rotation attempts so Write does not thrash.
	w.rotateBackoffUntil = now.Add(rotateBackoffPeriod)
	return w.openLocked()
}

func (w *RotatingLogWriter) rotateLocked(now time.Time) error {
	oldPath := w.path + ".old"
	if err := w.remove(oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return w.fallbackTruncateOrBackoffLocked(now)
	}
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	if err := w.rename(w.path, oldPath); err != nil {
		return w.fallbackTruncateOrBackoffLocked(now)
	}
	w.rotateBackoffUntil = time.Time{}
	return w.openLocked()
}

func (w *RotatingLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return 0, os.ErrClosed
	}
	if w.file == nil {
		if err := w.openLocked(); err != nil {
			return 0, err
		}
	}
	now := w.now()
	if w.written > 0 && w.written+int64(len(p)) > MaxLogFileBytes && (w.rotateBackoffUntil.IsZero() || !now.Before(w.rotateBackoffUntil)) {
		if err := w.rotateLocked(now); err != nil {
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

	w.closed = true
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		return err
	}
	return nil
}

type resilientLogWriter struct {
	primary io.Writer
	mirror  io.Writer
}

func (w *resilientLogWriter) Write(p []byte) (int, error) {
	n, err := w.primary.Write(p)
	if w.mirror != nil {
		_, _ = w.mirror.Write(p)
	}
	return n, err
}

// NewResilientLogWriter always writes to logFile and mirrors best-effort to stdout only
// when stdout.Stat() succeeds, never aborting logFile writes on broken pipe or invalid handles.
func NewResilientLogWriter(logFile io.Writer, stdout *os.File) io.Writer {
	var validStdout io.Writer
	if stdout != nil {
		if _, err := stdout.Stat(); err == nil {
			validStdout = stdout
		}
	}
	switch {
	case logFile != nil && validStdout != nil:
		return &resilientLogWriter{primary: logFile, mirror: validStdout}
	case logFile != nil:
		return logFile
	case validStdout != nil:
		return validStdout
	default:
		return io.Discard
	}
}
