//go:build darwin

package antigravity

import (
	"context"
	"os/exec"
	"time"
)

func checkPlatformKeyring(configDir string) bool {
	if checkKeyringFn != nil {
		return checkKeyringFn(configDir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	// Deliberately omit -w so macOS Keychain checks entry metadata without prompting for unlock.
	cmd := exec.CommandContext(ctx, "security", "find-generic-password", "-s", "gemini", "-a", "antigravity")
	if err := cmd.Run(); err == nil {
		return true
	}
	return hasNonEmptyOAuthTokenFile(configDir)
}
