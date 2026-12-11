//go:build !windows

package detect

// SystemLocale returns empty on non-Windows platforms so i18n.DetectLocale falls back to POSIX env vars.
func SystemLocale() string {
	return ""
}
