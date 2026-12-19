//go:build !windows

package fsutil

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func isTransientFileLockErr(_ error) bool {
	return false
}

func fixLongPlatformPath(path string) string {
	return path
}

func resolveStrictExistingPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func clearReadOnlyPath(_ string) {}

// DefaultDesktopDir resolves the active user's Desktop folder on non-Windows platforms.
func DefaultDesktopDir() (string, error) {
	home, homeErr := os.UserHomeDir()
	if dir := resolveXDGDesktopDir(home, os.Getenv("XDG_DESKTOP_DIR"), os.Getenv("XDG_CONFIG_HOME")); dir != "" {
		return dir, nil
	}
	return "", fmt.Errorf(i18n.T("定位桌面目录失败：%w", "failed to locate Desktop directory: %w"), homeErr)
}

// ReplaceFile atomically replaces target with source on non-Windows platforms.
func ReplaceFile(source, target string) error {
	return os.Rename(source, target)
}
