//go:build windows

package detect

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DetectOS inspects Windows version and architecture against the v1 floor
// (Windows 10/11 64-bit).
func DetectOS() OSInfo {
	major, minor, build := windows.RtlGetNtVersionNumbers()
	info := OSInfo{
		GOOS:    runtime.GOOS,
		GOARCH:  runtime.GOARCH,
		Major:   int(major),
		Build:   int(build),
		Display: fmt.Sprintf("Windows %d.%d (Build %d, %s)", major, minor, build, runtime.GOARCH),
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		info.Supported = false
		info.Reason = fmt.Sprintf("当前系统为 %s 架构，v1 仅支持 64 位 Windows（amd64 / arm64）。", runtime.GOARCH)
		return info
	}
	if major < 10 {
		info.Supported = false
		info.Reason = fmt.Sprintf("当前系统版本过旧（%s），v1 最低要求 Windows 10 64 位。", info.Display)
		return info
	}
	info.Supported = true
	return info
}

// FreeDiskBytes returns free bytes available to the current user at path.
func FreeDiskBytes(path string) (uint64, error) {
	p := path
	if p == "" {
		p = `C:\`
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
	ptr, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return 0, err
	}
	_ = unsafe.Sizeof(freeBytesAvailable)
	return freeBytesAvailable, nil
}

// DetectCodexApp performs a read-only check for OpenAI Codex / ChatGPT Desktop on Windows.
func DetectCodexApp(ctx context.Context) (bool, string) {
	local := os.Getenv("LOCALAPPDATA")
	progFiles := os.Getenv("ProgramFiles")
	candidates := []string{
		filepath.Join(local, "Programs", "Codex", "Codex.exe"),
		filepath.Join(local, "OpenAI", "Codex", "Codex.exe"),
		filepath.Join(local, "Programs", "ChatGPT", "ChatGPT.exe"),
		filepath.Join(progFiles, "ChatGPT", "ChatGPT.exe"),
		filepath.Join(progFiles, "Codex", "Codex.exe"),
	}
	for _, p := range candidates {
		if p == "" || strings.HasPrefix(p, string(os.PathSeparator)) {
			continue
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return true, p
		}
	}

	// Also check Microsoft Store AppX packages read-only with a short timeout.
	qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		qCtx,
		"powershell",
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		"Get-AppxPackage | Where-Object { $_.Name -like '*OpenAI*' -or $_.Name -like '*ChatGPT*' -or $_.Name -like '*Codex*' } | Select-Object -First 1 -ExpandProperty PackageFullName",
	)
	out, err := cmd.Output()
	if err == nil {
		if pkg := strings.TrimSpace(string(out)); pkg != "" {
			return true, "Microsoft Store (" + pkg + ")"
		}
	}
	return false, ""
}
