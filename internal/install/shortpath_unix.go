//go:build !windows

package install

import "io/fs"

func tryWindowsShortPath(_ string) (string, bool) {
	return "", false
}

func fileLiveSize(_ string, d fs.DirEntry) int64 {
	if fi, err := d.Info(); err == nil {
		return fi.Size()
	}
	return 0
}
