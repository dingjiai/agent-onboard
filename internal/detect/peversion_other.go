//go:build !windows

package detect

// ReadPEProductVersion is a Windows-only zero-process PE version reader.
func ReadPEProductVersion(_ string) (string, bool) {
	return "", false
}
