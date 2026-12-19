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

func TestUnixPathFenceRecoversCorruptedMarkersWithoutLosingUserContent(t *testing.T) {
	cases := []struct {
		name      string
		initial   string
		wantKept  []string
		wantParse string
	}{
		{
			name: "orphaned_begin_before_user_lines",
			initial: "# top user comment\n" +
				unixPathFenceBegin + "\n" +
				"export MY_CUSTOM=1\n" +
				"alias ll='ls -la'\n",
			wantKept: []string{"# top user comment", "export MY_CUSTOM=1", "alias ll='ls -la'"},
		},
		{
			name: "orphaned_end_only",
			initial: "export FOO=1\n" +
				unixPathFenceEnd + "\n" +
				"export BAR=2\n",
			wantKept: []string{"export FOO=1", "export BAR=2"},
		},
		{
			name: "reversed_end_before_begin_with_user_lines",
			initial: "export BEFORE=1\n" +
				unixPathFenceEnd + "\n" +
				"export MIDDLE=2\n" +
				unixPathFenceBegin + "\n" +
				"export AFTER=3\n",
			wantKept: []string{"export BEFORE=1", "export MIDDLE=2", "export AFTER=3"},
		},
		{
			name: "orphaned_begin_then_valid_block_preserves_middle_user_lines",
			initial: "export TOP=1\n" +
				unixPathFenceBegin + "\n" +
				"export USER_BETWEEN=yes\n" +
				unixPathFenceBegin + "\n" +
				`export PATH="/opt/old/bin:$PATH"` + "\n" +
				unixPathFenceEnd + "\n" +
				"export BOTTOM=2\n",
			wantKept:  []string{"export TOP=1", "export USER_BETWEEN=yes", "export BOTTOM=2"},
			wantParse: "/opt/old/bin",
		},
		{
			name: "duplicate_blocks_and_crlf",
			initial: "export A=1\r\n" +
				unixPathFenceBegin + "\r\n" +
				`export PATH="/opt/one:$PATH"` + "\r\n" +
				unixPathFenceEnd + "\r\n" +
				"export B=2\r\n" +
				unixPathFenceBegin + "\r\n" +
				`export PATH="/opt/two:$PATH"` + "\r\n" +
				unixPathFenceEnd + "\r\n" +
				"export C=3\r\n",
			wantKept:  []string{"export A=1", "export B=2", "export C=3"},
			wantParse: "/opt/one",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			bashrc := filepath.Join(home, ".bashrc")
			if err := os.WriteFile(bashrc, []byte(tc.initial), 0o644); err != nil {
				t.Fatal(err)
			}
			store := unixUserPathStore{HomeDir: home, ShellEnv: "/bin/bash", GOOS: "linux"}

			gotParse, err := store.Get()
			if err != nil {
				t.Fatalf("Get() error: %v", err)
			}
			if gotParse != tc.wantParse {
				t.Fatalf("Get() = %q, want %q", gotParse, tc.wantParse)
			}

			// Repeated installs must repair into one clean fence without losing any user lines.
			for range 2 {
				if err := store.Set("/opt/ao/bin"); err != nil {
					t.Fatalf("Set failed: %v", err)
				}
			}
			afterSet, err := os.ReadFile(bashrc)
			if err != nil {
				t.Fatal(err)
			}
			text := string(afterSet)
			if strings.Count(text, unixPathFenceBegin) != 1 || strings.Count(text, unixPathFenceEnd) != 1 {
				t.Fatalf("expected exactly one repaired fence pair, got:\n%s", text)
			}
			for _, want := range tc.wantKept {
				if !strings.Contains(text, want) {
					t.Fatalf("user line %q was lost during fence repair:\n%s", want, text)
				}
			}

			// Removing managed PATH must keep all user lines intact and leave zero fence markers.
			if err := store.Set(""); err != nil {
				t.Fatalf("Set(\"\") failed: %v", err)
			}
			afterStrip, err := os.ReadFile(bashrc)
			if err != nil {
				t.Fatal(err)
			}
			stripped := string(afterStrip)
			if strings.Contains(stripped, unixPathFenceBegin) || strings.Contains(stripped, unixPathFenceEnd) {
				t.Fatalf("expected all fence markers removed, got:\n%s", stripped)
			}
			for _, want := range tc.wantKept {
				if !strings.Contains(stripped, want) {
					t.Fatalf("user line %q was lost after Set(\"\"):\n%s", want, stripped)
				}
			}
		})
	}
}

func TestUnixUserPathStoreSetRejectsControlChars(t *testing.T) {
	home := t.TempDir()
	store := unixUserPathStore{HomeDir: home, ShellEnv: "/bin/bash", GOOS: "linux"}
	for _, bad := range []string{
		"/opt/ao\n" + unixPathFenceEnd + "\necho pwned\n" + unixPathFenceBegin,
		"/opt/ao\r/bin",
		"/opt/ao\x00/bin",
	} {
		if err := store.Set(bad); err == nil {
			t.Fatalf("expected Set(%q) rejected", bad)
		}
	}
	for _, name := range []string{".bashrc", ".profile"} {
		if _, err := os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
			t.Fatalf("expected %s not created on rejected Set, err=%v", name, err)
		}
	}
}
