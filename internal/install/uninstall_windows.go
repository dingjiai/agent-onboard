//go:build windows

package install

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

const (
	deferredSelfDeleteMaxAttempts = 60
	deferredSelfDeleteRmdirTries  = 5
)

func resolveSystemExe(name string) string {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	candidate := filepath.Join(sysRoot, "System32", name)
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return name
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
	candidates := []string{os.TempDir(), sysRoot}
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

// buildDeferredSelfDeleteSpec constructs the cmd.exe /d /v:off /s /c command line and
// environment variables used for deferred self-deletion on Windows.
// Paths and ping.exe are passed via child environment variables so spaces, '&', '%', '!',
// and ')' inside user profile paths can never break batch syntax or depend on PATH.
// Once both exe and .old are gone, it transitions into a bounded 5-attempt rmdir loop and
// exits immediately so keeping an unrelated user file never causes a 60s reinstall race.
func buildDeferredSelfDeleteSpec(cmdExe, pingExe, exePath, binDir, appHome string) (cmdLine string, extraEnv []string) {
	if strings.TrimSpace(pingExe) == "" {
		pingExe = resolveSystemExe("ping.exe")
	}
	cleanExe := filepath.Clean(exePath)
	cleanOld := cleanExe + ".old"
	cleanBin := filepath.Clean(binDir)
	cleanHome := filepath.Clean(appHome)

	cmdLine = fmt.Sprintf(
		`"%s" /d /v:off /s /c "for /L %%i in (1,1,%d) do @("%%AO_PING%%" -n 2 127.0.0.1 >nul 2>&1 & del /f /q "%%AO_DEL_EXE%%" "%%AO_DEL_OLD%%" >nul 2>&1 & if not exist "%%AO_DEL_EXE%%" if not exist "%%AO_DEL_OLD%%" ((for /L %%j in (1,1,%d) do @(rmdir "%%AO_DEL_BIN%%" >nul 2>&1 & rmdir "%%AO_DEL_HOME%%" >nul 2>&1 & (if not exist "%%AO_DEL_HOME%%" exit 0) & "%%AO_PING%%" -n 2 127.0.0.1 >nul 2>&1)) & exit 0))"`,
		cmdExe, deferredSelfDeleteMaxAttempts, deferredSelfDeleteRmdirTries,
	)
	extraEnv = []string{
		"AO_PING=" + filepath.Clean(pingExe),
		"AO_DEL_EXE=" + cleanExe,
		"AO_DEL_OLD=" + cleanOld,
		"AO_DEL_BIN=" + cleanBin,
		"AO_DEL_HOME=" + cleanHome,
	}
	return cmdLine, extraEnv
}

// defaultDeferredSelfDelete spawns a windowless cmd.exe (/d disables AutoRun,
// /v:off disables delayed expansion) from a safe non-target working directory that retries
// up to ~60s until the current process exits, then deletes the binary, any leftover .old
// file, and retries removing binDir and appHome if empty.
func defaultDeferredSelfDelete(exePath, binDir, appHome string) error {
	cmdExe := resolveSystemExe("cmd.exe")
	pingExe := resolveSystemExe("ping.exe")
	cmdLine, extraEnv := buildDeferredSelfDeleteSpec(cmdExe, pingExe, exePath, binDir, appHome)

	cmd := exec.Command(cmdExe)
	cmd.Dir = resolveDeferredWorkDir(appHome, binDir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.Env = append(os.Environ(), extraEnv...)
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
