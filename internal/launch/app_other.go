//go:build !windows && !darwin

package launch

import (
	"context"
	"errors"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func defaultIsDesktopAppRunning(_ string) bool {
	return false
}

func defaultLaunchDesktopAppWithEnv(_ context.Context, _ string, _ []string) (bool, error) {
	return false, errors.New(i18n.T("当前系统暂不支持直接拉起桌面端应用", "launching the desktop app directly is not supported on this OS"))
}
