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
