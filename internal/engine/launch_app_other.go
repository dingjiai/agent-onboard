//go:build !windows

package engine

import (
	"context"
	"errors"
)

func defaultLaunchDesktopApp(_ context.Context, _ string) error {
	return errors.New("当前系统暂不支持直接拉起桌面端应用")
}
