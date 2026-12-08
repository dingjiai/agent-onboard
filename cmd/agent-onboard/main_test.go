package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/cli"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var mainAmbientEnvVars = []string{
	"AGENT_ONBOARD_API_KEY",
	"OPENAI_API_KEY",
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
	"AGENT_ONBOARD_AGENT",
}

func TestMain(m *testing.M) {
	for _, k := range mainAmbientEnvVars {
		_ = os.Setenv(k, "")
	}
	os.Exit(m.Run())
}

type mainMemPathStore struct{ val string }

func (m *mainMemPathStore) Get() (string, error) { return m.val, nil }
func (m *mainMemPathStore) Set(v string) error   { m.val = v; return nil }

func TestInspectInvocationJSONModeDiagLogAndBundleHint(t *testing.T) {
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
		{[]string{"doctor", "--json=t"}, true, false, false},
		{[]string{"doctor", "--json=false"}, false, true, true},
		{[]string{"doctor", "--json=f"}, false, true, true},
		{[]string{"doctor", "--json", "--help"}, false, false, false},
		{[]string{"doctor", "--json", "-help"}, false, false, false},
		{[]string{"doctor", "--json", "--help=true"}, false, false, false},
		{[]string{"doctor", "--json", "-h=true"}, false, false, false},
		{[]string{"doctor", "--bundle", "--help"}, false, false, false},
		{[]string{"doctor", "-h"}, false, false, false},
		{[]string{"doctor", "--", "--json"}, false, true, true},
		{[]string{"doctor", "extra", "--json"}, false, true, true},
		{[]string{"doctor", "--bundle-out", "-h"}, false, true, false},
		{[]string{"install", "--help"}, false, false, false},
		{[]string{"--help"}, false, false, false},
		{[]string{"-help"}, false, false, false},
		{[]string{"--help=true"}, false, false, false},
		{[]string{"help"}, false, false, false},
		{[]string{"uninstall", "--yes"}, false, false, true},
		{[]string{"uninstall", "--unknown-flag"}, false, false, true},
		{[]string{"--version"}, false, false, false},
		{[]string{"-version"}, false, false, false},
		{[]string{"version"}, false, false, false},
		{[]string{"--agent", "claude", "doctor", "--json"}, true, false, false},
		{[]string{"--agent=claude", "doctor", "--json", "--bundle"}, true, false, false},
		{[]string{"doctor", "--agent", "claude", "--json"}, true, false, false},
		{[]string{"doctor", "--agent", "--json"}, false, true, true},
		{[]string{"--agent", "claude", "doctor", "--bundle"}, false, true, false},
		{[]string{"--agent", "claude", "uninstall", "--yes"}, false, false, true},
		{[]string{"--agent", "claude", "--help"}, false, false, false},
		{[]string{"configure", "--apikey=my-secret"}, false, false, false},
	}

	for _, tc := range cases {
		inv := cli.InspectInvocation(tc.args)
		if inv.JSONMode != tc.wantJSON {
			t.Fatalf("InspectInvocation(%v).JSONMode = %v, want %v", tc.args, inv.JSONMode, tc.wantJSON)
		}
		if inv.EnableDiagLog != tc.wantDiagLog {
			t.Fatalf("InspectInvocation(%v).EnableDiagLog = %v, want %v", tc.args, inv.EnableDiagLog, tc.wantDiagLog)
		}
		if inv.ShowBundleHint != tc.wantHint {
			t.Fatalf("InspectInvocation(%v).ShowBundleHint = %v, want %v", tc.args, inv.ShowBundleHint, tc.wantHint)
		}
	}
}

func TestCompositionRootDefaultRegistryAndSinglePassParse(t *testing.T) {
	reg := newDefaultRegistry()
	if reg == nil {
		t.Fatal("expected non-nil default agent.Registry")
	}
	wantIDs := []string{"codex", "claude"}
	if got := reg.IDs(); !reflect.DeepEqual(got, wantIDs) {
		t.Fatalf("newDefaultRegistry().IDs() = %v, want %v", got, wantIDs)
	}
	if def := reg.Default(); def == nil || def.Meta().ID != "codex" {
		t.Fatalf("expected default adapter codex, got %v", def)
	}

	// Verify runWithDeps + defaultRunDeps executes cli.Parse only once across lifecycle + dispatch.
	appHome := t.TempDir()
	t.Setenv("AGENT_ONBOARD_HOME", appHome)
	t.Setenv("AGENT_ONBOARD_NO_PAUSE", "1")

	deps := defaultRunDeps()
	var out, errOut bytes.Buffer
	deps.stdin = strings.NewReader("")
	deps.stdout = &out
	deps.stderr = &errOut
	deps.stdoutIsTTY = func() bool { return false }
	deps.enableUTF8 = func() func() { return func() {} }
	deps.disableQuickEdit = func() func() { return func() {} }
	deps.pauseBeforeExit = func(io.Reader, io.Writer) {}

	origParse := deps.parseInvocation
	var parseCalls atomic.Int32
	deps.parseInvocation = func(args []string) (cli.Invocation, error) {
		parseCalls.Add(1)
		return origParse(args)
	}
	deps.initPrinter = func(args []string) (*ui.Printer, func()) {
		inv, _ := origParse(args)
		p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		if inv.EnableDiagLog {
			t.Fatalf("expected EnableDiagLog=false for --version")
		}
		return p, p.CloseLogger
	}

	if code := runWithDeps([]string{"--version"}, deps); code != 0 {
		t.Fatalf("runWithDeps(--version) = %d, want 0 (stderr=%s)", code, errOut.String())
	}
	if parseCalls.Load() != 1 {
		t.Fatalf("expected parseInvocation called once by runWithDeps, got %d", parseCalls.Load())
	}
	if !strings.Contains(out.String(), "agent-onboard ") {
		t.Fatalf("expected version output on stdout, got %q", out.String())
	}
}

func TestExplorerDoubleClickUninstallPostPauseSelfDeleteOrder(t *testing.T) {
	t.Cleanup(func() { install.SetDeferredExitHook(nil) })

	for _, k := range mainAmbientEnvVars {
		t.Setenv(k, "")
	}

	root := t.TempDir()
	appHome := filepath.Join(root, "agent-onboard")
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	installedExe := filepath.Join(binDir, "agent-onboard.exe")
	if err := os.WriteFile(installedExe, []byte("self-installed-exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	codexHome := filepath.Join(root, "codex-home")
	claudeHome := filepath.Join(root, "claude-home")
	if err := os.MkdirAll(claudeHome, 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed a managed Codex configuration and state.json so Explorer double-click (`args == nil`)
	// enters the Quick Menu and selects `[4] 还原配置并彻底卸载`.
	cw, err := codex.New().Config(agent.RuntimeDeps{ConfigHomeOverride: codexHome})
	if err != nil {
		t.Fatalf("codex writer: %v", err)
	}
	if _, err := cw.Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-doubleclick-uninstall-123456",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}

	st := state.New("0.1.5-test")
	st.ManagedBinDir = binDir
	if err := state.Save(appHome, st); err != nil {
		t.Fatalf("save state: %v", err)
	}

	var (
		mu             sync.Mutex
		events         []string
		registeredHook func(fn func())
	)
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	var out, errOut bytes.Buffer
	// Input "4\ny\n" drives Quick Menu `[4] 卸载` + confirmation `y`.
	menuInput := strings.NewReader("4\ny\n")
	pauseInput := strings.NewReader("\n")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	deps := runDeps{
		stdin:            pauseInput,
		stdout:           &out,
		stderr:           &errOut,
		stdoutIsTTY:      func() bool { return true },
		enableUTF8:       func() func() { return func() {} },
		disableQuickEdit: func() func() { return func() {} },
		notifySignals:    func(chan<- os.Signal) {},
		stopSignals:      func(chan<- os.Signal) {},
		forceExit:        func(code int) { t.Errorf("unexpected forceExit(%d)", code) },
		setDeferredExitHook: func(register func(fn func())) {
			registeredHook = register
			install.SetDeferredExitHook(register)
		},
		takePendingSelfDelete: install.TakePendingSelfDelete,
		initPrinter: func(args []string) (*ui.Printer, func()) {
			p := ui.NewPrinter(menuInput, &out, &errOut)
			p.IsTTYFunc = func() bool { return true }
			return p, p.CloseLogger
		},
		pauseBeforeExit: func(in io.Reader, w io.Writer) {
			// Verify self-delete reaper has NOT fired while blocked at "按回车键退出..."!
			mu.Lock()
			for _, ev := range events {
				if ev == "3_DeferredSelfDeleteExecuted" {
					t.Errorf("self-delete reaper executed prematurely before PauseBeforeExit returned: %v", events)
				}
			}
			mu.Unlock()
			_, _ = io.ReadAll(in)
			record("2_PauseBeforeExitReturned")
		},
		runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
			app := &cli.App{
				Engine: &engine.Engine{
					Version:            "0.1.5-test",
					UI:                 printer,
					Registry:           newDefaultRegistry(),
					AppHome:            appHome,
					CodexHome:          codexHome,
					ClaudeHome:         claudeHome,
					PathStore:          &mainMemPathStore{val: binDir},
					MachinePathStore:   &mainMemPathStore{},
					ProxyOverride:      &direct,
					EnvAuditFn:         func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
					ExePathFn:          func() (string, error) { return installedExe, nil },
					DoubleClickCheckFn: func() bool { return true },
					DeferredSelfDeleteFn: func(_, _, _ string) error {
						if registeredHook == nil {
							return errors.New("expected SetDeferredExitHook registered before runApp")
						}
						registeredHook(func() {
							record("3_DeferredSelfDeleteExecuted")
						})
						return nil
					},
				},
			}
			runErr := app.Run(ctx, args)
			if runErr == nil {
				record("1_UninstallCompleted")
			}
			return runErr
		},
	}

	// Explorer double-click passes zero CLI arguments (`args == nil`).
	if code := runWithDeps(nil, deps); code != 0 {
		t.Fatalf("runWithDeps(nil) exit code = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, out.String(), errOut.String())
	}

	wantOrder := []string{
		"1_UninstallCompleted",
		"2_PauseBeforeExitReturned",
		"3_DeferredSelfDeleteExecuted",
	}
	mu.Lock()
	gotOrder := append([]string(nil), events...)
	mu.Unlock()
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("Explorer double-click uninstall lifecycle order = %v, want %v", gotOrder, wantOrder)
	}
	if pending := install.TakePendingSelfDelete(); pending != nil {
		t.Fatalf("expected no residual pending self-delete closure after runWithDeps returned")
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
	t.Run("first Ctrl+C cancels ctx, skips PauseBeforeExit, and returns exit code 130", func(t *testing.T) {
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

		if code := runWithDeps([]string{"install"}, deps); code != 130 {
			t.Fatalf("expected exit code 130 on canceled run, got %d", code)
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

	t.Run("second Ctrl+C waits for active EnterCommitGuard within grace window before forceExit", func(t *testing.T) {
		var mu sync.Mutex
		var events []string
		record := func(ev string) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}

		var sigCh chan<- os.Signal
		sigReady := make(chan struct{})
		forced := make(chan int, 1)
		var out, errOut bytes.Buffer

		deps := runDeps{
			stdin:              &bytes.Buffer{},
			stdout:             &out,
			stderr:             &errOut,
			stdoutIsTTY:        func() bool { return true },
			commitGuardTimeout: 500 * time.Millisecond,
			enableUTF8:         func() func() { return func() { record("restoreUTF8") } },
			disableQuickEdit:   func() func() { return func() { record("restoreConsole") } },
			initPrinter: func(args []string) (*ui.Printer, func()) {
				return ui.NewPrinter(&bytes.Buffer{}, &out, &errOut), func() { record("closeLogger") }
			},
			pauseBeforeExit: func(_ io.Reader, _ io.Writer) {},
			notifySignals: func(ch chan<- os.Signal) {
				sigCh = ch
				close(sigReady)
			},
			stopSignals: func(chan<- os.Signal) {},
			forceExit: func(code int) {
				record("forceExit")
				forced <- code
			},
			runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
				<-sigReady
				releaseCommit := cli.EnterCommitGuard()
				defer releaseCommit()

				sigCh <- os.Interrupt
				<-ctx.Done()
				sigCh <- os.Interrupt

				time.Sleep(40 * time.Millisecond)
				record("commitCompleted")
				releaseCommit()

				select {
				case <-time.After(time.Second):
					return errors.New("timed out waiting for forceExit after commit release")
				case code := <-forced:
					forced <- code
					return context.Canceled
				}
			},
		}

		_ = runWithDeps([]string{"configure"}, deps)

		select {
		case code := <-forced:
			if code != 130 {
				t.Fatalf("forceExit code = %d, want 130", code)
			}
		default:
			t.Fatalf("expected forceExit(130)")
		}

		want := []string{"commitCompleted", "restoreConsole", "restoreUTF8", "closeLogger", "forceExit"}
		mu.Lock()
		got := append([]string(nil), events...)
		mu.Unlock()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("2nd-Ctrl+C commit guard order = %v, want %v", got, want)
		}
	})

	t.Run("second Ctrl+C enforces bounded timeout when commit guard hangs", func(t *testing.T) {
		releaseStuck := cli.EnterCommitGuard()
		defer releaseStuck()

		var sigCh chan<- os.Signal
		sigReady := make(chan struct{})
		forced := make(chan int, 1)
		var out, errOut bytes.Buffer

		deps := runDeps{
			stdin:              &bytes.Buffer{},
			stdout:             &out,
			stderr:             &errOut,
			stdoutIsTTY:        func() bool { return false },
			commitGuardTimeout: 35 * time.Millisecond,
			enableUTF8:         func() func() { return func() {} },
			disableQuickEdit:   func() func() { return func() {} },
			initPrinter: func(args []string) (*ui.Printer, func()) {
				return ui.NewPrinter(&bytes.Buffer{}, &out, &errOut), func() {}
			},
			pauseBeforeExit: func(_ io.Reader, _ io.Writer) {},
			notifySignals: func(ch chan<- os.Signal) {
				sigCh = ch
				close(sigReady)
			},
			stopSignals: func(chan<- os.Signal) {},
			forceExit: func(code int) {
				forced <- code
			},
			runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
				<-sigReady
				sigCh <- os.Interrupt
				<-ctx.Done()
				sigCh <- os.Interrupt
				select {
				case code := <-forced:
					forced <- code
					return context.Canceled
				case <-time.After(time.Second):
					return errors.New("2nd Ctrl+C deadlocked on stuck commit guard")
				}
			},
		}

		_ = runWithDeps([]string{"configure"}, deps)
		select {
		case code := <-forced:
			if code != 130 {
				t.Fatalf("forceExit code = %d, want 130", code)
			}
		default:
			t.Fatalf("expected forceExit(130) after commit guard timeout")
		}
	})

	t.Run("second Ctrl+C waits for live config.CommitMultiFileTx via wired SetCommitGuardHooks", func(t *testing.T) {
		codexHome := t.TempDir()
		cw, err := codex.New().Config(agent.RuntimeDeps{ConfigHomeOverride: codexHome})
		if err != nil {
			t.Fatalf("codex writer: %v", err)
		}

		var (
			mu     sync.Mutex
			events []string
		)
		record := func(ev string) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}

		var sigCh chan<- os.Signal
		sigReady := make(chan struct{})
		enteredCommit := make(chan struct{})
		allowFinishCommit := make(chan struct{})
		forced := make(chan int, 1)
		var out, errOut bytes.Buffer

		deps := runDeps{
			stdin:              &bytes.Buffer{},
			stdout:             &out,
			stderr:             &errOut,
			stdoutIsTTY:        func() bool { return true },
			commitGuardTimeout: time.Second,
			setCommitGuardHooks: func(enter, exit func()) {
				if enter == nil && exit == nil {
					config.SetCommitGuardHooks(nil, nil)
					return
				}
				var enterOnce, exitOnce sync.Once
				config.SetCommitGuardHooks(func() {
					if enter != nil {
						enter()
					}
					enterOnce.Do(func() {
						close(enteredCommit)
						<-allowFinishCommit
					})
				}, func() {
					exitOnce.Do(func() {
						if _, statErr := os.Stat(filepath.Join(cw.BackupDir(), config.ManifestFile)); statErr != nil {
							t.Errorf("commit guard released before manifest.json was written: %v", statErr)
						}
						record("liveCommitManifestFlushed")
					})
					if exit != nil {
						exit()
					}
				})
			},
			enableUTF8:       func() func() { return func() { record("restoreUTF8") } },
			disableQuickEdit: func() func() { return func() { record("restoreConsole") } },
			initPrinter: func(args []string) (*ui.Printer, func()) {
				return ui.NewPrinter(&bytes.Buffer{}, &out, &errOut), func() { record("closeLogger") }
			},
			pauseBeforeExit: func(_ io.Reader, _ io.Writer) {},
			notifySignals: func(ch chan<- os.Signal) {
				sigCh = ch
				close(sigReady)
			},
			stopSignals: func(chan<- os.Signal) {},
			forceExit: func(code int) {
				if _, statErr := os.Stat(filepath.Join(cw.BackupDir(), config.ManifestFile)); statErr != nil {
					t.Errorf("forceExit fired before manifest.json was written: %v", statErr)
				}
				record("forceExit")
				forced <- code
			},
			runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
				<-sigReady
				writeDone := make(chan error, 1)
				go func() {
					_, wErr := cw.Write(config.WriteOptions{
						BaseURL: "https://api.example.com/v1",
						APIKey:  "sk-live-commit-guard-123456",
						Model:   "gpt-5.4-codex",
					})
					writeDone <- wErr
				}()

				<-enteredCommit
				sigCh <- os.Interrupt
				<-ctx.Done()
				sigCh <- os.Interrupt
				time.Sleep(30 * time.Millisecond)
				close(allowFinishCommit)

				if wErr := <-writeDone; wErr != nil {
					return wErr
				}
				select {
				case code := <-forced:
					forced <- code
					return context.Canceled
				case <-time.After(time.Second):
					return errors.New("timed out waiting for forceExit after live CommitMultiFileTx")
				}
			},
		}

		_ = runWithDeps([]string{"configure"}, deps)
		select {
		case code := <-forced:
			if code != 130 {
				t.Fatalf("forceExit code = %d, want 130", code)
			}
		default:
			t.Fatalf("expected forceExit(130)")
		}

		want := []string{"liveCommitManifestFlushed", "restoreConsole", "restoreUTF8", "closeLogger", "forceExit"}
		mu.Lock()
		got := append([]string(nil), events...)
		mu.Unlock()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("live CommitMultiFileTx 2nd-Ctrl+C order = %v, want %v", got, want)
		}
	})
}

func TestRunWithDepsFatalErrorRendersRedactedLogPathAndBundleHint(t *testing.T) {
	logDir := filepath.Join(t.TempDir(), "logs")
	secret := "myNonSkRuntimeSecretValue778899"

	var out, errOut bytes.Buffer
	var logPath string
	deps := runDeps{
		stdin:            &bytes.Buffer{},
		stdout:           &out,
		stderr:           &errOut,
		stdoutIsTTY:      func() bool { return false },
		enableUTF8:       func() func() { return func() {} },
		disableQuickEdit: func() func() { return func() {} },
		pauseBeforeExit:  func(io.Reader, io.Writer) {},
		notifySignals:    func(chan<- os.Signal) {},
		stopSignals:      func(chan<- os.Signal) {},
		initPrinter: func(args []string) (*ui.Printer, func()) {
			p := ui.NewPrinter(&bytes.Buffer{}, &out, &errOut)
			logger, err := ui.NewDiagLogger(logDir, 3)
			if err != nil {
				t.Fatalf("NewDiagLogger: %v", err)
			}
			p.Logger = logger
			logPath = logger.Path()
			return p, p.CloseLogger
		},
		runApp: func(ctx context.Context, printer *ui.Printer, args []string) error {
			printer.RegisterSecret(secret)
			return &ui.UserError{
				Title:    "模拟网关鉴权失败",
				Cause:    "上游拒绝了凭证 " + secret,
				ExitCode: ui.ExitEnvBlocked,
			}
		},
	}

	code := runWithDeps([]string{"configure"}, deps)
	if code != ui.ExitEnvBlocked {
		t.Fatalf("exit code = %d, want %d", code, ui.ExitEnvBlocked)
	}
	rendered := errOut.String()
	if strings.Contains(rendered, secret) {
		t.Fatalf("stderr leaked registered secret:\n%s", rendered)
	}
	if !strings.Contains(rendered, "诊断日志（已脱敏）："+logPath) {
		t.Fatalf("expected diagnostic log path in stderr:\n%s", rendered)
	}
	if !strings.Contains(rendered, "doctor --bundle") {
		t.Fatalf("expected bundle hint in stderr:\n%s", rendered)
	}

	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read diag log: %v", err)
	}
	if strings.Contains(string(rawLog), secret) {
		t.Fatalf("diagnostic log leaked registered secret:\n%s", string(rawLog))
	}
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
