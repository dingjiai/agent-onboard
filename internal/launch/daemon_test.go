package launch

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/detect"
)

func TestStopCodexDaemonBestEffort(t *testing.T) {
	t.Run("invokes_codex_app_server_daemon_stop_with_3s_timeout", func(t *testing.T) {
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

		r.StopCodexDaemonBestEffort(context.Background())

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
		if !hasDL || dlDelta <= 0 || dlDelta > 4*time.Second {
			t.Fatalf("expected ~3s deadline on stop context, hasDL=%v delta=%v", hasDL, dlDelta)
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
		r.StopCodexDaemonBestEffort(context.Background())
		if called != 0 {
			t.Fatalf("expected DaemonStopFn not called when codex is missing, got %d", called)
		}
	})
}
