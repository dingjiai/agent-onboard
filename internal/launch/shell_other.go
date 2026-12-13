//go:build !windows

package launch

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
)

var posixEnvNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func expandPlatformEnvVars(s string) string { return s }

func detectSystemGitBash(_ string) (string, bool) { return "", false }

func readPlatformUserEnv(_ bool) map[string]string { return nil }

func readPlatformUserPath() (string, bool, error) {
	val, err := install.DefaultUserPathStore().Get()
	return val, false, err
}

func posixSingleQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func validateNoShellControlChars(val string) error {
	if strings.ContainsAny(val, "\r\n\x00") {
		return errors.New(i18n.T("启动参数或环境变量包含非法换行或空字符", "launch argument or environment value contains illegal newline or NUL byte"))
	}
	return nil
}

func validatePosixEnvName(name string) error {
	if !posixEnvNameRe.MatchString(name) {
		return fmt.Errorf(i18n.T("非法环境变量名：%q", "invalid POSIX environment variable name: %q"), name)
	}
	return nil
}

func formatDarwinTerminalCommand(req WorkspaceLaunchRequest, targetBin string) (string, error) {
	if err := validateNoShellControlChars(targetBin); err != nil {
		return "", err
	}
	if err := validateNoShellControlChars(req.WorkspaceDir); err != nil {
		return "", err
	}
	var parts, cp, un []string
	for _, p := range req.ExtraPaths {
		if err := validateNoShellControlChars(p); err != nil {
			return "", err
		}
		if t := strings.TrimSpace(p); t != "" {
			cp = append(cp, t)
		}
	}
	if len(cp) > 0 {
		parts = append(parts, `export PATH=`+posixSingleQuote(strings.Join(cp, ":"))+`:"$PATH"`)
	}
	for _, k := range req.UnsetEnv {
		if t := strings.TrimSpace(k); t != "" {
			if err := validatePosixEnvName(t); err != nil {
				return "", err
			}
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
		tk := strings.TrimSpace(k)
		if tk == "" {
			continue
		}
		if err := validatePosixEnvName(tk); err != nil {
			return "", err
		}
		rawVal := req.ExtraEnv[k]
		if err := validateNoShellControlChars(rawVal); err != nil {
			return "", err
		}
		if tv := strings.TrimSpace(rawVal); tv != "" {
			parts = append(parts, "export "+tk+"="+posixSingleQuote(tv))
		}
	}
	cmdParts := []string{posixSingleQuote(targetBin)}
	for _, a := range req.Args {
		if err := validateNoShellControlChars(a); err != nil {
			return "", err
		}
		cmdParts = append(cmdParts, posixSingleQuote(a))
	}
	if wsDir := strings.TrimSpace(req.WorkspaceDir); wsDir != "" {
		parts = append(parts, "cd "+posixSingleQuote(wsDir))
	}
	return strings.Join(append(parts, strings.Join(cmdParts, " ")), " && "), nil
}

func mapDarwinOsascriptError(err error, output []byte) error {
	if err == nil {
		return nil
	}
	outStr := strings.TrimSpace(string(output))
	combined := strings.ToLower(outStr + " " + err.Error())
	if strings.Contains(combined, "-1743") || strings.Contains(combined, "not authorized to send apple events") {
		return errors.New(i18n.T(
			"macOS 拒绝了自动打开终端（错误 -1743）：请在“系统设置 → 隐私与安全性 → 自动化”中允许当前应用控制“终端 (Terminal)”，然后重试。",
			"macOS denied opening Terminal automatically (error -1743): enable Terminal control for this app in System Settings -> Privacy & Security -> Automation and retry.",
		))
	}
	if outStr != "" {
		return fmt.Errorf("%w: %s", err, outStr)
	}
	return err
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
		shellCmd, err := formatDarwinTerminalCommand(req, targetBin)
		if err != nil {
			return err
		}
		const appleScript = "on run argv\n\ttell application \"Terminal\" to do script (item 1 of argv)\nend run"
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "osascript", "-e", appleScript, "--", shellCmd)
		c.Dir = req.WorkspaceDir
		c.Env = req.MergedEnv
		out, runErr := c.CombinedOutput()
		return mapDarwinOsascriptError(runErr, out)
	}
	return errors.New(i18n.T("当前非图形终端环境不支持自动弹出新窗口", "opening a new terminal window automatically is not supported in this non-graphical environment"))
}
