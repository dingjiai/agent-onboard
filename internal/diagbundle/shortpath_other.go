//go:build !windows

package diagbundle

func resolvePlatformPathAliases(_ string) (shortPath, longPath string) {
	return "", ""
}
