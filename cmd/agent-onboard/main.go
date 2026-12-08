package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/cli"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"golang.org/x/term"
)

var (
	version = "0.1.0-dev"
	commit  = "none"
	date    = "unknown"
)

type runDeps struct {
	stdin            io.Reader
	stdout           io.Writer
	stderr           io.Writer
	stdoutIsTTY      func() bool
	enableUTF8       func() func()
	disableQuickEdit func() func()
	pauseBeforeExit  func(io.Reader, io.Writer)
	notifySignals    func(chan<- os.Signal)
	stopSignals      func(chan<- os.Signal)
	forceExit        func(int)
	initPrinter      func(args []string) (*ui.Printer, func())
	runApp           func(ctx context.Context, printer *ui.Printer, args []string) error
}

func defaultRunDeps() runDeps {
	return runDeps{
		stdin:            os.Stdin,
		stdout:           os.Stdout,
		stderr:           os.Stderr,
		stdoutIsTTY:      func() bool { return term.IsTerminal(int(os.Stdout.Fd())) },
		enableUTF8:       ui.EnableUTF8Console,
		disableQuickEdit: ui.DisableQuickEdit,
		pauseBeforeExit:  ui.PauseBeforeExit,
		notifySignals:    func(ch chan<- os.Signal) { signal.Notify(ch, os.Interrupt, syscall.SIGTERM) },
		stopSignals:      signal.Stop,
		forceExit:        os.Exit,
		initPrinter: func(args []string) (*ui.Printer, func()) {
			appHome, appHomeErr := state.AppHome()
			if curExe, exeErr := os.Executable(); exeErr == nil || appHomeErr == nil {
				install.CleanupStaleOldBinaries(appHome, curExe)
			}

			printer := ui.NewPrinter(os.Stdin, os.Stdout, os.Stderr)
			if shouldEnableDiagLog(args) && appHomeErr == nil {
				if logger, lErr := ui.NewDiagLogger(filepath.Join(appHome, "logs"), ui.DefaultMaxDiagLogFiles); lErr == nil {
					printer.Logger = logger
					logger.Log("start", fmt.Sprintf("agent-onboard %s args=%d", version, len(args)))
				}
			}
			return printer, printer.CloseLogger
		},
		runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
			app := &cli.App{
				Engine: &engine.Engine{
					Version: version,
					UI:      printer,
				},
				Commit: commit,
				Date:   date,
			}
			return app.Run(ctx, args)
		},
	}
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	return runWithDeps(args, defaultRunDeps())
}

func runWithDeps(args []string, deps runDeps) int {
	jsonMode := isJSONOutputMode(args)

	restoreUTF8 := func() {}
	if deps.stdoutIsTTY != nil && deps.stdoutIsTTY() && deps.enableUTF8 != nil {
		if fn := deps.enableUTF8(); fn != nil {
			restoreUTF8 = sync.OnceFunc(fn)
		}
	}
	defer restoreUTF8()

	restoreConsole := func() {}
	if !jsonMode && deps.disableQuickEdit != nil {
		if fn := deps.disableQuickEdit(); fn != nil {
			restoreConsole = sync.OnceFunc(fn)
		}
	}
	defer restoreConsole()

	var printer *ui.Printer
	closeLogger := func() {}
	if deps.initPrinter != nil {
		var closeFn func()
		printer, closeFn = deps.initPrinter(args)
		if closeFn != nil {
			closeLogger = sync.OnceFunc(closeFn)
		}
	}
	defer closeLogger()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 2)
	if deps.notifySignals != nil {
		deps.notifySignals(sigCh)
	}
	if deps.stopSignals != nil {
		defer deps.stopSignals(sigCh)
	}

	done := make(chan struct{})
	defer close(done)

	go func() {
		select {
		case <-sigCh:
			cancel()
		case <-done:
			return
		}
		// Second interrupt: force-restore console, codepage, and diag log before immediate exit.
		select {
		case <-sigCh:
			restoreConsole()
			restoreUTF8()
			closeLogger()
			if deps.forceExit != nil {
				deps.forceExit(130)
			}
		case <-done:
			return
		}
	}()

	err := deps.runApp(ctx, printer, args)
	if err != nil {
		var secrets []string
		if printer != nil {
			secrets = printer.Secrets()
			if printer.Logger != nil {
				printer.Logger.Log("error", err.Error(), secrets...)
			}
		}
		ui.RenderError(deps.stderr, err, secrets...)
		if logPath := printer.LogPath(); logPath != "" {
			if _, statErr := os.Stat(logPath); statErr == nil {
				fmt.Fprintf(deps.stderr, "\n  诊断日志（已脱敏）：%s\n", logPath)
			}
		}
		if shouldShowBundleHint(args) {
			fmt.Fprintln(deps.stderr, "\n  如需协助排障，可运行 agent-onboard doctor --bundle 在桌面生成脱敏诊断包。")
		}
	}

	closeLogger()
	restoreConsole()
	if !jsonMode && ctx.Err() == nil && deps.pauseBeforeExit != nil {
		deps.pauseBeforeExit(deps.stdin, deps.stdout)
	}
	return ui.ErrorExitCode(err)
}

// isJSONOutputMode reports whether args invoke `doctor --json` (not `--help`),
// in which case stdout must stay strictly pure JSON without pause prompts or log files.
func isJSONOutputMode(args []string) bool {
	_, rest, err := cli.ExtractLeadingAgentFlag(args)
	if err != nil {
		return false
	}
	if len(rest) < 2 || rest[0] != "doctor" {
		return false
	}
	jsonFlag := false
	for i := 1; i < len(rest); i++ {
		a := rest[i]
		if a == "-h" || a == "--help" {
			return false
		}
		lower := strings.ToLower(strings.TrimSpace(a))
		switch lower {
		case "--bundle-out", "-bundle-out", "--agent", "-agent":
			i++
		case "--json", "-json", "--json=true", "-json=true", "--json=1", "-json=1":
			jsonFlag = true
		case "--json=false", "-json=false", "--json=0", "-json=0":
			jsonFlag = false
		}
	}
	return jsonFlag
}

// isDoctorBundleMode reports whether args invoke `doctor` with `--bundle` or `--bundle-out`
// (and not `--help`).
func isDoctorBundleMode(args []string) bool {
	_, rest, err := cli.ExtractLeadingAgentFlag(args)
	if err != nil {
		return false
	}
	if len(rest) < 2 || rest[0] != "doctor" {
		return false
	}
	bundleFlag := false
	for i := 1; i < len(rest); i++ {
		a := rest[i]
		if a == "-h" || a == "--help" {
			return false
		}
		lower := strings.ToLower(strings.TrimSpace(a))
		switch {
		case lower == "--agent" || lower == "-agent":
			i++
		case lower == "--bundle" || lower == "-bundle" ||
			lower == "--bundle=true" || lower == "-bundle=true" ||
			lower == "--bundle=1" || lower == "-bundle=1":
			bundleFlag = true
		case lower == "--bundle=false" || lower == "-bundle=false" ||
			lower == "--bundle=0" || lower == "-bundle=0":
			bundleFlag = false
		case lower == "--bundle-out" || lower == "-bundle-out":
			if i+1 < len(rest) && strings.TrimSpace(rest[i+1]) != "" {
				bundleFlag = true
				i++
			}
		case strings.HasPrefix(lower, "--bundle-out=") || strings.HasPrefix(lower, "-bundle-out="):
			if idx := strings.IndexByte(a, '='); idx >= 0 && strings.TrimSpace(a[idx+1:]) != "" {
				bundleFlag = true
			}
		}
	}
	return bundleFlag
}

// shouldShowBundleHint reports whether fatal error output should include the concise
// one-line diagnostic bundle hint. Skips machine-readable JSON mode, help/version
// invocations, and commands that already requested a diagnostic bundle.
func shouldShowBundleHint(args []string) bool {
	if isJSONOutputMode(args) || isDoctorBundleMode(args) {
		return false
	}
	_, rest, err := cli.ExtractLeadingAgentFlag(args)
	if err != nil {
		return true
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "-h", "--help", "help", "-v", "-V", "--version", "version":
			return false
		}
		for _, a := range rest[1:] {
			if a == "-h" || a == "--help" {
				return false
			}
		}
	}
	return true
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
	_, rest, err := cli.ExtractLeadingAgentFlag(args)
	if err != nil || len(rest) == 0 {
		return true
	}
	switch rest[0] {
	case "-h", "--help", "help", "-v", "-V", "--version", "version", "uninstall":
		return false
	}
	for _, a := range rest[1:] {
		if a == "-h" || a == "--help" {
			return false
		}
	}
	return true
}
