package detect

import "fmt"

// MinWindows10Build is Windows 10 1809 (October 2018 Update), the minimum build
// providing ConPTY and modern Node.js LTS runtime compatibility.
const MinWindows10Build = 17763

// EvaluateWindowsVersion validates Windows version/build and CPU architecture
// against the v1 support floor (64-bit Windows 10 Build 17763+ / Windows 11).
func EvaluateWindowsVersion(major, minor, build uint32, goarch string) OSInfo {
	info := OSInfo{
		GOOS:    "windows",
		GOARCH:  goarch,
		Major:   int(major),
		Build:   int(build),
		Display: fmt.Sprintf("Windows %d.%d (Build %d, %s)", major, minor, build, goarch),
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
