//go:build !windows

package ui

import "io"

// ShouldPauseOnExit returns false on non-Windows platforms.
func ShouldPauseOnExit() bool {
	return false
}

// PauseBeforeExit is a no-op on non-Windows platforms.
func PauseBeforeExit(_ io.Reader, _ io.Writer) {}
