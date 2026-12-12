//go:build !windows

package launch

import (
	"errors"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func expandPlatformEnvVars(s string) string { return s }

func detectSystemGitBash(_ string) (string, bool) { return "", false }

func readPlatformUserEnv(_ bool) map[string]string { return nil }

func posixSingleQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func formatDarwinTerminalCommand(req WorkspaceLaunchRequest, targetBin string) string {
	var parts, cp, un []string
	for _, p := range req.ExtraPaths {
		if t := strings.TrimSpace(p); t != "" {
			cp = append(cp, t)
		}
	}
	if len(cp) > 0 {
		parts = append(parts, `export PATH=`+posixSingleQuote(strings.Join(cp, ":"))+`:"$PATH"`)
	}
	for _, k := range req.UnsetEnv {
		if t := strings.TrimSpace(k); t != "" {
			un = append(un, t)
		}
	}
	if len(un) > 0 {
		parts = append(parts, "unset "+strings.Join(un, " "))
	}
	keys := make([]string, 0, len(req.ExtraEnv))
	for k := range req.ExtraEnv {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if tk, tv := strings.TrimSpace(k), strings.TrimSpace(req.ExtraEnv[k]); tk != "" && tv != "" {
			parts = append(parts, "export "+tk+"="+posixSingleQuote(tv))
		}
	}
	cmdParts := []string{posixSingleQuote(targetBin)}
	for _, a := range req.Args {
		cmdParts = append(cmdParts, posixSingleQuote(a))
	}
	if wsDir := strings.TrimSpace(req.WorkspaceDir); wsDir != "" {
		parts = append(parts, "cd "+posixSingleQuote(wsDir))
	}
	return strings.Join(append(parts, strings.Join(cmdParts, " ")), " && ")
}

func escapeAppleScriptString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func defaultLaunchWorkspace(req WorkspaceLaunchRequest) error {
	targetBin := strings.TrimSpace(req.BinaryPath)
	if targetBin == "" {
		targetBin = strings.TrimSpace(req.BinaryName)
	}
	if targetBin == "" {
		return errors.New(i18n.T("未指定要启动的助手命令", "assistant command to launch is not specified"))
	}
	if runtime.GOOS == "darwin" {
		shellCmd := formatDarwinTerminalCommand(req, targetBin)
		script := `tell application "Terminal" to do script "` + escapeAppleScriptString(shellCmd) + `"`
		c := exec.Command("osascript", "-e", script)
		c.Dir = req.WorkspaceDir
		c.Env = req.MergedEnv
		if err := c.Start(); err != nil {
			return err
		}
		if c.Process != nil {
			_ = c.Process.Release()
		}
		return nil
	}
	return errors.New(i18n.T("当前非图形终端环境不支持自动弹出新窗口", "opening a new terminal window automatically is not supported in this non-graphical environment"))
}
