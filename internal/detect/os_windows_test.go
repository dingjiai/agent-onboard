//go:build windows

package detect

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveWindowsPowerShellPath(t *testing.T) {
	// 1. Custom SystemRoot when binary exists.
	got := resolveWindowsPowerShellPath(`D:\Win`, func(p string) bool {
		return strings.EqualFold(p, `D:\Win\System32\WindowsPowerShell\v1.0\powershell.exe`)
	})
	want := filepath.Join(`D:\Win`, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// 2. Empty SystemRoot defaults to C:\Windows.
	got = resolveWindowsPowerShellPath("", func(p string) bool {
		return strings.EqualFold(p, `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`)
	})
	wantDefault := filepath.Join(`C:\Windows`, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if got != wantDefault {
		t.Fatalf("default root got %q, want %q", got, wantDefault)
	}

	// 3. Falls back to bare "powershell" only if absolute path doesn't exist.
	got = resolveWindowsPowerShellPath(`C:\NonExistent`, func(string) bool { return false })
	if got != "powershell" {
		t.Fatalf("fallback got %q, want %q", got, "powershell")
	}

	// 4. On a real Windows machine, windowsPowerShellPath resolves to an absolute powershell.exe path.
	realPath := windowsPowerShellPath()
	if !filepath.IsAbs(realPath) || !strings.HasSuffix(strings.ToLower(realPath), `powershell.exe`) {
		t.Fatalf("expected absolute powershell.exe on Windows host, got %q", realPath)
	}
}
