package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type countingPathStore struct {
	val  string
	sets int
}

func (s *countingPathStore) Get() (string, error) { return s.val, nil }
func (s *countingPathStore) Set(v string) error {
	s.sets++
	s.val = v
	return nil
}

func TestPromoteUserPathEntriesHoistsManagedPathToFront(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	root := t.TempDir()
	sep := string(os.PathListSeparator)
	npmGlobal := filepath.Join(root, "AppData", "Roaming", "npm")
	managedNode := filepath.Join(root, "ao", "runtimes", "node")
	managedCodex := filepath.Join(root, "ao", "agents", "codex-cli", "npm")

	// Managed paths already exist AFTER npmGlobal -> PromoteUserPathEntries must hoist them to the front.
	store := &countingPathStore{
		val: strings.Join([]string{npmGlobal, managedNode, managedCodex}, sep),
	}
	_ = os.Setenv("PATH", store.val)

	added, err := PromoteUserPathEntries(store, []string{managedCodex, managedNode})
	if err != nil {
		t.Fatalf("PromoteUserPathEntries: %v", err)
	}
	if len(added) != 0 {
		t.Fatalf("expected 0 newly added entries when hoisting existing paths, got %v", added)
	}
	if store.sets != 1 {
		t.Fatalf("expected 1 store.Set call to hoist entries, got %d", store.sets)
	}
	parts := SplitPathList(store.val, sep)
	if len(parts) != 3 || !sameDirPath(parts[0], managedCodex) || !sameDirPath(parts[1], managedNode) || !sameDirPath(parts[2], npmGlobal) {
		t.Fatalf("unexpected hoisted PATH order: %v", parts)
	}

	// Second call in the exact same leading order must be a zero-write no-op.
	added2, err := PromoteUserPathEntries(store, []string{managedCodex, managedNode})
	if err != nil {
		t.Fatalf("second PromoteUserPathEntries: %v", err)
	}
	if len(added2) != 0 || store.sets != 1 {
		t.Fatalf("expected zero-write no-op on already-leading entries: added=%v sets=%d", added2, store.sets)
	}

	// Current process PATH must also have managedCodex and managedNode at the front.
	procParts := SplitPathList(os.Getenv("PATH"), sep)
	if len(procParts) < 2 || !sameDirPath(procParts[0], managedCodex) || !sameDirPath(procParts[1], managedNode) {
		t.Fatalf("unexpected process PATH order: %v", procParts)
	}
}

func TestRebindAllManagedNpmShimsRebindsCmdAndRemovesPs1(t *testing.T) {
	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexDir := ManagedInstallDir(appHome, "agents/codex-cli/npm")
	claudeDir := ManagedInstallDir(appHome, "agents/claude-cli/npm")
	for _, d := range []string{codexDir, claudeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	sampleCmd := "@ECHO off\r\nSETLOCAL\r\nSET \"_prog=node\"\r\n\"%_prog%\"  \"%dp0%\\node_modules\\pkg\\bin.js\" %*\r\n"
	codexCmd := filepath.Join(codexDir, "codex.cmd")
	codexPs1 := filepath.Join(codexDir, "codex.ps1")
	claudeCmd := filepath.Join(claudeDir, "claude.cmd")
	claudePs1 := filepath.Join(claudeDir, "claude.ps1")
	for _, p := range []string{codexCmd, claudeCmd} {
		if err := os.WriteFile(p, []byte(sampleCmd), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{codexPs1, claudePs1} {
		if err := os.WriteFile(p, []byte("# ps1 shim"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := RebindAllManagedNpmShims(appHome, nodeDir); err != nil {
		t.Fatalf("RebindAllManagedNpmShims: %v", err)
	}

	for _, ps1 := range []string{codexPs1, claudePs1} {
		if _, err := os.Stat(ps1); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, stat err=%v", ps1, err)
		}
	}
	for _, cmdPath := range []string{codexCmd, claudeCmd} {
		raw, err := os.ReadFile(cmdPath)
		if err != nil {
			t.Fatalf("read %s: %v", cmdPath, err)
		}
		if !strings.Contains(string(raw), managedNodeShimMarker) {
			t.Fatalf("expected %s pinned to managed node, got:\n%s", cmdPath, string(raw))
		}
	}
}

func TestJoinPathListQuotesSemicolonEntriesOnWindows(t *testing.T) {
	got := joinPathList([]string{`C:\Alice;Bob\bin`, `"C:\Program Files\Foo;Bar"`, `C:\Tools`}, ";")
	want := `"C:\Alice;Bob\bin";"C:\Program Files\Foo;Bar";C:\Tools`
	if got != want {
		t.Fatalf("joinPathList(;) = %q, want %q", got, want)
	}
	parts := SplitPathList(got, ";")
	if len(parts) != 3 {
		t.Fatalf("SplitPathList(%q) = %v, want 3 entries", got, parts)
	}
	if unix := joinPathList([]string{"/opt/a;b", "/usr/bin"}, ":"); unix != "/opt/a;b:/usr/bin" {
		t.Fatalf("joinPathList(:) = %q, want unchanged", unix)
	}
	if os.PathListSeparator == ';' {
		origPath := os.Getenv("PATH")
		t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })
		semiDir := filepath.Join(t.TempDir(), "Alice;Bob", "bin")
		store := &countingPathStore{val: `"C:\Program Files\Foo;Bar";C:\Tools`}
		_ = os.Setenv("PATH", store.val)
		added, err := PromoteUserPathEntries(store, []string{semiDir})
		if err != nil || len(added) != 1 {
			t.Fatalf("PromoteUserPathEntries(semiDir) = (%v, %v)", added, err)
		}
		if !strings.HasPrefix(store.val, `"`+semiDir+`";`) {
			t.Fatalf("expected promoted semicolon entry quoted in store PATH, got %q", store.val)
		}
		if !strings.HasPrefix(os.Getenv("PATH"), `"`+semiDir+`";`) {
			t.Fatalf("expected promoted semicolon entry quoted in process PATH, got %q", os.Getenv("PATH"))
		}
		if err := RemoveUserPathEntries(store, []string{semiDir}); err != nil {
			t.Fatalf("RemoveUserPathEntries(semiDir): %v", err)
		}
		if store.val != `"C:\Program Files\Foo;Bar";C:\Tools` {
			t.Fatalf("expected store PATH restored after removing semicolon entry, got %q", store.val)
		}
	}
}
