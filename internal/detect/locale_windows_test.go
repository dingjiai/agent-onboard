//go:build windows

package detect

import (
	"errors"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
)

func TestWindowsLocaleSelectionAndFallback(t *testing.T) {
	tag, ok := firstPreferredLocale([]string{"en-US", "zh-CN"})
	if !ok || tag != "en-US" {
		t.Fatalf("firstPreferredLocale([en-US, zh-CN]) = (%q, %v), want (en-US, true)", tag, ok)
	}
	if i18n.NormalizeLocale(tag) != i18n.LocaleEN {
		t.Fatalf("multi-lang [en-US, zh-CN] must resolve to en")
	}
	for _, empty := range [][]string{nil, {}, {""}, {"   ", "zh-CN"}} {
		if got, ok := firstPreferredLocale(empty); ok || got != "" {
			t.Fatalf("firstPreferredLocale(%#v) = (%q, %v), want (\"\", false)", empty, got, ok)
		}
	}

	fallbackCalls := 0
	got := resolveWindowsSystemLocale(
		func() (string, bool) { return "zh-CN", true },
		func() (string, bool) {
			fallbackCalls++
			return "en-US", true
		},
	)
	if got != "zh-CN" || fallbackCalls != 0 {
		t.Fatalf("expected preferred language without fallback, got=%q fallbackCalls=%d", got, fallbackCalls)
	}

	got = resolveWindowsSystemLocale(
		func() (string, bool) { return "", false },
		func() (string, bool) {
			fallbackCalls++
			return "en-GB", true
		},
	)
	if got != "en-GB" || fallbackCalls != 1 {
		t.Fatalf("expected fallback locale en-GB, got=%q fallbackCalls=%d", got, fallbackCalls)
	}

	got = resolveWindowsSystemLocale(
		func() (string, bool) { return "", false },
		func() (string, bool) { return "", false },
	)
	if got != "" {
		t.Fatalf("expected empty locale when both APIs fail, got=%q", got)
	}
}

func TestSelectPEFixedFileVersion(t *testing.T) {
	// Invalid signature must be rejected even when version fields are populated.
	if _, _, ok := selectPEFixedFileVersion(windows.VS_FIXEDFILEINFO{
		Signature:        0xDEADBEEF,
		ProductVersionMS: 0x00010002,
		ProductVersionLS: 0x00030004,
	}); ok {
		t.Fatal("invalid VS_FIXEDFILEINFO signature must be rejected")
	}

	// ProductVersion takes precedence over FileVersion when non-zero.
	ms, ls, ok := selectPEFixedFileVersion(windows.VS_FIXEDFILEINFO{
		Signature:        vsFFISignature,
		ProductVersionMS: (22 << 16) | 14,
		ProductVersionLS: (1 << 16) | 0,
		FileVersionMS:    (1 << 16) | 0,
		FileVersionLS:    (0 << 16) | 9,
	})
	if !ok || ms != ((22<<16)|14) || ls != (1<<16) {
		t.Fatalf("expected ProductVersion precedence, got ms=%#x ls=%#x ok=%v", ms, ls, ok)
	}

	// Zero ProductVersion falls back to FileVersion.
	ms, ls, ok = selectPEFixedFileVersion(windows.VS_FIXEDFILEINFO{
		Signature:     vsFFISignature,
		FileVersionMS: (2 << 16) | 56,
		FileVersionLS: (1 << 16) | 2,
	})
	if !ok || ms != ((2<<16)|56) || ls != ((1<<16)|2) {
		t.Fatalf("expected FileVersion fallback, got ms=%#x ls=%#x ok=%v", ms, ls, ok)
	}

	// Missing both ProductVersion and FileVersion returns false.
	if _, _, ok := selectPEFixedFileVersion(windows.VS_FIXEDFILEINFO{Signature: vsFFISignature}); ok {
		t.Fatal("all-zero version fields must return ok=false")
	}
}

func TestDetectWindowsHostArchWithFallbacksAndARM64Emulation(t *testing.T) {
	// Missing API on older OS (ERROR_PROC_NOT_FOUND) safely falls back to goarch.
	got := detectWindowsHostArchWith("amd64", func(windows.Handle, *uint16, *uint16) error {
		return windows.ERROR_PROC_NOT_FOUND
	})
	if got != "amd64" {
		t.Fatalf("missing IsWow64Process2 fallback = %q, want amd64", got)
	}

	// Generic syscall error falls back to goarch.
	got = detectWindowsHostArchWith("arm64", func(windows.Handle, *uint16, *uint16) error {
		return errors.New("access denied")
	})
	if got != "arm64" {
		t.Fatalf("error fallback = %q, want arm64", got)
	}

	// amd64 binary running on ARM64 host reports native arm64 and triggers Emulated=true.
	got = detectWindowsHostArchWith("amd64", func(_ windows.Handle, procM, nativeM *uint16) error {
		*procM = winMachineAMD64
		*nativeM = winMachineARM64
		return nil
	})
	if got != "arm64" {
		t.Fatalf("arm64 host arch = %q, want arm64", got)
	}
	emu := EvaluateWindowsOS(10, 0, 22631, "amd64", got)
	if !emu.Supported || !emu.Emulated || emu.HostArch != "arm64" {
		t.Fatalf("expected emulated arm64 host evaluation, got %+v", emu)
	}

	// Unknown native machine code falls back to goarch.
	got = detectWindowsHostArchWith("amd64", func(_ windows.Handle, _, nativeM *uint16) error {
		*nativeM = 0xFFFF
		return nil
	})
	if got != "amd64" {
		t.Fatalf("unknown machine fallback = %q, want amd64", got)
	}

	// Live host smoke check: DetectOS and SystemLocale must complete cleanly.
	info := DetectOS()
	if info.GOOS != "windows" || strings.TrimSpace(info.HostArch) == "" {
		t.Fatalf("unexpected live DetectOS() result: %+v", info)
	}
	_ = SystemLocale()
}
