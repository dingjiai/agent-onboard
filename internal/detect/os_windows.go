//go:build windows

package detect

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

// DetectOS inspects Windows version and architecture against the v1 floor
// (Windows 10 Build 17763+ / Windows 11 64-bit), including native host arch
// detection via IsWow64Process2 to spot amd64-on-arm64 emulation.
func DetectOS() OSInfo {
	major, minor, build := windows.RtlGetNtVersionNumbers()
	hostArch := detectWindowsHostArch()
	return EvaluateWindowsOS(major, minor, build, runtime.GOARCH, hostArch)
}

func detectWindowsHostArch() string {
	return detectWindowsHostArchWith(runtime.GOARCH, windows.IsWow64Process2)
}

func detectWindowsHostArchWith(goarch string, query func(windows.Handle, *uint16, *uint16) error) string {
	if query == nil {
		return goarch
	}
	var processMachine uint16
	var nativeMachine uint16
	if err := query(windows.CurrentProcess(), &processMachine, &nativeMachine); err != nil {
		return goarch
	}
	if arch := mapWindowsMachineArch(nativeMachine); arch != "" {
		return arch
	}
	return goarch
}

// FreeDiskBytes returns free bytes available to the current user at path.
func FreeDiskBytes(path string) (uint64, error) {
	p := path
	if p == "" {
		p = `C:\`
	}
	p, _, _ = nearestExistingAncestor(p)
	ptr, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return 0, err
	}
	return freeBytesAvailable, nil
}

// FindWindowsTerminalExe locates wt.exe via PATH or %LOCALAPPDATA%\Microsoft\WindowsApps\wt.exe.
// It intentionally accepts 0-byte AppExecLink reparse stubs (Microsoft Store wt.exe).
func FindWindowsTerminalExe() string {
	return findWindowsTerminalExe(exec.LookPath, os.Stat, os.Getenv("LOCALAPPDATA"))
}

func findWindowsTerminalExe(lookPath func(string) (string, error), statFn func(string) (os.FileInfo, error), localAppData string) string {
	if statFn == nil {
		statFn = os.Stat
	}
	if lookPath != nil {
		if found, err := lookPath("wt.exe"); err == nil && strings.TrimSpace(found) != "" {
			clean := filepath.Clean(strings.TrimSpace(found))
			if info, sErr := statFn(clean); sErr == nil && !info.IsDir() {
				return clean
			}
		}
	}
	if base := strings.TrimSpace(localAppData); base != "" {
		cand := filepath.Join(base, "Microsoft", "WindowsApps", "wt.exe")
		if info, sErr := statFn(cand); sErr == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}
