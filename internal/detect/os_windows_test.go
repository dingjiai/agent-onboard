//go:build windows

package detect

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestResolveControlledFolderAccessState(t *testing.T) {
	type regResult struct {
		val    uint32
		exists bool
		err    error
	}
	makeReader := func(table map[string]regResult) func(subkey, valueName string) (uint32, bool, error) {
		return func(subkey, valueName string) (uint32, bool, error) {
			if valueName != cfaValueName {
				t.Fatalf("unexpected valueName %q", valueName)
			}
			r := table[subkey]
			return r.val, r.exists, r.err
		}
	}

	cases := []struct {
		name  string
		table map[string]regResult
		want  string
	}{
		{
			name: "policy_zero_overrides_local_enabled",
			table: map[string]regResult{
				cfaPolicySubkey:   {val: 0, exists: true},
				cfaDefenderSubkey: {val: 1, exists: true},
			},
			want: "off",
		},
		{
			name: "policy_missing_falls_back_to_local_enabled",
			table: map[string]regResult{
				cfaPolicySubkey:   {val: 0, exists: false},
				cfaDefenderSubkey: {val: 1, exists: true},
			},
			want: "enabled",
		},
		{
			name: "policy_audit_overrides_local_enabled",
			table: map[string]regResult{
				cfaPolicySubkey:   {val: 2, exists: true},
				cfaDefenderSubkey: {val: 1, exists: true},
			},
			want: "audit",
		},
		{
			name: "neither_exists_is_off",
			table: map[string]regResult{
				cfaPolicySubkey:   {exists: false},
				cfaDefenderSubkey: {exists: false},
			},
			want: "off",
		},
		{
			name: "policy_read_error_is_unknown",
			table: map[string]regResult{
				cfaPolicySubkey:   {err: errors.New("access denied")},
				cfaDefenderSubkey: {val: 1, exists: true},
			},
			want: "unknown",
		},
		{
			name: "local_read_error_is_unknown",
			table: map[string]regResult{
				cfaPolicySubkey:   {exists: false},
				cfaDefenderSubkey: {err: errors.New("access denied")},
			},
			want: "unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveControlledFolderAccessState(makeReader(tc.table))
			if got != tc.want {
				t.Fatalf("resolveControlledFolderAccessState = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveLongPathExtendedLengthPaths(t *testing.T) {
	// Pre-expand t.TempDir() because Windows CI runners often set %TEMP% to an 8.3 short path
	// (e.g. C:\Users\RUNNER~1\AppData\Local\Temp for C:\Users\runneradmin).
	base := resolveLongPath(t.TempDir())
	cur := base
	for len(cur) < 280 {
		cur = filepath.Join(cur, "long_detect_env_windows_segment_name")
	}
	extDir, _ := toExtendedLongPathInput(cur)
	if !strings.HasPrefix(extDir, `\\?\`) {
		t.Fatalf("expected \\\\?\\ prefix from toExtendedLongPathInput, got %q", extDir)
	}
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatalf("MkdirAll extended path (%d chars): %v", len(extDir), err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(extDir) })

	gotPlain := resolveLongPath(cur)
	if strings.HasPrefix(gotPlain, `\\?\`) {
		t.Fatalf("expected non-extended input to strip \\\\?\\ prefix, got %q", gotPlain)
	}
	if !strings.EqualFold(gotPlain, cur) {
		t.Fatalf("resolveLongPath(long) = %q, want %q", gotPlain, cur)
	}

	gotExt := resolveLongPath(extDir)
	if !strings.HasPrefix(gotExt, `\\?\`) {
		t.Fatalf("expected extended input to preserve \\\\?\\ prefix, got %q", gotExt)
	}

	// If the temp volume supports 8.3 short names, verify resolveLongPath expands the short form back to cur.
	if srcPtr, err := windows.UTF16PtrFromString(extDir); err == nil {
		buf := make([]uint16, 512)
		if n, err := windows.GetShortPathName(srcPtr, &buf[0], uint32(len(buf))); err == nil && n > 0 && int(n) < len(buf) {
			shortPlain := stripExtendedLongPathOutput(windows.UTF16ToString(buf[:n]))
			expanded := resolveLongPath(shortPlain)
			if !strings.EqualFold(expanded, cur) {
				t.Fatalf("resolveLongPath(short=%q) = %q, want %q", shortPlain, expanded, cur)
			}
		}
	}
}
