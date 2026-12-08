//go:build windows

package diagbundle

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// defaultDesktopDir resolves the active user's Desktop folder via KnownFolderPath,
// which transparently follows OneDrive Desktop redirection on Windows.
func defaultDesktopDir() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", fmt.Errorf("定位 Windows 桌面目录失败：%w", err)
	}
	return dir, nil
}
