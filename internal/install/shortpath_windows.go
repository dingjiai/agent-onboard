//go:build windows

package install

import (
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"golang.org/x/sys/windows"
)

func toExtendedShortPathInput(path string) (ext string, hadExtended bool) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", false
	}
	hadExtended = strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `\\.\`)
	return fsutil.ToExtendedWinPath(trimmed), hadExtended
}

func stripExtendedShortPathOutput(path string) string {
	if strings.HasPrefix(path, `\\?\UNC\`) || strings.HasPrefix(path, `\\?\unc\`) {
		return `\\` + path[8:]
	}
	if strings.HasPrefix(path, `\\?\`) {
		return path[4:]
	}
	return path
}

func tryWindowsShortPath(path string) (string, bool) {
	extIn, hadExtended := toExtendedShortPathInput(path)
	if extIn == "" {
		return "", false
	}
	src, err := windows.UTF16PtrFromString(extIn)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(src, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return "", false
	}
	if int(n) >= len(buf) {
		buf = make([]uint16, n+1)
		n, err = windows.GetShortPathName(src, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || int(n) >= len(buf) {
			return "", false
		}
	}
	out := windows.UTF16ToString(buf[:n])
	if !hadExtended {
		out = stripExtendedShortPathOutput(out)
	}
	return out, true
}
