//go:build windows

package install

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func toExtendedShortPathInput(path string) (ext string, hadExtended bool) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", false
	}
	if strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `\\.\`) {
		return trimmed, true
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		abs = filepath.Clean(trimmed)
	} else {
		abs = filepath.Clean(abs)
	}
	if strings.HasPrefix(abs, `\\?\`) || strings.HasPrefix(abs, `\\.\`) {
		return abs, true
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(abs, `\\`), false
	}
	if len(abs) >= 3 && ((abs[0] >= 'a' && abs[0] <= 'z') || (abs[0] >= 'A' && abs[0] <= 'Z')) && abs[1] == ':' && abs[2] == '\\' {
		return `\\?\` + abs, false
	}
	return abs, false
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
