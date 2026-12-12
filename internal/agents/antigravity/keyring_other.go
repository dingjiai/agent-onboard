//go:build !windows && !darwin && !linux

package antigravity

func checkPlatformKeyring(configDir string) bool {
	if checkKeyringFn != nil {
		return checkKeyringFn(configDir)
	}
	return hasNonEmptyOAuthTokenFile(configDir)
}
