//go:build windows

package inspect

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/detect"
)

func TestFindWindowsTerminalExeAcceptsZeroByteAppExecLink(t *testing.T) {
	localAppData := t.TempDir()
	wtPath := filepath.Join(localAppData, "Microsoft", "WindowsApps", "wt.exe")
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wtPath, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	got, ok := findWindowsTerminalExe(func(string) (string, error) { return "", os.ErrNotExist }, os.Stat, localAppData)
	if !ok || got != wtPath {
		t.Fatalf("findWindowsTerminalExe must accept 0-byte wt.exe, got (%q, %v)", got, ok)
	}
	if ver, okVer := detect.ReadPEProductVersionQuad(got); okVer || ver != "" {
		t.Fatalf("0-byte wt.exe stub must return empty version safely, got (%q, %v)", ver, okVer)
	}
}
