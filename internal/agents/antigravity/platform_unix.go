//go:build !windows

package antigravity

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/install"
)

type countingDiscard struct{ n int }

func (c *countingDiscard) Write(p []byte) (int, error) {
	c.n += len(p)
	return len(p), nil
}

func checkPlatformKeyring(configDir string) bool {
	if checkKeyringFn != nil {
		return checkKeyringFn(configDir)
	}
	switch runtime.GOOS {
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		// Omit -w so macOS Keychain checks metadata without prompting for unlock.
		if exec.CommandContext(ctx, "security", "find-generic-password", "-s", "gemini", "-a", "antigravity").Run() == nil {
			return true
		}
	case "linux":
		if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			var counter countingDiscard
			cmd := exec.CommandContext(ctx, "secret-tool", "lookup", "service", "gemini", "username", "antigravity")
			cmd.Stdout = &counter
			if cmd.Run() == nil && counter.n > 0 {
				return true
			}
		}
	}
	return hasNonEmptyOAuthTokenFile(configDir)
}

func projectPlatformEnv(configDir, _, envPath string, _ bool) error {
	if projectPlatformEnvHook != nil {
		return projectPlatformEnvHook(configDir, "", envPath, false)
	}
	apiKey, _, exists, err := readManagedEnvFile(envPath)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	body := ""
	if exists && strings.TrimSpace(apiKey) != "" {
		target := "$HOME/.gemini/antigravity-cli/" + envFileName
		if defaultEnv := filepath.Join(home, ".gemini", "antigravity-cli", envFileName); strings.TrimSpace(envPath) != "" && filepath.Clean(envPath) != filepath.Clean(defaultEnv) {
			target = shellDQEscaper.Replace(envPath)
		}
		body = `[ -f "` + target + `" ] && . "` + target + `"`
	}
	return install.SyncUnixRCFence(home, runtime.GOOS, os.Getenv("SHELL"), unixRCFenceBegin, unixRCFenceEnd, body)
}
