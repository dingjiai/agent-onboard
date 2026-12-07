//go:build !windows

package state

import "os"

// ReplaceFile atomically replaces target with source on Unix platforms.
func ReplaceFile(source, target string) error {
	return os.Rename(source, target)
}
