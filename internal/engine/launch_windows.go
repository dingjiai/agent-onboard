//go:build windows

package engine

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
)

// defaultLaunchWorkspace launches the target CLI in a fresh terminal window.
// Shell precedence: managed pwsh.exe -> system pwsh.exe -> powershell.exe -> cmd.exe.
// When Windows Terminal (wt.exe) is installed and a PowerShell host is selected, it launches via:
//
//	wt.exe -w new -d <WorkspaceDir> -- <shellExe> -NoLogo -NoProfile -NoExit -ExecutionPolicy Bypass -EncodedCommand <UTF-16LE Base64>
//
// Encoding the bootstrap script as UTF-16LE Base64 avoids both wt.exe bare-semicolon tab splitting
// and wt.exe IPC environment variable drops. If wt.exe fails to start, it seamlessly falls back
// to CREATE_NEW_CONSOLE directly launching the selected PowerShell/cmd executable.
func defaultLaunchWorkspace(req WorkspaceLaunchRequest) error {
	targetBin := strings.TrimSpace(req.BinaryPath)
	if targetBin == "" {
		targetBin = strings.TrimSpace(req.BinaryName)
	}
	if targetBin == "" {
		targetBin = "codex"
	}

	shellKind, shellExe := resolveWindowsLaunchShell(
		req.AppHome,
		exec.LookPath,
		os.Stat,
		func(rel string) string { return cmdutil.ResolveSystemExe(nil, rel) },
	)

	if shellKind == "pwsh" || shellKind == "powershell" {
		script := buildPowerShellBootstrapScript(req, targetBin)
		encoded := encodePowerShellUTF16LEBase64(script)

		// Try Windows Terminal first (do NOT filter 0-byte WindowsApps APPEXECLINK reparse points).
		if wtExe, ok := findWindowsTerminalExe(exec.LookPath, os.Stat, os.Getenv("LOCALAPPDATA")); ok {
			wtArgs := buildWTLaunchArgs(req.WorkspaceDir, shellExe, encoded)
			wtCmd := exec.Command(wtExe, wtArgs...)
			wtCmd.Dir = req.WorkspaceDir
			wtCmd.Env = req.MergedEnv
			if err := wtCmd.Start(); err == nil {
				if wtCmd.Process != nil {
					_ = wtCmd.Process.Release()
				}
				return nil
			}
			// Fall through to direct CREATE_NEW_CONSOLE launch so terminal startup never fails.
		}

		c := exec.Command(shellExe, "-NoLogo", "-NoProfile", "-NoExit", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encoded)
		c.Dir = req.WorkspaceDir
		c.Env = req.MergedEnv
		c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE}
		if err := c.Start(); err != nil {
			return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
		}
		if c.Process != nil {
			_ = c.Process.Release()
		}
		return nil
	}

	cmdExe := shellExe
	if cmdExe == "" {
		cmdExe = cmdutil.ResolveSystemExe(nil, "cmd.exe")
	}
	cmdLine, err := formatCmdLaunchCommandLine(cmdExe, targetBin, req.Args)
	if err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	c := exec.Command(cmdExe)
	c.Dir = req.WorkspaceDir
	c.Env = req.MergedEnv
	c.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_CONSOLE,
		CmdLine:       cmdLine,
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	if c.Process != nil {
		_ = c.Process.Release()
	}
	return nil
}
