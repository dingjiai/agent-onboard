//go:build !darwin

package detect

import "errors"

func convertBinaryPlistToXML(string) ([]byte, error) {
	return nil, errors.New("binary plist conversion is only supported on macOS")
}

// MacOSProductVersion returns "" on non-macOS systems.
func MacOSProductVersion() string { return "" }

// IsMacAppBundleRunning always returns false on non-macOS systems.
func IsMacAppBundleRunning(string) bool { return false }

func detectDarwinOSInfo(*OSInfo) {}
