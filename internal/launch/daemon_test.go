package launch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestStopCodexDaemonBestEffort(t *testing.T) {
	t.Run("invokes_codex_app_server_daemon_stop_with_6s_timeout", func(t *testing.T) {
		var (
			called  int
			gotBin  string
			gotArgs []string
			hasDL   bool
			dlDelta time.Duration
		)
		reg := agent.NewRegistry(codex.New())
		r := &Runner{
			Registry: reg,
			AppHome:  t.TempDir(),
			TargetOS: "windows",
			DetectOpts: &detect.Options{
				LookToolFn: func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
					if bin == "codex" {
						return `C:\managed\codex.cmd`, "0.157.0", true
					}
					return "", "", false
				},
			},
			DaemonStopFn: func(ctx context.Context, bin string, args, _ []string) error {
				called++
				gotBin = bin
				gotArgs = append([]string(nil), args...)
				if dl, ok := ctx.Deadline(); ok {
					hasDL = true
					dlDelta = time.Until(dl)
				}
				return errors.New("daemon not running") // must be silently ignored
			},
		}

		r.StopCodexDaemonBestEffort(context.Background(), t.TempDir())

		if called != 1 {
			t.Fatalf("expected DaemonStopFn called once, got %d", called)
		}
		if gotBin != `C:\managed\codex.cmd` {
			t.Fatalf("got bin %q, want C:\\managed\\codex.cmd", gotBin)
		}
		wantArgs := []string{"app-server", "daemon", "stop"}
		if !slices.Equal(gotArgs, wantArgs) {
			t.Fatalf("got args %v, want %v", gotArgs, wantArgs)
		}
		if !hasDL || dlDelta <= 3*time.Second || dlDelta > 7*time.Second {
			t.Fatalf("expected ~6s deadline on stop context, hasDL=%v delta=%v", hasDL, dlDelta)
		}
	})

	t.Run("skips_when_codex_not_installed", func(t *testing.T) {
		called := 0
		reg := agent.NewRegistry(codex.New())
		r := &Runner{
			Registry: reg,
			AppHome:  t.TempDir(),
			TargetOS: "windows",
			DetectOpts: &detect.Options{
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
					return "", "", false
				},
			},
			DaemonStopFn: func(context.Context, string, []string, []string) error {
				called++
				return nil
			},
		}
		r.StopCodexDaemonBestEffort(context.Background(), t.TempDir())
		if called != 0 {
			t.Fatalf("expected DaemonStopFn not called when codex is missing, got %d", called)
		}
	})

	t.Run("short_circuits_0ms_when_no_daemon_artifacts_and_no_mock", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			addLock bool
		}{
			{name: "empty_codex_home", addLock: false},
			{name: "only_persistent_daemon_lock", addLock: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				codexHome := t.TempDir()
				if tc.addLock {
					lockPath := filepath.Join(codexHome, "app-server-daemon", "daemon.lock")
					if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				r := &Runner{
					Registry: agent.NewRegistry(codex.New()),
					AppHome:  t.TempDir(),
					TargetOS: "windows",
					DetectOpts: &detect.Options{
						LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
							t.Fatalf("LookToolFn must not be called when 0ms short-circuit triggers")
							return "", "", false
						},
					},
				}
				r.StopCodexDaemonBestEffort(context.Background(), codexHome)
			})
		}
	})

	t.Run("synchronous_completion_before_return", func(t *testing.T) {
		var finished atomic.Bool
		r := &Runner{
			Registry: agent.NewRegistry(codex.New()),
			AppHome:  t.TempDir(),
			TargetOS: "windows",
			DetectOpts: &detect.Options{
				LookToolFn: func(_ context.Context, bin string, _ []string, _ string) (string, string, bool) {
					if bin == "codex" {
						return `C:\managed\codex.cmd`, "0.177.1", true
					}
					return "", "", false
				},
			},
			DaemonStopFn: func(context.Context, string, []string, []string) error {
				time.Sleep(25 * time.Millisecond)
				finished.Store(true)
				return nil
			},
		}
		r.StopCodexDaemonBestEffort(context.Background(), t.TempDir())
		if !finished.Load() {
			t.Fatalf("expected StopCodexDaemonBestEffort to complete synchronously before returning")
		}
	})
}

func TestHasCodexDaemonArtifacts(t *testing.T) {
	emptyHome := t.TempDir()
	if hasCodexDaemonArtifacts(emptyHome) {
		t.Fatalf("expected false for empty codexHome")
	}

	lockOnlyHome := t.TempDir()
	lockPath := filepath.Join(lockOnlyHome, "app-server-daemon", "daemon.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, []byte("lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hasCodexDaemonArtifacts(lockOnlyHome) {
		t.Fatalf("expected false when only daemon.lock exists")
	}

	for _, rel := range []string{
		filepath.Join("app-server-daemon", "daemon.pid"),
		filepath.Join("app-server-daemon", "app-server.pid"),
		filepath.Join("app-server-control", "app-server-control.sock"),
	} {
		home := t.TempDir()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !hasCodexDaemonArtifacts(home) {
			t.Fatalf("expected true when %s exists", rel)
		}
	}
}

func TestResolveCodexBinFromEnv(t *testing.T) {
	t.Run("windows_skips_zero_byte_and_resolves_cmd_and_exe", func(t *testing.T) {
		dir1 := t.TempDir()
		dir2 := t.TempDir()
		// 0-byte codex.exe in dir1 must be skipped in favor of real codex.cmd in dir1.
		if err := os.WriteFile(filepath.Join(dir1, "codex.exe"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		wantCmd := filepath.Join(dir1, "codex.cmd")
		if err := os.WriteFile(wantCmd, []byte("@echo off\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir2, "codex.exe"), []byte("MZ"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := resolveCodexBinFromEnv("codex", "windows", []string{"PATH=" + dir1 + ";" + dir2})
		if got != filepath.Clean(wantCmd) {
			t.Fatalf("got %q, want %q", got, filepath.Clean(wantCmd))
		}

		// When dir2 is first, non-empty codex.exe wins.
		wantExe := filepath.Join(dir2, "codex.exe")
		got2 := resolveCodexBinFromEnv("codex", "windows", []string{"PATH=" + dir2 + ";" + dir1})
		if got2 != filepath.Clean(wantExe) {
			t.Fatalf("got %q, want %q", got2, filepath.Clean(wantExe))
		}
	})

	t.Run("unix_resolves_executable_and_skips_missing", func(t *testing.T) {
		dir := t.TempDir()
		wantBin := filepath.Join(dir, "codex")
		if err := os.WriteFile(wantBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		got := resolveCodexBinFromEnv("codex", "linux", []string{"PATH=" + dir})
		if got != filepath.Clean(wantBin) {
			t.Fatalf("got %q, want %q", got, filepath.Clean(wantBin))
		}
		if missing := resolveCodexBinFromEnv("codex", "linux", []string{"PATH=" + t.TempDir()}); missing != "" {
			t.Fatalf("expected empty string when missing, got %q", missing)
		}
	})
}

func TestLaunchChecksRequiredDepsMinVersion(t *testing.T) {
	newRunner := func(nodeProbe TargetProbe) (*Runner, *int) {
		launched := 0
		reg := agent.NewRegistry(claude.New())
		r := &Runner{
			Registry: reg,
			AppHome:  t.TempDir(),
			TargetOS: "windows",
			DesktopDirFn: func() (string, error) {
				return t.TempDir(), nil
			},
			DetectOpts: &detect.Options{
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "claude" {
						return `C:\managed\claude.cmd`, "2.1.76", true
					}
					return "", "", false
				},
			},
			ProbeComponentFn: func(_ context.Context, componentID string) TargetProbe {
				if componentID == catalog.ComponentNode {
					return nodeProbe
				}
				return TargetProbe{Installed: true, Version: "2.1.76", Location: `C:\managed\claude.cmd`}
			},
			LaunchWorkspaceFn: func(WorkspaceLaunchRequest) error {
				launched++
				return nil
			},
		}
		return r, &launched
	}

	t.Run("rejects_missing_required_dep", func(t *testing.T) {
		r, launched := newRunner(TargetProbe{Installed: false})
		_, err := r.LaunchWorkspace(context.Background(), catalog.ComponentClaudeCLI)
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError when node is missing, got %v", err)
		}
		if *launched != 0 {
			t.Fatalf("must not launch when required dep is missing")
		}
	})

	t.Run("rejects_outdated_required_dep", func(t *testing.T) {
		r, launched := newRunner(TargetProbe{Installed: true, Version: "20.19.0", Location: `C:\node\node.exe`})
		_, err := r.LaunchClient(context.Background(), "", catalog.ComponentClaudeCLI, false)
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError when node 20.19.0 < 22.0.0, got %v", err)
		}
		if *launched != 0 {
			t.Fatalf("must not launch when required dep version is below MinVersion")
		}
	})

	t.Run("allows_launch_when_required_dep_meets_min_version", func(t *testing.T) {
		r, launched := newRunner(TargetProbe{Installed: true, Version: "22.14.0", Location: `C:\node\node.exe`})
		ws, err := r.LaunchClient(context.Background(), "", catalog.ComponentClaudeCLI, false)
		if err != nil {
			t.Fatalf("expected launch to succeed with node 22.14.0, got %v", err)
		}
		if ws == "" || *launched != 1 {
			t.Fatalf("expected 1 launch with workspace dir, got ws=%q launched=%d", ws, *launched)
		}
	})
}

func TestLaunchWorkspaceAutoSelectsDesktopApp(t *testing.T) {
	var appLaunched, cliLaunched int
	var gotLoc string
	reg := agent.NewRegistry(codex.NewApp())
	r := &Runner{
		Registry: reg,
		TargetOS: "windows",
		ProbeComponentFn: func(_ context.Context, id string) TargetProbe {
			if id == catalog.ComponentCodexApp {
				return TargetProbe{Installed: true, Location: `shell:AppsFolder\OpenAI.Codex_123!App`}
			}
			return TargetProbe{}
		},
		LaunchAppFn: func(_ context.Context, loc string) error {
			appLaunched++
			gotLoc = loc
			return nil
		},
		LaunchWorkspaceFn: func(WorkspaceLaunchRequest) error {
			cliLaunched++
			return nil
		},
	}
	loc, err := r.LaunchWorkspace(context.Background(), "")
	if err != nil {
		t.Fatalf("LaunchWorkspace(\"\") with sole codex-app: %v", err)
	}
	if appLaunched != 1 || cliLaunched != 0 || loc != gotLoc {
		t.Fatalf("expected desktop app launcher called once (cli=0), got app=%d cli=%d loc=%q", appLaunched, cliLaunched, loc)
	}
}

func TestDesktopAppDetailedLaunchAndRunningHooks(t *testing.T) {
	reg := agent.NewRegistry(codex.NewApp(), codex.NewCLI())
	storeLoc := `Microsoft Store (OpenAI.Codex_1.2.3.0_x64__2p2nqsd0c76g0)`
	newRunner := func() *Runner {
		return &Runner{
			Registry: reg,
			TargetOS: "windows",
			ProbeComponentFn: func(_ context.Context, id string) TargetProbe {
				if id == catalog.ComponentCodexApp {
					return TargetProbe{Installed: true, Location: storeLoc}
				}
				return TargetProbe{}
			},
		}
	}

	// 1. Instance-level IsAppRunningFn takes precedence.
	rInst := newRunner()
	rInst.IsAppRunningFn = func(loc string) bool { return loc == storeLoc }
	if !rInst.IsDesktopAppRunning(context.Background(), catalog.ComponentCodexApp) {
		t.Fatalf("expected IsDesktopAppRunning=true via IsAppRunningFn")
	}
	if rInst.IsDesktopAppRunning(context.Background(), catalog.ComponentCodexCLI) {
		t.Fatalf("expected IsDesktopAppRunning=false for CLI target")
	}

	// 2. Package-level SetDesktopAppHooksForTest drives both IsDesktopAppRunning and LaunchClientDetailed.
	restore := SetDesktopAppHooksForTest(
		func(loc string) bool { return loc == storeLoc },
		func(_ context.Context, loc string, _ []string) (bool, error) {
			if loc != storeLoc {
				t.Fatalf("unexpected launch location: %q", loc)
			}
			return true, nil
		},
	)
	t.Cleanup(restore)

	if !HasDesktopAppHooksForTest() {
		t.Fatalf("expected HasDesktopAppHooksForTest=true while hook installed")
	}
	rHook := newRunner()
	if !rHook.IsDesktopAppRunning(context.Background(), catalog.ComponentCodexApp) {
		t.Fatalf("expected IsDesktopAppRunning=true via test hook")
	}
	res, err := rHook.LaunchClientDetailed(context.Background(), catalog.ComponentCodexApp, catalog.ComponentCodexApp, false)
	if err != nil || res.Target != storeLoc || !res.FocusedExisting {
		t.Fatalf("LaunchClientDetailed = (%+v, %v), want Target=%q FocusedExisting=true", res, err, storeLoc)
	}

	// 3. Explicit LaunchAppFn stays backward-compatible and reports FocusedExisting=false.
	var compatCalled bool
	rCompat := newRunner()
	rCompat.LaunchAppFn = func(_ context.Context, loc string) error {
		compatCalled = loc == storeLoc
		return nil
	}
	compatRes, err := rCompat.LaunchClientDetailed(context.Background(), catalog.ComponentCodexApp, catalog.ComponentCodexApp, false)
	if err != nil || !compatCalled || compatRes.Target != storeLoc || compatRes.FocusedExisting {
		t.Fatalf("compat LaunchClientDetailed = (%+v, %v) called=%v", compatRes, err, compatCalled)
	}

	// 4. Restore clears hooks cleanly.
	restore()
	if HasDesktopAppHooksForTest() {
		t.Fatalf("expected HasDesktopAppHooksForTest=false after restore")
	}
}
