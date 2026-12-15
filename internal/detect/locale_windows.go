//go:build windows

package detect

import (
	"strings"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
)

const localeNameMaxLength = 85

var (
	modKernel32Locale            = windows.NewLazySystemDLL("kernel32.dll")
	procGetUserDefaultLocaleName = modKernel32Locale.NewProc("GetUserDefaultLocaleName")
)

func init() {
	i18n.RegisterSystemLocaleDetector(SystemLocale)
}

// SystemLocale queries the active Windows UI language via Win32 MUI APIs without
// spawning child processes, returning an empty string when unavailable.
func SystemLocale() string {
	return resolveWindowsSystemLocale(getUserPreferredUILanguage, getUserDefaultLocaleName)
}

func resolveWindowsSystemLocale(preferredFn, fallbackFn func() (string, bool)) string {
	if preferredFn != nil {
		if tag, ok := preferredFn(); ok {
			return tag
		}
	}
	if fallbackFn != nil {
		if tag, ok := fallbackFn(); ok {
			return tag
		}
	}
	return ""
}

func firstPreferredLocale(langs []string) (string, bool) {
	if len(langs) == 0 {
		return "", false
	}
	if first := strings.TrimSpace(langs[0]); first != "" {
		return first, true
	}
	return "", false
}

func getUserPreferredUILanguage() (string, bool) {
	langs, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
	if err != nil {
		return "", false
	}
	return firstPreferredLocale(langs)
}

func getUserDefaultLocaleName() (string, bool) {
	if procGetUserDefaultLocaleName.Find() != nil {
		return "", false
	}
	buf := make([]uint16, localeNameMaxLength)
	r1, _, _ := procGetUserDefaultLocaleName.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if r1 == 0 {
		return "", false
	}
	if tag := strings.TrimSpace(windows.UTF16ToString(buf)); tag != "" {
		return tag, true
	}
	return "", false
}
