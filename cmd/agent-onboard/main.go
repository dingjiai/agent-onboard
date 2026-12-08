package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/cli"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"golang.org/x/term"
)

const (
	exitInterrupted           = 130
	defaultCommitGuardTimeout = 2 * time.Second
)

var (
	version = "0.1.0-dev"
	commit  = "none"
	date    = "unknown"
)

type runDeps struct {
	stdin                 io.Reader
	stdout                io.Writer
	stderr                io.Writer
	stdoutIsTTY           func() bool
	enableUTF8            func() func()
	disableQuickEdit      func() func()
	pauseBeforeExit       func(io.Reader, io.Writer)
	notifySignals         func(chan<- os.Signal)
	stopSignals           func(chan<- os.Signal)
	forceExit             func(int)
	commitGuardTimeout    time.Duration
	setCommitGuardHooks   func(enter, exit func())
	parseInvocation       func(args []string) (cli.Invocation, error)
	setDeferredExitHook   func(register func(fn func()))
	takePendingSelfDelete func() func()
	initPrinter           func(args []string) (*ui.Printer, func())
	runApp                func(ctx context.Context, printer *ui.Printer, args []string) error
}

// newDefaultRegistry wires all concrete AI coding agent adapters at the Composition Root
// (Codex CLI first as default, followed by Claude Code).
func newDefaultRegistry() *agent.Registry {
	return agent.NewRegistry(codex.New(), claude.New())
}

func defaultRunDeps() runDeps {
	var (
		parseMu    sync.Mutex
		hasCached  bool
		cachedArgs []string
		cachedInv  cli.Invocation
		cachedErr  error
	)
	parseOnce := func(args []string) (cli.Invocation, error) {
		parseMu.Lock()
		defer parseMu.Unlock()
		if hasCached && slices.Equal(cachedArgs, args) {
			return cachedInv, cachedErr
		}
		inv, err := cli.Parse(args)
		if !hasCached {
			hasCached = true
			if args != nil {
				cachedArgs = slices.Clone(args)
			}
			cachedInv = inv
			cachedErr = err
		}
		return inv, err
	}

	return runDeps{
		stdin:                 os.Stdin,
		stdout:                os.Stdout,
		stderr:                os.Stderr,
		stdoutIsTTY:           func() bool { return term.IsTerminal(int(os.Stdout.Fd())) },
		enableUTF8:            ui.EnableUTF8Console,
		disableQuickEdit:      ui.DisableQuickEdit,
		pauseBeforeExit:       ui.PauseBeforeExit,
		notifySignals:         func(ch chan<- os.Signal) { signal.Notify(ch, os.Interrupt, syscall.SIGTERM) },
		stopSignals:           signal.Stop,
		forceExit:             os.Exit,
		commitGuardTimeout:    defaultCommitGuardTimeout,
		setCommitGuardHooks:   config.SetCommitGuardHooks,
		parseInvocation:       parseOnce,
		setDeferredExitHook:   install.SetDeferredExitHook,
		takePendingSelfDelete: install.TakePendingSelfDelete,
		initPrinter: func(args []string) (*ui.Printer, func()) {
			appHome, appHomeErr := state.AppHome()
			inv, _ := parseOnce(args)

			printer := ui.NewPrinter(os.Stdin, os.Stdout, os.Stderr)
			if inv.EnableDiagLog && appHomeErr == nil {
				if logger, lErr := ui.NewDiagLogger(filepath.Join(appHome, "logs"), ui.DefaultMaxDiagLogFiles); lErr == nil {
					printer.Logger = logger
					logger.Log("start", fmt.Sprintf("agent-onboard %s args=%d", version, len(args)))
				}
			}
			return printer, printer.CloseLogger
		},
		runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
			inv, err := parseOnce(args)
			if err != nil {
				return err
			}
			app := &cli.App{
				Engine: &engine.Engine{
					Version:  version,
					UI:       printer,
					Registry: newDefaultRegistry(),
				},
				Commit: commit,
				Date:   date,
			}
			return app.RunInvocation(ctx, inv)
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
	parseFn := deps.parseInvocation
	if parseFn == nil {
		parseFn = cli.Parse
	}
	inv, _ := parseFn(args)

	setCommitHooks := deps.setCommitGuardHooks
	if setCommitHooks == nil {
		setCommitHooks = config.SetCommitGuardHooks
	}
	setCommitHooks(cli.AcquireCommitGuard, cli.ReleaseCommitGuard)
	defer setCommitHooks(nil, nil)

	setHook := deps.setDeferredExitHook
	if setHook == nil {
		setHook = install.SetDeferredExitHook
	}
	takePending := deps.takePendingSelfDelete
	if takePending == nil {
		takePending = install.TakePendingSelfDelete
	}

	// Register the post-PauseBeforeExit self-delete collector as the OUTERMOST defer so any
	// detached Windows `.exe` reaper scheduled during Quick Menu `[4] 卸载` is strictly held
	// until AFTER `PauseBeforeExit("按回车键退出...")` and `restoreUTF8` complete (`RT-NEW-1`, `UCI-8`).
	var (
		deferredMu  sync.Mutex
		deferredFns []func()
	)
	setHook(func(fn func()) {
		if fn == nil {
			return
		}
		deferredMu.Lock()
		deferredFns = append(deferredFns, fn)
		deferredMu.Unlock()
	})
	runDeferredSelfDelete := sync.OnceFunc(func() {
		pending := takePending()
		setHook(nil)
		deferredMu.Lock()
		fns := deferredFns
		deferredFns = nil
		deferredMu.Unlock()
		for _, fn := range fns {
			fn()
		}
		if pending != nil {
			pending()
		}
	})
	defer runDeferredSelfDelete()

	restoreUTF8 := func() {}
	if deps.stdoutIsTTY != nil && deps.stdoutIsTTY() && deps.enableUTF8 != nil {
		if fn := deps.enableUTF8(); fn != nil {
			restoreUTF8 = sync.OnceFunc(fn)
		}
	}
	defer restoreUTF8()

	restoreConsole := func() {}
	if !inv.JSONMode && deps.disableQuickEdit != nil {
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

	guardTimeout := deps.commitGuardTimeout
	if guardTimeout <= 0 {
		guardTimeout = defaultCommitGuardTimeout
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
		// Second interrupt: allow any in-flight atomic manifest/config commit up to guardTimeout (2s)
		// to finish cleanly (`UCI-3`), then restore console, codepage, and diag log before immediate exit.
		select {
		case <-sigCh:
			cli.WaitForCommitGuard(guardTimeout)
			restoreConsole()
			restoreUTF8()
			closeLogger()
			runDeferredSelfDelete()
			if deps.forceExit != nil {
				deps.forceExit(exitInterrupted)
			}
		case <-done:
			return
		}
	}()

	var err error
	if deps.runApp != nil {
		err = deps.runApp(ctx, printer, args)
	}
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
		if inv.ShowBundleHint && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(deps.stderr, "\n  如需协助排障，可运行 agent-onboard doctor --bundle 在桌面生成脱敏诊断包。")
		}
	}

	closeLogger()
	restoreConsole()
	if !inv.JSONMode && ctx.Err() == nil && deps.pauseBeforeExit != nil {
		deps.pauseBeforeExit(deps.stdin, deps.stdout)
	}

	if err != nil {
		var ue *ui.UserError
		if (!errors.As(err, &ue) || ue.ExitCode == 0) && errors.Is(err, context.Canceled) {
			return exitInterrupted
		}
	}
	return ui.ErrorExitCode(err)
}
