//go:build windows

package diagbundle

import (
	"fmt"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
)

// DefaultDesktopDir resolves the active user's Desktop folder via KnownFolderPath,
// which transparently follows OneDrive Desktop redirection on Windows.
func DefaultDesktopDir() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", fmt.Errorf(i18n.T("定位 Windows 桌面目录失败：%w", "failed to locate Windows Desktop directory: %w"), err)
	}
	return dir, nil
}

func shortPathAlias(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	pPtr, err := windows.UTF16PtrFromString(trimmed)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 260)
	n, err := windows.GetShortPathName(pPtr, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return ""
	}
	if int(n) >= len(buf) {
		buf = make([]uint16, n+1)
		n, err = windows.GetShortPathName(pPtr, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || int(n) >= len(buf) {
			return ""
		}
	}
	short := windows.UTF16ToString(buf[:n])
	if strings.EqualFold(short, trimmed) {
		return ""
	}
	return short
}
