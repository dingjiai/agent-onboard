package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
)

func TestFindWindowsTerminalExeAcceptsZeroByteAppExecLink(t *testing.T) {
	localAppData := t.TempDir()
	wtPath := filepath.Join(localAppData, "Microsoft", "WindowsApps", "wt.exe")
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Simulate 0-byte WindowsApps APPEXECLINK reparse point.
	if err := os.WriteFile(wtPath, nil, 0o755); err != nil {
		t.Fatal(err)
	}

	got, ok := findWindowsTerminalExe(func(string) (string, error) { return "", os.ErrNotExist }, os.Stat, localAppData)
	if !ok || got != wtPath {
		t.Fatalf("findWindowsTerminalExe must accept 0-byte wt.exe, got (%q, %v)", got, ok)
	}
}

func TestProbeComponentManagedFirstAndUnmanagedWT(t *testing.T) {
	eng := newIsolatedEngine(t)
	eng.DetectOpts = &detect.Options{
		OSOverride: &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Supported: true},
	}

	// Managed pwsh.exe under <AppHome>/runtimes/pwsh/pwsh.exe -> Managed=true
	pwshDir := install.RuntimeDir(eng.AppHome, catalog.ComponentPwsh)
	if err := os.MkdirAll(pwshDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pwshExe := filepath.Join(pwshDir, "pwsh.exe")
	if err := os.WriteFile(pwshExe, []byte("fake-pwsh"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := state.New(eng.Version)
	st.EnsureRuntime(catalog.ComponentPwsh).Version = "7.7.1"
	if err := state.Save(eng.AppHome, st); err != nil {
		t.Fatal(err)
	}

	pwshProbe := eng.ProbeComponent(context.Background(), catalog.ComponentPwsh)
	if !pwshProbe.Installed || !pwshProbe.Managed || pwshProbe.Location != pwshExe || pwshProbe.Version != "7.7.1" {
		t.Fatalf("unexpected managed pwsh probe: %+v", pwshProbe)
	}

	// Managed git under <AppHome>/runtimes/git/bin/bash.exe -> Managed=true
	gitBash := install.GitBashPath(eng.AppHome)
	if err := os.MkdirAll(filepath.Dir(gitBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitBash, []byte("fake-bash"), 0o755); err != nil {
		t.Fatal(err)
	}
	st.EnsureRuntime(catalog.ComponentGit).Version = "2.56.1.2"
	if err := state.Save(eng.AppHome, st); err != nil {
		t.Fatal(err)
	}

	gitProbe := eng.ProbeComponent(context.Background(), "git-bash") // alias resolves to "git"
	if !gitProbe.Installed || !gitProbe.Managed || gitProbe.ID != catalog.ComponentGit || gitProbe.Location != gitBash {
		t.Fatalf("unexpected managed git probe: %+v", gitProbe)
	}

	// Unmanaged WT (no state.Runtimes["wt"]) -> isStoreComponentManaged must be false
	if isStoreComponentManaged(catalog.ComponentWT, st) {
		t.Fatal("expected Win11 preinstalled wt without state record to be unmanaged")
	}
	st.EnsureRuntime(catalog.ComponentWT).PackageName = catalog.AppxNameWT
	if !isStoreComponentManaged(catalog.ComponentWT, st) {
		t.Fatal("expected wt with state.Runtimes[wt] to be managed")
	}
}
