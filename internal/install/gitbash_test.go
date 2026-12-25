package install

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDetectGitBashProbeOrder(t *testing.T) {
	root := t.TempDir()
	mkFile := func(rel string) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("stub"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	envBash := mkFile("custom/bash.exe")
	gitExe := mkFile("path-git/cmd/git.exe")
	pathBash := mkFile("path-git/bin/bash.exe")
	pfRoot := filepath.Join(root, "pf")
	pfBash := mkFile("pf/Git/bin/bash.exe")
	localRoot := filepath.Join(root, "local")
	localBash := mkFile("local/Programs/Git/bin/bash.exe")

	got, ok := detectGitBashWith(
		func(k string) string {
			if k == "CLAUDE_CODE_GIT_BASH_PATH" {
				return `  "` + envBash + `"  `
			}
			if k == "ProgramFiles" {
				return pfRoot
			}
			return ""
		},
		func(bin string) (string, error) { return gitExe, nil },
		os.Stat,
	)
	if !ok || got != envBash {
		t.Fatalf("step 1 env override = (%q, %v), want (%q, true)", got, ok, envBash)
	}

	got, ok = detectGitBashWith(
		func(k string) string {
			if k == "ProgramFiles" {
				return pfRoot
			}
			return ""
		},
		func(bin string) (string, error) {
			if bin == "git.exe" {
				return gitExe, nil
			}
			return "", errors.New("not found")
		},
		os.Stat,
	)
	if !ok || got != pathBash {
		t.Fatalf("step 2 PATH git.exe = (%q, %v), want (%q, true)", got, ok, pathBash)
	}

	usrGitExe := mkFile("usr-git/cmd/git.exe")
	usrBash := mkFile("usr-git/usr/bin/bash.exe")
	got, ok = detectGitBashWith(
		func(string) string { return "" },
		func(bin string) (string, error) { return usrGitExe, nil },
		os.Stat,
	)
	if !ok || got != usrBash {
		t.Fatalf("step 2b PATH usr/bin/bash.exe = (%q, %v), want (%q, true)", got, ok, usrBash)
	}

	got, ok = detectGitBashWith(
		func(k string) string {
			if k == "ProgramFiles" {
				return pfRoot
			}
			if k == "LOCALAPPDATA" {
				return localRoot
			}
			return ""
		},
		func(string) (string, error) { return "", errors.New("not found") },
		os.Stat,
	)
	if !ok || got != pfBash {
		t.Fatalf("step 3 ProgramFiles = (%q, %v), want (%q, true)", got, ok, pfBash)
	}

	got, ok = detectGitBashWith(
		func(k string) string {
			if k == "LOCALAPPDATA" {
				return localRoot
			}
			return ""
		},
		func(string) (string, error) { return "", errors.New("not found") },
		os.Stat,
	)
	if !ok || got != localBash {
		t.Fatalf("step 3 LOCALAPPDATA = (%q, %v), want (%q, true)", got, ok, localBash)
	}

	got, ok = detectGitBashWith(
		func(string) string { return "" },
		func(string) (string, error) { return "", errors.New("not found") },
		os.Stat,
	)
	if ok || got != "" {
		t.Fatalf("step 4 missing = (%q, %v), want (\"\", false)", got, ok)
	}
}

func TestWave5DetectGitBashRejectsWSLSystem32AndFindsManagedPortableGit(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app-home")

	wslShim := filepath.Join(root, "Windows", "System32", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(wslShim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wslShim, []byte("wsl-shim"), 0o755); err != nil {
		t.Fatal(err)
	}

	getenv := func(k string) string {
		if k == "CLAUDE_CODE_GIT_BASH_PATH" {
			return wslShim
		}
		return ""
	}
	noGitOnPath := func(string) (string, error) { return "", os.ErrNotExist }

	if got, ok := detectGitBashInWith(appHome, getenv, noGitOnPath, os.Stat); ok {
		t.Fatalf("expected System32 WSL bash.exe shim rejected, got %q", got)
	}

	managedBash := GitBashPath(appHome)
	if err := os.MkdirAll(filepath.Dir(managedBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedBash, []byte("portable-git-bash"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, ok := detectGitBashInWith(appHome, getenv, noGitOnPath, os.Stat)
	if !ok || got != managedBash {
		t.Fatalf("DetectGitBashIn = (%q, %v), want (%q, true)", got, ok, managedBash)
	}
}

func TestExtractFirstSemVerPreservesGitWindowsQuadVersion(t *testing.T) {
	cases := map[string]string{
		"git version 2.56.1.windows.2":                       "2.56.1.2",
		"git version 2.56.1.windows.1\n":                     "2.56.1.1",
		"2.49.0.windows.1":                                   "2.49.0.1",
		"2.56.1.2":                                           "2.56.1.2",
		"GNU bash, version 5.2.37(1)-release (x86_64-pc-ms)": "5.2.37",
		"": "",
	}
	for in, want := range cases {
		if got := extractFirstSemVer(in); got != want {
			t.Errorf("extractFirstSemVer(%q) = %q, want %q", in, got, want)
		}
	}
}
