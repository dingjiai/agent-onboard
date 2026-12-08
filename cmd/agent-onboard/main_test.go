package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestIsJSONOutputModeDiagLogAndBundleHint(t *testing.T) {
	cases := []struct {
		args        []string
		wantJSON    bool
		wantDiagLog bool
		wantHint    bool
	}{
		{nil, false, true, true},
		{[]string{"install"}, false, true, true},
		{[]string{"configure"}, false, true, true},
		{[]string{"update"}, false, true, true},
		{[]string{"doctor"}, false, true, true},
		{[]string{"doctor", "--bundle"}, false, true, false},
		{[]string{"doctor", "-bundle"}, false, true, false},
		{[]string{"doctor", "--bundle=true"}, false, true, false},
		{[]string{"doctor", "--bundle=false"}, false, true, true},
		{[]string{"doctor", "--bundle-out", "diag.zip"}, false, true, false},
		{[]string{"doctor", "--bundle-out=diag.zip"}, false, true, false},
		{[]string{"doctor", "--json"}, true, false, false},
		{[]string{"doctor", "--json", "--bundle"}, true, false, false},
		{[]string{"doctor", "--bundle", "--json"}, true, false, false},
		{[]string{"doctor", "--json", "--bundle-out", "diag.zip"}, true, false, false},
		{[]string{"doctor", "--bundle-out", "--json"}, false, true, false},
		{[]string{"doctor", "-json"}, true, false, false},
		{[]string{"doctor", "--json=true"}, true, false, false},
		{[]string{"doctor", "--json=false"}, false, true, true},
		{[]string{"doctor", "--json", "--help"}, false, false, false},
		{[]string{"doctor", "--bundle", "--help"}, false, false, false},
		{[]string{"doctor", "-h"}, false, false, false},
		{[]string{"install", "--help"}, false, false, false},
		{[]string{"--help"}, false, false, false},
		{[]string{"help"}, false, false, false},
		{[]string{"uninstall", "--yes"}, false, false, true},
		{[]string{"--version"}, false, false, false},
		{[]string{"version"}, false, false, false},
		{[]string{"--agent", "claude", "doctor", "--json"}, true, false, false},
		{[]string{"--agent=claude", "doctor", "--json", "--bundle"}, true, false, false},
		{[]string{"doctor", "--agent", "claude", "--json"}, true, false, false},
		{[]string{"doctor", "--agent", "--json"}, false, true, true},
		{[]string{"--agent", "claude", "doctor", "--bundle"}, false, true, false},
		{[]string{"--agent", "claude", "uninstall", "--yes"}, false, false, true},
		{[]string{"--agent", "claude", "--help"}, false, false, false},
	}

	for _, tc := range cases {
		if got := isJSONOutputMode(tc.args); got != tc.wantJSON {
			t.Fatalf("isJSONOutputMode(%v) = %v, want %v", tc.args, got, tc.wantJSON)
		}
		if got := shouldEnableDiagLog(tc.args); got != tc.wantDiagLog {
			t.Fatalf("shouldEnableDiagLog(%v) = %v, want %v", tc.args, got, tc.wantDiagLog)
		}
		if got := shouldShowBundleHint(tc.args); got != tc.wantHint {
			t.Fatalf("shouldShowBundleHint(%v) = %v, want %v", tc.args, got, tc.wantHint)
		}
	}
}

func TestRunCleanupOrderAndGating(t *testing.T) {
	t.Run("interactive normal exit restores console before pause and UTF8 after pause", func(t *testing.T) {
		var mu sync.Mutex
		var events []string
		record := func(ev string) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}

		var out, errOut bytes.Buffer
		deps := runDeps{
			stdin:       &bytes.Buffer{},
			stdout:      &out,
			stderr:      &errOut,
			stdoutIsTTY: func() bool { return true },
			enableUTF8: func() func() {
				record("enableUTF8")
				return func() { record("restoreUTF8") }
			},
			disableQuickEdit: func() func() {
				record("disableQuickEdit")
				return func() { record("restoreConsole") }
			},
			initPrinter: func(args []string) (*ui.Printer, func()) {
				return ui.NewPrinter(&bytes.Buffer{}, &out, &errOut), func() { record("closeLogger") }
			},
			pauseBeforeExit: func(_ io.Reader, _ io.Writer) {
				record("pause")
			},
			notifySignals: func(chan<- os.Signal) {},
			stopSignals:   func(chan<- os.Signal) {},
			forceExit:     func(int) { t.Errorf("unexpected forceExit") },
			runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
				record("runApp")
				return nil
			},
		}

		if code := runWithDeps([]string{"doctor"}, deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}

		want := []string{
			"enableUTF8",
			"disableQuickEdit",
			"runApp",
			"closeLogger",
			"restoreConsole",
			"pause",
			"restoreUTF8",
		}
		if !reflect.DeepEqual(events, want) {
			t.Fatalf("events = %v, want %v", events, want)
		}
	})

	t.Run("jsonMode on TTY still enables UTF8 but skips QuickEdit and pause", func(t *testing.T) {
		var events []string
		var out, errOut bytes.Buffer
		deps := runDeps{
			stdin:       &bytes.Buffer{},
			stdout:      &out,
			stderr:      &errOut,
			stdoutIsTTY: func() bool { return true },
			enableUTF8: func() func() {
				events = append(events, "enableUTF8")
				return func() { events = append(events, "restoreUTF8") }
			},
			disableQuickEdit: func() func() {
				events = append(events, "disableQuickEdit")
				return func() { events = append(events, "restoreConsole") }
			},
			initPrinter: func(args []string) (*ui.Printer, func()) {
				return ui.NewPrinter(&bytes.Buffer{}, &out, &errOut), func() { events = append(events, "closeLogger") }
			},
			pauseBeforeExit: func(_ io.Reader, _ io.Writer) {
				events = append(events, "pause")
			},
			notifySignals: func(chan<- os.Signal) {},
			stopSignals:   func(chan<- os.Signal) {},
			runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
				events = append(events, "runApp")
				return nil
			},
		}

		if code := runWithDeps([]string{"doctor", "--json"}, deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}

		want := []string{"enableUTF8", "runApp", "closeLogger", "restoreUTF8"}
		if !reflect.DeepEqual(events, want) {
			t.Fatalf("events = %v, want %v", events, want)
		}
	})

	t.Run("non-TTY stdout skips EnableUTF8Console", func(t *testing.T) {
		utf8Called := false
		var out, errOut bytes.Buffer
		deps := runDeps{
			stdin:       &bytes.Buffer{},
			stdout:      &out,
			stderr:      &errOut,
			stdoutIsTTY: func() bool { return false },
			enableUTF8: func() func() {
				utf8Called = true
				return func() {}
			},
			disableQuickEdit: func() func() { return func() {} },
			initPrinter: func(args []string) (*ui.Printer, func()) {
				return ui.NewPrinter(&bytes.Buffer{}, &out, &errOut), func() {}
			},
			pauseBeforeExit: func(_ io.Reader, _ io.Writer) {},
			notifySignals:   func(chan<- os.Signal) {},
			stopSignals:     func(chan<- os.Signal) {},
			runApp:          func(ctx context.Context, printer *ui.Printer, args []string) error { return nil },
		}

		if code := runWithDeps([]string{"doctor"}, deps); code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
		if utf8Called {
			t.Fatalf("enableUTF8 should not be called when stdout is not a TTY")
		}
	})
}

func TestRunTwoStageSignalHandling(t *testing.T) {
	t.Run("first Ctrl+C cancels ctx and skips PauseBeforeExit", func(t *testing.T) {
		var sigCh chan<- os.Signal
		sigReady := make(chan struct{})
		paused := false
		var out, errOut bytes.Buffer

		deps := runDeps{
			stdin:            &bytes.Buffer{},
			stdout:           &out,
			stderr:           &errOut,
			stdoutIsTTY:      func() bool { return true },
			enableUTF8:       func() func() { return func() {} },
			disableQuickEdit: func() func() { return func() {} },
			initPrinter: func(args []string) (*ui.Printer, func()) {
				return ui.NewPrinter(&bytes.Buffer{}, &out, &errOut), func() {}
			},
			pauseBeforeExit: func(_ io.Reader, _ io.Writer) { paused = true },
			notifySignals: func(ch chan<- os.Signal) {
				sigCh = ch
				close(sigReady)
			},
			stopSignals: func(chan<- os.Signal) {},
			forceExit:   func(int) { t.Errorf("unexpected forceExit on single interrupt") },
			runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
				<-sigReady
				sigCh <- os.Interrupt
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(2 * time.Second):
					return errors.New("timed out waiting for ctx cancellation")
				}
			},
		}

		if code := runWithDeps([]string{"install"}, deps); code == 0 {
			t.Fatalf("expected non-zero exit code on canceled run")
		}
		if paused {
			t.Fatalf("PauseBeforeExit must be skipped when ctx is canceled")
		}
	})

	t.Run("second Ctrl+C while blocked restores console, UTF8, logger and calls forceExit(130)", func(t *testing.T) {
		var mu sync.Mutex
		var cleanupOrder []string
		record := func(ev string) {
			mu.Lock()
			cleanupOrder = append(cleanupOrder, ev)
			mu.Unlock()
		}

		var sigCh chan<- os.Signal
		sigReady := make(chan struct{})
		forced := make(chan int, 1)
		unblockApp := make(chan struct{})
		var out, errOut bytes.Buffer

		deps := runDeps{
			stdin:       &bytes.Buffer{},
			stdout:      &out,
			stderr:      &errOut,
			stdoutIsTTY: func() bool { return true },
			enableUTF8: func() func() {
				return func() { record("restoreUTF8") }
			},
			disableQuickEdit: func() func() {
				return func() { record("restoreConsole") }
			},
			initPrinter: func(args []string) (*ui.Printer, func()) {
				return ui.NewPrinter(&bytes.Buffer{}, &out, &errOut), func() { record("closeLogger") }
			},
			pauseBeforeExit: func(_ io.Reader, _ io.Writer) {
				t.Errorf("unexpected pauseBeforeExit after cancel")
			},
			notifySignals: func(ch chan<- os.Signal) {
				sigCh = ch
				close(sigReady)
			},
			stopSignals: func(chan<- os.Signal) {},
			forceExit: func(code int) {
				record("forceExit")
				forced <- code
				close(unblockApp)
			},
			runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
				<-sigReady
				// 1st Ctrl+C cancels ctx, but app simulates being stuck in a blocking syscall/read.
				sigCh <- os.Interrupt
				select {
				case <-ctx.Done():
				case <-time.After(2 * time.Second):
					return errors.New("timed out waiting for 1st interrupt")
				}
				// 2nd Ctrl+C must still be caught because 2nd select waits on <-done, not <-ctx.Done().
				sigCh <- os.Interrupt
				select {
				case <-unblockApp:
					return context.Canceled
				case <-time.After(2 * time.Second):
					return errors.New("timed out waiting for 2nd interrupt forceExit")
				}
			},
		}

		_ = runWithDeps([]string{"install"}, deps)

		select {
		case code := <-forced:
			if code != 130 {
				t.Fatalf("forceExit code = %d, want 130", code)
			}
		default:
			t.Fatalf("forceExit was not called on 2nd interrupt")
		}

		want := []string{"restoreConsole", "restoreUTF8", "closeLogger", "forceExit"}
		mu.Lock()
		got := append([]string(nil), cleanupOrder...)
		mu.Unlock()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("2nd-interrupt cleanup order = %v, want %v", got, want)
		}
	})
}

func TestDefaultInitPrinterDoesNotDeleteStaleOldBinaries(t *testing.T) {
	appHome := t.TempDir()
	t.Setenv("AGENT_ONBOARD_HOME", appHome)

	staleOld := filepath.Join(appHome, "bin", "agent-onboard.exe.old")
	if err := os.MkdirAll(filepath.Dir(staleOld), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleOld, []byte("rollback-backup"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, closeFn := defaultRunDeps().initPrinter([]string{"doctor", "--json"})
	if closeFn != nil {
		closeFn()
	}

	if _, err := os.Stat(staleOld); err != nil {
		t.Fatalf("initPrinter must not delete stale .old binaries outside instance lock: %v", err)
	}
}
