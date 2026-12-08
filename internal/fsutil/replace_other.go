//go:build !windows

package fsutil

import "os"

func isTransientFileLockErr(_ error) bool {
	return false
}

func fixLongPlatformPath(path string) string {
	return path
}

func clearReadOnlyPath(_ string) {}

// ReplaceFile atomically replaces target with source on non-Windows platforms.
func ReplaceFile(source, target string) error {
	return os.Rename(source, target)
}
