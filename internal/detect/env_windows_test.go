//go:build windows

package detect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
)

func TestInspectDirWritableReadOnlyExtendedLongPath(t *testing.T) {
	cur := t.TempDir()
	for len(cur) < 280 {
		cur = filepath.Join(cur, "long_detect_env_windows_segment_name")
	}
	extDir := fsutil.ToExtendedWinPath(cur)
	if !strings.HasPrefix(extDir, `\\?\`) {
		t.Fatalf("expected \\\\?\\ prefix, got %q", extDir)
	}
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatalf("MkdirAll extended path (%d chars): %v", len(extDir), err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(extDir) })

	got := InspectDirWritableReadOnly(cur)
	if got == nil || !*got {
		t.Fatalf("InspectDirWritableReadOnly(%d chars) = %v, want true", len(cur), got)
	}
}

func TestLookupEffectiveEnvRespectsExplicitEmptyProcessEnv(t *testing.T) {
	// Even if a variable exists in Windows registry (like PATH or USERNAME),
	// explicitly setting it to "" in the process env must short-circuit without touching registry.
	t.Setenv("USERNAME", "")
	if got := LookupEffectiveEnv("USERNAME"); got != "" {
		t.Fatalf("LookupEffectiveEnv(USERNAME) with explicit empty process env = %q, want empty", got)
	}
	t.Setenv("AO_TEST_LOOKUP_ENV", "  hello-world  ")
	if got := LookupEffectiveEnv("AO_TEST_LOOKUP_ENV"); got != "hello-world" {
		t.Fatalf("LookupEffectiveEnv(AO_TEST_LOOKUP_ENV) = %q, want hello-world", got)
	}
}

func TestBuildAppxPSFilter(t *testing.T) {
	t.Run("exact_name_with_excludes", func(t *testing.T) {
		got := buildAppxPSFilter(AppxMatchOptions{
			ExactName:         "OpenAI.Codex",
			ExcludeSubstrings: []string{"runtime", "preview"},
		})
		for _, want := range []string{
			"Get-AppxPackage -Name 'OpenAI.Codex'",
			"-not $_.IsFramework",
			"$_.Name -eq 'OpenAI.Codex'",
			"$_.Name -notlike '*runtime*'",
			"$_.Name -notlike '*preview*'",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("ExactName filter missing %q: %s", want, got)
			}
		}
	})

	t.Run("multiple_name_contains_and_excludes", func(t *testing.T) {
		got := buildAppxPSFilter(AppxMatchOptions{
			NameContains:      []string{"codex", "chatgpt", "  "},
			ExcludeSubstrings: []string{"runtime", "o'brien", "o\u2019'brien"},
		})
		if strings.Contains(got, "Get-AppxPackage -Name") {
			t.Fatalf("multi-needle filter must not narrow with single -Name: %s", got)
		}
		for _, want := range []string{
			"($_.Name -like '*codex*' -or $_.Name -like '*chatgpt*')",
			"$_.Name -notlike '*runtime*'",
			"$_.Name -notlike '*o''brien*'",
			"$_.Name -notlike '*o\u2019\u2019''brien*'",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("multi NameContains filter missing %q: %s", want, got)
			}
		}
	})

	t.Run("empty_options", func(t *testing.T) {
		if got := buildAppxPSFilter(AppxMatchOptions{NameContains: []string{" ", ""}}); got != "" {
			t.Fatalf("expected empty filter, got %q", got)
		}
	})
}
