//go:build linux

package antigravity

import (
	"context"
	"os"
	"os/exec"
	"strings"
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
	if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		var counter countingDiscard
		cmd := exec.CommandContext(ctx, "secret-tool", "lookup", "service", "gemini", "username", "antigravity")
		cmd.Stdout = &counter
		if err := cmd.Run(); err == nil && counter.n > 0 {
			return true
		}
	}
	return hasNonEmptyOAuthTokenFile(configDir)
}
