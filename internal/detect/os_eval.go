package detect

import (
	"fmt"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const (
	MinWindows10Build = 17763 // Windows 10 1809 (ConPTY + modern Node LTS floor)
	MinWindows11Build = 22000 // Windows 11 21H2

	winMachineI386  uint16 = 0x014C
	winMachineAMD64 uint16 = 0x8664
	winMachineARM64 uint16 = 0xAA64
)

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

// EvaluateWindowsOS validates Windows version/build, binary GOARCH, and native host
// architecture (discovered via IsWow64Process2) against the Windows 10 1809+ 64-bit floor.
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
		display += i18n.Tf(" [在 %s 宿主机上模拟运行]", " [emulated on %s host]", hostArch)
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
		info.Reason = i18n.Tf("当前系统为 %s 架构，仅支持 64 位 Windows（amd64 / arm64）。", "Unsupported architecture %s; 64-bit Windows (amd64 / arm64) is required.", goarch)
		return info
	}
	if major < 10 || (major == 10 && build < MinWindows10Build) {
		info.Reason = i18n.Tf("当前系统版本过旧（%s），最低要求 Windows 10 1809（Build %d）及以上 64 位系统。", "OS version too old (%s); requires 64-bit Windows 10 1809 (Build %d) or later.", info.Display, MinWindows10Build)
		return info
	}
	info.Supported = true
	return info
}
