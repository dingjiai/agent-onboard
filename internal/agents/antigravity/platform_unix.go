//go:build !windows

package antigravity

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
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
	if testing.Testing() {
		return hasNonEmptyOAuthTokenFile(configDir)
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

func defaultAdminSettingsPath() string {
	switch runtime.GOOS {
	case "darwin":
		return "/Library/Application Support/Antigravity/admin_settings.json"
	case "linux":
		return "/etc/antigravity/admin_settings.json"
	default:
		return ""
	}
}
