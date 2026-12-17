//go:build windows && amd64

package main

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"
	"soide/internal/config"
	"soide/internal/engine"
	"soide/internal/ui"
	"soide/internal/winapi"

	"github.com/egoist/mygo"
)

func main() {
	os.Exit(run())
}

func run() (exitCode int) {
	opts, flagOut, flagCode, flagErr := config.ParseCLIFlags(os.Args[1:])
	if flagErr != nil {
		return config.WriteFlagResult(flagOut, flagCode, winapi.AttachParentConsole, func() io.Writer { return os.Stderr })
	}
	if opts.Version {
		return config.WriteFlagResult(
			config.FormatVersionString(config.AppVersion, runtime.GOOS, runtime.GOARCH),
			0,
			winapi.AttachParentConsole,
			func() io.Writer { return os.Stdout },
		)
	}

	// Dynamic Go memory limit: keep compact (32 MiB) for headless/minimized tray mode,
	// and give GUI startup comfortable headroom (64 MiB; raised to 128 MiB while windows are open)
	// to eliminate GC assist stutter during text shaping and D3D11 frame rendering.
	if opts.Headless || opts.Minimized || opts.Once {
		debug.SetMemoryLimit(32 << 20)
	} else {
		debug.SetMemoryLimit(64 << 20)
	}

	config.InitConsoleForMode(opts, winapi.AttachParentConsole, winapi.EnsureConsole)

	if opts.WaitPID > 0 {
		winapi.WaitForPIDExit(uint32(opts.WaitPID), 8000)
	}

	daemonMutex, proceed, lockErr := config.AcquireInstanceLocks(opts, config.InstanceLockOps{
		SetAppName:      mygo.App.SetName,
		RequestGUILock:  mygo.App.RequestSingleInstanceLock,
		TryAcquireMutex: winapi.TryAcquireInstanceMutex,
	})
	if lockErr != nil {
		config.ReportInstanceLockError(
			opts,
			lockErr,
			config.LogEarlyError,
			func(line string) {
				if f, err := config.NewRotatingLogWriter(config.LogPath()); err == nil && f != nil {
					log.New(f, "", log.LstdFlags|log.Lmicroseconds).Println(line)
					_ = f.Close()
				}
			},
			winapi.ShowWarningMessageBox,
		)
		return 1
	}
	if !proceed {
		return 0
	}
	if daemonMutex != 0 {
		defer winapi.ReleaseHandle(daemonMutex)
	}

	var logWriter io.Writer
	logFile, _ := config.NewRotatingLogWriter(config.LogPath())
	if logFile != nil {
		defer func() { _ = logFile.Close() }()
		logWriter = logFile
	}
	logOut := config.NewResilientLogWriter(logWriter, os.Stdout)
	logger := log.New(logOut, "", log.LstdFlags|log.Lmicroseconds)

	privErr := winapi.EnableRequiredPrivileges()
	isElevated := privErr == nil
	privWarning := ""
	if privErr != nil {
		privWarning = privErr.Error()
		if opts.Once || opts.Headless {
			logger.Printf("[Warn] Running without full elevation (%v); Standby P0 purge requires Administrator.", privErr)
		}
	}

	cfgPath := config.PortablePath()
	cfg := config.Load(cfgPath)

	snapshotter := engine.NewSnapshotter()
	if opts.ExcludeCSV != "" {
		snapshotter.SetRuntimeExclusions(config.ParseRuleLines(opts.ExcludeCSV))
	}
	ledger := engine.NewLedger()
	ledger.SetPowerRollbackPath(config.PowerRollbackPath())
	if rec, rem := ledger.RecoverOrphanedPowerState(logger); rec > 0 || rem > 0 {
		logger.Printf("[Ledger] Startup power journal recovery: recovered=%d remaining=%d", rec, rem)
	}
	reaper := engine.NewReaper(snapshotter, ledger)
	extGuard := engine.NewExtGuard(cfg.ProcessMemoryCapsMB)
	defer reaper.Close()

	var gov *engine.Governor
	defer func() {
		if r := recover(); r != nil {
			var stopGov func()
			if gov != nil {
				stopGov = gov.Stop
			}
			config.RunPanicGuard(r, stopGov, extGuard.ReleaseAll, ledger.RestoreAll, logger)
			exitCode = 1
		}
	}()

	if opts.Once {
		snapshotter.SetRuleLists(cfg.WhitelistRules, cfg.BlacklistRules, cfg.DisabledCoreWhitelist, cfg.BlacklistThrottleForeground)
		ledger.SetEcoPriorityClass(cfg.EcoPriorityClass)
		reaper.SetDCConservativeAvailPct(cfg.DCConservativeAvailPct)
		reaper.SetACBackgroundEco(cfg.ACBackgroundEco)
		reaper.SetEcoCPUCeilingPct(cfg.EcoCPUCeilingPct)
		reaper.SetCleanAreas(cfg.CleanAreas)
		ps := winapi.QuerySystemPower()
		trig := engine.TriggerManual
		if opts.Deep {
			trig = engine.TriggerDeepClean
		}
		rep, err := reaper.Reap(trig, ps.OnBattery || ps.BatterySaverOn)
		if err != nil {
			logger.Printf("[Error] Reap failed: %v", err)
			return 1
		}
		printReapReport(rep)
		if !opts.KeepDye {
			procs, _ := ledger.RestoreAll()
			logger.Printf("[Once] Restored %d dyed background processes", procs)
		}
		reaper.WaitAsyncPostClean(15 * time.Second)
		return 0
	}

	gov = engine.NewGovernor(snapshotter, ledger, reaper, extGuard, cfg, logger)

	if opts.Headless {
		if err := gov.Start(); err != nil {
			logger.Printf("[Fatal] Governor start failed: %v", err)
			return 1
		}
		winapi.OptimizeSelfResources()
		logger.Printf("[Ready] Soide Headless Daemon active. Press [Enter] to reap, [Ctrl+C] to rollback & quit.")

		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(sigCh)
		inputCh := make(chan struct{}, 1)
		go func() {
			sc := bufio.NewScanner(os.Stdin)
			for sc.Scan() {
				select {
				case inputCh <- struct{}{}:
				default:
				}
			}
		}()

		for {
			select {
			case <-sigCh:
				gov.Stop()
				return 0
			case <-inputCh:
				if rep, err := gov.TriggerManualReap(); err == nil && rep != nil {
					printReapReport(rep)
				}
			}
		}
	}

	shell := ui.NewShell(gov, snapshotter, ledger, reaper, extGuard, cfg, cfgPath, isElevated, privWarning, logger)
	if err := shell.Run(opts.Minimized); err != nil {
		gov.Stop()
		logger.Printf("[Fatal] UI runtime exited with error: %v", err)
		return 1
	}
	return 0
}

func printReapReport(r *engine.ReapReport) {
	if r == nil {
		return
	}
	fmt.Printf("\n=== Soide Reap Report (%s | Battery=%v) ===\n", r.Trigger, r.OnBattery)
	fmt.Printf("  Latency   : Total %.1f ms  (Snapshot %.1f ms | Strip %.1f ms | Purge %.1f ms)\n",
		float64(r.TotalElapsed.Microseconds())/1000.0,
		float64(r.SnapshotElapsed.Microseconds())/1000.0,
		float64(r.StripElapsed.Microseconds())/1000.0,
		float64(r.PurgeElapsed.Microseconds())/1000.0,
	)
	fmt.Printf("  Processes : Full-Strip %d | Soft-Trim %d | Protected/Exempt %d | Cooldown %d\n",
		r.StrippedFullCount, r.StrippedSoftCount, r.ExemptCount, r.CooldownSkippedCount,
	)
	fmt.Printf("  Memory    : Load %d%% -> %d%% | Used %.0f -> %.0f MB (Freed %+.0f MB | Combined %.0f MB)\n",
		r.MemLoadBefore, r.MemLoadAfter, r.UsedBeforeMB, r.UsedAfterMB, r.FreedUsedMB, r.CombinedMB,
	)
	fmt.Printf("  Lists     : Free+Zero %.0f -> %.0f MB (%+.0f MB) | Standby %.0f -> %.0f MB | P0 %.0f -> %.0f MB\n\n",
		r.FreeBeforeMB, r.FreeAfterMB, r.FreedFreeZeroMB,
		r.StandbyBeforeMB, r.StandbyAfterMB,
		r.StandbyP0BeforeMB, r.StandbyP0AfterMB,
	)
}
