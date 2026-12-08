//go:build !windows

package ui

func stubConsoleHooksForTest() func() {
	return func() {}
}
