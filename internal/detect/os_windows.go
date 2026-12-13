//go:build windows

package detect

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL         = windows.NewLazySystemDLL("kernel32.dll")
	procIsWow64Process2 = kernel32DLL.NewProc("IsWow64Process2")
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
	if procIsWow64Process2.Find() != nil {
		return runtime.GOARCH
	}
	var processMachine uint16
	var nativeMachine uint16
	r1, _, _ := procIsWow64Process2.Call(
		uintptr(windows.CurrentProcess()),
		uintptr(unsafe.Pointer(&processMachine)),
		uintptr(unsafe.Pointer(&nativeMachine)),
	)
	if r1 == 0 {
		return runtime.GOARCH
	}
	if arch := mapWindowsMachineArch(nativeMachine); arch != "" {
		return arch
	}
	return runtime.GOARCH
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
