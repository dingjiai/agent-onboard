//go:build !windows

package detect

import (
	"fmt"
	"runtime"
	"syscall"
)

// DetectOS inspects the current Unix OS. v1 release targets Windows, while
// Linux/macOS remain compilable and runnable for testing.
func DetectOS() OSInfo {
	info := OSInfo{
		GOOS:      runtime.GOOS,
		GOARCH:    runtime.GOARCH,
		HostArch:  runtime.GOARCH,
		Display:   fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		Supported: true,
	}
	detectDarwinOSInfo(&info)
	return info
}

// FreeDiskBytes returns free bytes available to the current user at path.
func FreeDiskBytes(path string) (uint64, error) {
	p := path
	if p == "" {
		p = "/"
	}
	p, _, _ = nearestExistingAncestor(p)
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// FindWindowsTerminalExe is a no-op on non-Windows platforms.
func FindWindowsTerminalExe() string { return "" }
