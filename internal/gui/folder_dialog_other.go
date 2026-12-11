//go:build !windows

package gui

import (
	"errors"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func pickWorkspaceFolder(_ uintptr, _, _ string) (string, bool, error) {
	return "", false, errors.New(i18n.T("当前平台不支持原生文件夹选择对话框", "native folder picker is not supported on this platform"))
}
