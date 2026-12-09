//go:build windows

package engine

import (
	"fmt"
	"os/exec"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
)

func defaultLaunchWorkspace(req WorkspaceLaunchRequest) error {
	targetBin := strings.TrimSpace(req.BinaryName)
	if targetBin == "" {
		targetBin = "codex"
	}

	psExe := cmdutil.ResolveSystemExe(nil, "WindowsPowerShell\\v1.0\\powershell.exe")
	if psExe == "" {
		if found, err := exec.LookPath("powershell.exe"); err == nil {
			psExe = found
		}
	}

	// Prefer Windows Terminal (wt.exe) when installed on Windows 11/10.
	if wtExe, err := exec.LookPath("wt.exe"); err == nil && strings.TrimSpace(wtExe) != "" && psExe != "" {
		wtCmd := exec.Command(
			wtExe,
			"-d", req.WorkspaceDir,
			psExe, "-NoExit", "-ExecutionPolicy", "Bypass", "-Command", targetBin,
		)
		wtCmd.Dir = req.WorkspaceDir
		wtCmd.Env = req.MergedEnv
		if err := wtCmd.Start(); err == nil {
			if wtCmd.Process != nil {
				_ = wtCmd.Process.Release()
			}
			return nil
		}
	}

	cmdExe := cmdutil.ResolveSystemExe(nil, "cmd.exe")
	args := buildCmdStartArgs(req.WorkspaceDir, psExe, cmdExe, targetBin)

	c := exec.Command(cmdExe, args...)
	c.Dir = req.WorkspaceDir
	c.Env = req.MergedEnv
	if err := c.Start(); err != nil {
		return fmt.Errorf("启动终端进程失败：%w", err)
	}
	if c.Process != nil {
		_ = c.Process.Release()
	}
	return nil
}

// buildCmdStartArgs constructs the cmd.exe /c start arguments with an explicit empty
// quoted title ("") so cmd.exe never misinterprets a spaceless target or flag as the title.
func buildCmdStartArgs(workspaceDir, psExe, cmdExe, targetBin string) []string {
	if psExe != "" {
		return []string{"/c", "start", "", "/D", workspaceDir, psExe, "-NoExit", "-ExecutionPolicy", "Bypass", "-Command", targetBin}
	}
	return []string{"/c", "start", "", "/D", workspaceDir, cmdExe, "/k", targetBin}
}
