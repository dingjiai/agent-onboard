//go:build !windows

package detect

// ReadPEProductVersion is a Windows-only zero-process PE version reader.
func ReadPEProductVersion(_ string) (string, bool) {
	return "", false
}

// ReadPEProductVersionQuad is a Windows-only zero-process 4-part PE version reader.
func ReadPEProductVersionQuad(_ string) (string, bool) {
	return "", false
}
