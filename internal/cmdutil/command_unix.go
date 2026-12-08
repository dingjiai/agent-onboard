//go:build !windows

package cmdutil

import (
	"context"
	"os"
	"os/exec"
)

// PrepareCommand constructs an exec.Cmd with deduplicated extraEnv merged over
// the inherited process environment.
func PrepareCommand(ctx context.Context, name string, args []string, extraEnv []string) (*exec.Cmd, error) {
	return PrepareCommandWithBaseEnv(ctx, name, args, nil, extraEnv)
}

// PrepareCommandWithBaseEnv constructs an exec.Cmd starting from baseEnv
// (defaulting to os.Environ() when nil), merging extraEnv, and setting WaitDelay.
func PrepareCommandWithBaseEnv(ctx context.Context, name string, args []string, baseEnv, extraEnv []string) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = defaultCommandWaitDelay
	if baseEnv != nil || len(extraEnv) > 0 {
		base := baseEnv
		if base == nil {
			base = os.Environ()
		}
		cmd.Env = MergeEnv(base, extraEnv)
	}
	return cmd, nil
}
