//go:build !windows

package detect

import "context"

// DetectAppxPackageFast is a Windows-only zero-subprocess Store / MSIX detector.
func DetectAppxPackageFast(_ AppxMatchOptions) (AppxPackageInfo, bool) {
	return AppxPackageInfo{}, false
}

// DetectAppxPackage is a Windows-only Microsoft Store / MSIX package detector.
func DetectAppxPackage(_ context.Context, _ AppxMatchOptions) (AppxPackageInfo, bool) {
	return AppxPackageInfo{}, false
}
