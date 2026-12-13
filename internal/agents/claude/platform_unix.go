//go:build !windows

package claude

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
)

var checkKeychainFn func(configDir string) bool

// SetKeychainTestHook overrides macOS Keychain probing for isolated unit tests.
func SetKeychainTestHook(fn func(configDir string) bool) func() {
	orig := checkKeychainFn
	checkKeychainFn = fn
	return func() { checkKeychainFn = orig }
}

func keychainServiceName(configDir string, lookupEnv func(string) string) string {
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}
	clean := filepath.Clean(strings.TrimSpace(configDir))
	if strings.TrimSpace(lookupEnv("CLAUDE_CONFIG_DIR")) == "" {
		if uh, err := userHomeDirFn(); err == nil && strings.TrimSpace(uh) != "" {
			defaultDir := filepath.Clean(filepath.Join(uh, ".claude"))
			if fsutil.SamePath(clean, defaultDir) {
				return "Claude Code-credentials"
			}
		}
	}
	sum := sha256.Sum256([]byte(clean))
	return fmt.Sprintf("Claude Code-credentials-%x", sum[:4])
}

func checkPlatformKeychain(configDir string, lookupEnv func(string) string) bool {
	if checkKeychainFn != nil {
		return checkKeychainFn(configDir)
	}
	if testing.Testing() || runtime.GOOS != "darwin" {
		return false
	}
	service := keychainServiceName(configDir, lookupEnv)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	// Omit -w so macOS Keychain only checks entry existence without triggering an unlock prompt.
	return exec.CommandContext(ctx, "security", "find-generic-password", "-s", service).Run() == nil
}
