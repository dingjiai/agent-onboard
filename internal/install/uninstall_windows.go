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
)

var (
	selfDeleteTempDirFn = os.TempDir
	selfDeleteRenameFn  = os.Rename
	selfDeleteChdirFn   = os.Chdir
)

func resolveSystemExe(name string) string {
	return cmdutil.ResolveSystemExe(nil, name)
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
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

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
	pid := os.Getpid()
	// waitfor.exe accepts ONLY alphanumeric characters in signal names; when ping.exe
	// is blocked by AppLocker/EDR or loopback ICMP fails, waitfor /t 1 sleeps ~1s
	// via a Win32 kernel wait object instead of busy-spinning 60 iterations in ~50ms.
	sleepOuter := fmt.Sprintf(`("%%AO_PING%%" -n 2 127.0.0.1 >nul 2>&1 || "%%AO_WAITFOR%%" /t 1 AOSD%dX%%i >nul 2>&1)`, pid)
	sleepInner := fmt.Sprintf(`("%%AO_PING%%" -n 2 127.0.0.1 >nul 2>&1 || "%%AO_WAITFOR%%" /t 1 AOSDR%dX%%j >nul 2>&1)`, pid)
	cmdLine = fmt.Sprintf(
		`"%s" /d /v:off /s /c "for /L %%i in (1,1,%d) do @(%s & del /f /q "%%AO_DEL_EXE%%" "%%AO_DEL_OLD%%" >nul 2>&1 & if not exist "%%AO_DEL_EXE%%" if not exist "%%AO_DEL_OLD%%" ((for /L %%j in (1,1,%d) do @((if defined AO_DEL_BIN rmdir "%%AO_DEL_BIN%%" >nul 2>&1) & (if defined AO_DEL_HOME rmdir "%%AO_DEL_HOME%%" >nul 2>&1) & (if not defined AO_DEL_HOME exit 0) & (if not exist "%%AO_DEL_HOME%%" exit 0) & %s)) & exit 0))"`,
		cmdExe, deferredSelfDeleteMaxAttempts, sleepOuter, deferredSelfDeleteRmdirTries, sleepInner,
	)
	extraEnv = []string{
		"AO_PING=" + filepath.Clean(pingExe),
		"AO_WAITFOR=" + filepath.Clean(waitForExe),
		"AO_DEL_EXE=" + cleanOrEmpty(exePath),
		"AO_DEL_OLD=" + cleanOrEmpty(oldPath),
		"AO_DEL_BIN=" + cleanOrEmpty(binDir),
		"AO_DEL_HOME=" + cleanOrEmpty(appHome),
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
	baseEnv := cmdutil.UnsetEnv(os.Environ(), "AO_DEL_EXE", "AO_DEL_OLD", "AO_DEL_BIN", "AO_DEL_HOME", "AO_PING", "AO_WAITFOR")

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
