//go:build !windows

package ui

import "io"

// DisableQuickEdit is a no-op on non-Windows platforms.
func DisableQuickEdit() func() {
	return func() {}
}

// ShouldPauseOnExit returns false on non-Windows platforms.
func ShouldPauseOnExit() bool {
	return false
}

// PauseBeforeExit is a no-op on non-Windows platforms.
func PauseBeforeExit(_ io.Reader, _ io.Writer) {}
