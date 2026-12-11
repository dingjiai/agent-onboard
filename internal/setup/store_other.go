//go:build !windows

package setup

import (
	"context"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (r *Runner) execRemoveStoreAppx(ctx context.Context, displayName, pkg string) (string, error) {
	if r.CmdRunner != nil {
		return r.CmdRunner(ctx, "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-Command", buildRemoveStoreAppxCommand(pkg)}, nil)
	}
	return "", &ui.UserError{
		Title: i18n.Tf("当前系统不支持自动卸载 %s", "Automatic %s uninstall is not supported on this OS", displayName),
		Cause: i18n.Tf("%s 自动卸载仅支持 Windows。", "Automatic %s uninstall is only supported on Windows.", displayName),
	}
}
