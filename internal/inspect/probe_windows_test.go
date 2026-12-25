//go:build windows

package inspect

import (
	"context"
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

func TestResolveSystemPwshVersionFallbacks(t *testing.T) {
	stubPath := filepath.Join(t.TempDir(), "Microsoft", "WindowsApps", "pwsh.exe")
	if err := os.MkdirAll(filepath.Dir(stubPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stubPath, nil, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. 0-byte WindowsApps stub hits Appx fast path (prefers ArchVersion over year-based BundleVersion)
	// and never spawns a subprocess.
	got := resolveSystemPwshVersion(
		stubPath,
		func(opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			if opts.ExactName != "Microsoft.PowerShell" {
				t.Fatalf("ExactName = %q, want Microsoft.PowerShell", opts.ExactName)
			}
			return detect.AppxPackageInfo{ArchVersion: "7.5.1.0", BundleVersion: "2026.100.0.0"}, true
		},
		func(context.Context, string, []string, []string) (string, error) {
			t.Fatal("Appx fast path must short-circuit without calling runProbe")
			return "", nil
		},
	)
	if got != "7.5.1.0" {
		t.Fatalf("resolveSystemPwshVersion(WindowsApps Appx) = %q, want 7.5.1.0", got)
	}

	// 2. Non-WindowsApps shim (e.g. Scoop) falls back to --version probe.
	shimPath := filepath.Join(t.TempDir(), "scoop", "shims", "pwsh.exe")
	if err := os.MkdirAll(filepath.Dir(shimPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shimPath, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	gotShim := resolveSystemPwshVersion(
		shimPath,
		func(detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			t.Fatal("non-WindowsApps path must not query Appx")
			return detect.AppxPackageInfo{}, false
		},
		func(_ context.Context, bin string, args []string, _ []string) (string, error) {
			if bin != shimPath || len(args) != 1 || args[0] != "--version" {
				t.Fatalf("unexpected probe invocation: bin=%q args=%v", bin, args)
			}
			return "PowerShell 7.5.2\n", nil
		},
	)
	if gotShim != "7.5.2" {
		t.Fatalf("resolveSystemPwshVersion(shim --version) = %q, want 7.5.2", gotShim)
	}

	// 3. Unparseable Appx + unparseable --version output safely returns empty string.
	if bad := resolveSystemPwshVersion(
		stubPath,
		func(detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{ArchVersion: "not-a-version"}, true
		},
		func(context.Context, string, []string, []string) (string, error) {
			return "fatal shim error", nil
		},
	); bad != "" {
		t.Fatalf("resolveSystemPwshVersion(unparseable) = %q, want empty", bad)
	}
}

func TestProbeSystemGitHonorsLookupEnvAndPathGitBash(t *testing.T) {
	root := t.TempDir()
	customCmdDir := filepath.Join(root, "CustomGit", "cmd")
	customBinDir := filepath.Join(root, "CustomGit", "bin")
	for _, d := range []string{customCmdDir, customBinDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitExe := filepath.Join(customCmdDir, "git.exe")
	bashExe := filepath.Join(customBinDir, "bash.exe")
	for _, f := range []string{gitExe, bashExe} {
		if err := os.WriteFile(f, []byte("stub"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Custom PATH-installed Git (outside ProgramFiles/LocalAppData) must still resolve bash.exe.
	t.Setenv("PATH", customCmdDir)
	prPath := probeSystemGit(context.Background(), "", nil, func(string) string { return "" })
	if !prPath.Installed || prPath.Location != bashExe {
		t.Fatalf("probeSystemGit(PATH git) = (%+v), want Installed=true Location=%q", prPath, bashExe)
	}

	// 2. CLAUDE_CODE_GIT_BASH_PATH provided via LookupEnvFn (e.g. HKCU\Environment) takes precedence.
	envBash := filepath.Join(root, "FromReg", "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(envBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envBash, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	prEnv := probeSystemGit(context.Background(), "", nil, func(name string) string {
		if name == "CLAUDE_CODE_GIT_BASH_PATH" {
			return envBash
		}
		return ""
	})
	if !prEnv.Installed || prEnv.Location != envBash {
		t.Fatalf("probeSystemGit(LookupEnvFn) = (%+v), want Installed=true Location=%q", prEnv, envBash)
	}
}
