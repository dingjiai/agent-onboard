//go:build !windows

package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func defaultDeferredSelfDelete(_, binDir, appHome string) error {
	_ = fsutil.RemoveStrictDescendant(appHome, binDir)
	_ = os.Remove(appHome)
	return nil
}

func externalDirNeedsAdmin(dir string) bool {
	if os.Geteuid() == 0 {
		return false
	}
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return false
	}
	f, err := os.CreateTemp(clean, ".ao-perm-*")
	if err != nil {
		return true
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return false
}

func externalUninstallNeedsAdminOS(_, _, location string) bool {
	return externalDirNeedsAdmin(filepath.Dir(location))
}

func uninstallExternalRuntimeOS(_ context.Context, _, displayName, externalLocation string, _ CommandRunner) error {
	return externalManualUninstallErr(displayName, externalLocation, i18n.T("请通过系统包管理器（如 brew / apt / dnf / nvm）手动卸载。", "Uninstall it manually via your system package manager (brew / apt / dnf / nvm)."))
}

func removeExternalNpmPathsElevated(_ context.Context, extPrefix, npmPackage string, _, _ []string) error {
	return &ui.UserError{
		Title: i18n.Tf("卸载外部 %s 需要管理员权限", "Administrator privileges required to uninstall external %s", npmPackage),
		Cause: i18n.Tf("当前用户对目录 %s 没有写权限。", "Current user does not have write permission to %s.", extPrefix),
		Fix:   []string{i18n.Tf("请在终端执行：sudo npm uninstall -g --prefix %q %s", "Run in terminal: sudo npm uninstall -g --prefix %q %s", extPrefix, npmPackage)},
	}
}

func removeExternalFileElevated(_ context.Context, filePath string) error {
	return &ui.UserError{
		Title: i18n.T("删除外部文件需要管理员权限", "Administrator privileges required to remove external binary"),
		Cause: i18n.Tf("当前用户对路径 %s 没有写权限。", "Current user does not have write permission to %s.", filePath),
		Fix:   []string{i18n.Tf("请在终端执行：sudo rm -f %q", "Run in terminal: sudo rm -f %q", filePath)},
	}
}
