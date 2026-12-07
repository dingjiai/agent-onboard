package detect

import "fmt"

const (
	// MinWindows10Build is Windows 10 1809 (October 2018 Update), the minimum build
	// providing ConPTY and modern Node.js LTS runtime compatibility.
	MinWindows10Build = 17763

	// MinWindows11Build is the initial Windows 11 release build (21H2, Build 22000).
	MinWindows11Build = 22000

	// IMAGE_FILE_MACHINE_* constants returned by kernel32!IsWow64Process2.
	winMachineI386  uint16 = 0x014C
	winMachineAMD64 uint16 = 0x8664
	winMachineARM64 uint16 = 0xAA64
)

// mapWindowsMachineArch converts a Windows IMAGE_FILE_MACHINE_* value into a Go GOARCH string.
func mapWindowsMachineArch(machine uint16) string {
	switch machine {
	case winMachineARM64:
		return "arm64"
	case winMachineAMD64:
		return "amd64"
	case winMachineI386:
		return "386"
	default:
		return ""
	}
}

// EvaluateWindowsVersion validates Windows version/build and CPU architecture
// against the v1 support floor (64-bit Windows 10 Build 17763+ / Windows 11).
func EvaluateWindowsVersion(major, minor, build uint32, goarch string) OSInfo {
	return EvaluateWindowsOS(major, minor, build, goarch, "")
}

// EvaluateWindowsOS validates Windows version/build, binary GOARCH, and true native
// host architecture (as discovered via IsWow64Process2) against the v1 support floor.
func EvaluateWindowsOS(major, minor, build uint32, goarch, hostArch string) OSInfo {
	var display string
	switch {
	case major == 10 && build >= MinWindows11Build:
		display = fmt.Sprintf("Windows 11 (Build %d, %s)", build, goarch)
	case major == 10:
		display = fmt.Sprintf("Windows 10 (Build %d, %s)", build, goarch)
	default:
		display = fmt.Sprintf("Windows %d.%d (Build %d, %s)", major, minor, build, goarch)
	}

	emulated := hostArch != "" && hostArch != goarch
	if emulated {
		display += fmt.Sprintf(" [在 %s 宿主机上模拟运行]", hostArch)
	}

	info := OSInfo{
		GOOS:     "windows",
		GOARCH:   goarch,
		HostArch: hostArch,
		Emulated: emulated,
		Major:    int(major),
		Build:    int(build),
		Display:  display,
	}
	if goarch != "amd64" && goarch != "arm64" {
		info.Supported = false
		info.Reason = fmt.Sprintf("当前系统为 %s 架构，v1 仅支持 64 位 Windows（amd64 / arm64）。", goarch)
		return info
	}
	if major < 10 {
		info.Supported = false
		info.Reason = fmt.Sprintf("当前系统版本过旧（%s），v1 最低要求 Windows 10 1809（Build %d）及以上 64 位系统。", info.Display, MinWindows10Build)
		return info
	}
	if major == 10 && build < MinWindows10Build {
		info.Supported = false
		info.Reason = fmt.Sprintf("当前 Windows 10 版本过旧（%s），低于最低要求的 1809（Build %d），缺少现代终端（ConPTY）与新版 Node.js 运行支持。", info.Display, MinWindows10Build)
		return info
	}
	info.Supported = true
	return info
}
