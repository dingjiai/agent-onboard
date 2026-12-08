//go:build !windows

package codex

import (
	"context"
	"os"
	"runtime"
)

// DetectCodexApp checks standard macOS application paths read-only.
func DetectCodexApp(_ context.Context) (bool, string) {
	if runtime.GOOS == "darwin" {
		for _, p := range []string{"/Applications/Codex.app", "/Applications/ChatGPT.app"} {
			if _, err := os.Stat(p); err == nil {
				return true, p
			}
		}
	}
	return false, ""
}
