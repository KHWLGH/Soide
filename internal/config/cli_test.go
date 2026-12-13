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
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"soide/internal/winapi"
)

func TestParseCLIFlagsHelpDeepTextAndConsoleOrder(t *testing.T) {
	// -h returns flag.ErrHelp (exit 0) and mentions 9-area Deep Clean (#8.15).
	_, helpOut, code, err := ParseCLIFlags([]string{"-h"})
	if !errors.Is(err, flag.ErrHelp) || code != 0 {
		t.Fatalf("-h parse = (code=%d, err=%v), want (0, flag.ErrHelp)", code, err)
	}
	if !strings.Contains(helpOut, "9-area Deep Clean") || strings.Contains(helpOut, "7-area") {
		t.Fatalf("unexpected -deep usage text:\n%s", helpOut)
	}

	// -once=true parses without error and selects AttachParentConsole (#8.3).
	opts, _, code, err := ParseCLIFlags([]string{"-once=true", "-deep", "-exclude", "foo.exe,bar.exe"})
	if err != nil || code != 0 || !opts.Once || !opts.Deep || opts.ExcludeCSV != "foo.exe,bar.exe" {
		t.Fatalf("-once=true parse = (%+v, code=%d, err=%v)", opts, code, err)
	}
	attachCalled, ensureCalled := false, false
	InitConsoleForMode(opts,
		func() bool { attachCalled = true; return true },
		func() bool { ensureCalled = true; return true },
	)
	if !attachCalled || ensureCalled {
		t.Fatalf("-once console init = (attach=%v, ensure=%v), want (true, false)", attachCalled, ensureCalled)
	}

	// -headless=true selects EnsureConsole (#8.3).
	headlessOpts, _, code, err := ParseCLIFlags([]string{"-headless=true"})
	if err != nil || code != 0 || !headlessOpts.Headless {
		t.Fatalf("-headless=true parse = (%+v, code=%d, err=%v)", headlessOpts, code, err)
	}
	attachCalled, ensureCalled = false, false
	InitConsoleForMode(headlessOpts,
		func() bool { attachCalled = true; return true },
		func() bool { ensureCalled = true; return true },
	)
	if attachCalled || !ensureCalled {
		t.Fatalf("-headless console init = (attach=%v, ensure=%v), want (false, true)", attachCalled, ensureCalled)
	}

	// GUI mode calls neither AttachParentConsole nor EnsureConsole.
	guiOpts, _, code, err := ParseCLIFlags([]string{"-minimized"})
	if err != nil || code != 0 || !guiOpts.Minimized {
		t.Fatalf("-minimized parse = (%+v, code=%d, err=%v)", guiOpts, code, err)
	}
	attachCalled, ensureCalled = false, false
	InitConsoleForMode(guiOpts,
		func() bool { attachCalled = true; return true },
		func() bool { ensureCalled = true; return true },
	)
	if attachCalled || ensureCalled {
		t.Fatalf("GUI console init = (attach=%v, ensure=%v), want (false, false)", attachCalled, ensureCalled)
	}

	// -?, unknown flags, and malformed flags produce error output and attach console BEFORE reading stderr (#8.3).
	for _, badArgs := range [][]string{{"-?"}, {"-unknown-flag"}, {"-wait-pid=abc"}} {
		_, out, code, parseErr := ParseCLIFlags(badArgs)
		if parseErr == nil || code != 2 || !strings.Contains(out, "Usage of soide:") {
			t.Fatalf("ParseCLIFlags(%v) = (code=%d, err=%v, out=%q)", badArgs, code, parseErr, out)
		}
		var events []string
		var stderrBuf bytes.Buffer
		ret := WriteFlagResult(
			out,
			code,
			func() bool {
				events = append(events, "attach")
				return true
			},
			func() io.Writer {
				events = append(events, "getErrOut")
				return &stderrBuf
			},
		)
		if ret != 2 {
			t.Fatalf("WriteFlagResult(%v) = %d, want 2", badArgs, ret)
		}
		if !reflect.DeepEqual(events, []string{"attach", "getErrOut"}) {
			t.Fatalf("console attach ordering for %v = %v, want [attach getErrOut]", badArgs, events)
		}
		if stderrBuf.String() != out {
			t.Fatalf("stderr output mismatch for %v", badArgs)
		}
	}

	// Verify soide.manifest keeps requireAdministrator intact (#8.3).
	manifestPath := filepath.Join("..", "..", "cmd", "soide", "soide.manifest")
	manifestBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("ReadFile(%s) failed: %v", manifestPath, err)
	}
	if !strings.Contains(string(manifestBytes), `level="requireAdministrator"`) {
		t.Fatal(`soide.manifest missing level="requireAdministrator"`)
	}
}

func TestAcquireInstanceLocksOrderingAndMutualExclusion(t *testing.T) {
	// 1. GUI mode calls SetName -> RequestSingleInstanceLock FIRST; when false, skips daemon mutex.
	var order []string
	h, proceed, err := AcquireInstanceLocks(CLIOptions{}, InstanceLockOps{
		SetAppName:      func(name string) { order = append(order, "setName:"+name) },
		RequestGUILock:  func() bool { order = append(order, "reqGUILock"); return false },
		TryAcquireMutex: func(string) (uintptr, error) { t.Fatal("daemon mutex must not be acquired when GUI lock returns false"); return 0, nil },
	})
	if err != nil || proceed || h != 0 {
		t.Fatalf("secondary GUI lock = (%v, %v, %v), want (0, false, nil)", h, proceed, err)
	}
	if !reflect.DeepEqual(order, []string{"setName:Soide", "reqGUILock"}) {
		t.Fatalf("secondary GUI lock call order = %v", order)
	}

	// 2. Real Win32 mutex blocks GUI vs -headless and -headless vs -headless.
	testMutexName := fmt.Sprintf(`Local\SoideTestDaemon_%d`, os.Getpid())
	acquireRealTestMutex := func(string) (uintptr, error) {
		return winapi.TryAcquireInstanceMutex(testMutexName)
	}

	order = nil
	hGUI, proceedGUI, errGUI := AcquireInstanceLocks(CLIOptions{}, InstanceLockOps{
		SetAppName:      func(name string) { order = append(order, "setName:"+name) },
		RequestGUILock:  func() bool { order = append(order, "reqGUILock"); return true },
		TryAcquireMutex: func(name string) (uintptr, error) { order = append(order, "mutex:"+name); return acquireRealTestMutex(name) },
	})
	if errGUI != nil || !proceedGUI || hGUI == 0 {
		t.Fatalf("primary GUI lock = (0x%X, %v, %v)", hGUI, proceedGUI, errGUI)
	}
	if !reflect.DeepEqual(order, []string{"setName:Soide", "reqGUILock", "mutex:" + SingleDaemonMutexName}) {
		t.Fatalf("primary GUI lock order = %v", order)
	}

	// Launching -headless while GUI holds daemon mutex must fail cleanly.
	hHeadless, proceedHeadless, errHeadless := AcquireInstanceLocks(CLIOptions{Headless: true}, InstanceLockOps{
		SetAppName:      func(string) { t.Fatal("headless must not call SetName") },
		RequestGUILock:  func() bool { t.Fatal("headless must not call RequestSingleInstanceLock"); return false },
		TryAcquireMutex: acquireRealTestMutex,
	})
	if errHeadless == nil || proceedHeadless || hHeadless != 0 {
		winapi.ReleaseHandle(hHeadless)
		t.Fatalf("headless while GUI running = (0x%X, %v, %v), want error", hHeadless, proceedHeadless, errHeadless)
	}

	// Release GUI handle -> headless now acquires, and GUI cannot co-run with headless.
	winapi.ReleaseHandle(hGUI)
	hHeadless, proceedHeadless, errHeadless = AcquireInstanceLocks(CLIOptions{Headless: true}, InstanceLockOps{
		SetAppName:      func(string) { t.Fatal("headless must not call SetName") },
		RequestGUILock:  func() bool { t.Fatal("headless must not call RequestSingleInstanceLock"); return false },
		TryAcquireMutex: acquireRealTestMutex,
	})
	if errHeadless != nil || !proceedHeadless || hHeadless == 0 {
		t.Fatalf("primary headless lock = (0x%X, %v, %v)", hHeadless, proceedHeadless, errHeadless)
	}
	defer winapi.ReleaseHandle(hHeadless)

	hGUI2, proceedGUI2, errGUI2 := AcquireInstanceLocks(CLIOptions{}, InstanceLockOps{
		SetAppName:      func(string) {},
		RequestGUILock:  func() bool { return true },
		TryAcquireMutex: acquireRealTestMutex,
	})
	if errGUI2 == nil || proceedGUI2 || hGUI2 != 0 {
		winapi.ReleaseHandle(hGUI2)
		t.Fatalf("GUI while headless running = (0x%X, %v, %v), want error", hGUI2, proceedGUI2, errGUI2)
	}

	// -once skips daemon mutex.
	hOnce, proceedOnce, errOnce := AcquireInstanceLocks(CLIOptions{Once: true}, InstanceLockOps{
		SetAppName:      func(string) { t.Fatal("-once must not call SetName") },
		RequestGUILock:  func() bool { t.Fatal("-once must not call RequestSingleInstanceLock"); return false },
		TryAcquireMutex: func(string) (uintptr, error) { t.Fatal("-once must not acquire daemon mutex"); return 0, nil },
	})
	if errOnce != nil || !proceedOnce || hOnce != 0 {
		t.Fatalf("-once lock = (0x%X, %v, %v), want (0, true, nil)", hOnce, proceedOnce, errOnce)
	}
}

func TestPanicGuardStopsGovernorBeforeRollbackAndRunsDefers(t *testing.T) {
	var events []string
	var logBuf bytes.Buffer
	logger := log.New(&logBuf, "", 0)

	var reaperClosed atomic.Bool
	var logClosed atomic.Bool

	exitCode := func() (exitCode int) {
		defer func() {
			logClosed.Store(true)
			events = append(events, "closeLog")
		}()
		defer func() {
			reaperClosed.Store(true)
			events = append(events, "closeReaper")
		}()
		defer func() {
			if r := recover(); r != nil {
				RunPanicGuard(
					r,
					func() { events = append(events, "stopGov") },
					func() int { events = append(events, "releaseExts"); return 2 },
					func() (int, bool) { events = append(events, "restoreLedger"); return 5, true },
					logger,
				)
				exitCode = 1
			}
		}()
		panic("boom")
	}()

	if exitCode != 1 {
		t.Fatalf("exitCode = %d, want 1", exitCode)
	}
	if !reaperClosed.Load() || !logClosed.Load() {
		t.Fatalf("expected reaper & log defers to run on panic exit: reaper=%v log=%v", reaperClosed.Load(), logClosed.Load())
	}
	wantOrder := []string{"stopGov", "releaseExts", "restoreLedger", "closeReaper", "closeLog"}
	if !reflect.DeepEqual(events, wantOrder) {
		t.Fatalf("panic cleanup order = %v, want %v", events, wantOrder)
	}
	if !strings.Contains(logBuf.String(), "[PanicGuard] Recovered (boom)") {
		t.Fatalf("missing PanicGuard log line: %q", logBuf.String())
	}

	// Verify nil gov (e.g. -once mode panic) runs safely.
	var nilEvents []string
	RunPanicGuard(
		"once-boom",
		nil,
		func() int { nilEvents = append(nilEvents, "releaseExts"); return 1 },
		func() (int, bool) { nilEvents = append(nilEvents, "restoreLedger"); return 3, false },
		logger,
	)
	if !reflect.DeepEqual(nilEvents, []string{"releaseExts", "restoreLedger"}) {
		t.Fatalf("nil-gov panic cleanup = %v", nilEvents)
	}

	// Verify LogEarlyError runs cleanly without panicking.
	LogEarlyError("[Test] early error check %d", 1)
}

func TestCLIVersionFlagAndFormatting(t *testing.T) {
	opts, out, code, err := ParseCLIFlags([]string{"-version"})
	if err != nil || code != 0 || !opts.Version || out != "" {
		t.Fatalf("ParseCLIFlags([-version]) = (%+v, out=%q, code=%d, err=%v)", opts, out, code, err)
	}

	formatted := FormatVersionString(AppVersion, "windows", "amd64")
	want := fmt.Sprintf("Soide v%s (windows/amd64)\n", AppVersion)
	if formatted != want {
		t.Fatalf("FormatVersionString = %q, want %q", formatted, want)
	}

	var events []string
	var stdoutBuf bytes.Buffer
	ret := WriteFlagResult(
		formatted,
		0,
		func() bool {
			events = append(events, "attach")
			return true
		},
		func() io.Writer {
			events = append(events, "getOut")
			return &stdoutBuf
		},
	)
	if ret != 0 {
		t.Fatalf("WriteFlagResult(-version) = %d, want 0", ret)
	}
	if !reflect.DeepEqual(events, []string{"attach", "getOut"}) {
		t.Fatalf("WriteFlagResult(-version) attach order = %v, want [attach getOut]", events)
	}
	if stdoutBuf.String() != want {
		t.Fatalf("stdout output = %q, want %q", stdoutBuf.String(), want)
	}
}

func TestReportInstanceLockErrorGUIAndHeadless(t *testing.T) {
	sampleErr := errors.New("mutex already exists")

	// 1. GUI mode writes both early log & file log and shows a native warning dialog.
	var earlyMsg, fileMsg, dlgTitle, dlgText string
	ReportInstanceLockError(
		CLIOptions{},
		sampleErr,
		func(format string, args ...any) { earlyMsg = fmt.Sprintf(format, args...) },
		func(line string) { fileMsg = line },
		func(title, text string) { dlgTitle, dlgText = title, text },
	)
	if !strings.Contains(earlyMsg, "mutex already exists") || !strings.Contains(fileMsg, "mutex already exists") {
		t.Fatalf("expected conflict logged in GUI mode: early=%q file=%q", earlyMsg, fileMsg)
	}
	if dlgTitle == "" || !strings.Contains(dlgText, "-headless") {
		t.Fatalf("expected GUI warning dialog on daemon conflict, got title=%q text=%q", dlgTitle, dlgText)
	}

	// 2. -headless mode logs conflict without blocking on a GUI dialog.
	dialogShown := false
	earlyMsg, fileMsg = "", ""
	ReportInstanceLockError(
		CLIOptions{Headless: true},
		sampleErr,
		func(format string, args ...any) { earlyMsg = fmt.Sprintf(format, args...) },
		func(line string) { fileMsg = line },
		func(title, text string) { dialogShown = true },
	)
	if dialogShown {
		t.Fatal("-headless mode must not pop up a GUI MessageBox")
	}
	if !strings.Contains(earlyMsg, "mutex already exists") || !strings.Contains(fileMsg, "mutex already exists") {
		t.Fatalf("expected conflict logged in headless mode: early=%q file=%q", earlyMsg, fileMsg)
	}
}
