package fsutil

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// createTestDirLink creates a directory symlink (on Unix) or unprivileged NTFS
// directory junction via mklink /J (on Windows) strictly inside t.TempDir() and
// registers automatic link-only removal via t.Cleanup.
func createTestDirLink(t *testing.T, linkPath, targetDir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		sysRoot := os.Getenv("SystemRoot")
		cmdExe := "cmd.exe"
		if sysRoot != "" {
			candidate := filepath.Join(sysRoot, "System32", "cmd.exe")
			if _, err := os.Stat(candidate); err == nil {
				cmdExe = candidate
			}
		}
		cmd := exec.Command(cmdExe, "/d", "/c", "mklink", "/J", linkPath, targetDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J %q -> %q failed: %v (%s)", linkPath, targetDir, err, string(out))
		}
	} else {
		if err := os.Symlink(targetDir, linkPath); err != nil {
			t.Fatalf("os.Symlink(%q, %q): %v", targetDir, linkPath, err)
		}
	}
	t.Cleanup(func() {
		_ = os.Remove(linkPath)
	})
}

func TestAtomicWriteFileAndReplaceFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nested", "sample.json")

	// Initial write with mode == 0 defaults safely to 0o600 (readable by owner).
	if err := AtomicWriteFile(target, []byte("v1"), 0); err != nil {
		t.Fatalf("AtomicWriteFile initial: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "v1" {
		t.Fatalf("initial read = %q, err=%v; want v1", string(got), err)
	}

	// Overwrite preserves atomicity and leaves zero sibling temp files.
	if err := AtomicWriteFile(target, []byte("v2-updated"), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile overwrite: %v", err)
	}
	got2, err := os.ReadFile(target)
	if err != nil || string(got2) != "v2-updated" {
		t.Fatalf("overwrite read = %q, err=%v; want v2-updated", string(got2), err)
	}
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "sample.json" {
		t.Fatalf("unexpected temp residue in %s: %v", filepath.Dir(target), entries)
	}

	// Direct ReplaceFile creates and overwrites target cleanly.
	src := filepath.Join(dir, "src.tmp")
	dst := filepath.Join(dir, "dst.txt")
	if err := os.WriteFile(src, []byte("replaced-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceFile(src, dst); err != nil {
		t.Fatalf("ReplaceFile: %v", err)
	}
	got3, err := os.ReadFile(dst)
	if err != nil || string(got3) != "replaced-payload" {
		t.Fatalf("ReplaceFile content = %q, err=%v", string(got3), err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("expected source removed after ReplaceFile, stat err=%v", err)
	}
}

func TestRetryFileOpBackoffContextAndBudget(t *testing.T) {
	if len(fileOpRetryDelays) != 7 {
		t.Fatalf("len(fileOpRetryDelays) = %d, want 7 (8 total attempts)", len(fileOpRetryDelays))
	}
	var total time.Duration
	for _, d := range fileOpRetryDelays {
		total += d
	}
	if total != 5050*time.Millisecond {
		t.Fatalf("total retry delay = %v, want 5.05s", total)
	}

	origDelays := fileOpRetryDelays
	origClassifier := isTransientFileLockFn
	t.Cleanup(func() {
		fileOpRetryDelays = origDelays
		isTransientFileLockFn = origClassifier
	})

	errTransient := errors.New("simulated transient sharing violation")
	errFatal := errors.New("simulated permanent failure")

	fileOpRetryDelays = []time.Duration{
		1 * time.Millisecond,
		2 * time.Millisecond,
		4 * time.Millisecond,
		8 * time.Millisecond,
		16 * time.Millisecond,
	}
	isTransientFileLockFn = func(err error) bool {
		return errors.Is(err, errTransient)
	}

	if err := RetryFileOp(nil); err != nil {
		t.Fatalf("RetryFileOp(nil) = %v, want nil", err)
	}

	// 1. Succeeds on 3rd attempt after 2 transient errors.
	attempts := 0
	if err := RetryFileOp(func() error {
		attempts++
		if attempts < 3 {
			return errTransient
		}
		return nil
	}); err != nil || attempts != 3 {
		t.Fatalf("eventual success: attempts=%d err=%v, want 3 & nil", attempts, err)
	}

	// 2. Non-transient error stops immediately without retrying.
	attempts = 0
	if err := RetryFileOp(func() error {
		attempts++
		return errFatal
	}); !errors.Is(err, errFatal) || attempts != 1 {
		t.Fatalf("non-transient: attempts=%d err=%v, want 1 & errFatal", attempts, err)
	}

	// 3. Exhausts all 6 attempts (1 initial + 5 retries) and returns last transient error.
	attempts = 0
	if err := RetryFileOp(func() error {
		attempts++
		return errTransient
	}); !errors.Is(err, errTransient) || attempts != 6 {
		t.Fatalf("exhausted: attempts=%d err=%v, want 6 & errTransient", attempts, err)
	}

	// 4. Context cancellation aborts backoff promptly.
	fileOpRetryDelays = []time.Duration{500 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	attempts = 0
	if err := RetryFileOpContext(ctx, func() error {
		attempts++
		return errTransient
	}); !errors.Is(err, context.Canceled) || attempts != 1 {
		t.Fatalf("canceled context: attempts=%d err=%v, want 1 & context.Canceled", attempts, err)
	}

	// 5. RenameWithRetry & RemoveAllWithRetry on temp paths.
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	dst := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(src, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RenameWithRetry(src, dst); err != nil {
		t.Fatalf("RenameWithRetry: %v", err)
	}
	sub := filepath.Join(dir, "sub", "child")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAllWithRetry(filepath.Join(dir, "sub")); err != nil {
		t.Fatalf("RemoveAllWithRetry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub")); !os.IsNotExist(err) {
		t.Fatalf("expected sub dir removed, stat err=%v", err)
	}
}

func TestInstanceLockExclusionReleaseAndReleaseAndUnlink(t *testing.T) {
	if _, err := AcquireInstanceLock("   "); err == nil {
		t.Fatalf("expected empty appHome to fail")
	}

	base := t.TempDir()
	homeA := filepath.Join(base, "home-a")
	homeB := filepath.Join(base, "home-b")
	if err := os.MkdirAll(homeA, 0o700); err != nil {
		t.Fatal(err)
	}

	lockA, err := AcquireInstanceLock(homeA)
	if err != nil {
		t.Fatalf("AcquireInstanceLock(homeA): %v", err)
	}
	defer func() { _ = lockA.Release() }()

	// Second acquisition on the same appHome must fail with ErrAlreadyRunning.
	if lockA2, err := AcquireInstanceLock(homeA); !errors.Is(err, ErrAlreadyRunning) {
		if lockA2 != nil {
			_ = lockA2.Release()
		}
		t.Fatalf("second AcquireInstanceLock(homeA) = %v, want ErrAlreadyRunning", err)
	}

	// Distinct appHome must not collide.
	lockB, err := AcquireInstanceLock(homeB)
	if err != nil {
		t.Fatalf("AcquireInstanceLock(homeB): %v", err)
	}
	if err := lockB.Release(); err != nil {
		t.Fatalf("lockB.Release: %v", err)
	}

	// Normal Release() is idempotent and on Unix MUST NOT unlink .agent-onboard.lock.
	if err := lockA.Release(); err != nil {
		t.Fatalf("lockA.Release first: %v", err)
	}
	if err := lockA.Release(); err != nil {
		t.Fatalf("lockA.Release second (idempotent): %v", err)
	}
	if runtime.GOOS != "windows" {
		lockFile := filepath.Join(homeA, InstanceLockFileName)
		if _, err := os.Lstat(lockFile); err != nil {
			t.Fatalf("Unix Release() must keep %s in place to avoid flock+unlink race, Lstat err=%v", lockFile, err)
		}
	}

	// Re-acquire and perform full-uninstall teardown via ReleaseAndUnlink(),
	// verifying defer Release() afterwards is a safe no-op AND os.Remove(homeA)
	// succeeds immediately without ENOTEMPTY!
	if runtime.GOOS == "windows" {
		// Simulate a leftover .agent-onboard.lock file (e.g. from WSL/shared dir)
		// to verify Windows ReleaseAndUnlink also cleans it before rmdir.
		if err := os.WriteFile(filepath.Join(homeA, InstanceLockFileName), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lockTeardown, err := AcquireInstanceLock(homeA)
	if err != nil {
		t.Fatalf("re-acquire homeA for teardown: %v", err)
	}
	if err := lockTeardown.ReleaseAndUnlink(); err != nil {
		t.Fatalf("ReleaseAndUnlink: %v", err)
	}
	// Calling Release() or ReleaseAndUnlink() again (as in a deferred caller cleanup) must be a no-op.
	if err := lockTeardown.Release(); err != nil {
		t.Fatalf("deferred Release after ReleaseAndUnlink: %v", err)
	}
	if err := lockTeardown.ReleaseAndUnlink(); err != nil {
		t.Fatalf("second ReleaseAndUnlink: %v", err)
	}

	// Zero-trace proof: non-recursive os.Remove(homeA) MUST succeed cleanly (no ENOTEMPTY!).
	if err := os.Remove(homeA); err != nil {
		t.Fatalf("os.Remove(homeA) failed after ReleaseAndUnlink: %v", err)
	}
	if _, err := os.Stat(homeA); !os.IsNotExist(err) {
		t.Fatalf("expected homeA completely removed, stat err=%v", err)
	}

	// Nil receiver safety.
	var nilLock *InstanceLock
	if err := nilLock.Release(); err != nil {
		t.Fatalf("nilLock.Release = %v", err)
	}
	if err := nilLock.ReleaseAndUnlink(); err != nil {
		t.Fatalf("nilLock.ReleaseAndUnlink = %v", err)
	}

	// On Unix, O_NOFOLLOW must reject a symlink planted at .agent-onboard.lock.
	if runtime.GOOS != "windows" {
		homeSymlink := filepath.Join(base, "home-symlink-lock")
		if err := os.MkdirAll(homeSymlink, 0o700); err != nil {
			t.Fatal(err)
		}
		victim := filepath.Join(base, "victim.txt")
		if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(homeSymlink, InstanceLockFileName)); err != nil {
			t.Fatal(err)
		}
		if badLock, err := AcquireInstanceLock(homeSymlink); err == nil {
			_ = badLock.Release()
			t.Fatalf("expected Unix O_NOFOLLOW to reject symlink at .agent-onboard.lock")
		}
	}
}

func TestEnsureAndRemoveStrictDescendantBoundariesAndIdempotency(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "app-home")
	siblingPrefix := filepath.Join(base, "app-home-evil")
	outside := filepath.Join(base, "outside-user-data")
	for _, d := range []string{root, siblingPrefix, outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	outsideFile := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(outsideFile, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	siblingFile := filepath.Join(siblingPrefix, "keep.txt")
	if err := os.WriteFile(siblingFile, []byte("sibling-precious"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Invalid, empty, relative, root==target, and sibling escapes MUST all fail closed.
	invalidCases := []struct {
		name   string
		root   string
		target string
	}{
		{"empty_root", "", filepath.Join(root, "node")},
		{"empty_target", root, ""},
		{"whitespace_target", root, "   "},
		{"relative_root", "relative/root", filepath.Join(root, "node")},
		{"relative_target", root, "node"},
		{"nul_in_target", root, filepath.Join(root, "bad\x00name")},
		{"root_equals_target", root, root},
		{"root_equals_target_trailing_sep", root, root + string(os.PathSeparator)},
		{"sibling_shared_prefix", root, siblingPrefix},
		{"sibling_shared_prefix_child", root, siblingFile},
		{"outside_dir", root, outside},
		{"parent_of_root", root, base},
		{"dotdot_escape_to_sibling", root, root + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "app-home-evil"},
		{"dotdot_inside_root", root, root + string(os.PathSeparator) + "a" + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "b"},
	}
	if runtime.GOOS == "windows" {
		invalidCases = append(invalidCases,
			struct{ name, root, target string }{"windows_case_folded_root_equals_target", strings.ToLower(root), strings.ToUpper(root)},
			struct{ name, root, target string }{"windows_drive_relative_target", root, `C:relative\node`},
			struct{ name, root, target string }{"windows_driveless_rooted_target", root, `\agent-onboard\node`},
			struct{ name, root, target string }{"windows_device_namespace", root, `\\.\pipe\evil`},
		)
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			exists, err := EnsureStrictDescendant(tc.root, tc.target)
			if err == nil || !errors.Is(err, ErrContainmentViolation) {
				t.Fatalf("EnsureStrictDescendant(%q, %q) = (%v, %v), want ErrContainmentViolation", tc.root, tc.target, exists, err)
			}
			if rmErr := RemoveStrictDescendant(tc.root, tc.target); rmErr == nil || !errors.Is(rmErr, ErrContainmentViolation) {
				t.Fatalf("RemoveStrictDescendant(%q, %q) = %v, want ErrContainmentViolation", tc.root, tc.target, rmErr)
			}
		})
	}

	// Verify outside & sibling files remain completely untouched.
	if b, err := os.ReadFile(outsideFile); err != nil || string(b) != "precious" {
		t.Fatalf("outsideFile corrupted or missing: err=%v got=%q", err, string(b))
	}
	if b, err := os.ReadFile(siblingFile); err != nil || string(b) != "sibling-precious" {
		t.Fatalf("siblingFile corrupted or missing: err=%v got=%q", err, string(b))
	}

	// 2. Valid existing child creation, verification, deletion, and idempotent retry on already-deleted targets!
	managedChild := filepath.Join(root, "agents", "claude", "npm")
	if err := os.MkdirAll(managedChild, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedChild, "cli.js"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}

	exists, err := EnsureStrictDescendant(root, managedChild)
	if err != nil || !exists {
		t.Fatalf("EnsureStrictDescendant existing child = (%v, %v), want (true, nil)", exists, err)
	}
	if err := RemoveStrictDescendant(root, managedChild); err != nil {
		t.Fatalf("RemoveStrictDescendant first call: %v", err)
	}
	if _, err := os.Stat(managedChild); !os.IsNotExist(err) {
		t.Fatalf("expected managedChild deleted, stat err=%v", err)
	}

	// Retry on already-deleted deep child MUST return (false, nil) / nil (100% idempotent).
	exists, err = EnsureStrictDescendant(root, managedChild)
	if err != nil || exists {
		t.Fatalf("EnsureStrictDescendant deleted deep child = (%v, %v), want (false, nil)", exists, err)
	}
	if err := RemoveStrictDescendant(root, managedChild); err != nil {
		t.Fatalf("RemoveStrictDescendant second call (idempotent): %v", err)
	}

	// Retry on already-deleted immediate child of root (<root>/node where ancestor == root!).
	deletedImmediate := filepath.Join(root, "node")
	exists, err = EnsureStrictDescendant(root, deletedImmediate)
	if err != nil || exists {
		t.Fatalf("EnsureStrictDescendant deleted immediate child = (%v, %v), want (false, nil)", exists, err)
	}
	if err := RemoveStrictDescendant(root, deletedImmediate); err != nil {
		t.Fatalf("RemoveStrictDescendant deleted immediate child: %v", err)
	}

	// Retry when even rootDir itself was already deleted on an earlier uninstall run!
	deletedRoot := filepath.Join(base, "already-removed-apphome")
	deletedUnderDeletedRoot := filepath.Join(deletedRoot, "bin")
	exists, err = EnsureStrictDescendant(deletedRoot, deletedUnderDeletedRoot)
	if err != nil || exists {
		t.Fatalf("EnsureStrictDescendant under deleted rootDir = (%v, %v), want (false, nil)", exists, err)
	}
	// While root==target and outside escapes under a deleted rootDir MUST still be rejected!
	if _, err := EnsureStrictDescendant(deletedRoot, deletedRoot); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("deletedRoot == target must still fail, got %v", err)
	}
	if _, err := EnsureStrictDescendant(deletedRoot, outside); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("deletedRoot vs outside must still fail, got %v", err)
	}
}

func TestStrictDescendantJunctionAndSymlinkContainment(t *testing.T) {
	base := t.TempDir()
	victimDir := filepath.Join(base, "external-victim")
	if err := os.MkdirAll(filepath.Join(victimDir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	victimSecret := filepath.Join(victimDir, "nested", "user-codex.toml")
	if err := os.WriteFile(victimSecret, []byte("do-not-delete"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(base, "ao-home")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Leaf junction/symlink inside root pointing outside MUST be refused without traversing!
	leafLink := filepath.Join(root, "npm-global")
	createTestDirLink(t, leafLink, victimDir)

	if exists, err := EnsureStrictDescendant(root, leafLink); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("leaf link EnsureStrictDescendant = (%v, %v), want ErrContainmentViolation", exists, err)
	}
	if err := RemoveStrictDescendant(root, leafLink); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("leaf link RemoveStrictDescendant = %v, want ErrContainmentViolation", err)
	}

	// 2. Intermediate junction/symlink inside root pointing outside MUST be refused
	// for BOTH existing and non-existent targets beneath it!
	intermLink := filepath.Join(root, "agents")
	createTestDirLink(t, intermLink, victimDir)

	existingViaInterm := filepath.Join(intermLink, "nested")
	missingViaInterm := filepath.Join(intermLink, "nonexistent-agent")
	for _, candidate := range []string{existingViaInterm, missingViaInterm} {
		if exists, err := EnsureStrictDescendant(root, candidate); !errors.Is(err, ErrContainmentViolation) {
			t.Fatalf("intermediate link EnsureStrictDescendant(%q) = (%v, %v), want ErrContainmentViolation", candidate, exists, err)
		}
		if err := RemoveStrictDescendant(root, candidate); !errors.Is(err, ErrContainmentViolation) {
			t.Fatalf("intermediate link RemoveStrictDescendant(%q) = %v, want ErrContainmentViolation", candidate, err)
		}
	}

	// 3. Boomerang link (<root>/boomerang -> externalDir -> link back to <root>/real) MUST ALSO be refused!
	realSub := filepath.Join(root, "real-sub", "child")
	if err := os.MkdirAll(realSub, 0o700); err != nil {
		t.Fatal(err)
	}
	externalHop := filepath.Join(base, "external-hop")
	if err := os.MkdirAll(externalHop, 0o700); err != nil {
		t.Fatal(err)
	}
	backLink := filepath.Join(externalHop, "back")
	createTestDirLink(t, backLink, filepath.Join(root, "real-sub"))
	boomerangLink := filepath.Join(root, "boomerang")
	createTestDirLink(t, boomerangLink, externalHop)

	boomerangTarget := filepath.Join(boomerangLink, "back", "child")
	if exists, err := EnsureStrictDescendant(root, boomerangTarget); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("boomerang link EnsureStrictDescendant = (%v, %v), want ErrContainmentViolation", exists, err)
	}

	// Verify external victim file survived 100% intact.
	if b, err := os.ReadFile(victimSecret); err != nil || string(b) != "do-not-delete" {
		t.Fatalf("victimSecret missing or modified: err=%v got=%q", err, string(b))
	}

	// 4. Legitimate user-junctioned parent folder ABOVE rootDir (e.g. C:\Users\...\AppData\Local -> D:\AppData\Local)
	// MUST be 100% supported for both junction-prefixed and canonical target paths!
	realLocalAppData := filepath.Join(base, "real-d-drive-localappdata")
	realAppHome := filepath.Join(realLocalAppData, "agent-onboard")
	realNodeDir := filepath.Join(realAppHome, "node")
	if err := os.MkdirAll(realNodeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realNodeDir, "node.exe"), []byte("portable-node"), 0o700); err != nil {
		t.Fatal(err)
	}

	junctionLocalAppData := filepath.Join(base, "user-c-appdata-local")
	createTestDirLink(t, junctionLocalAppData, realLocalAppData)

	junctionAppHome := filepath.Join(junctionLocalAppData, "agent-onboard")
	junctionNodeDir := filepath.Join(junctionAppHome, "node")

	// Both junction-prefixed and canonical-prefixed child paths must validate as (true, nil).
	if exists, err := EnsureStrictDescendant(junctionAppHome, junctionNodeDir); err != nil || !exists {
		t.Fatalf("junctioned AppData child via junction path = (%v, %v), want (true, nil)", exists, err)
	}
	if exists, err := EnsureStrictDescendant(junctionAppHome, realNodeDir); err != nil || !exists {
		t.Fatalf("junctioned AppData child via canonical path = (%v, %v), want (true, nil)", exists, err)
	}
	// Passing canonical root as target when rootDir is junctioned MUST still be rejected as root==target!
	if _, err := EnsureStrictDescendant(junctionAppHome, realAppHome); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("junctionAppHome vs realAppHome (root==target) = %v, want ErrContainmentViolation", err)
	}

	// RemoveStrictDescendant through junctioned AppData removes the managed child cleanly and idempotently.
	if err := RemoveStrictDescendant(junctionAppHome, junctionNodeDir); err != nil {
		t.Fatalf("RemoveStrictDescendant via junctioned AppData: %v", err)
	}
	if _, err := os.Stat(realNodeDir); !os.IsNotExist(err) {
		t.Fatalf("expected realNodeDir deleted, stat err=%v", err)
	}
	if exists, err := EnsureStrictDescendant(junctionAppHome, junctionNodeDir); err != nil || exists {
		t.Fatalf("post-delete EnsureStrictDescendant via junctioned AppData = (%v, %v), want (false, nil)", exists, err)
	}
	// Even after appHome itself is removed under the junctioned AppData\Local, retry remains idempotent!
	if err := os.Remove(realAppHome); err != nil {
		t.Fatalf("os.Remove(realAppHome): %v", err)
	}
	if exists, err := EnsureStrictDescendant(junctionAppHome, junctionNodeDir); err != nil || exists {
		t.Fatalf("post-apphome-delete EnsureStrictDescendant via junctioned AppData = (%v, %v), want (false, nil)", exists, err)
	}
	if exists, err := EnsureStrictDescendant(junctionAppHome, realNodeDir); err != nil || exists {
		t.Fatalf("post-apphome-delete EnsureStrictDescendant canonical child = (%v, %v), want (false, nil)", exists, err)
	}

	// 5. Stacked outer OS-level symlink/junction (simulating macOS /var -> /private/var above both paths):
	privateVar := filepath.Join(base, "private-var")
	if err := os.MkdirAll(privateVar, 0o700); err != nil {
		t.Fatal(err)
	}
	varAlias := filepath.Join(base, "var-alias")
	createTestDirLink(t, varAlias, privateVar)

	realTargetBase := filepath.Join(privateVar, "real-d-local")
	if err := os.MkdirAll(filepath.Join(realTargetBase, "agent-onboard", "node"), 0o700); err != nil {
		t.Fatal(err)
	}
	createTestDirLink(t, filepath.Join(privateVar, "user-c-local"), realTargetBase)

	viaAliasJunctionRoot := filepath.Join(varAlias, "user-c-local", "agent-onboard")
	viaAliasRealChild := filepath.Join(varAlias, "real-d-local", "agent-onboard", "node")
	viaAliasRealRoot := filepath.Join(varAlias, "real-d-local", "agent-onboard")

	if exists, err := EnsureStrictDescendant(viaAliasJunctionRoot, viaAliasRealChild); err != nil || !exists {
		t.Fatalf("stacked /var->/private/var + AppData link EnsureStrictDescendant = (%v, %v), want (true, nil)", exists, err)
	}
	if _, err := EnsureStrictDescendant(viaAliasJunctionRoot, viaAliasRealRoot); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("stacked /var->/private/var root==target = %v, want ErrContainmentViolation", err)
	}
}

func TestCheckNoSymlinkAncestors(t *testing.T) {
	base := t.TempDir()
	realParent := filepath.Join(base, "real-parent")
	if err := os.MkdirAll(realParent, 0o700); err != nil {
		t.Fatal(err)
	}
	// Junction strictly ABOVE stopAt (simulating user-junctioned AppData\Local).
	junctionParent := filepath.Join(base, "junction-parent")
	createTestDirLink(t, junctionParent, realParent)

	appHome := filepath.Join(junctionParent, "agent-onboard")
	logsDir := filepath.Join(appHome, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logsDir, "run-001.jsonl")
	if err := os.WriteFile(logFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Clean hierarchy up to stopAt=appHome succeeds even though junctionParent ABOVE appHome is a link!
	if err := CheckNoSymlinkAncestors(logFile, appHome); err != nil {
		t.Fatalf("CheckNoSymlinkAncestors clean hierarchy: %v", err)
	}
	// Non-existent leaf under clean appHome also succeeds.
	if err := CheckNoSymlinkAncestors(filepath.Join(logsDir, "run-missing.jsonl"), appHome); err != nil {
		t.Fatalf("CheckNoSymlinkAncestors missing leaf: %v", err)
	}

	// 2. DU-P0-3: If appHome (stopAt itself!) is replaced with a symlink/junction, CheckNoSymlinkAncestors MUST reject!
	evilAppHome := filepath.Join(base, "evil-apphome-link")
	createTestDirLink(t, evilAppHome, realParent)
	if err := CheckNoSymlinkAncestors(filepath.Join(evilAppHome, "state.json"), evilAppHome); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("expected symlinked stopAt (appHome) rejected, got %v", err)
	}

	// 3. Intermediate directory (logs) replaced with a symlink/junction MUST reject!
	evilLogs := filepath.Join(appHome, "evil-logs")
	createTestDirLink(t, evilLogs, realParent)
	if err := CheckNoSymlinkAncestors(filepath.Join(evilLogs, "run-1.jsonl"), appHome); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("expected intermediate symlink/junction rejected, got %v", err)
	}

	// 4. Path outside stopAt MUST reject!
	outsidePath := filepath.Join(base, "other", "file.txt")
	if err := CheckNoSymlinkAncestors(outsidePath, appHome); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("expected path outside stopAt rejected, got %v", err)
	}
}
