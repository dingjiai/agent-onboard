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
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/detect"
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
