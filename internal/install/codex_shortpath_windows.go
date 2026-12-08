//go:build windows

package install

import "golang.org/x/sys/windows"

func tryWindowsShortPath(path string) (string, bool) {
	src, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, windows.MAX_PATH)
	n, err := windows.GetShortPathName(src, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return "", false
	}
	if int(n) >= len(buf) {
		buf = make([]uint16, n)
		n, err = windows.GetShortPathName(src, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || int(n) >= len(buf) {
			return "", false
		}
	}
	return windows.UTF16ToString(buf[:n]), true
}
