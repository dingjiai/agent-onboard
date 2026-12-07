package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/cli"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var (
	version = "0.1.0-dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	restoreConsole := ui.DisableQuickEdit()
	defer restoreConsole()
	restoreUTF8 := ui.EnableUTF8Console()
	defer restoreUTF8()

	jsonMode := isJSONOutputMode(os.Args[1:])

	appHome, appHomeErr := state.AppHome()
	if curExe, exeErr := os.Executable(); exeErr == nil || appHomeErr == nil {
		install.CleanupStaleOldBinaries(appHome, curExe)
	}

	printer := ui.NewPrinter(os.Stdin, os.Stdout, os.Stderr)
	if shouldEnableDiagLog(os.Args[1:]) {
		if appHomeErr == nil {
			if logger, lErr := ui.NewDiagLogger(filepath.Join(appHome, "logs"), ui.DefaultMaxDiagLogFiles); lErr == nil {
				printer.Logger = logger
				logger.Log("start", fmt.Sprintf("agent-onboard %s args=%d", version, len(os.Args)-1))
			}
		}
	}
	defer printer.CloseLogger()

	app := &cli.App{
		Engine: &engine.Engine{
			Version: version,
			UI:      printer,
		},
		Commit: commit,
		Date:   date,
	}

	err := app.Run(ctx, os.Args[1:])
	if err != nil {
		if printer.Logger != nil {
			printer.Logger.Log("error", err.Error(), printer.Secrets()...)
		}
		ui.RenderError(os.Stderr, err, printer.Secrets()...)
		if logPath := printer.LogPath(); logPath != "" {
			if _, statErr := os.Stat(logPath); statErr == nil {
				fmt.Fprintf(os.Stderr, "\n  诊断日志（已脱敏）：%s\n", logPath)
			}
		}
	}
	printer.CloseLogger()
	if !jsonMode {
		ui.PauseBeforeExit(os.Stdin, os.Stdout)
	}
	os.Exit(ui.ErrorExitCode(err))
}

// isJSONOutputMode reports whether args invoke `doctor --json` (not `--help`),
// in which case stdout must stay strictly pure JSON without pause prompts or log files.
func isJSONOutputMode(args []string) bool {
	if len(args) < 2 || args[0] != "doctor" {
		return false
	}
	jsonFlag := false
	for _, a := range args[1:] {
		if a == "-h" || a == "--help" {
			return false
		}
		lower := strings.ToLower(strings.TrimSpace(a))
		switch lower {
		case "--json", "-json", "--json=true", "-json=true", "--json=1", "-json=1":
			jsonFlag = true
		case "--json=false", "-json=false", "--json=0", "-json=0":
			jsonFlag = false
		}
	}
	return jsonFlag
}

// shouldEnableDiagLog skips creating log files for trivial read-only help/version
// queries, machine-readable JSON output, or explicit uninstall invocations.
func shouldEnableDiagLog(args []string) bool {
	if len(args) == 0 {
		return true
	}
	if isJSONOutputMode(args) {
		return false
	}
	switch args[0] {
	case "-h", "--help", "help", "-v", "-V", "--version", "version", "uninstall":
		return false
	}
	for _, a := range args[1:] {
		if a == "-h" || a == "--help" {
			return false
		}
	}
	return true
}
