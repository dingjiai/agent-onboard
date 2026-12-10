package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/cli"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestRunWithDepsDualModeDoubleClickAutoGUIAndForceCLI(t *testing.T) {
	t.Run("double-click zero-arg launches GUI, skips detach when non-detached, and skips PauseBeforeExit", func(t *testing.T) {
		var detachCalled, paused bool
		var gotCmd cli.CommandKind
		deps := runDeps{
			stdin:         strings.NewReader(""),
			stdout:        io.Discard,
			stderr:        io.Discard,
			stdoutIsTTY:   func() bool { return true },
			shouldAutoGUI: func() bool { return true },
			detachGUI:     func() (bool, error) { detachCalled = true; return false, nil },
			pauseBeforeExit: func(io.Reader, io.Writer) {
				paused = true
			},
			initPrinter: func(cli.Invocation, []string) (*ui.Printer, func()) {
				return ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard), func() {}
			},
			runApp: func(_ context.Context, _ *ui.Printer, inv cli.Invocation, parseErr error) error {
				if parseErr != nil {
					return parseErr
				}
				gotCmd = inv.Command
				return nil
			},
		}

		code := runWithDeps(nil, deps)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if !detachCalled {
			t.Fatalf("expected detachGUI() called on double-click auto-GUI")
		}
		if paused {
			t.Fatalf("expected pauseBeforeExit skipped in GUI mode")
		}
		if gotCmd != cli.CommandGUI {
			t.Fatalf("gotCmd = %q, want %q", gotCmd, cli.CommandGUI)
		}
	})

	t.Run("--cli forces CLI mode even when double-clicked", func(t *testing.T) {
		var detachCalled, paused bool
		var gotInv cli.Invocation
		deps := runDeps{
			stdin:         strings.NewReader(""),
			stdout:        io.Discard,
			stderr:        io.Discard,
			stdoutIsTTY:   func() bool { return true },
			shouldAutoGUI: func() bool { return true },
			detachGUI:     func() (bool, error) { detachCalled = true; return true, nil },
			pauseBeforeExit: func(io.Reader, io.Writer) {
				paused = true
			},
			initPrinter: func(cli.Invocation, []string) (*ui.Printer, func()) {
				return ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard), func() {}
			},
			runApp: func(_ context.Context, _ *ui.Printer, inv cli.Invocation, parseErr error) error {
				if parseErr != nil {
					return parseErr
				}
				gotInv = inv
				return nil
			},
		}

		code := runWithDeps([]string{"--cli"}, deps)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if detachCalled {
			t.Fatalf("expected detachGUI() NOT called when --cli is passed")
		}
		if !paused {
			t.Fatalf("expected pauseBeforeExit still runs in CLI mode")
		}
		if !gotInv.ForceCLI || gotInv.Command != cli.CommandDefault {
			t.Fatalf("gotInv = %+v, want ForceCLI=true Command=default", gotInv)
		}
	})

	t.Run("explicit gui subcommand parses and dispatches to GUILauncher", func(t *testing.T) {
		inv, err := cli.Parse([]string{"gui"})
		if err != nil {
			t.Fatalf("Parse(gui) err: %v", err)
		}
		if inv.Command != cli.CommandGUI {
			t.Fatalf("Command = %q, want gui", inv.Command)
		}
		var launched bool
		var out bytes.Buffer
		app := &cli.App{
			Out: &out,
		}
		app.GUILauncher = func(_ context.Context, _ *engine.Engine) error {
			launched = true
			return nil
		}
		if err := app.RunInvocation(context.Background(), inv); err != nil {
			t.Fatalf("RunInvocation(gui) err: %v", err)
		}
		if !launched {
			t.Fatalf("expected GUILauncher to be invoked")
		}
	})

	t.Run("gui with invalid flag does not detach GUI and returns non-zero exit code", func(t *testing.T) {
		var detachCalled bool
		var stderr bytes.Buffer
		deps := runDeps{
			stdin:       strings.NewReader(""),
			stdout:      io.Discard,
			stderr:      &stderr,
			stdoutIsTTY: func() bool { return false },
			detachGUI:   func() (bool, error) { detachCalled = true; return true, nil },
			initPrinter: func(cli.Invocation, []string) (*ui.Printer, func()) {
				return ui.NewPrinter(strings.NewReader(""), io.Discard, &stderr), func() {}
			},
			runApp: func(_ context.Context, _ *ui.Printer, _ cli.Invocation, parseErr error) error {
				return parseErr
			},
		}

		code := runWithDeps([]string{"gui", "--bad-flag"}, deps)
		if detachCalled {
			t.Fatalf("expected detachGUI() NOT called when gui flag parsing fails")
		}
		if code == 0 {
			t.Fatalf("expected non-zero exit code for gui --bad-flag, got 0")
		}
	})
}
