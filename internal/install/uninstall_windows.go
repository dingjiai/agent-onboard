//go:build windows

package install

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"golang.org/x/sys/windows"
)

const (
	deferredSelfDeleteMaxAttempts = 60
	deferredSelfDeleteRmdirTries  = 5
	psSelfDeleteMaxAttempts       = 80
	psSelfDeleteRmdirTries        = 10
	psSelfDeleteSleepMs           = 350
)

// Package-internal test seams so unit tests can verify cross-volume rename
// fallback, CWD relocation, and PowerShell -> cmd+waitfor reaper fallback
// without mutating host directories.
var (
	selfDeleteTempDirFn        = os.TempDir
	selfDeleteRenameFn         = os.Rename
	selfDeleteChdirFn          = os.Chdir
	selfDeletePowerShellPathFn = resolveSystemPowerShellExe
)

func resolveSystemExe(name string) string {
	return cmdutil.ResolveSystemExe(nil, name)
}

func resolveSystemPowerShellExe() string {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = strings.TrimSpace(os.Getenv("WINDIR"))
	}
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	cand := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if info, err := os.Stat(cand); err == nil && !info.IsDir() {
		return cand
	}
	return ""
}

func isSameOrSubDir(candidate, base string) bool {
	cleanCand := filepath.Clean(strings.TrimSpace(candidate))
	cleanBase := filepath.Clean(strings.TrimSpace(base))
	if cleanCand == "" || cleanCand == "." || cleanBase == "" || cleanBase == "." {
		return false
	}
	if absCand, err := filepath.Abs(cleanCand); err == nil {
		cleanCand = absCand
	}
	if absBase, err := filepath.Abs(cleanBase); err == nil {
		cleanBase = absBase
	}
	rel, err := filepath.Rel(strings.ToLower(cleanBase), strings.ToLower(cleanCand))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// resolveDeferredWorkDir chooses an existing working directory for the detached self-delete
// helper that is guaranteed NOT to be equal to or inside appHome or binDir (preventing the
// helper's own CWD handle from blocking rmdir).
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
		if clean == "" {
			continue
		}
		if isSameOrSubDir(clean, appHome) || isSameOrSubDir(clean, binDir) {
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

// relocateRunningExeForSelfDelete attempts to move the currently executing binary
// out of binDir so binDir and appHome can be removed synchronously without any
// reinstall race window (INS-P0-3, UCI-8):
//  1. Same-volume move to `%TEMP%\agent-onboard-cleanup-<pid>-<rand>.exe`
//  2. Fallback to `<filepath.Dir(appHome)>\.ao-del-<pid>.exe`
//  3. Fallback to leaving exePath in-place for deferred deletion.
func relocateRunningExeForSelfDelete(cleanExe, cleanBin, cleanHome string) (reapExePath string, relocated bool) {
	renameFn := selfDeleteRenameFn
	if renameFn == nil {
		renameFn = os.Rename
	}
	pid := os.Getpid()
	randSuffix := randomSelfDeleteHex()

	tempDir := os.TempDir()
	if selfDeleteTempDirFn != nil {
		tempDir = strings.TrimSpace(selfDeleteTempDirFn())
	}
	if tempDir != "" && !isSameOrSubDir(tempDir, cleanHome) && !isSameOrSubDir(tempDir, cleanBin) {
		cand := filepath.Join(tempDir, fmt.Sprintf("agent-onboard-cleanup-%d-%s.exe", pid, randSuffix))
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

// buildPowerShellSelfDeleteSpec constructs a hidden PowerShell reaper invocation
// using `Start-Sleep -Milliseconds 350` and passing all filesystem paths strictly
// via environment variables (zero string interpolation of user paths).
func buildPowerShellSelfDeleteSpec(exePath, oldPath, binDir, appHome string) (args []string, extraEnv []string) {
	script := fmt.Sprintf(
		`$ErrorActionPreference='SilentlyContinue';`+
			`for($i=0;$i -lt %d;$i++){`+
			`Start-Sleep -Milliseconds %d;`+
			`if($env:AO_DEL_EXE -and (Test-Path -LiteralPath $env:AO_DEL_EXE)){Remove-Item -LiteralPath $env:AO_DEL_EXE -Force -ErrorAction SilentlyContinue};`+
			`if($env:AO_DEL_OLD -and (Test-Path -LiteralPath $env:AO_DEL_OLD)){Remove-Item -LiteralPath $env:AO_DEL_OLD -Force -ErrorAction SilentlyContinue};`+
			`$eGone=(-not $env:AO_DEL_EXE) -or (-not (Test-Path -LiteralPath $env:AO_DEL_EXE));`+
			`$oGone=(-not $env:AO_DEL_OLD) -or (-not (Test-Path -LiteralPath $env:AO_DEL_OLD));`+
			`if($eGone -and $oGone){`+
			`if($env:AO_DEL_BIN -or $env:AO_DEL_HOME){`+
			`for($j=0;$j -lt %d;$j++){`+
			`if($env:AO_DEL_BIN){try{[System.IO.Directory]::Delete($env:AO_DEL_BIN,$false)}catch{}};`+
			`if($env:AO_DEL_HOME){try{[System.IO.Directory]::Delete($env:AO_DEL_HOME,$false)}catch{}};`+
			`if((-not $env:AO_DEL_HOME) -or (-not (Test-Path -LiteralPath $env:AO_DEL_HOME))){exit 0};`+
			`Start-Sleep -Milliseconds %d`+
			`}`+
			`};`+
			`exit 0`+
			`}`+
			`}`,
		psSelfDeleteMaxAttempts,
		psSelfDeleteSleepMs,
		psSelfDeleteRmdirTries,
		psSelfDeleteSleepMs,
	)

	args = []string{
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		script,
	}
	extraEnv = []string{
		"AO_DEL_EXE=" + cleanOrEmpty(exePath),
		"AO_DEL_OLD=" + cleanOrEmpty(oldPath),
		"AO_DEL_BIN=" + cleanOrEmpty(binDir),
		"AO_DEL_HOME=" + cleanOrEmpty(appHome),
	}
	return args, extraEnv
}

// buildDeferredSelfDeleteSpec constructs the cmd.exe /d /v:off /s /c fallback command line
// and environment variables used for deferred self-deletion on Windows.
// Paths, ping.exe, and waitfor.exe are passed via child environment variables so spaces,
// '&', '%', '!', and ')' inside user profile paths can never break batch syntax or depend
// on PATH. When ping.exe is blocked by AppLocker/EDR or loopback ICMP fails, `|| "%AO_WAITFOR%" /t 1`
// sleeps via a Win32 kernel wait object instead of busy-spinning 60 iterations in ~50ms (INS-P0-3).
func buildDeferredSelfDeleteSpec(cmdExe, pingExe, exePath, binDir, appHome string) (cmdLine string, extraEnv []string) {
	return buildDeferredSelfDeleteSpecWithWaitFor(cmdExe, pingExe, "", exePath, cleanOrEmpty(exePath)+".old", binDir, appHome)
}

func buildDeferredSelfDeleteSpecWithWaitFor(cmdExe, pingExe, waitForExe, exePath, oldPath, binDir, appHome string) (cmdLine string, extraEnv []string) {
	if strings.TrimSpace(pingExe) == "" {
		pingExe = resolveSystemExe("ping.exe")
	}
	if strings.TrimSpace(waitForExe) == "" {
		waitForExe = resolveSystemExe("waitfor.exe")
	}
	cleanExe := cleanOrEmpty(exePath)
	cleanOld := cleanOrEmpty(oldPath)
	if cleanOld == "" || cleanOld == ".old" {
		if cleanExe != "" {
			cleanOld = cleanExe + ".old"
		} else {
			cleanOld = ""
		}
	}
	cleanBin := cleanOrEmpty(binDir)
	cleanHome := cleanOrEmpty(appHome)

	pid := os.Getpid()
	// waitfor.exe accepts ONLY alphanumeric characters (a-z, A-Z, 0-9) in signal names
	// (underscores/hyphens fail immediately with rc=1 without sleeping!).
	sleepOuter := fmt.Sprintf(`("%%AO_PING%%" -n 2 127.0.0.1 >nul 2>&1 || "%%AO_WAITFOR%%" /t 1 AOSD%dX%%i >nul 2>&1)`, pid)
	sleepInner := fmt.Sprintf(`("%%AO_PING%%" -n 2 127.0.0.1 >nul 2>&1 || "%%AO_WAITFOR%%" /t 1 AOSDR%dX%%j >nul 2>&1)`, pid)

	cmdLine = fmt.Sprintf(
		`"%s" /d /v:off /s /c "for /L %%i in (1,1,%d) do @(%s & del /f /q "%%AO_DEL_EXE%%" "%%AO_DEL_OLD%%" >nul 2>&1 & if not exist "%%AO_DEL_EXE%%" if not exist "%%AO_DEL_OLD%%" ((for /L %%j in (1,1,%d) do @((if defined AO_DEL_BIN rmdir "%%AO_DEL_BIN%%" >nul 2>&1) & (if defined AO_DEL_HOME rmdir "%%AO_DEL_HOME%%" >nul 2>&1) & (if not defined AO_DEL_HOME exit 0) & (if not exist "%%AO_DEL_HOME%%" exit 0) & %s)) & exit 0))"`,
		cmdExe, deferredSelfDeleteMaxAttempts, sleepOuter, deferredSelfDeleteRmdirTries, sleepInner,
	)
	extraEnv = []string{
		"AO_PING=" + filepath.Clean(pingExe),
		"AO_WAITFOR=" + filepath.Clean(waitForExe),
		"AO_DEL_EXE=" + cleanExe,
		"AO_DEL_OLD=" + cleanOld,
		"AO_DEL_BIN=" + cleanBin,
		"AO_DEL_HOME=" + cleanHome,
	}
	return cmdLine, extraEnv
}

func cleanOrEmpty(p string) string {
	t := strings.TrimSpace(p)
	if t == "" {
		return ""
	}
	return filepath.Clean(t)
}

func sanitizeSelfDeleteBaseEnv(base []string) []string {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	cleaned := cmdutil.UnsetEnv(base, "PSModulePath", "AO_DEL_EXE", "AO_DEL_OLD", "AO_DEL_BIN", "AO_DEL_HOME", "AO_PING", "AO_WAITFOR")
	modulesDir := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "Modules")
	if info, err := os.Stat(modulesDir); err == nil && info.IsDir() {
		cleaned = cmdutil.MergeEnv(cleaned, []string{"PSModulePath=" + modulesDir})
	}
	return cleaned
}

func spawnDetachedSelfDeleteReaper(workDir, reapExePath, oldPath, rmdirBin, rmdirHome string) error {
	baseEnv := sanitizeSelfDeleteBaseEnv(os.Environ())

	if psPathFn := selfDeletePowerShellPathFn; psPathFn != nil {
		if psExe := strings.TrimSpace(psPathFn()); psExe != "" {
			psArgs, psExtra := buildPowerShellSelfDeleteSpec(reapExePath, oldPath, rmdirBin, rmdirHome)
			psCmd := exec.Command(psExe, psArgs...)
			psCmd.Dir = workDir
			psCmd.Stdin, psCmd.Stdout, psCmd.Stderr = nil, nil, nil
			psCmd.Env = cmdutil.MergeEnv(baseEnv, psExtra)
			psCmd.SysProcAttr = &syscall.SysProcAttr{
				CreationFlags: windows.CREATE_NO_WINDOW,
			}
			if err := psCmd.Start(); err == nil {
				if psCmd.Process != nil {
					_ = psCmd.Process.Release()
				}
				return nil
			}
		}
	}

	cmdExe := resolveSystemExe("cmd.exe")
	pingExe := resolveSystemExe("ping.exe")
	waitForExe := resolveSystemExe("waitfor.exe")
	cmdLine, extraEnv := buildDeferredSelfDeleteSpecWithWaitFor(cmdExe, pingExe, waitForExe, reapExePath, oldPath, rmdirBin, rmdirHome)

	cmd := exec.Command(cmdExe)
	cmd.Dir = workDir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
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

// defaultDeferredSelfDelete relocates the current process CWD out of binDir/appHome,
// sweeps stale managed binary artifacts, attempts a same-volume rename of the running
// executable out of binDir, synchronously removes binDir and appHome (degrading
// gracefully if an external shell CWD still holds binDir), and queues (via
// SetDeferredExitHook when registered, or executes immediately otherwise) the detached
// final `.exe` cleanup command (INS-P0-3, RT-NEW-1, RT-NEW-6, UCI-8).
func defaultDeferredSelfDelete(exePath, binDir, appHome string) error {
	cleanExe := filepath.Clean(exePath)
	cleanBin := filepath.Clean(binDir)
	cleanHome := filepath.Clean(appHome)

	workDir := resolveDeferredWorkDir(cleanHome, cleanBin)
	if selfDeleteChdirFn != nil {
		_ = selfDeleteChdirFn(workDir)
	}

	// Sweep stale `.old`, `.new`, `.new.part`, `.part`, `.tmp.*`, `.stage-*` before renaming or rmdir.
	sweepStaleManagedBinDir(cleanHome, cleanBin)

	reapExe, relocated := relocateRunningExeForSelfDelete(cleanExe, cleanBin, cleanHome)
	oldPath := ""
	rmdirBin := cleanBin
	rmdirHome := cleanHome

	if relocated {
		// exePath is already out of binDir! Synchronously remove binDir and appHome now.
		// If a parent shell CWD holds ERROR_SHARING_VIOLATION on binDir (or a user file
		// remains), os.Remove fails non-fatally and rmdirBin/rmdirHome remain set for
		// the non-destructive background rmdir retry.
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
