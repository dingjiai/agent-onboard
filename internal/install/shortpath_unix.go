//go:build !windows

package install

func tryWindowsShortPath(_ string) (string, bool) {
	return "", false
}
