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

const deferredSelfDeleteMaxAttempts = 60

func resolveSystemCmdExe() string {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	candidate := filepath.Join(sysRoot, "System32", "cmd.exe")
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return "cmd.exe"
}

// buildDeferredSelfDeleteSpec constructs the cmd.exe /d /v:off /c command line and
// environment variables used for deferred self-deletion on Windows.
// Paths are passed via child environment variables so spaces, '&', '%', '!', and ')'
// inside user profile paths can never break batch syntax or trigger command injection.
func buildDeferredSelfDeleteSpec(cmdExe, exePath, binDir, appHome string) (cmdLine string, extraEnv []string) {
	cleanExe := filepath.Clean(exePath)
	cleanOld := cleanExe + ".old"
	cleanBin := filepath.Clean(binDir)
	cleanHome := filepath.Clean(appHome)

	cmdLine = fmt.Sprintf(
		`"%s" /d /v:off /c "for /L %%i in (1,1,%d) do @(ping -n 2 127.0.0.1 >nul & del /f /q "%%AO_DEL_EXE%%" "%%AO_DEL_OLD%%" >nul 2>&1 & if not exist "%%AO_DEL_EXE%%" (rmdir "%%AO_DEL_BIN%%" >nul 2>&1 & rmdir "%%AO_DEL_HOME%%" >nul 2>&1 & exit 0))"`,
		cmdExe, deferredSelfDeleteMaxAttempts,
	)
	extraEnv = []string{
		"AO_DEL_EXE=" + cleanExe,
		"AO_DEL_OLD=" + cleanOld,
		"AO_DEL_BIN=" + cleanBin,
		"AO_DEL_HOME=" + cleanHome,
	}
	return cmdLine, extraEnv
}

// defaultDeferredSelfDelete spawns a detached, windowless cmd.exe (/d disables AutoRun,
// /v:off disables delayed expansion) that retries up to ~60s until the current process exits
// (including when a double-clicked console pauses at "按回车键退出..."), then deletes the
// binary, any leftover .old file, binDir, and appHome if empty.
func defaultDeferredSelfDelete(exePath, binDir, appHome string) error {
	cmdExe := resolveSystemCmdExe()
	cmdLine, extraEnv := buildDeferredSelfDeleteSpec(cmdExe, exePath, binDir, appHome)

	cmd := exec.Command(cmdExe)
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS,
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
