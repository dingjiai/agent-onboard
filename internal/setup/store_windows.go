//go:build windows

package setup

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"golang.org/x/sys/windows"
)

var runElevatedWaitStoreAppxFn = install.RunElevatedWait

func (r *Runner) execRemoveStoreAppx(ctx context.Context, displayName, pkg string) (string, error) {
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	innerCmd := buildRemoveStoreAppxCommand(pkg)
	psArgs := []string{"-NoProfile", "-NonInteractive", "-Command", innerCmd}
	if r.CmdRunner != nil {
		return r.CmdRunner(ctx, psExe, psArgs, nil)
	}
	cmd, err := cmdutil.PrepareCommand(ctx, psExe, psArgs, nil)
	if err != nil {
		return "", fmt.Errorf(i18n.T("准备卸载 %s 命令失败：%w", "failed to prepare %s uninstall command: %w"), displayName, err)
	}
	raw, err := cmdutil.CombinedOutput(cmd)
	out := string(raw)
	if err != nil && !windows.GetCurrentProcessToken().IsElevated() && isAdminRequiredStoreAppxErr(out, err) {
		if r.UI != nil {
			r.UI.Warn(i18n.Tf("卸载 %s 需要管理员权限，正在请求 Windows 管理员授权重试...", "Administrator elevation is required to uninstall %s; requesting UAC elevation to retry...", displayName))
		}
		return runElevatedRemoveStoreAppx(ctx, psExe, innerCmd)
	}
	return out, err
}

func isAdminRequiredStoreAppxErr(out string, err error) bool {
	combined := strings.ToLower(out)
	if err != nil {
		combined += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(combined, "0x80073d28") || strings.Contains(combined, "error_packaged_service_requires_admin_privileges")
}

func runElevatedRemoveStoreAppx(ctx context.Context, psExe, innerCmd string) (string, error) {
	code, runErr := runElevatedWaitStoreAppxFn(ctx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", cmdutil.PSModulePathPin + innerCmd})
	if errors.Is(runErr, install.ErrElevationCanceled) {
		return "", install.ErrElevationCanceled
	}
	if runErr != nil {
		return "", runErr
	}
	if code != 0 {
		return "", fmt.Errorf("elevated Remove-AppxPackage exited with code %d", code)
	}
	return "", nil
}
