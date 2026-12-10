//go:build !windows

package engine

import (
	"context"
	"errors"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func defaultLaunchDesktopApp(_ context.Context, _ string) error {
	return defaultLaunchDesktopAppWithEnv(context.Background(), "", nil)
}

func defaultLaunchDesktopAppWithEnv(_ context.Context, _ string, _ []string) error {
	return errors.New(i18n.T("当前系统暂不支持直接拉起桌面端应用", "launching the desktop app directly is not supported on this OS"))
}
