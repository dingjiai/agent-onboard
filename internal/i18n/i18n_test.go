package i18n

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"unicode/utf16"
)

func TestDefaultLocaleIsZHCN(t *testing.T) {
	// Fresh package default must be zh-CN to keep existing tests deterministic on EN hosts.
	if got := Current(); got != LocaleZHCN {
		t.Fatalf("default Current() = %q, want %q", got, LocaleZHCN)
	}
	if IsEN() {
		t.Fatalf("default IsEN() = true, want false")
	}
}

func TestNormalizeLocale(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"zh", LocaleZHCN},
		{"ZH", LocaleZHCN},
		{"zh-CN", LocaleZHCN},
		{"zh_CN", LocaleZHCN},
		{"zh_CN.UTF-8", LocaleZHCN},
		{"zh-Hans", LocaleZHCN},
		{"zh-Hans-CN", LocaleZHCN},
		{"zh-TW", LocaleZHCN},
		{"zh-HK", LocaleZHCN},
		{"zh-SG", LocaleZHCN},
		{"zh.UTF-8", LocaleZHCN},
		{"zh@euro", LocaleZHCN},
		{"  zh_CN.utf8  ", LocaleZHCN},
		{"zhx", LocaleEN},
		{"en", LocaleEN},
		{"en-US", LocaleEN},
		{"en_GB.UTF-8", LocaleEN},
		{"ja-JP", LocaleEN},
		{"de-DE", LocaleEN},
		{"fr-FR", LocaleEN},
		{"C.UTF-8", LocaleEN},
		{"POSIX", LocaleEN},
		{"", LocaleEN},
		{"   ", LocaleEN},
	}
	for _, tc := range cases {
		if got := NormalizeLocale(tc.raw); got != tc.want {
			t.Errorf("NormalizeLocale(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestDetectLocaleEnvOverride(t *testing.T) {
	t.Setenv(EnvLangOverride, "en-US")
	if got := DetectLocale(); got != LocaleEN {
		t.Fatalf("DetectLocale() with %s=en-US = %q, want %q", EnvLangOverride, got, LocaleEN)
	}

	t.Setenv(EnvLangOverride, "zh_TW.UTF-8")
	if got := DetectLocale(); got != LocaleZHCN {
		t.Fatalf("DetectLocale() with %s=zh_TW.UTF-8 = %q, want %q", EnvLangOverride, got, LocaleZHCN)
	}

	t.Setenv(EnvLangOverride, "ja-JP")
	if got := DetectLocale(); got != LocaleEN {
		t.Fatalf("DetectLocale() with %s=ja-JP = %q, want %q", EnvLangOverride, got, LocaleEN)
	}
}

func TestSetAndTranslationHelpers(t *testing.T) {
	prev := Current()
	t.Cleanup(func() { Set(prev) })

	Set(LocaleEN)
	if !IsEN() || Current() != LocaleEN {
		t.Fatalf("after Set(en): IsEN=%v Current=%q", IsEN(), Current())
	}
	if got := T("中文", "English"); got != "English" {
		t.Fatalf("T() = %q, want English", got)
	}
	if got := Tf("共 %d 项", "%d items", 3); got != "3 items" {
		t.Fatalf("Tf() = %q, want '3 items'", got)
	}

	Set("zh_HK")
	if IsEN() || Current() != LocaleZHCN {
		t.Fatalf("after Set(zh_HK): IsEN=%v Current=%q", IsEN(), Current())
	}
	if got := T("中文", "English"); got != "中文" {
		t.Fatalf("T() = %q, want 中文", got)
	}
	if got := Tf("共 %d 项", "%d items", 3); got != "共 3 项" {
		t.Fatalf("Tf() = %q, want '共 3 项'", got)
	}
}

func TestParseFirstMultiSZ(t *testing.T) {
	// Simulate ["en-US", "zh-CN"] double-NUL terminated REG_MULTI_SZ buffer.
	var buf []uint16
	buf = append(buf, utf16.Encode([]rune("en-US"))...)
	buf = append(buf, 0)
	buf = append(buf, utf16.Encode([]rune("zh-CN"))...)
	buf = append(buf, 0, 0)

	if got := parseFirstMultiSZ(buf); got != "en-US" {
		t.Fatalf("parseFirstMultiSZ() = %q, want en-US", got)
	}
	if NormalizeLocale(parseFirstMultiSZ(buf)) != LocaleEN {
		t.Fatalf("multi-lang [en-US, zh-CN] must resolve to en")
	}

	if got := parseFirstMultiSZ([]uint16{0, 0}); got != "" {
		t.Fatalf("empty multi-sz = %q, want empty", got)
	}
	if got := parseFirstMultiSZ(nil); got != "" {
		t.Fatalf("nil multi-sz = %q, want empty", got)
	}
}

func TestDetectLocaleFromEnvOrder(t *testing.T) {
	env := map[string]string{
		"LANG":        "zh_CN.UTF-8",
		"LC_MESSAGES": "en_US.UTF-8",
	}
	got, ok := detectLocaleFromEnv(func(k string) string { return env[k] })
	if !ok || got != "en_US.UTF-8" {
		t.Fatalf("detectLocaleFromEnv = (%q, %v), want (en_US.UTF-8, true)", got, ok)
	}
	env["LC_ALL"] = "zh-TW"
	got, ok = detectLocaleFromEnv(func(k string) string { return env[k] })
	if !ok || got != "zh-TW" {
		t.Fatalf("detectLocaleFromEnv with LC_ALL = (%q, %v), want (zh-TW, true)", got, ok)
	}
}

func TestConcurrentAccess(t *testing.T) {
	prev := Current()
	t.Cleanup(func() { Set(prev) })

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if (id+j)%2 == 0 {
					Set(LocaleEN)
				} else {
					Set(LocaleZHCN)
				}
				_ = Current()
				_ = IsEN()
				_ = T("a", "b")
			}
		}(i)
	}
	wg.Wait()
}

func TestBilingualSentinelError(t *testing.T) {
	prev := Current()
	t.Cleanup(func() { Set(prev) })

	errFoo := NewError("文件损坏", "file corrupt")
	wrapped := fmt.Errorf("load: %w", errFoo)

	Set(LocaleZHCN)
	if !errors.Is(wrapped, errFoo) {
		t.Fatal("errors.Is failed in zh-CN")
	}
	if errFoo.Error() != "文件损坏" {
		t.Fatalf("zh-CN Error() = %q", errFoo.Error())
	}

	Set(LocaleEN)
	if !errors.Is(wrapped, errFoo) {
		t.Fatal("errors.Is failed in en")
	}
	if errFoo.Error() != "file corrupt" {
		t.Fatalf("en Error() = %q", errFoo.Error())
	}
}
