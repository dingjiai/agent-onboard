package i18n

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"unicode/utf16"
)

const (
	LocaleZHCN = "zh-CN"
	LocaleEN   = "en"

	// EnvLangOverride is an internal test-only override for forcing locale detection
	// in automated unit and E2E tests regardless of host OS language.
	EnvLangOverride = "AGENT_ONBOARD_LANG"
)

// isEN holds the active process locale (false => zh-CN, true => en).
// Zero value is false (zh-CN) so existing unit tests calling internal packages directly
// remain deterministic on English hosts and CI runners.
var isEN atomic.Bool

// NormalizeLocale normalizes a BCP-47 / POSIX locale string into either LocaleZHCN or LocaleEN.
// Any valid "zh" primary language subtag (e.g. "zh", "zh-CN", "zh_CN.UTF-8", "zh-Hans", "zh-TW", "zh-HK")
// maps to LocaleZHCN; everything else (including empty or unknown values) falls back to LocaleEN.
func NormalizeLocale(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return LocaleEN
	}
	if idx := strings.IndexAny(s, ".@"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s, "_", "-")))
	if s == "zh" || strings.HasPrefix(s, "zh-") {
		return LocaleZHCN
	}
	return LocaleEN
}

// DetectLocale probes the active device UI locale without spawning child processes or writing to disk.
func DetectLocale() string {
	if override := strings.TrimSpace(os.Getenv(EnvLangOverride)); override != "" {
		return NormalizeLocale(override)
	}
	return detectSystemLocale()
}

// Set updates the active process locale after normalizing it.
func Set(locale string) {
	isEN.Store(NormalizeLocale(locale) == LocaleEN)
}

// Current returns the currently active process locale ("zh-CN" or "en").
func Current() string {
	if isEN.Load() {
		return LocaleEN
	}
	return LocaleZHCN
}

// IsEN reports whether the currently active process locale is English.
func IsEN() bool {
	return isEN.Load()
}

// T returns zh when the active locale is zh-CN, or en when the active locale is en.
func T(zh, en string) string {
	if isEN.Load() {
		return en
	}
	return zh
}

// Tf formats zhFmt or enFmt according to the active locale.
func Tf(zhFmt, enFmt string, args ...any) string {
	return fmt.Sprintf(T(zhFmt, enFmt), args...)
}

type bilingualError struct {
	zh string
	en string
}

func (e *bilingualError) Error() string {
	if e == nil {
		return ""
	}
	return T(e.zh, e.en)
}

// NewError returns a pointer-unique sentinel error whose Error() string evaluates
// dynamically according to the active locale while remaining 100% compatible with errors.Is.
func NewError(zh, en string) error {
	return &bilingualError{zh: zh, en: en}
}

func detectLocaleFromEnv(getenv func(string) string) (string, bool) {
	if getenv == nil {
		return "", false
	}
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v, true
		}
	}
	return "", false
}

// parseFirstMultiSZ extracts the first NUL-terminated UTF-16 string from a REG_MULTI_SZ buffer.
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
