package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestAtomicWriteAndReplaceFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sub", "config.json")

	if err := AtomicWriteFile(target, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile first write: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"v":1}` {
		t.Fatalf("unexpected content: err=%v got=%q", err, got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(target)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 permissions, got %v (err=%v)", info.Mode().Perm(), err)
		}
	}

	if err := AtomicWriteFile(target, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile overwrite: %v", err)
	}
	got, _ = os.ReadFile(target)
	if string(got) != `{"v":2}` {
		t.Fatalf("unexpected overwritten content: %q", got)
	}
}

func TestAtomicWriteFilePreservesSymlinkAndDanglingTarget(t *testing.T) {
	base := t.TempDir()
	dotfilesDir := filepath.Join(base, "dotfiles")
	if err := os.MkdirAll(dotfilesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realFile := filepath.Join(dotfilesDir, "config.toml")
	if err := os.WriteFile(realFile, []byte("old = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(base, "codex")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(cfgDir, "config.toml")
	if err := os.Symlink(realFile, linkPath); err != nil {
		t.Skipf("symlink creation unavailable in this environment: %v", err)
	}

	if err := AtomicWriteFile(linkPath, []byte("new = 2\n"), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile through symlink failed: %v", err)
	}
	info, err := os.Lstat(linkPath)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink to remain intact, mode=%v err=%v", info.Mode(), err)
	}
	gotReal, err := os.ReadFile(realFile)
	if err != nil || string(gotReal) != "new = 2\n" {
		t.Fatalf("expected underlying dotfiles target updated, got %q err=%v", string(gotReal), err)
	}

	// Dangling relative symlink pointing into a not-yet-created dotfiles subdir.
	danglingLink := filepath.Join(cfgDir, "dangling.json")
	relTarget := filepath.Join("..", "dotfiles", "nested", "settings.json")
	if err := os.Symlink(relTarget, danglingLink); err != nil {
		t.Fatalf("create dangling symlink: %v", err)
	}
	if err := AtomicWriteFile(danglingLink, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile through dangling symlink failed: %v", err)
	}
	dInfo, err := os.Lstat(danglingLink)
	if err != nil || dInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected dangling symlink to remain symlink, err=%v", err)
	}
	resolvedTarget := filepath.Join(dotfilesDir, "nested", "settings.json")
	gotDangling, err := os.ReadFile(resolvedTarget)
	if err != nil || string(gotDangling) != `{"ok":true}` {
		t.Fatalf("expected dangling target created at %s, got %q err=%v", resolvedTarget, string(gotDangling), err)
	}
}

func TestEnsureAndRemoveStrictDescendant(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ao")
	sibling := filepath.Join(base, "ao-other")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{root, sibling, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	child := filepath.Join(root, "runtimes", "node")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	exists, err := EnsureStrictDescendant(root, child)
	if err != nil || !exists {
		t.Fatalf("expected valid existing child, got exists=%v err=%v", exists, err)
	}

	missingChild := filepath.Join(root, "agents", "claude")
	exists, err = EnsureStrictDescendant(root, missingChild)
	if err != nil || exists {
		t.Fatalf("expected valid missing child, got exists=%v err=%v", exists, err)
	}

	invalidTargets := []string{
		root,
		outside,
		filepath.Join(sibling, "bin"),
		"relative/path",
		"C:foo",
		`C:foo\bar`,
		`\\?\C:foo`,
		`\\.\C:foo`,
		`\\.\C:\Windows`,
		`\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\foo`,
		`\\?\UNC\`,
		root + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "outside",
	}
	for _, bad := range invalidTargets {
		if _, err := EnsureStrictDescendant(root, bad); !errors.Is(err, ErrContainmentViolation) {
			t.Fatalf("expected ErrContainmentViolation for %q, got %v", bad, err)
		}
	}
	for _, badRoot := range []string{"C:foo", `C:foo\bar`, `\\?\C:foo`, `\\.\C:foo`, `\\.\C:\Windows`, `\\?\UNC\`} {
		if err := validateInputPath(badRoot, "test"); !errors.Is(err, ErrContainmentViolation) {
			t.Fatalf("validateInputPath(%q) = %v, want ErrContainmentViolation", badRoot, err)
		}
	}
	for _, validWin := range []string{`\\?\C:\Users\Alice\app`, `\\?\UNC\server\share\app`, `C:\Users\Alice\app`, `C:/Users/Alice/app`} {
		if err := validateInputPath(validWin, "test"); err != nil {
			t.Fatalf("validateInputPath(%q) unexpected error: %v", validWin, err)
		}
	}

	linkParent := filepath.Join(base, "onedrive-link")
	if err := os.Symlink(root, linkParent); err == nil {
		if exists, err := EnsureStrictDescendant(linkParent, filepath.Join(linkParent, "runtimes", "node")); err != nil || !exists {
			t.Fatalf("expected symlinked root descendant to succeed, got exists=%v err=%v", exists, err)
		}
	}

	if err := RemoveStrictDescendant(root, child); err != nil {
		t.Fatalf("RemoveStrictDescendant failed: %v", err)
	}
	if _, err := os.Stat(child); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected child removed, stat err=%v", err)
	}
}

func TestRetryFileOpAndInstanceLock(t *testing.T) {
	origCheck := isTransientFileLockFn
	origDelays := fileOpRetryDelays
	t.Cleanup(func() {
		isTransientFileLockFn = origCheck
		fileOpRetryDelays = origDelays
	})
	fileOpRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	tempErr := errors.New("sharing violation")
	isTransientFileLockFn = func(err error) bool { return errors.Is(err, tempErr) }

	attempts := 0
	err := RetryFileOp(func() error {
		attempts++
		if attempts < 3 {
			return tempErr
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Fatalf("RetryFileOp expected 3 attempts nil err, got attempts=%d err=%v", attempts, err)
	}

	appHome := filepath.Join(t.TempDir(), "app")
	lk1, err := AcquireInstanceLock(appHome)
	if err != nil {
		t.Fatalf("AcquireInstanceLock 1: %v", err)
	}
	if _, err := AcquireInstanceLock(appHome); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}
	if err := lk1.ReleaseAndUnlink(); err != nil {
		t.Fatalf("ReleaseAndUnlink: %v", err)
	}
	lk2, err := AcquireInstanceLock(appHome)
	if err != nil {
		t.Fatalf("AcquireInstanceLock after release: %v", err)
	}
	_ = lk2.Release()
}

func TestIsSameOrDescendantAndMalformedUNC(t *testing.T) {
	if IsSameOrDescendant("C:foo", "C:foo") {
		t.Fatalf("drive-relative C:foo must be rejected by IsSameOrDescendant")
	}
	for _, bad := range []string{`\\`, `\\server`, `\\server\`, `\\\server\share`, `\\?\UNC\server`, `\\?\UNC\server\`} {
		if err := validateInputPath(bad, "test"); err == nil {
			t.Fatalf("expected malformed UNC %q rejected", bad)
		}
		if IsSameOrDescendant(bad, bad) {
			t.Fatalf("expected IsSameOrDescendant(%q, %q) = false", bad, bad)
		}
	}
	if err := validateInputPath(`\\server\share\dir`, "test"); err != nil {
		t.Fatalf("expected valid UNC accepted, got %v", err)
	}
	if err := validateInputPath(`\\?\UNC\server\share\dir`, "test"); err != nil {
		t.Fatalf("expected valid extended UNC accepted, got %v", err)
	}
}

func TestRemoveFilePreservingSymlink(t *testing.T) {
	dir := t.TempDir()
	if err := RemoveFilePreservingSymlink(dir); err == nil {
		t.Fatal("expected file removal to reject directories")
	}
	reg := filepath.Join(dir, "regular.txt")
	if err := os.WriteFile(reg, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveFilePreservingSymlink(reg); err != nil {
		t.Fatalf("RemoveFilePreservingSymlink regular: %v", err)
	}
	if _, err := os.Stat(reg); !os.IsNotExist(err) {
		t.Fatalf("expected regular file removed")
	}
	if err := RemoveFilePreservingSymlink(filepath.Join(dir, "nonexistent")); err != nil {
		t.Fatalf("RemoveFilePreservingSymlink nonexistent: %v", err)
	}

	target := filepath.Join(dir, "dotfiles-target.json")
	link := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable in this environment: %v", err)
	}
	// Simulate dangling symlink -> AtomicWriteFile creates target -> RemoveFilePreservingSymlink deletes target while keeping link.
	if err := AtomicWriteFile(link, []byte(`{"key":"secret"}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile via dangling symlink: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("expected target file created through symlink: %v", err)
	}
	if err := RemoveFilePreservingSymlink(link); err != nil {
		t.Fatalf("RemoveFilePreservingSymlink symlink: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected underlying target file removed, err=%v", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink itself preserved, info=%v err=%v", info, err)
	}
	// Removing again on dangling symlink is a no-op.
	if err := RemoveFilePreservingSymlink(link); err != nil {
		t.Fatalf("RemoveFilePreservingSymlink dangling symlink: %v", err)
	}
}
