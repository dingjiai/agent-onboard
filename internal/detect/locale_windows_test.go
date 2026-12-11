//go:build windows

package detect

import (
	"testing"
	"unicode/utf16"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func TestParseFirstMultiSZ(t *testing.T) {
	var buf []uint16
	buf = append(buf, utf16.Encode([]rune("en-US"))...)
	buf = append(buf, 0)
	buf = append(buf, utf16.Encode([]rune("zh-CN"))...)
	buf = append(buf, 0, 0)

	if got := parseFirstMultiSZ(buf); got != "en-US" {
		t.Fatalf("parseFirstMultiSZ() = %q, want en-US", got)
	}
	if i18n.NormalizeLocale(parseFirstMultiSZ(buf)) != i18n.LocaleEN {
		t.Fatalf("multi-lang [en-US, zh-CN] must resolve to en")
	}
	if got := parseFirstMultiSZ([]uint16{0, 0}); got != "" {
		t.Fatalf("empty multi-sz = %q, want empty", got)
	}
	if got := parseFirstMultiSZ(nil); got != "" {
		t.Fatalf("nil multi-sz = %q, want empty", got)
	}
}
