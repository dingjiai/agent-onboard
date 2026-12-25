//go:build windows

package install

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	deferredSelfDeleteMaxAttempts = 60
	deferredSelfDeleteRmdirTries  = 5
)

var (
	selfDeleteTempDirFn = os.TempDir
	selfDeleteRenameFn  = os.Rename
	selfDeleteChdirFn   = os.Chdir
)

func resolveSystemExe(name string) string {
	return cmdutil.ResolveSystemExe(nil, name)
}

func isSameOrSubDir(candidate, base string) bool { return fsutil.IsSameOrDescendant(base, candidate) }

func resolveDeferredWorkDir(appHome, binDir string) string {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	tempDir := os.TempDir()
	if selfDeleteTempDirFn != nil {
		tempDir = selfDeleteTempDirFn()
	}
	candidates := []string{tempDir, sysRoot}
	for _, p := range []string{appHome, binDir} {
		if vol := filepath.VolumeName(filepath.Clean(strings.TrimSpace(p))); vol != "" {
			candidates = append(candidates, vol+`\`)
		}
	}
	candidates = append(candidates, `C:\`)
	return resolveDeferredWorkDirFrom(appHome, binDir, candidates)
}

func resolveDeferredWorkDirFrom(appHome, binDir string, candidates []string) string {
	for _, cand := range candidates {
		clean := strings.TrimSpace(cand)
		if clean == "" || isSameOrSubDir(clean, appHome) || isSameOrSubDir(clean, binDir) {
			continue
		}
		if info, err := os.Stat(clean); err == nil && info.IsDir() {
			return filepath.Clean(clean)
		}
	}
	return `C:\`
}

func randomSelfDeleteHex() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}

func relocateRunningExeForSelfDelete(cleanExe, cleanBin, cleanHome string) (reapExePath string, relocated bool) {
	renameFn := selfDeleteRenameFn
	if renameFn == nil {
		renameFn = os.Rename
	}
	pid := os.Getpid()
	tempDir := os.TempDir()
	if selfDeleteTempDirFn != nil {
		tempDir = strings.TrimSpace(selfDeleteTempDirFn())
	}
	if tempDir != "" && !isSameOrSubDir(tempDir, cleanHome) && !isSameOrSubDir(tempDir, cleanBin) {
		cand := filepath.Join(tempDir, fmt.Sprintf("agent-onboard-cleanup-%d-%s.exe", pid, randomSelfDeleteHex()))
		if err := renameFn(cleanExe, cand); err == nil {
			return cand, true
		}
	}
	if cleanHome != "" {
		parentDir := filepath.Dir(cleanHome)
		if parentDir != "" && parentDir != cleanHome && !isSameOrSubDir(parentDir, cleanHome) {
			cand := filepath.Join(parentDir, fmt.Sprintf(".ao-del-%d.exe", pid))
			_ = os.Remove(cand)
			if err := renameFn(cleanExe, cand); err == nil {
				return cand, true
			}
		}
	}
	return cleanExe, false
}

// buildDeferredSelfDeleteSpec constructs a single hidden cmd.exe /d /v:off /s /c reaper
// passing all paths strictly via AO_DEL_* environment variables (zero user-path interpolation).
func buildDeferredSelfDeleteSpec(cmdExe, pingExe, exePath, binDir, appHome string) (cmdLine string, extraEnv []string) {
	cleanExe := cleanOrEmpty(exePath)
	oldPath := ""
	if cleanExe != "" {
		oldPath = cleanExe + ".old"
	}
	return buildDeferredSelfDeleteCmd(cmdExe, pingExe, "", cleanExe, oldPath, binDir, appHome)
}

func buildDeferredSelfDeleteCmd(cmdExe, pingExe, waitForExe, exePath, oldPath, binDir, appHome string) (cmdLine string, extraEnv []string) {
	if strings.TrimSpace(pingExe) == "" {
		pingExe = resolveSystemExe("ping.exe")
	}
	if strings.TrimSpace(waitForExe) == "" {
		waitForExe = resolveSystemExe("waitfor.exe")
	}
	tempDir := os.TempDir()
	if selfDeleteTempDirFn != nil {
		if td := strings.TrimSpace(selfDeleteTempDirFn()); td != "" {
			tempDir = td
		}
	}
	wv2Dir := ""
	if strings.TrimSpace(tempDir) != "" {
		wv2Dir = filepath.Join(filepath.Clean(tempDir), "agent-onboard-wv2")
	}
	pid := os.Getpid()
	// waitfor.exe accepts ONLY alphanumeric characters in signal names; when ping.exe
	// is blocked by AppLocker/EDR or loopback ICMP fails, waitfor /t 1 sleeps ~1s
	// via a Win32 kernel wait object instead of busy-spinning 60 iterations in ~50ms.
	sleepOuter := fmt.Sprintf(`("%%AO_PING%%" -n 2 127.0.0.1 >nul 2>&1 || "%%AO_WAITFOR%%" /t 1 AOSD%dX%%i >nul 2>&1)`, pid)
	sleepInner := fmt.Sprintf(`("%%AO_PING%%" -n 2 127.0.0.1 >nul 2>&1 || "%%AO_WAITFOR%%" /t 1 AOSDR%dX%%j >nul 2>&1)`, pid)
	cmdLine = fmt.Sprintf(
		`"%s" /d /v:off /s /c "for /L %%i in (1,1,%d) do @(%s & (if defined AO_DEL_WV2 rmdir /s /q "%%AO_DEL_WV2%%" >nul 2>&1) & del /f /q "%%AO_DEL_EXE%%" "%%AO_DEL_OLD%%" >nul 2>&1 & if not exist "%%AO_DEL_EXE%%" if not exist "%%AO_DEL_OLD%%" ((for /L %%j in (1,1,%d) do @((if defined AO_DEL_WV2 rmdir /s /q "%%AO_DEL_WV2%%" >nul 2>&1) & (if defined AO_DEL_BIN rmdir "%%AO_DEL_BIN%%" >nul 2>&1) & (if defined AO_DEL_HOME rmdir "%%AO_DEL_HOME%%" >nul 2>&1) & (if not defined AO_DEL_HOME exit 0) & (if not exist "%%AO_DEL_HOME%%" exit 0) & %s)) & exit 0))"`,
		cmdExe, deferredSelfDeleteMaxAttempts, sleepOuter, deferredSelfDeleteRmdirTries, sleepInner,
	)
	extraEnv = []string{
		"AO_PING=" + filepath.Clean(pingExe),
		"AO_WAITFOR=" + filepath.Clean(waitForExe),
		"AO_DEL_EXE=" + cleanOrEmpty(exePath),
		"AO_DEL_OLD=" + cleanOrEmpty(oldPath),
		"AO_DEL_BIN=" + cleanOrEmpty(binDir),
		"AO_DEL_HOME=" + cleanOrEmpty(appHome),
		"AO_DEL_WV2=" + cleanOrEmpty(wv2Dir),
	}
	return cmdLine, extraEnv
}

func cleanOrEmpty(p string) string {
	if t := strings.TrimSpace(p); t != "" {
		return filepath.Clean(t)
	}
	return ""
}

func spawnDetachedSelfDeleteReaper(workDir, reapExePath, oldPath, rmdirBin, rmdirHome string) error {
	cmdExe := resolveSystemExe("cmd.exe")
	pingExe := resolveSystemExe("ping.exe")
	waitForExe := resolveSystemExe("waitfor.exe")
	cmdLine, extraEnv := buildDeferredSelfDeleteCmd(cmdExe, pingExe, waitForExe, reapExePath, oldPath, rmdirBin, rmdirHome)
	baseEnv := cmdutil.UnsetEnv(os.Environ(), "AO_DEL_EXE", "AO_DEL_OLD", "AO_DEL_BIN", "AO_DEL_HOME", "AO_DEL_WV2", "AO_PING", "AO_WAITFOR")

	cmd := exec.Command(cmdExe)
	cmd.Dir = workDir
	cmd.Env = cmdutil.MergeEnv(baseEnv, extraEnv)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
		CmdLine:       cmdLine,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

func defaultDeferredSelfDelete(exePath, binDir, appHome string) error {
	cleanExe := filepath.Clean(exePath)
	cleanBin := cleanOrEmpty(binDir)
	cleanHome := cleanOrEmpty(appHome)

	workDir := resolveDeferredWorkDir(cleanHome, cleanBin)
	if selfDeleteChdirFn != nil {
		_ = selfDeleteChdirFn(workDir)
	}
	if cleanHome != "" && cleanBin != "" {
		sweepStaleManagedBinDir(cleanHome, cleanBin)
	}
	_ = os.Remove(cleanExe + ".old")

	reapExe, relocated := relocateRunningExeForSelfDelete(cleanExe, cleanBin, cleanHome)
	oldPath := ""
	rmdirBin := cleanBin
	rmdirHome := cleanHome
	if relocated {
		if rmdirBin != "" {
			if err := os.Remove(rmdirBin); err == nil || os.IsNotExist(err) {
				rmdirBin = ""
			}
		}
		if rmdirBin == "" && rmdirHome != "" {
			if err := os.Remove(rmdirHome); err == nil || os.IsNotExist(err) {
				rmdirHome = ""
			}
		}
	} else {
		oldPath = cleanExe + ".old"
	}

	return queueOrRunSelfDelete(func() error {
		return spawnDetachedSelfDeleteReaper(workDir, reapExe, oldPath, rmdirBin, rmdirHome)
	})
}

const (
	seeMaskNoCloseProcess = 0x00000040
	errSuccessRebootReq   = 3010
	errUnknownProduct     = 1605
)

type shellExecuteInfoW struct {
	cbSize         uint32
	fMask          uint32
	hwnd           uintptr
	lpVerb         *uint16
	lpFile         *uint16
	lpParameters   *uint16
	lpDirectory    *uint16
	nShow          int32
	hInstApp       uintptr
	lpIDList       uintptr
	lpClass        *uint16
	hkeyClass      uintptr
	dwHotKey       uint32
	hIconOrMonitor uintptr
	hProcess       windows.Handle
}

var (
	shell32DLL         = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteEx = shell32DLL.NewProc("ShellExecuteExW")
	runElevatedWaitFn  = runElevatedWaitWindows
	externalStatFn     = os.Stat
	msiGUIDRegex       = regexp.MustCompile(`\{[0-9A-Fa-f]{8}-(?:[0-9A-Fa-f]{4}-){3}[0-9A-Fa-f]{12}\}`)
	innoUninsBaseRegex = regexp.MustCompile(`(?i)^unins[0-9]{3}\.exe$`)
)

// RunElevatedWait launches exePath with args under Windows UAC ("runas") and waits synchronously for exit.
func RunElevatedWait(ctx context.Context, exePath string, args []string) (uint32, error) {
	return runElevatedWaitFn(ctx, exePath, args)
}

func runElevatedWaitWindows(ctx context.Context, exePath string, args []string) (uint32, error) {
	verbPtr, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return 1, err
	}
	filePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return 1, err
	}
	escaped := make([]string, 0, len(args))
	for _, a := range args {
		escaped = append(escaped, windows.EscapeArg(a))
	}
	var paramsPtr *uint16
	if len(escaped) > 0 {
		paramsPtr, err = windows.UTF16PtrFromString(strings.Join(escaped, " "))
		if err != nil {
			return 1, err
		}
	}
	sei := shellExecuteInfoW{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		fMask:        seeMaskNoCloseProcess,
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: paramsPtr,
		nShow:        windows.SW_HIDE,
	}
	r1, _, callErr := procShellExecuteEx.Call(uintptr(unsafe.Pointer(&sei)))
	if r1 == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) {
			return uint32(windows.ERROR_CANCELLED), ErrElevationCanceled
		}
		return 1, fmt.Errorf(i18n.T("请求 Windows 管理员授权失败：%w", "failed to request Windows administrator elevation: %w"), callErr)
	}
	if sei.hProcess == 0 {
		return 0, nil
	}
	defer windows.CloseHandle(sei.hProcess)
	for {
		event, wErr := windows.WaitForSingleObject(sei.hProcess, 150)
		if wErr != nil {
			return 1, wErr
		}
		if event == windows.WAIT_OBJECT_0 {
			var code uint32
			if gErr := windows.GetExitCodeProcess(sei.hProcess, &code); gErr != nil {
				return 1, gErr
			}
			return code, nil
		}
		if ctx.Err() != nil {
			return 1, ctx.Err()
		}
	}
}

type regUninstallEntry struct {
	HiveHKLM             bool
	SubKey               string
	DisplayName          string
	Publisher            string
	InstallLocation      string
	UninstallString      string
	QuietUninstallString string
	WindowsInstaller     uint64
}

func isProtectedWindowsDir(path string) bool {
	clean := filepath.Clean(stripExtendedShortPathOutput(strings.TrimSpace(path)))
	if clean == "" || clean == "." {
		return false
	}
	for _, envKey := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "SystemRoot", "ProgramData"} {
		if root := strings.TrimSpace(os.Getenv(envKey)); root != "" && fsutil.IsSameOrDescendant(root, clean) {
			return true
		}
	}
	low := strings.ToLower(clean)
	for _, seg := range []string{`:\program files`, `:\program files (x86)`, `:\windows`, `:\programdata`} {
		if idx := strings.Index(low, seg); idx == 1 {
			end := idx + len(seg)
			if end == len(low) || low[end] == '\\' {
				return true
			}
		}
	}
	return false
}

func parseUninstallerExePath(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, `"`) {
		if end := strings.Index(s[1:], `"`); end > 0 {
			return filepath.Clean(strings.TrimSpace(s[1 : end+1]))
		}
		return ""
	}
	if idx := strings.Index(strings.ToLower(s), ".exe"); idx > 0 {
		return filepath.Clean(strings.TrimSpace(s[:idx+4]))
	}
	return ""
}

func matchesComponentRegistryIdentity(componentID string, entry regUninstallEntry) bool {
	lowName := strings.ToLower(strings.TrimSpace(entry.DisplayName))
	lowPub := strings.ToLower(strings.TrimSpace(entry.Publisher))
	switch strings.ToLower(strings.TrimSpace(componentID)) {
	case "node":
		return strings.Contains(lowName, "node.js")
	case "git":
		return strings.HasPrefix(lowName, "git") &&
			(strings.EqualFold(entry.SubKey, "Git_is1") || strings.Contains(lowPub, "git") || lowName == "git" || strings.HasPrefix(lowName, "git "))
	case "pwsh":
		return strings.Contains(lowName, "powershell") && !strings.Contains(lowName, "windows powershell")
	default:
		return false
	}
}

func matchWindowsRegistryEntry(componentID, detectedLocation string, entry regUninstallEntry) (*WindowsUninstallerSpec, bool) {
	if !matchesComponentRegistryIdentity(componentID, entry) {
		return nil, false
	}
	uninsExe := parseUninstallerExePath(entry.QuietUninstallString)
	if uninsExe == "" {
		uninsExe = parseUninstallerExePath(entry.UninstallString)
	}
	matchedRoot := ""
	if loc := strings.TrimSpace(entry.InstallLocation); loc != "" && fsutil.IsSameOrDescendant(loc, detectedLocation) {
		matchedRoot = filepath.Clean(loc)
	} else if uninsExe != "" && !strings.EqualFold(filepath.Base(uninsExe), "msiexec.exe") && fsutil.IsSameOrDescendant(filepath.Dir(uninsExe), detectedLocation) {
		matchedRoot = filepath.Clean(filepath.Dir(uninsExe))
	}
	if matchedRoot == "" {
		return nil, false
	}
	needsAdmin := entry.HiveHKLM || isProtectedWindowsDir(matchedRoot)

	if entry.WindowsInstaller == 1 || strings.Contains(strings.ToLower(entry.UninstallString), "msiexec") {
		guid := msiGUIDRegex.FindString(entry.SubKey)
		if guid == "" {
			guid = msiGUIDRegex.FindString(entry.UninstallString)
		}
		if guid == "" {
			return nil, false
		}
		return &WindowsUninstallerSpec{
			DisplayName: entry.DisplayName, InstallDir: matchedRoot, Kind: "msi",
			Exe: resolveSystemExe("msiexec.exe"), Args: []string{"/x", guid, "/qn", "/norestart"}, NeedsAdmin: needsAdmin,
		}, true
	}
	if uninsExe != "" && innoUninsBaseRegex.MatchString(filepath.Base(uninsExe)) && fsutil.IsSameOrDescendant(matchedRoot, uninsExe) {
		if info, err := externalStatFn(uninsExe); err == nil && !info.IsDir() {
			return &WindowsUninstallerSpec{
				DisplayName: entry.DisplayName, InstallDir: matchedRoot, Kind: "inno",
				Exe: uninsExe, Args: []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART"}, NeedsAdmin: needsAdmin,
			}, true
		}
	}
	return nil, false
}

// FindWindowsRegistryUninstaller scans HKLM (64/32-bit) and HKCU Uninstall keys for a verified
// MSI or Inno Setup uninstaller matching both component identity and detectedLocation.
func FindWindowsRegistryUninstaller(componentID, detectedLocation string) (*WindowsUninstallerSpec, bool) {
	if strings.TrimSpace(detectedLocation) == "" {
		return nil, false
	}
	const uninstallKeyPath = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`
	views := []struct {
		root   registry.Key
		wow64  uint32
		isHKLM bool
	}{
		{registry.LOCAL_MACHINE, registry.WOW64_64KEY, true},
		{registry.LOCAL_MACHINE, registry.WOW64_32KEY, true},
		{registry.CURRENT_USER, 0, false},
	}
	for _, v := range views {
		k, err := registry.OpenKey(v.root, uninstallKeyPath, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE|v.wow64)
		if err != nil {
			continue
		}
		names, err := k.ReadSubKeyNames(-1)
		_ = k.Close()
		if err != nil {
			continue
		}
		for _, sub := range names {
			sk, sErr := registry.OpenKey(v.root, uninstallKeyPath+`\`+sub, registry.QUERY_VALUE|v.wow64)
			if sErr != nil {
				continue
			}
			e := regUninstallEntry{HiveHKLM: v.isHKLM, SubKey: sub}
			e.DisplayName, _, _ = sk.GetStringValue("DisplayName")
			e.Publisher, _, _ = sk.GetStringValue("Publisher")
			e.InstallLocation, _, _ = sk.GetStringValue("InstallLocation")
			e.UninstallString, _, _ = sk.GetStringValue("UninstallString")
			e.QuietUninstallString, _, _ = sk.GetStringValue("QuietUninstallString")
			e.WindowsInstaller, _, _ = sk.GetIntegerValue("WindowsInstaller")
			_ = sk.Close()
			if spec, ok := matchWindowsRegistryEntry(componentID, detectedLocation, e); ok {
				return spec, true
			}
		}
	}
	return nil, false
}

func externalUninstallNeedsAdminOS(_, _, location string) bool {
	return isProtectedWindowsDir(filepath.Dir(location))
}

func uninstallExternalRuntimeOS(ctx context.Context, componentID, displayName, externalLocation string, runner CommandRunner) error {
	spec, ok := FindWindowsRegistryUninstaller(componentID, externalLocation)
	if !ok {
		return externalManualUninstallErr(displayName, externalLocation, i18n.T("请通过 Windows「设置 -> 应用」或对应包管理器（如 winget / scoop / nvm）手动卸载。", "Uninstall it manually via Windows Settings -> Apps or your package manager (winget / scoop / nvm)."))
	}
	if spec.NeedsAdmin {
		code, err := RunElevatedWait(ctx, spec.Exe, spec.Args)
		if err != nil {
			return err
		}
		if code == 0 || (spec.Kind == "msi" && (code == errSuccessRebootReq || code == errUnknownProduct)) {
			return nil
		}
		return fmt.Errorf(i18n.T("原厂卸载程序退出异常（退出码 %d）", "vendor uninstaller exited with code %d"), code)
	}
	run := runner
	if run == nil {
		run = DefaultCommandRunner
	}
	if out, err := run(ctx, spec.Exe, spec.Args, nil); err != nil {
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			return fmt.Errorf(i18n.T("执行原厂卸载程序失败：%w (%s)", "vendor uninstaller failed: %w (%s)"), err, trimmed)
		}
		return fmt.Errorf(i18n.T("执行原厂卸载程序失败：%w", "vendor uninstaller failed: %w"), err)
	}
	return nil
}

func removePathsElevated(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	const removeSafeFn = "function Remove-SafePath([string]$t) { " +
		"$it = Get-Item -LiteralPath $t -Force -ErrorAction SilentlyContinue; " +
		"if (-not $it) { return }; " +
		"if ($it.Attributes -band [IO.FileAttributes]::ReparsePoint) { " +
		"if ($it.Attributes -band [IO.FileAttributes]::ReadOnly) { try { $it.Attributes = $it.Attributes -band (-bnot [IO.FileAttributes]::ReadOnly) } catch {} }; " +
		"if ($it.Attributes -band [IO.FileAttributes]::Directory) { [IO.Directory]::Delete($t) } else { [IO.File]::Delete($t) }; " +
		"return }; " +
		"if ($it.PSIsContainer) { " +
		"foreach ($c in @(Get-ChildItem -LiteralPath $t -Force)) { if ($null -ne $c) { Remove-SafePath $c.FullName } }; " +
		"if ($it.Attributes -band [IO.FileAttributes]::ReadOnly) { try { $it.Attributes = $it.Attributes -band (-bnot [IO.FileAttributes]::ReadOnly) } catch {} }; " +
		"[IO.Directory]::Delete($t, $false) " +
		"} else { " +
		"if ($it.Attributes -band [IO.FileAttributes]::ReadOnly) { try { $it.Attributes = $it.Attributes -band (-bnot [IO.FileAttributes]::ReadOnly) } catch {} }; " +
		"[IO.File]::Delete($t) } }"
	stmts := make([]string, 0, len(paths)+2)
	stmts = append(stmts, "$ErrorActionPreference='Stop'", removeSafeFn)
	for _, p := range paths {
		stmts = append(stmts, "Remove-SafePath "+cmdutil.QuotePowerShellLiteral(p))
	}
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	code, err := RunElevatedWait(ctx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", cmdutil.PSModulePathPin + strings.Join(stmts, "; ")})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf(i18n.T("提权清理外部路径失败（退出码 %d）", "elevated removal of external paths failed (exit code %d)"), code)
	}
	return nil
}
