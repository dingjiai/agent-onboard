//go:build !windows

package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"golang.org/x/sys/unix"
)

func defaultDeferredSelfDelete(exePath, _, _ string) error { return os.Remove(exePath) }

func isProtectedWindowsDir(string) bool { return false }

func externalUninstallNeedsAdminOS(_, driver, location string) bool {
	if os.Geteuid() == 0 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(driver), "macos-app") {
		return CheckMacAppBundleWritable(location) != nil
	}
	dir := filepath.Clean(strings.TrimSpace(filepath.Dir(location)))
	if dir == "" || dir == "." {
		return false
	}
	return unix.Access(dir, unix.W_OK) != nil
}

func uninstallExternalRuntimeOS(_ context.Context, _, displayName, externalLocation string, _ CommandRunner) error {
	return externalManualUninstallErr(displayName, externalLocation, i18n.T("请通过系统包管理器（如 brew / apt / dnf / nvm）手动卸载。", "Uninstall it manually via your system package manager (brew / apt / dnf / nvm)."))
}

func removePathsElevated(_ context.Context, paths []string) error {
	target := strings.Join(paths, " ")
	return &ui.UserError{
		Title: i18n.T("清理外部组件需要管理员权限", "Administrator privileges required to remove external files"),
		Cause: i18n.Tf("当前用户对路径没有写权限：%s", "Current user lacks write permission for: %s", target),
		Fix:   []string{i18n.Tf("请在终端使用 sudo 移除：%s", "Remove in terminal with sudo: rm -rf %s", target)},
	}
}
