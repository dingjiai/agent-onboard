//go:build !windows

package antigravity

import (
	"os"
	"runtime"
	"strings"
)

var (
	unixHomeOverride  string
	unixGOOSOverride  string
	unixShellOverride string
)

func projectPlatformEnv(configDir, backupDir, envPath string, isRestore bool) error {
	if projectPlatformEnvHook != nil {
		return projectPlatformEnvHook(configDir, backupDir, envPath, isRestore)
	}
	apiKey, _, exists, err := readManagedEnvFile(envPath)
	if err != nil {
		return err
	}
	home := strings.TrimSpace(unixHomeOverride)
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	goos := strings.TrimSpace(unixGOOSOverride)
	if goos == "" {
		goos = runtime.GOOS
	}
	shellEnv := strings.TrimSpace(unixShellOverride)
	if shellEnv == "" {
		shellEnv = os.Getenv("SHELL")
	}
	active := exists && strings.TrimSpace(apiKey) != ""
	return syncUnixAntigravityRCFence(home, goos, shellEnv, envPath, active)
}
