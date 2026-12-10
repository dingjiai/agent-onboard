//go:build !windows

package diagbundle

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// defaultDesktopDir resolves the active user's Desktop folder on non-Windows platforms.
func DefaultDesktopDir() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DESKTOP_DIR")); xdg != "" {
		return filepath.Clean(xdg), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("定位桌面目录失败：%w", err)
	}
	return filepath.Join(home, "Desktop"), nil
}

func shortPathAlias(string) string { return "" }
