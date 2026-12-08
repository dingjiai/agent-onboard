//go:build windows

package detect

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"golang.org/x/sys/windows"
)

var (
	kernel32DLL         = syscall.NewLazyDLL("kernel32.dll")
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
	psArgs := []string{
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		"Get-AppxPackage | Where-Object { $_.Name -like '*OpenAI*' -or $_.Name -like '*ChatGPT*' -or $_.Name -like '*Codex*' } | Select-Object -First 1 -ExpandProperty PackageFullName",
	}
	baseEnv := sanitizePowerShellBaseEnv(os.Environ(), func(p string) bool {
		info, err := os.Stat(p)
		return err == nil && info.IsDir()
	})
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(qCtx, windowsPowerShellPath(), psArgs, baseEnv, nil)
	if err == nil {
		out, err := cmd.Output()
		if err == nil {
			if pkg := strings.TrimSpace(string(out)); pkg != "" {
				return true, "Microsoft Store (" + pkg + ")"
			}
		}
	}
	return false, ""
}

func sanitizePowerShellBaseEnv(base []string, isDir func(string) bool) []string {
	sysRoot := lookupWindowsEnvValue(base, "SystemRoot")
	if sysRoot == "" {
		sysRoot = lookupWindowsEnvValue(base, "WINDIR")
	}
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	cleaned := cmdutil.UnsetEnv(base, "PSModulePath")
	modulesDir := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "Modules")
	if isDir != nil && isDir(modulesDir) {
		cleaned = cmdutil.MergeEnv(cleaned, []string{"PSModulePath=" + modulesDir})
	}
	return cleaned
}

func lookupWindowsEnvValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		entry := env[i]
		if entry == "" || entry[0] == '=' {
			continue
		}
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		if strings.EqualFold(entry[:idx], name) {
			if trimmed := strings.TrimSpace(entry[idx+1:]); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func windowsPowerShellPath() string {
	return resolveWindowsPowerShellPath(os.Getenv("SystemRoot"), func(p string) bool {
		info, err := os.Stat(p)
		return err == nil && !info.IsDir()
	})
}

func resolveWindowsPowerShellPath(systemRoot string, exists func(string) bool) string {
	root := strings.TrimSpace(systemRoot)
	if root == "" {
		root = `C:\Windows`
	}
	candidate := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if exists != nil && exists(candidate) {
		return candidate
	}
	return "powershell"
}
