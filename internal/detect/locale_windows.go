//go:build windows

package detect

import (
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
)

const (
	muiLanguageName     = 0x08
	localeNameMaxLength = 85
)

var (
	modKernel32Locale               = windows.NewLazySystemDLL("kernel32.dll")
	procGetUserPreferredUILanguages = modKernel32Locale.NewProc("GetUserPreferredUILanguages")
	procGetUserDefaultLocaleName    = modKernel32Locale.NewProc("GetUserDefaultLocaleName")
)

func init() {
	i18n.RegisterSystemLocaleDetector(SystemLocale)
}

// SystemLocale queries the active Windows UI language via Win32 MUI APIs without
// spawning child processes, returning an empty string when unavailable.
func SystemLocale() string {
	if tag, ok := getUserPreferredUILanguage(); ok {
		return tag
	}
	if tag, ok := getUserDefaultLocaleName(); ok {
		return tag
	}
	return ""
}

func getUserPreferredUILanguage() (string, bool) {
	if procGetUserPreferredUILanguages.Find() != nil {
		return "", false
	}
	var numLangs uint32
	var bufLen uint32
	r1, _, _ := procGetUserPreferredUILanguages.Call(
		muiLanguageName,
		uintptr(unsafe.Pointer(&numLangs)),
		0,
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r1 == 0 || bufLen == 0 {
		return "", false
	}
	buf := make([]uint16, bufLen)
	r1, _, _ = procGetUserPreferredUILanguages.Call(
		muiLanguageName,
		uintptr(unsafe.Pointer(&numLangs)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r1 == 0 || numLangs == 0 || bufLen == 0 {
		return "", false
	}
	limit := int(bufLen)
	if limit > len(buf) {
		limit = len(buf)
	}
	if first := parseFirstMultiSZ(buf[:limit]); first != "" {
		return first, true
	}
	return "", false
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

func parseFirstMultiSZ(buf []uint16) string {
	if len(buf) == 0 {
		return ""
	}
	end := len(buf)
	for i, u := range buf {
		if u == 0 {
			end = i
			break
		}
	}
	if end == 0 {
		return ""
	}
	return strings.TrimSpace(string(utf16.Decode(buf[:end])))
}
