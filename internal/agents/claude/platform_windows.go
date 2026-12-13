//go:build windows

package claude

var checkKeychainFn func(configDir string) bool

// SetKeychainTestHook overrides platform Keychain probing for isolated unit tests.
func SetKeychainTestHook(fn func(configDir string) bool) func() {
	orig := checkKeychainFn
	checkKeychainFn = fn
	return func() { checkKeychainFn = orig }
}

func checkPlatformKeychain(configDir string, _ func(string) string) bool {
	if checkKeychainFn != nil {
		return checkKeychainFn(configDir)
	}
	return false
}
