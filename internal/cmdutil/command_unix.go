//go:build !windows

package cmdutil

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// PrepareCommand constructs an exec.Cmd with deduplicated extraEnv merged over
// the inherited process environment and Unix process-group termination on
// context cancellation/timeout.
func PrepareCommand(ctx context.Context, name string, args []string, extraEnv []string) (*exec.Cmd, error) {
	return PrepareCommandWithBaseEnv(ctx, name, args, nil, extraEnv)
}

// PrepareCommandWithBaseEnv constructs an exec.Cmd starting from baseEnv
// (defaulting to os.Environ() when nil), merging extraEnv, resolving bare
// command names against the merged PATH, configuring a dedicated process group
// (Setpgid: true) with SIGKILL group cancellation, and setting WaitDelay.
func PrepareCommandWithBaseEnv(ctx context.Context, name string, args []string, baseEnv, extraEnv []string) (*exec.Cmd, error) {
	cleanName := unwrapUnixCommandName(name)
	var mergedEnv []string
	if baseEnv != nil || len(extraEnv) > 0 {
		base := baseEnv
		if base == nil {
			base = os.Environ()
		}
		mergedEnv = MergeEnv(base, extraEnv)
	}

	resolved := cleanName
	if len(mergedEnv) > 0 && cleanName != "" && !strings.ContainsRune(cleanName, '/') {
		if p, ok := resolveTargetUnix(cleanName, mergedEnv); ok {
			resolved = p
		}
	}

	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.WaitDelay = defaultCommandWaitDelay
	if len(mergedEnv) > 0 {
		cmd.Env = mergedEnv
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if ctx != nil {
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return os.ErrProcessDone
			}
			pid := cmd.Process.Pid
			if pid > 0 {
				if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil || errors.Is(err, syscall.ESRCH) {
					return nil
				}
			}
			return cmd.Process.Kill()
		}
	}
	return cmd, nil
}

// Run executes cmd (whose process group is configured by PrepareCommand /
// PrepareCommandWithBaseEnv so context cancellation kills the entire child tree).
func Run(cmd *exec.Cmd) error {
	if cmd == nil {
		return errors.New("cmdutil: nil command")
	}
	return cmd.Run()
}

// Output runs cmd and returns its standard output.
func Output(cmd *exec.Cmd) ([]byte, error) {
	if cmd == nil {
		return nil, errors.New("cmdutil: nil command")
	}
	return cmd.Output()
}

// CombinedOutput runs cmd and returns its combined standard output and standard error.
func CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	if cmd == nil {
		return nil, errors.New("cmdutil: nil command")
	}
	return cmd.CombinedOutput()
}

// ResolveSystemExe returns exeName as-is on non-Windows platforms (or resolves
// from /usr/bin and /bin if present).
func ResolveSystemExe(_ []string, exeName string) string {
	return exeName
}

func unwrapUnixCommandName(s string) string {
	for {
		trimmed := strings.TrimSpace(s)
		if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
			s = trimmed[1 : len(trimmed)-1]
			continue
		}
		return trimmed
	}
}

func resolveTargetUnix(name string, env []string) (string, bool) {
	pathVal, ok := lookupEnv(env, "PATH")
	if !ok || strings.TrimSpace(pathVal) == "" {
		return "", false
	}
	for _, dir := range filepath.SplitList(pathVal) {
		dir = strings.TrimSpace(strings.Trim(strings.TrimSpace(dir), `"`))
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, name)
		info, err := os.Stat(cand)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return cand, true
		}
	}
	return "", false
}
