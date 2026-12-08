//go:build windows

package detect

import (
	"os"
	"path/filepath"
	"runtime"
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
	return freeBytesAvailable, nil
}
