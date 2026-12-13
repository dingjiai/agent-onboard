package install

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUnixUserPathStoreFenceIdempotentSpacesAndZeroTraceCleanup(t *testing.T) {
	home := t.TempDir()
	store := unixUserPathStore{HomeDir: home, ShellEnv: "/bin/zsh", GOOS: "darwin"}

	// Empty home: Get() must return empty and NEVER leak host os.Getenv("PATH").
	got, err := store.Get()
	if err != nil || got != "" {
		t.Fatalf("empty Get() = (%q, %v), want (\"\", nil)", got, err)
	}

	dirWithSpace := "/Users/alice/Library/Application Support/agent-onboard/bin"
	nodeBin := "/Users/alice/Library/Application Support/agent-onboard/runtimes/node/bin"
	if err := store.Set(dirWithSpace + ":" + nodeBin); err != nil {
		t.Fatalf("Set failed: %v", err)
	}

	zshrc := filepath.Join(home, ".zshrc")
	raw, err := os.ReadFile(zshrc)
	if err != nil {
		t.Fatalf("read .zshrc: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, unixPathFenceBegin) || !strings.Contains(text, unixPathFenceEnd) {
		t.Fatalf("missing fence markers in .zshrc:\n%s", text)
	}
	if !strings.Contains(text, `:$PATH"`) {
		t.Fatalf("expected literal :$PATH suffix in .zshrc:\n%s", text)
	}
	// Must not create unused .bashrc on macOS.
	if _, statErr := os.Stat(filepath.Join(home, ".bashrc")); !os.IsNotExist(statErr) {
		t.Fatalf("unexpected .bashrc created on darwin")
	}

	got, err = store.Get()
	if err != nil || got != dirWithSpace+":"+nodeBin {
		t.Fatalf("Get() = (%q, %v), want %q", got, err, dirWithSpace+":"+nodeBin)
	}

	// Idempotent rewrite does not duplicate fence blocks.
	if err := store.Set(dirWithSpace + ":" + nodeBin); err != nil {
		t.Fatalf("second Set failed: %v", err)
	}
	raw2, _ := os.ReadFile(zshrc)
	if strings.Count(string(raw2), unixPathFenceBegin) != 1 {
		t.Fatalf("expected single fence block, got:\n%s", string(raw2))
	}

	// Set("") removes newly created empty .zshrc cleanly (zero trace).
	if err := store.Set(""); err != nil {
		t.Fatalf("Set empty failed: %v", err)
	}
	if _, statErr := os.Stat(zshrc); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty .zshrc to be deleted on Set(\"\"), got err=%v", statErr)
	}
}

func TestUnixUserPathStorePreservesExistingUserContentOnLinux(t *testing.T) {
	home := t.TempDir()
	bashrc := filepath.Join(home, ".bashrc")
	origUserContent := "# user custom config\nexport EDITOR=vim\n"
	if err := os.WriteFile(bashrc, []byte(origUserContent), 0o644); err != nil {
		t.Fatalf("write .bashrc: %v", err)
	}

	store := unixUserPathStore{HomeDir: home, ShellEnv: "/bin/bash", GOOS: "linux"}
	specialDir := `/home/bob/my "dir"/$app/bin`
	if err := store.Set(specialDir); err != nil {
		t.Fatalf("Set failed: %v", err)
	}

	got, err := store.Get()
	if err != nil || got != specialDir {
		t.Fatalf("Get() roundtrip = (%q, %v), want %q", got, err, specialDir)
	}

	// Both .bashrc and .profile should be updated on linux.
	for _, name := range []string{".bashrc", ".profile"} {
		b, rErr := os.ReadFile(filepath.Join(home, name))
		if rErr != nil || !strings.Contains(string(b), unixPathFenceBegin) {
			t.Fatalf("expected fence in %s, err=%v", name, rErr)
		}
	}

	// Uninstall strips fence while keeping original .bashrc intact and deleting newly created .profile.
	if err := store.Set(""); err != nil {
		t.Fatalf("Set empty failed: %v", err)
	}
	afterBashrc, err := os.ReadFile(bashrc)
	if err != nil {
		t.Fatalf("read .bashrc after strip: %v", err)
	}
	if string(afterBashrc) != origUserContent {
		t.Fatalf(".bashrc mismatch after strip:\ngot:  %q\nwant: %q", string(afterBashrc), origUserContent)
	}
	if _, statErr := os.Stat(filepath.Join(home, ".profile")); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty .profile to be removed after Set(\"\")")
	}
}

func TestSyncUnixRCFencePreservesPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file mode bits are not enforced on Windows")
	}
	home := t.TempDir()
	zshrc := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(zshrc, []byte("export FOO=bar\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := unixUserPathStore{HomeDir: home, ShellEnv: "/bin/zsh", GOOS: "darwin"}
	if err := store.Set("/opt/ao/bin"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	info, err := os.Stat(zshrc)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected .zshrc mode 0600 preserved, got %04o", info.Mode().Perm())
	}
}
