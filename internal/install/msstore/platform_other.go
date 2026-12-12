//go:build !windows

package msstore

import (
	"context"
	"errors"
	"os/exec"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func defaultLookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func defaultIsElevated() bool {
	return false
}

func defaultRunElevatedWait(_ context.Context, _ string, _ []string) (uint32, error) {
	return 1, errors.New(i18n.T("管理员提权安装仅支持 Windows", "Elevated installation is only supported on Windows"))
}
