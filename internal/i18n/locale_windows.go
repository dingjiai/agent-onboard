//go:build windows

package i18n

import (
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	muiLanguageName     = 0x08
	localeNameMaxLength = 85
)

var (
	modKernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	procGetUserPreferredUILanguages = modKernel32.NewProc("GetUserPreferredUILanguages")
	procGetUserDefaultLocaleName    = modKernel32.NewProc("GetUserDefaultLocaleName")
)

func detectSystemLocale() string {
	if tag, ok := getUserPreferredUILanguage(); ok {
		return NormalizeLocale(tag)
	}
	if tag, ok := getUserDefaultLocaleName(); ok {
		return NormalizeLocale(tag)
	}
	if tag, ok := detectLocaleFromEnv(os.Getenv); ok {
		return NormalizeLocale(tag)
	}
	return LocaleEN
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
