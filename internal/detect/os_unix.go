//go:build !windows

package detect

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// DetectOS inspects the current Unix OS. v1 release targets Windows, while
// Linux/macOS remain compilable and runnable for testing.
func DetectOS() OSInfo {
	return OSInfo{
		GOOS:      runtime.GOOS,
		GOARCH:    runtime.GOARCH,
		HostArch:  runtime.GOARCH,
		Display:   fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		Supported: true,
	}
}

// FreeDiskBytes returns free bytes available to the current user at path.
func FreeDiskBytes(path string) (uint64, error) {
	p := path
	if p == "" {
		p = "/"
	}
	p = filepath.Clean(p)
	for {
		if _, err := os.Stat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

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
