//go:build windows

package diagbundle

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func toExtendedDiagPath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `\\.\`) {
		return trimmed
	}
	clean := filepath.Clean(trimmed)
	if strings.HasPrefix(clean, `\\`) {
		return `\\?\UNC\` + strings.TrimPrefix(clean, `\\`)
	}
	if len(clean) >= 3 && ((clean[0] >= 'a' && clean[0] <= 'z') || (clean[0] >= 'A' && clean[0] <= 'Z')) && clean[1] == ':' && clean[2] == '\\' {
		return `\\?\` + clean
	}
	return ""
}

func stripExtendedDiagPath(path string) string {
	if strings.HasPrefix(path, `\\?\UNC\`) || strings.HasPrefix(path, `\\?\unc\`) {
		return `\\` + path[8:]
	}
	if strings.HasPrefix(path, `\\?\`) {
		return path[4:]
	}
	return path
}

// resolvePlatformPathAliases resolves both the Windows 8.3 short path and the
// expanded long path (using \\?\ extended-length prefixes) when path exists on
// disk so PathMasker masks all short/long representations of local user dirs (DU-P0-2).
func resolvePlatformPathAliases(path string) (shortPath, longPath string) {
	ext := toExtendedDiagPath(path)
	if ext == "" {
		return "", ""
	}
	ptr, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return "", ""
	}

	sBuf := make([]uint16, windows.MAX_PATH)
	if sn, sErr := windows.GetShortPathName(ptr, &sBuf[0], uint32(len(sBuf))); sErr == nil && sn > 0 {
		if int(sn) >= len(sBuf) {
			sBuf = make([]uint16, sn+1)
			sn, sErr = windows.GetShortPathName(ptr, &sBuf[0], uint32(len(sBuf)))
		}
		if sErr == nil && sn > 0 && int(sn) < len(sBuf) {
			shortPath = stripExtendedDiagPath(windows.UTF16ToString(sBuf[:sn]))
		}
	}

	lBuf := make([]uint16, windows.MAX_PATH)
	if ln, lErr := windows.GetLongPathName(ptr, &lBuf[0], uint32(len(lBuf))); lErr == nil && ln > 0 {
		if int(ln) >= len(lBuf) {
			lBuf = make([]uint16, ln+1)
			ln, lErr = windows.GetLongPathName(ptr, &lBuf[0], uint32(len(lBuf)))
		}
		if lErr == nil && ln > 0 && int(ln) < len(lBuf) {
			longPath = stripExtendedDiagPath(windows.UTF16ToString(lBuf[:ln]))
		}
	}

	return shortPath, longPath
}
