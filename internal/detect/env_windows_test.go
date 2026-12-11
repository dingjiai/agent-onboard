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
