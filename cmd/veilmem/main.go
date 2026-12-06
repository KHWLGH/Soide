//go:build windows && amd64

package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"veilmem/internal/config"
	"veilmem/internal/engine"
	"veilmem/internal/ui"
	"veilmem/internal/winapi"
)

func wantsParentConsole(args []string) bool {
	for _, a := range args {
		switch strings.ToLower(strings.TrimSpace(a)) {
		case "-once", "--once", "-headless", "--headless", "-h", "-help", "--help":
			return true
		}
	}
	return false
}

func main() {
	// Keep Go runtime heap tight so tray-only mode stays compact.
	debug.SetMemoryLimit(24 << 20)

	// Attach and rebind parent console BEFORE flag.Parse so -h / -once / -headless print cleanly even under -H=windowsgui.
	if wantsParentConsole(os.Args[1:]) {
		winapi.AttachParentConsole()
	}

	onceFlag := flag.Bool("once", false, "Run a single memory reap benchmark and exit")
	deepFlag := flag.Bool("deep", false, "With -once, run full 7-area Deep Clean (includes Modified + Full Standby)")
	keepDyeFlag := flag.Bool("keep-dye", false, "With -once, leave background Priority=1/BelowNormal/EcoQoS active on exit")
	headlessFlag := flag.Bool("headless", false, "Run headless console daemon without starting MyGo UI/tray")
	minimizedFlag := flag.Bool("minimized", false, "Start silently in system tray without opening the Mica window")
	waitPID := flag.Uint("wait-pid", 0, "Wait for a previous VeilMem PID to exit before acquiring the single-instance lock")
	excludeCSV := flag.String("exclude", "", "Additional comma-separated process names to exempt")
	flag.Parse()

	if *waitPID > 0 {
		winapi.WaitForPIDExit(uint32(*waitPID), 8000)
	}

	logFile, _ := config.NewRotatingLogWriter(config.LogPath())
	if logFile != nil {
		defer logFile.Close()
	}

	var logOut io.Writer
	if *onceFlag || *headlessFlag {
		if logFile != nil {
			logOut = io.MultiWriter(os.Stdout, logFile)
		} else {
			logOut = os.Stdout
		}
	} else {
		if _, err := os.Stdout.Stat(); err == nil {
			if logFile != nil {
				logOut = io.MultiWriter(os.Stdout, logFile)
			} else {
				logOut = os.Stdout
			}
		} else if logFile != nil {
			logOut = logFile
		} else {
			logOut = io.Discard
		}
	}
	logger := log.New(logOut, "", log.LstdFlags|log.Lmicroseconds)

	privErr := winapi.EnableRequiredPrivileges()
	isElevated := privErr == nil
	privWarning := ""
	if privErr != nil {
		privWarning = privErr.Error()
		if *onceFlag || *headlessFlag {
			logger.Printf("[Warn] Running without full elevation (%v); Standby P0 purge requires Administrator.", privErr)
		}
	}

	cfgPath := config.PortablePath()
	cfg := config.Load(cfgPath)
	if *excludeCSV != "" {
		for _, pat := range config.ParseRuleLines(*excludeCSV) {
			cfg.AddWhitelistRule(pat, "命令行参数")
		}
	}

	snapshotter := engine.NewSnapshotter()
	ledger := engine.NewLedger()
	reaper := engine.NewReaper(snapshotter, ledger)
	extGuard := engine.NewExtGuard(cfg.ProcessMemoryCapsMB)
	defer reaper.Close()

	defer func() {
		if r := recover(); r != nil {
			jobs := extGuard.ReleaseAll()
			procs, overlay := ledger.RestoreAll()
			logger.Printf("[PanicGuard] Recovered (%v) -> rolled back %d processes, lifted %d job caps, overlay=%v\n%s",
				r, procs, jobs, overlay, string(debug.Stack()))
			os.Exit(1)
		}
	}()

	if *onceFlag {
		snapshotter.SetRuleLists(cfg.WhitelistRules, cfg.BlacklistRules, cfg.DisabledCoreWhitelist, cfg.BlacklistThrottleForeground)
		ledger.SetEcoPriorityClass(cfg.EcoPriorityClass)
		reaper.SetDCConservativeAvailPct(cfg.DCConservativeAvailPct)
		reaper.SetACBackgroundEco(cfg.ACBackgroundEco)
		reaper.SetEcoCPUCeilingPct(cfg.EcoCPUCeilingPct)
		reaper.SetCleanAreas(cfg.CleanAreas)
		ps := winapi.QuerySystemPower()
		trig := engine.TriggerManual
		if *deepFlag {
			trig = engine.TriggerDeepClean
		}
		rep, err := reaper.Reap(trig, ps.OnBattery || ps.BatterySaverOn)
		if err != nil {
			logger.Fatalf("[Error] Reap failed: %v", err)
		}
		printReapReport(rep)
		if !*keepDyeFlag {
			procs, _ := ledger.RestoreAll()
			logger.Printf("[Once] Restored %d dyed background processes", procs)
		}
		return
	}

	gov := engine.NewGovernor(snapshotter, ledger, reaper, extGuard, cfg, logger)

	if *headlessFlag {
		if err := gov.Start(); err != nil {
			logger.Fatalf("[Fatal] Governor start failed: %v", err)
		}
		winapi.OptimizeSelfResources()
		logger.Printf("[Ready] VeilMem Headless Daemon active. Press [Enter] to reap, [Ctrl+C] to rollback & quit.")

		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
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
				return
			case <-inputCh:
				if rep, err := gov.TriggerManualReap(); err == nil && rep != nil {
					printReapReport(rep)
				}
			}
		}
	}

	shell := ui.NewShell(gov, snapshotter, ledger, reaper, extGuard, cfg, cfgPath, isElevated, privWarning, logger)
	if err := shell.Run(*minimizedFlag); err != nil {
		gov.Stop()
		logger.Fatalf("[Fatal] UI runtime exited with error: %v", err)
	}
}

func printReapReport(r *engine.ReapReport) {
	if r == nil {
		return
	}
	fmt.Printf("\n=== VeilMem Reap Report (%s | Battery=%v) ===\n", r.Trigger, r.OnBattery)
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
