//go:build windows

package setup

import (
	"context"
	"fmt"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func (r *Runner) execRemoveStoreAppx(ctx context.Context, displayName, pkg string) (string, error) {
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	psArgs := []string{"-NoProfile", "-NonInteractive", "-Command", buildRemoveStoreAppxCommand(pkg)}
	if r.CmdRunner != nil {
		return r.CmdRunner(ctx, psExe, psArgs, nil)
	}
	cmd, err := cmdutil.PrepareCommand(ctx, psExe, psArgs, nil)
	if err != nil {
		return "", fmt.Errorf(i18n.T("准备卸载 %s 命令失败：%w", "failed to prepare %s uninstall command: %w"), displayName, err)
	}
	raw, err := cmdutil.Output(cmd)
	return string(raw), err
}
