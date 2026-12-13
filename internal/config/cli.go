//go:build windows && amd64

package config

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"runtime/debug"
)

// SingleDaemonMutexName provides mutual exclusion between GUI and headless Soide daemons.
const SingleDaemonMutexName = `Local\SoideSingleDaemon`

// CLIOptions captures parsed Soide command-line options.
type CLIOptions struct {
	Version    bool
	Once       bool
	Deep       bool
	KeepDye    bool
	Headless   bool
	Minimized  bool
	WaitPID    uint
	ExcludeCSV string
}

// ParseCLIFlags parses Soide CLI arguments with flag.ContinueOnError so the caller can
// attach a parent console before writing flag errors or help text.
func ParseCLIFlags(args []string) (CLIOptions, string, int, error) {
	var opts CLIOptions
	var out bytes.Buffer
	fs := flag.NewFlagSet("soide", flag.ContinueOnError)
	fs.SetOutput(&out)
	fs.BoolVar(&opts.Version, "version", false, "Print Soide version and exit")
	fs.BoolVar(&opts.Once, "once", false, "Run a single memory reap benchmark and exit")
	fs.BoolVar(&opts.Deep, "deep", false, "With -once, run full 9-area Deep Clean (includes Modified + Full Standby)")
	fs.BoolVar(&opts.KeepDye, "keep-dye", false, "With -once, leave background Priority=1/BelowNormal/EcoQoS active on exit")
	fs.BoolVar(&opts.Headless, "headless", false, "Run headless console daemon without starting MyGo UI/tray")
	fs.BoolVar(&opts.Minimized, "minimized", false, "Start silently in system tray without opening the Mica window")
	fs.UintVar(&opts.WaitPID, "wait-pid", 0, "Wait for a previous Soide PID to exit before acquiring the single-instance lock")
	fs.StringVar(&opts.ExcludeCSV, "exclude", "", "Additional comma-separated process names to exempt")
	if err := fs.Parse(args); err != nil {
		code := 2
		if errors.Is(err, flag.ErrHelp) {
			code = 0
		}
		return opts, out.String(), code, err
	}
	return opts, out.String(), 0, nil
}

// FormatVersionString formats the CLI -version output line.
func FormatVersionString(version, goos, goarch string) string {
	return fmt.Sprintf("Soide v%s (%s/%s)\n", version, goos, goarch)
}

// WriteFlagResult attaches the parent console before reading stderr/stdout and writing flag output.
func WriteFlagResult(flagOut string, flagCode int, attachParent func() bool, getErrOut func() io.Writer) int {
	attachParent()
	if flagOut != "" && getErrOut != nil {
		if errOut := getErrOut(); errOut != nil {
			_, _ = io.WriteString(errOut, flagOut)
		}
	}
	return flagCode
}

// InitConsoleForMode initializes console handles for CLI modes (-once or -headless).
func InitConsoleForMode(opts CLIOptions, attachParent, ensureConsole func() bool) {
	if opts.Once {
		attachParent()
	} else if opts.Headless {
		ensureConsole()
	}
}

// InstanceLockOps abstracts single-instance GUI and daemon mutex operations for testing.
type InstanceLockOps struct {
	SetAppName      func(string)
	RequestGUILock  func() bool
	TryAcquireMutex func(string) (uintptr, error)
}

// AcquireInstanceLocks enforces single-instance GUI forwarding and GUI/-headless mutual exclusion.
func AcquireInstanceLocks(opts CLIOptions, ops InstanceLockOps) (uintptr, bool, error) {
	if !opts.Once && !opts.Headless {
		ops.SetAppName("Soide")
		if !ops.RequestGUILock() {
			return 0, false, nil
		}
		h, err := ops.TryAcquireMutex(SingleDaemonMutexName)
		if err != nil {
			return 0, false, err
		}
		return h, true, nil
	}
	if opts.Headless && !opts.Once {
		h, err := ops.TryAcquireMutex(SingleDaemonMutexName)
		if err != nil {
			return 0, false, err
		}
		return h, true, nil
	}
	return 0, true, nil
}

// LogEarlyError writes an error message to stderr/stdout if either handle is valid before logFile opens.
func LogEarlyError(format string, args ...any) {
	var out io.Writer = io.Discard
	if os.Stderr != nil {
		if _, err := os.Stderr.Stat(); err == nil {
			out = os.Stderr
		}
	}
	if out == io.Discard && os.Stdout != nil {
		if _, err := os.Stdout.Stat(); err == nil {
			out = os.Stdout
		}
	}
	log.New(out, "", log.LstdFlags|log.Lmicroseconds).Printf(format, args...)
}

// ReportInstanceLockError logs a single-instance daemon conflict and, in GUI mode
// (where windowsgui builds have no attached terminal), surfaces a native dialog
// plus a diagnostic line in soide.log so launches never fail silently.
func ReportInstanceLockError(
	opts CLIOptions,
	lockErr error,
	logEarly func(format string, args ...any),
	writeLogFile func(line string),
	showDialog func(title, text string),
) {
	msg := fmt.Sprintf("[Error] Another Soide instance (GUI or headless) is already running: %v", lockErr)
	if logEarly != nil {
		logEarly("%s", msg)
	}
	if writeLogFile != nil {
		writeLogFile(msg)
	}
	if !opts.Once && !opts.Headless && showDialog != nil {
		showDialog(
			"Soide 已在运行",
			"检测到已有 Soide 后台守护实例（如 -headless 模式）正在运行。\n\n请先退出正在运行的后台实例，再启动图形界面。",
		)
	}
}

// RunPanicGuard stops the governor (when active) before releasing job caps and restoring dyed processes.
func RunPanicGuard(
	rec any,
	stopGov func(),
	releaseExts func() int,
	restoreLedger func() (int, bool),
	logger *log.Logger,
) {
	if stopGov != nil {
		stopGov()
	}
	var jobs int
	if releaseExts != nil {
		jobs = releaseExts()
	}
	var procs int
	var overlay bool
	if restoreLedger != nil {
		procs, overlay = restoreLedger()
	}
	if logger != nil {
		logger.Printf("[PanicGuard] Recovered (%v) -> rolled back %d processes, lifted %d job caps, overlay=%v\n%s",
			rec, procs, jobs, overlay, string(debug.Stack()))
	}
}
