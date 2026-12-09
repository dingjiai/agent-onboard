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

	rep, err := AtomicWritePrivateFileWithReport(target, []byte(`{"v":2}`), 0o600)
	if err != nil || !rep.Hardened {
		t.Fatalf("AtomicWritePrivateFileWithReport: err=%v rep=%+v", err, rep)
	}
	got, _ = os.ReadFile(target)
	if string(got) != `{"v":2}` {
		t.Fatalf("unexpected overwritten content: %q", got)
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
		root + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "outside",
	}
	for _, bad := range invalidTargets {
		if _, err := EnsureStrictDescendant(root, bad); !errors.Is(err, ErrContainmentViolation) {
			t.Fatalf("expected ErrContainmentViolation for %q, got %v", bad, err)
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
