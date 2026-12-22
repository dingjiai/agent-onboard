//go:build windows

package install

import (
	"io/fs"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"golang.org/x/sys/windows"
)

// fileLiveSize reads a file's live size from the NTFS FCB/MFT via an open handle
// so active writers (e.g. npm streaming a tarball into _cacache/tmp) are observed
// even before NTFS flushes directory-entry WIN32_FIND_DATA caches on handle close.
func fileLiveSize(path string, d fs.DirEntry) int64 {
	if ptr, err := windows.UTF16PtrFromString(fsutil.ToExtendedWinPath(path)); err == nil {
		h, openErr := windows.CreateFile(
			ptr,
			windows.FILE_READ_ATTRIBUTES,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil,
			windows.OPEN_EXISTING,
			0,
			0,
		)
		if openErr == nil {
			var info windows.ByHandleFileInformation
			infoErr := windows.GetFileInformationByHandle(h, &info)
			_ = windows.CloseHandle(h)
			if infoErr == nil {
				return (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
			}
		}
	}
	if fi, err := d.Info(); err == nil {
		return fi.Size()
	}
	return 0
}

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
