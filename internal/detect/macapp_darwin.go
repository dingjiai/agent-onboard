//go:build darwin

package detect

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"golang.org/x/sys/unix"
)

func convertBinaryPlistToXML(plistPath string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd, err := cmdutil.PrepareCommand(ctx, "/usr/bin/plutil", []string{"-convert", "xml1", "-o", "-", "--", plistPath}, nil)
	if err != nil {
		return nil, err
	}
	return cmdutil.Output(cmd)
}

// MacOSProductVersion returns the live macOS product version (e.g. "15.2") via sysctl.
func MacOSProductVersion() string {
	ver, err := unix.Sysctl("kern.osproductversion")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(ver)
}

// IsMacAppBundleRunning reports whether any running process executable resides under
// <appPath>/Contents/ using `ps -ww -axo comm=` (case-insensitive for APFS).
func IsMacAppBundleRunning(appPath string) bool {
	if testing.Testing() {
		return false
	}
	clean := filepath.Clean(strings.TrimSpace(appPath))
	if clean == "" || !filepath.IsAbs(clean) {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		clean = resolved
	}
	prefix := strings.ToLower(clean + "/Contents/")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd, err := cmdutil.PrepareCommand(ctx, "/bin/ps", []string{"-ww", "-axo", "comm="}, nil)
	if err != nil {
		return false
	}
	out, err := cmdutil.Output(cmd)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), prefix) {
			return true
		}
	}
	return false
}

func detectDarwinOSInfo(info *OSInfo) {
	if info == nil {
		return
	}
	if ver := MacOSProductVersion(); ver != "" {
		if major := ParseMacProductVersion(ver); major > 0 {
			info.Major = major
		}
		info.Display = fmt.Sprintf("macOS %s (%s)", ver, runtime.GOARCH)
	}
	if runtime.GOARCH == "amd64" {
		if translated, err := unix.SysctlUint32("sysctl.proc_translated"); err == nil && translated == 1 {
			info.HostArch = "arm64"
			info.Emulated = true
		}
	}
}
