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
	t.Setenv("LOCALAPPDATA", localAppData)
	t.Setenv("PATH", t.TempDir())
	wtPath := filepath.Join(localAppData, "Microsoft", "WindowsApps", "wt.exe")
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wtPath, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	got := detect.FindWindowsTerminalExe()
	if got != wtPath {
		t.Fatalf("FindWindowsTerminalExe must accept 0-byte wt.exe, got %q, want %q", got, wtPath)
	}
	if ver, okVer := detect.ReadPEProductVersionQuad(got); okVer || ver != "" {
		t.Fatalf("0-byte wt.exe stub must return empty version safely, got (%q, %v)", ver, okVer)
	}
}

func TestDeriveGitExeCandidates(t *testing.T) {
	usrBin := deriveGitExeCandidates(`C:\Program Files\Git\usr\bin\bash.exe`)
	if len(usrBin) == 0 || usrBin[0] != `C:\Program Files\Git\cmd\git.exe` {
		t.Fatalf("usr\\bin\\bash.exe primary candidate = %v, want C:\\Program Files\\Git\\cmd\\git.exe", usrBin)
	}
	binBash := deriveGitExeCandidates(`C:\Program Files\Git\bin\bash.exe`)
	if len(binBash) != 1 || binBash[0] != `C:\Program Files\Git\cmd\git.exe` {
		t.Fatalf("bin\\bash.exe candidates = %v, want [C:\\Program Files\\Git\\cmd\\git.exe]", binBash)
	}
	directGit := deriveGitExeCandidates(`C:\Program Files\Git\cmd\git.exe`)
	if len(directGit) != 1 || directGit[0] != `C:\Program Files\Git\cmd\git.exe` {
		t.Fatalf("git.exe candidates = %v, want [C:\\Program Files\\Git\\cmd\\git.exe]", directGit)
	}
}
