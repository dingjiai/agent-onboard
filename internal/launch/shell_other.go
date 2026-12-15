//go:build !windows

package launch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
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

func formatDarwinTerminalCommand(req WorkspaceLaunchRequest, targetBin, pipe string) (string, string, error) {
	if err := validateNoShellControlChars(targetBin); err != nil {
		return "", "", err
	}
	if err := validateNoShellControlChars(req.WorkspaceDir); err != nil {
		return "", "", err
	}
	var parts, cp, un []string
	var payload strings.Builder
	if len(req.ExtraEnv) > 0 {
		if err := validateNoShellControlChars(pipe); err != nil {
			return "", "", err
		}
		keys := slices.Sorted(maps.Keys(req.ExtraEnv))
		var reads []string
		for _, key := range keys {
			if err := validatePosixEnvName(key); err != nil {
				return "", "", err
			}
			value := req.ExtraEnv[key]
			if err := validateNoShellControlChars(value); err != nil {
				return "", "", err
			}
			reads = append(reads, "IFS= read -r "+key)
			payload.WriteString(value)
			payload.WriteByte('\n')
		}
		parts = append(parts, "{ "+strings.Join(reads, " && ")+"; } < "+posixSingleQuote(pipe), "export "+strings.Join(keys, " "))
	}
	for _, p := range req.ExtraPaths {
		if err := validateNoShellControlChars(p); err != nil {
			return "", "", err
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
				return "", "", err
			}
			un = append(un, t)
		}
	}
	if len(un) > 0 {
		parts = append(parts, "unset "+strings.Join(un, " "))
	}
	cmdParts := []string{posixSingleQuote(targetBin)}
	for _, a := range req.Args {
		if err := validateNoShellControlChars(a); err != nil {
			return "", "", err
		}
		cmdParts = append(cmdParts, posixSingleQuote(a))
	}
	if wsDir := strings.TrimSpace(req.WorkspaceDir); wsDir != "" {
		parts = append(parts, "cd "+posixSingleQuote(wsDir))
	}
	command := strings.Join(append(parts, strings.Join(cmdParts, " ")), " && ")
	return "( " + command + " )", payload.String(), nil
}

func sendDarwinEnv(ctx context.Context, pipe, payload string) error {
	writer := exec.CommandContext(ctx, "/bin/sh", "-c", `test -p "$1" && exec /bin/cat > "$1"`, "agent-onboard", pipe)
	writer.Stdin = strings.NewReader(payload)
	if err := writer.Run(); err != nil {
		return fmt.Errorf(i18n.T("无法向终端传递启动环境：%w", "failed to deliver the terminal environment: %w"), err)
	}
	return nil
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
		var pipe string
		if len(req.ExtraEnv) > 0 {
			dir, err := os.MkdirTemp("", "agent-onboard-")
			if err != nil {
				return err
			}
			defer os.Remove(dir)
			pipe = filepath.Join(dir, "env")
			if err := unix.Mkfifo(pipe, 0o600); err != nil {
				return err
			}
			defer os.Remove(pipe)
		}
		shellCmd, payload, err := formatDarwinTerminalCommand(req, targetBin, pipe)
		if err != nil {
			return err
		}
		const appleScript = "on run argv\n\ttell application \"Terminal\" to do script (item 1 of argv)\nend run"
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "osascript", "-e", appleScript, "--", shellCmd)
		c.Dir = req.WorkspaceDir
		out, runErr := c.CombinedOutput()
		if runErr != nil || pipe == "" {
			return mapDarwinOsascriptError(runErr, out)
		}
		sendCtx, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		return sendDarwinEnv(sendCtx, pipe, payload)
	}
	if req.RequireNewWindow || !isInteractiveTTY(os.Stdin, os.Stdout) {
		return errors.New(i18n.T("当前非图形终端环境不支持自动弹出新窗口", "opening a new terminal window automatically is not supported in this non-graphical environment"))
	}
	return runForegroundWorkspace(req, targetBin, os.Stdin, os.Stdout, os.Stderr)
}

func isInteractiveTTY(stdin, stdout *os.File) bool {
	if stdin == nil || stdout == nil {
		return false
	}
	return term.IsTerminal(int(stdin.Fd())) && term.IsTerminal(int(stdout.Fd()))
}

// runForegroundWorkspace executes the assistant directly in the current terminal
// with the controlled workspace directory and in-memory environment (never writing
// credentials into shell RC files), forwarding SIGTERM and preserving exit codes.
func runForegroundWorkspace(req WorkspaceLaunchRequest, targetBin string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(context.Background(), targetBin, req.Args, req.MergedEnv, nil)
	if err != nil {
		return err
	}
	if wsDir := strings.TrimSpace(req.WorkspaceDir); wsDir != "" {
		cmd.Dir = wsDir
	}
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	leaveForeground := ui.EnterForegroundChild()
	defer leaveForeground()

	termCh := make(chan os.Signal, 1)
	signal.Notify(termCh, syscall.SIGTERM)
	defer signal.Stop(termCh)

	if err := cmd.Start(); err != nil {
		return err
	}

	waitDone := make(chan struct{})
	go func() {
		select {
		case <-termCh:
			if cmd.Process != nil {
				_ = cmd.Process.Signal(syscall.SIGTERM)
			}
		case <-waitDone:
		}
	}()

	waitErr := cmd.Wait()
	close(waitDone)
	if waitErr == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		code := exitErr.ExitCode()
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
		if code <= 0 {
			code = 1
		}
		label := strings.TrimSpace(req.BinaryName)
		if label == "" {
			label = filepath.Base(targetBin)
		}
		return &ui.UserError{
			Title:    i18n.Tf("%s 已退出（退出码 %d）", "%s exited with status %d", label, code),
			Cause:    exitErr.Error(),
			ExitCode: code,
			Err:      exitErr,
		}
	}
	return waitErr
}
