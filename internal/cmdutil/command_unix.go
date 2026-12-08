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
	cmd := exec.CommandContext(ctx, name, args...)
	if len(extraEnv) > 0 {
		cmd.Env = MergeEnv(os.Environ(), extraEnv)
	}
	return cmd, nil
}
