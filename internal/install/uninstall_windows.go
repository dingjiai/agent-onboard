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
	parentDir := filepath.Dir(cleanHome)
	if parentDir != "" && parentDir != cleanHome && !isSameOrSubDir(parentDir, cleanHome) {
		cand := filepath.Join(parentDir, fmt.Sprintf(".ao-del-%d.exe", pid))
		_ = os.Remove(cand)
		if err := renameFn(cleanExe, cand); err == nil {
			return cand, true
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
	cleanBin := filepath.Clean(binDir)
	cleanHome := filepath.Clean(appHome)

	workDir := resolveDeferredWorkDir(cleanHome, cleanBin)
	if selfDeleteChdirFn != nil {
		_ = selfDeleteChdirFn(workDir)
	}
	sweepStaleManagedBinDir(cleanHome, cleanBin)

	reapExe, relocated := relocateRunningExeForSelfDelete(cleanExe, cleanBin, cleanHome)
	oldPath := ""
	rmdirBin := cleanBin
	rmdirHome := cleanHome
	if relocated {
		if err := os.Remove(cleanBin); err == nil || os.IsNotExist(err) {
			rmdirBin = ""
		}
		if rmdirBin == "" {
			if err := os.Remove(cleanHome); err == nil || os.IsNotExist(err) {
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
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || clean == "." {
		return false
	}
	for _, envKey := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "SystemRoot"} {
		if root := strings.TrimSpace(os.Getenv(envKey)); root != "" && fsutil.IsSameOrDescendant(root, clean) {
			return true
		}
	}
	return false
}

func externalDirNeedsAdmin(dir string) bool {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return false
	}
	if isProtectedWindowsDir(clean) {
		return true
	}
	f, err := os.CreateTemp(clean, ".ao-perm-*")
	if err != nil {
		return true
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return false
}

func parseUninstallerExePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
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
	installLoc := strings.TrimSpace(entry.InstallLocation)
	uninsRaw := strings.TrimSpace(entry.QuietUninstallString)
	if uninsRaw == "" {
		uninsRaw = strings.TrimSpace(entry.UninstallString)
	}
	uninsExe := parseUninstallerExePath(uninsRaw)
	if uninsExe == "" && entry.UninstallString != "" {
		uninsExe = parseUninstallerExePath(entry.UninstallString)
	}

	// Dual verification #2: detectedLocation must lie inside InstallLocation or uninstaller root.
	pathMatched := false
	matchedRoot := ""
	if installLoc != "" && fsutil.IsSameOrDescendant(installLoc, detectedLocation) {
		pathMatched, matchedRoot = true, filepath.Clean(installLoc)
	} else if uninsExe != "" && !strings.EqualFold(filepath.Base(uninsExe), "msiexec.exe") {
		if dir := filepath.Dir(uninsExe); dir != "" && fsutil.IsSameOrDescendant(dir, detectedLocation) {
			pathMatched, matchedRoot = true, filepath.Clean(dir)
		}
	}
	if !pathMatched {
		return nil, false
	}

	needsAdmin := entry.HiveHKLM || externalDirNeedsAdmin(matchedRoot)

	// 1. MSI package (Node.js, PowerShell 7, etc.)
	if entry.WindowsInstaller == 1 || strings.Contains(strings.ToLower(entry.UninstallString), "msiexec") {
		guid := msiGUIDRegex.FindString(entry.SubKey)
		if guid == "" {
			guid = msiGUIDRegex.FindString(entry.UninstallString)
		}
		if guid == "" {
			return nil, false
		}
		return &WindowsUninstallerSpec{
			DisplayName: entry.DisplayName,
			InstallDir:  matchedRoot,
			Kind:        "msi",
			Exe:         resolveSystemExe("msiexec.exe"),
			Args:        []string{"/x", guid, "/qn", "/norestart"},
			NeedsAdmin:  needsAdmin,
		}, true
	}

	// 2. Inno Setup package (Git for Windows, etc.)
	if uninsExe != "" && innoUninsBaseRegex.MatchString(filepath.Base(uninsExe)) {
		if !fsutil.IsSameOrDescendant(matchedRoot, uninsExe) {
			return nil, false
		}
		if info, err := externalStatFn(uninsExe); err != nil || info.IsDir() {
			return nil, false
		}
		return &WindowsUninstallerSpec{
			DisplayName: entry.DisplayName,
			InstallDir:  matchedRoot,
			Kind:        "inno",
			Exe:         uninsExe,
			Args:        []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART"},
			NeedsAdmin:  needsAdmin,
		}, true
	}
	return nil, false
}

// FindWindowsRegistryUninstaller scans HKLM (64/32-bit) and HKCU Uninstall keys for a verified
// MSI or Inno Setup uninstaller matching both component identity and detectedLocation.
func FindWindowsRegistryUninstaller(componentID, detectedLocation string) (*WindowsUninstallerSpec, bool) {
	if strings.TrimSpace(detectedLocation) == "" {
		return nil, false
	}
	type hiveView struct {
		root   registry.Key
		path   string
		access uint32
		isHKLM bool
	}
	views := []hiveView{
		{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`, registry.ENUMERATE_SUB_KEYS | registry.QUERY_VALUE | registry.WOW64_64KEY, true},
		{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`, registry.ENUMERATE_SUB_KEYS | registry.QUERY_VALUE | registry.WOW64_32KEY, true},
		{registry.CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`, registry.ENUMERATE_SUB_KEYS | registry.QUERY_VALUE, false},
	}
	for _, v := range views {
		k, err := registry.OpenKey(v.root, v.path, v.access)
		if err != nil {
			continue
		}
		names, err := k.ReadSubKeyNames(-1)
		_ = k.Close()
		if err != nil {
			continue
		}
		for _, sub := range names {
			sk, sErr := registry.OpenKey(v.root, v.path+`\`+sub, registry.QUERY_VALUE|(v.access&(registry.WOW64_64KEY|registry.WOW64_32KEY)))
			if sErr != nil {
				continue
			}
			var e regUninstallEntry
			e.HiveHKLM = v.isHKLM
			e.SubKey = sub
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

func externalUninstallNeedsAdminOS(componentID, driver, location string) bool {
	if driver == "portable-zip" || driver == "portable-git" {
		if spec, ok := FindWindowsRegistryUninstaller(componentID, location); ok {
			return spec.NeedsAdmin
		}
	}
	return externalDirNeedsAdmin(filepath.Dir(location))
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

func quotePSLiteral(p string) string {
	return "'" + strings.ReplaceAll(p, "'", "''") + "'"
}

func removeExternalNpmPathsElevated(ctx context.Context, _, _ string, pkgDirs, shimPaths []string) error {
	var stmts []string
	stmts = append(stmts, "$ErrorActionPreference='Stop'")
	for _, d := range pkgDirs {
		stmts = append(stmts, "if (Test-Path -LiteralPath "+quotePSLiteral(d)+") { Remove-Item -LiteralPath "+quotePSLiteral(d)+" -Recurse -Force }")
	}
	for _, s := range shimPaths {
		stmts = append(stmts, "if (Test-Path -LiteralPath "+quotePSLiteral(s)+") { Remove-Item -LiteralPath "+quotePSLiteral(s)+" -Force }")
	}
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	code, err := RunElevatedWait(ctx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", strings.Join(stmts, "; ")})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf(i18n.T("提权清理外部 npm 包失败（退出码 %d）", "elevated removal of external npm package failed (exit code %d)"), code)
	}
	return nil
}

func removeExternalFileElevated(ctx context.Context, filePath string) error {
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	cmd := "$ErrorActionPreference='Stop'; if (Test-Path -LiteralPath " + quotePSLiteral(filePath) + ") { Remove-Item -LiteralPath " + quotePSLiteral(filePath) + " -Force }"
	code, err := RunElevatedWait(ctx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", cmd})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf(i18n.T("提权删除外部文件失败（退出码 %d）", "elevated removal of external file failed (exit code %d)"), code)
	}
	return nil
}
