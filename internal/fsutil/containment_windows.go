//go:build windows

package fsutil

import (
	"errors"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

func stripExtendedPrefixForScan(p string) string {
	if strings.HasPrefix(p, `\\?\UNC\`) || strings.HasPrefix(p, `\\?\unc\`) {
		return `\\` + p[8:]
	}
	if strings.HasPrefix(p, `\\?\`) {
		return p[4:]
	}
	return p
}

func isAsciiAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isStrictAbsPath(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) == "" {
		return false
	}
	// Reject Win32 device namespace paths (\\.\...).
	if strings.HasPrefix(raw, `\\.\`) || strings.HasPrefix(raw, `//./`) {
		return false
	}
	plain := stripExtendedPrefixForScan(raw)
	if plain == "" {
		return false
	}
	// UNC path: \\server\share...
	if (strings.HasPrefix(plain, `\\`) || strings.HasPrefix(plain, `//`)) && len(plain) > 2 {
		clean := filepath.Clean(plain)
		vol := filepath.VolumeName(clean)
		return strings.HasPrefix(vol, `\\`) && len(vol) > 2 && filepath.IsAbs(clean)
	}
	// Drive-letter absolute path: C:\... or C:/... (rejects drive-relative C:foo and drive-less \foo).
	if len(plain) >= 3 && isAsciiAlpha(plain[0]) && plain[1] == ':' && (plain[2] == '\\' || plain[2] == '/') {
		return true
	}
	return false
}

func normalizeComparablePath(path string) string {
	plain := stripExtendedPrefixForScan(path)
	clean := filepath.Clean(plain)
	if len(clean) >= 2 && isAsciiAlpha(clean[0]) && clean[1] == ':' {
		upper := clean[0]
		if upper >= 'a' && upper <= 'z' {
			upper -= 'a' - 'A'
		}
		clean = string(upper) + clean[1:]
	}
	return clean
}

// resolveLongPlatformPath expands 8.3 short names on an existing Windows path using
// extended-length \\?\ prefixes so paths >= MAX_PATH (260) succeed even when
// HKLM LongPathsEnabled=0. It does not follow NTFS junctions across volumes.
func resolveLongPlatformPath(existingPath string) string {
	if existingPath == "" {
		return ""
	}
	ext := toExtendedWinPath(existingPath)
	inPtr, err := windows.UTF16PtrFromString(ext)
	if err != nil {
		return normalizeComparablePath(existingPath)
	}
	buf := make([]uint16, 260)
	n, err := windows.GetLongPathName(inPtr, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return normalizeComparablePath(existingPath)
	}
	if int(n) >= len(buf) {
		buf = make([]uint16, n+1)
		n, err = windows.GetLongPathName(inPtr, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || int(n) >= len(buf) {
			return normalizeComparablePath(existingPath)
		}
	}
	return normalizeComparablePath(windows.UTF16ToString(buf[:n]))
}

const (
	winFileNameNormalized = 0x0
	winFileNameOpened     = 0x8
	winVolumeNameDOS      = 0x0
)

func resolveFinalPathByHandle(existingPath string) (string, error) {
	pathPtr, err := windows.UTF16PtrFromString(toExtendedWinPath(existingPath))
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(
		pathPtr,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)

	for _, flags := range []uint32{
		winFileNameNormalized | winVolumeNameDOS,
		winFileNameOpened | winVolumeNameDOS,
	} {
		buf := make([]uint16, 260)
		n, callErr := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), flags)
		if callErr == nil && n > 0 && int(n) >= len(buf) {
			buf = make([]uint16, n+1)
			n, callErr = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), flags)
		}
		if callErr == nil && n > 0 && int(n) < len(buf) {
			resolved := stripExtendedPrefixForScan(windows.UTF16ToString(buf[:n]))
			return resolveLongPlatformPath(resolved), nil
		}
		err = callErr
	}
	return "", err
}

func evalAndLongPath(existingPath string) (string, error) {
	// Prefer Win32 GetFinalPathNameByHandle: in Go 1.23+, filepath.EvalSymlinks fails
	// with syscall.ENOTDIR when traversing NTFS directory junctions (IO_REPARSE_TAG_MOUNT_POINT),
	// whereas CreateFile(FILE_FLAG_BACKUP_SEMANTICS) + GetFinalPathNameByHandle resolves
	// both NTFS junctions and symlinks as well as 8.3 short names.
	if resolved, err := resolveFinalPathByHandle(existingPath); err == nil && resolved != "" {
		return resolved, nil
	} else if err != nil {
		var errno syscall.Errno
		if !errors.As(err, &errno) || (errno != windows.ERROR_NOT_SUPPORTED && errno != windows.ERROR_INVALID_FUNCTION) {
			return "", err
		}
	}

	resolved, err := filepath.EvalSymlinks(fixLongWinPath(existingPath))
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) && (errno == windows.ERROR_NOT_SUPPORTED || errno == windows.ERROR_INVALID_FUNCTION) {
			if checkErr := CheckNoSymlinkAncestors(existingPath, ""); checkErr != nil {
				return "", checkErr
			}
			return resolveLongPlatformPath(existingPath), nil
		}
		return "", err
	}
	return resolveLongPlatformPath(stripExtendedPrefixForScan(resolved)), nil
}

func samePathFold(a, b string) bool {
	return strings.EqualFold(normalizeComparablePath(a), normalizeComparablePath(b))
}

func sameVolumeFold(a, b string) bool {
	va := filepath.VolumeName(a)
	vb := filepath.VolumeName(b)
	return va != "" && strings.EqualFold(va, vb)
}

func splitPathPrefixesAndSegments(normPath string) (prefixes []string, segments []string) {
	vol := filepath.VolumeName(normPath)
	root := vol + `\`
	rest := strings.TrimPrefix(normPath[len(vol):], `\`)
	if rest == "" {
		return []string{root}, nil
	}
	segments = strings.Split(rest, `\`)
	prefixes = make([]string, 0, len(segments)+1)
	prefixes = append(prefixes, root)
	cur := root
	for _, seg := range segments {
		cur = filepath.Join(cur, seg)
		prefixes = append(prefixes, cur)
	}
	return prefixes, segments
}
