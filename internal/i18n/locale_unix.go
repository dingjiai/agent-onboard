//go:build !windows

package i18n

import "os"

func detectSystemLocale() string {
	if tag, ok := detectLocaleFromEnv(os.Getenv); ok {
		return NormalizeLocale(tag)
	}
	return LocaleEN
}
