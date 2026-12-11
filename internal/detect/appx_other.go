//go:build !windows

package detect

import "context"

// DetectAppxPackage is a Windows-only Microsoft Store / MSIX package detector.
func DetectAppxPackage(_ context.Context, _ AppxMatchOptions) (AppxPackageInfo, bool) {
	return AppxPackageInfo{}, false
}
