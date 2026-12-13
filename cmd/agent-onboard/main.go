package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/cli"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"golang.org/x/term"
)

const (
	exitInterrupted = 130
	envGUIWorker    = "AGENT_ONBOARD_GUI_WORKER"
)

var (
	version = "0.2.0-dev"
	commit  = "none"
	date    = "unknown"
)

type runDeps struct {
	stdin                 io.Reader
	stdout                io.Writer
	stderr                io.Writer
	stdoutIsTTY           func() bool
	detectLocale          func() string
	enableUTF8            func() func()
	enableVT              func() func()
	disableQuickEdit      func() func()
	shouldAutoGUI         func() bool
	detachGUI             func() (bool, error)
	isGUIWorker           func() bool
	showErrorBox          func(title, message string)
	pauseBeforeExit       func(io.Reader, io.Writer)
	notifySignals         func(chan<- os.Signal)
	stopSignals           func(chan<- os.Signal)
	forceExit             func(int)
	parseInvocation       func(args []string) (cli.Invocation, error)
	setDeferredExitHook   func(register func(fn func()))
	takePendingSelfDelete func() func()
	initPrinter           func(inv cli.Invocation, args []string) (*ui.Printer, func())
	runApp                func(ctx context.Context, printer *ui.Printer, inv cli.Invocation, parseErr error) error
}

// newDefaultRegistry wires all concrete first-class AI target adapters at the Composition Root.
func newDefaultRegistry() *agent.Registry {
	return agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI(), antigravity.NewCLI())
}

func defaultRunDeps() runDeps {
	return runDeps{
		stdin:            os.Stdin,
		stdout:           os.Stdout,
		stderr:           os.Stderr,
		stdoutIsTTY:      func() bool { return term.IsTerminal(int(os.Stdout.Fd())) },
		detectLocale:     i18n.DetectLocale,
		enableUTF8:       ui.EnableUTF8Console,
		enableVT:         ui.EnableVirtualTerminal,
		disableQuickEdit: ui.DisableQuickEdit,
		shouldAutoGUI: func() bool {
			if os.Getenv("AGENT_ONBOARD_CLI") == "1" {
				return false
			}
			if strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT")) != "" {
				return false
			}
			return ui.ShouldPauseOnExit()
		},
		detachGUI:             detachGUIWorker,
		isGUIWorker:           func() bool { return os.Getenv(envGUIWorker) == "1" },
		showErrorBox:          ui.ShowErrorMessageBox,
		pauseBeforeExit:       ui.PauseBeforeExit,
		notifySignals:         func(ch chan<- os.Signal) { signal.Notify(ch, os.Interrupt, syscall.SIGTERM) },
		stopSignals:           signal.Stop,
		forceExit:             os.Exit,
		parseInvocation:       cli.Parse,
		setDeferredExitHook:   install.SetDeferredExitHook,
		takePendingSelfDelete: install.TakePendingSelfDelete,
		initPrinter: func(inv cli.Invocation, args []string) (*ui.Printer, func()) {
			printer := ui.NewPrinter(os.Stdin, os.Stdout, os.Stderr)
			if inv.EnableDiagLog {
				if appHome, err := state.AppHome(); err == nil {
					if logger, lErr := ui.NewDiagLogger(filepath.Join(appHome, "logs"), ui.DefaultMaxDiagLogFiles); lErr == nil {
						printer.Logger = logger
						logger.Log("start", fmt.Sprintf("agent-onboard %s args=%d", version, len(args)))
					}
				}
			}
			return printer, printer.CloseLogger
		},
		runApp: func(ctx context.Context, printer *ui.Printer, inv cli.Invocation, parseErr error) error {
			if parseErr != nil {
				return parseErr
			}
			app := &cli.App{
				Engine: &engine.Engine{
					Version:  version,
					UI:       printer,
					Registry: newDefaultRegistry(),
				},
				GUILauncher: func(ctx context.Context, eng *engine.Engine) error {
					return runGUIWorkbench(ctx, eng)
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
	if deps.detectLocale != nil {
		prevLocale := i18n.Current()
		i18n.Set(deps.detectLocale())
		defer i18n.Set(prevLocale)
	}

	parseFn := deps.parseInvocation
	if parseFn == nil {
		parseFn = cli.Parse
	}
	inv, parseErr := parseFn(args)

	autoGUI := parseErr == nil && inv.Command == cli.CommandDefault && !inv.ForceCLI && deps.shouldAutoGUI != nil && deps.shouldAutoGUI()
	isGUI := parseErr == nil && (inv.Command == cli.CommandGUI || autoGUI)
	guiWorker := deps.isGUIWorker != nil && deps.isGUIWorker()
	if isGUI && !guiWorker && deps.detachGUI != nil {
		if detached, detachErr := deps.detachGUI(); detachErr == nil && detached {
			return 0
		}
	}
	if autoGUI {
		inv = cli.Invocation{Command: cli.CommandGUI, EnableDiagLog: inv.EnableDiagLog, ShowBundleHint: false}
		parseErr = nil
	}
	if guiWorker {
		detect.CaptureOrigExeFromEnv()
		cleanupStaleOldBinary()
	}

	setHook := deps.setDeferredExitHook
	if setHook == nil {
		setHook = install.SetDeferredExitHook
	}
	takePending := deps.takePendingSelfDelete
	if takePending == nil {
		takePending = install.TakePendingSelfDelete
	}

	var deferredHookFn atomic.Pointer[func()]
	setHook(func(fn func()) {
		if fn != nil {
			f := fn
			deferredHookFn.Store(&f)
		}
	})
	runDeferredSelfDelete := sync.OnceFunc(func() {
		pending := takePending()
		setHook(nil)
		if fnPtr := deferredHookFn.Swap(nil); fnPtr != nil && *fnPtr != nil {
			(*fnPtr)()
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

	restoreVT := func() {}
	if !inv.JSONMode && deps.stdoutIsTTY != nil && deps.stdoutIsTTY() && deps.enableVT != nil {
		if fn := deps.enableVT(); fn != nil {
			restoreVT = sync.OnceFunc(fn)
		}
	}
	defer restoreVT()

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
		printer, closeFn = deps.initPrinter(inv, args)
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
		select {
		case <-sigCh:
			ui.RestoreActiveTerminalState()
			restoreConsole()
			restoreVT()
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
		err = deps.runApp(ctx, printer, inv, parseErr)
	}
	if err != nil {
		var secrets []string
		if printer != nil {
			secrets = printer.Secrets()
			if printer.Logger != nil {
				printer.Logger.Log("error", err.Error(), secrets...)
			}
		}
		if guiWorker && deps.showErrorBox != nil {
			deps.showErrorBox(
				i18n.T("agent-onboard 启动失败", "agent-onboard Failed to Start"),
				redact.ScrubLogText(err.Error(), secrets...),
			)
		} else {
			ui.RenderError(deps.stderr, err, secrets...)
			if logPath := printer.LogPath(); logPath != "" {
				if _, statErr := os.Stat(logPath); statErr == nil {
					fmt.Fprintf(deps.stderr, i18n.T("\n  诊断日志（已脱敏）：%s\n", "\n  Diagnostic log (redacted): %s\n"), logPath)
				}
			}
			if inv.ShowBundleHint && !errors.Is(err, context.Canceled) {
				fmt.Fprintln(deps.stderr, i18n.T(
					"\n  如需协助排障，可运行 agent-onboard doctor --bundle 在桌面生成脱敏诊断包。",
					"\n  For troubleshooting, run `agent-onboard doctor --bundle` to export a redacted diagnostic bundle to your Desktop.",
				))
			}
		}
	}

	closeLogger()
	restoreConsole()
	skipPause := guiWorker || (isGUI && err == nil) || (err == nil && printer != nil && printer.SkipExitPause)
	if !inv.JSONMode && !skipPause && ctx.Err() == nil && deps.pauseBeforeExit != nil {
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
