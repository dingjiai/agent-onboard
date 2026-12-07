package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadSaveAndHelpers(t *testing.T) {
	dir := t.TempDir()
	s, err := Load(dir, "0.1.0")
	if err != nil {
		t.Fatalf("Load empty: %v", err)
	}
	if s.ToolVersion != "0.1.0" {
		t.Fatalf("ToolVersion = %q", s.ToolVersion)
	}

	s.MarkStep("doctor")
	s.MarkStep("doctor")
	s.ManagedNodeDir = filepath.Join(dir, "node")
	s.ManagedBinDir = filepath.Join(dir, "bin")
	s.AddPathEntry(filepath.Join(dir, "node"))
	s.AddPathEntry(filepath.Join(dir, "node"))
	s.ConfigBackups["codex"] = filepath.Join(dir, "backup")

	if err := Save(dir, s); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := Load(dir, "0.1.0")
	if err != nil {
		t.Fatalf("Load saved: %v", err)
	}
	if !loaded.HasStep("doctor") || len(loaded.CompletedSteps) != 1 {
		t.Fatalf("CompletedSteps = %v", loaded.CompletedSteps)
	}
	if loaded.ManagedBinDir != filepath.Join(dir, "bin") {
		t.Fatalf("ManagedBinDir = %q, want %q", loaded.ManagedBinDir, filepath.Join(dir, "bin"))
	}
	if len(loaded.AddedPathEntries) != 1 {
		t.Fatalf("AddedPathEntries = %v", loaded.AddedPathEntries)
	}
	if loaded.ConfigBackups["codex"] == "" {
		t.Fatalf("ConfigBackups missing codex")
	}

	// Backward-compatibility: legacy state.json without managed_bin_dir loads cleanly.
	legacyDir := t.TempDir()
	legacyJSON := `{"schema_version":1,"tool_version":"0.1.0","managed_node_dir":"C:\\node"}` + "\n"
	if err := os.WriteFile(filepath.Join(legacyDir, stateFileName), []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy, err := Load(legacyDir, "0.2.0")
	if err != nil {
		t.Fatalf("Load legacy state: %v", err)
	}
	if legacy.ManagedBinDir != "" || legacy.ManagedNodeDir != `C:\node` {
		t.Fatalf("unexpected legacy load: %+v", legacy)
	}
}

func TestAtomicWriteFileReplacesExisting(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sample.txt")

	if err := AtomicWriteFile(target, []byte("v1"), 0o600); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := AtomicWriteFile(target, []byte("v2"), 0o600); err != nil {
		t.Fatalf("second write: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "v2" {
		t.Fatalf("got %q, want v2", string(got))
	}
}

func TestAcquireInstanceLockLifecycle(t *testing.T) {
	homeA := t.TempDir()
	homeB := t.TempDir()

	releaseA, err := AcquireInstanceLock(homeA)
	if err != nil {
		t.Fatalf("first AcquireInstanceLock(homeA): %v", err)
	}
	defer releaseA()

	// Second acquisition on the same appHome must fail with ErrAlreadyRunning.
	if rel2, err := AcquireInstanceLock(homeA); !errors.Is(err, ErrAlreadyRunning) {
		if rel2 != nil {
			rel2()
		}
		t.Fatalf("second AcquireInstanceLock(homeA) = %v, want ErrAlreadyRunning", err)
	}

	// Independent appHome must not collide.
	releaseB, err := AcquireInstanceLock(homeB)
	if err != nil {
		t.Fatalf("AcquireInstanceLock(homeB): %v", err)
	}
	releaseB()

	// Release is idempotent and allows immediate re-acquisition.
	releaseA()
	releaseA()

	releaseA2, err := AcquireInstanceLock(homeA)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	releaseA2()
}

func TestRetryFileOpBackoffAndHelpers(t *testing.T) {
	origDelays := fileOpRetryDelays
	origClassifier := isTransientFileLockFn
	defer func() {
		fileOpRetryDelays = origDelays
		isTransientFileLockFn = origClassifier
	}()

	errTransient := errors.New("simulated sharing violation")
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

	// 1. Succeeds on the 3rd attempt after 2 transient errors.
	attempts := 0
	start := time.Now()
	err := RetryFileOp(func() error {
		attempts++
		if attempts < 3 {
			return errTransient
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected eventual success, got: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if elapsed := time.Since(start); elapsed < 2*time.Millisecond {
		t.Fatalf("expected backoff delay >= 2ms, got %v", elapsed)
	}

	// 2. Non-transient error stops immediately without retrying.
	attempts = 0
	err = RetryFileOp(func() error {
		attempts++
		return errFatal
	})
	if !errors.Is(err, errFatal) || attempts != 1 {
		t.Fatalf("non-transient: attempts=%d err=%v, want 1 & errFatal", attempts, err)
	}

	// 3. Exhausts all 6 attempts (1 initial + 5 backoff retries) and returns last transient error.
	attempts = 0
	err = RetryFileOp(func() error {
		attempts++
		return errTransient
	})
	if !errors.Is(err, errTransient) || attempts != 6 {
		t.Fatalf("exhausted retries: attempts=%d err=%v, want 6 & errTransient", attempts, err)
	}

	// 4. RenameWithRetry & RemoveAllWithRetry work on real temp paths.
	dir := t.TempDir()
	src := filepath.Join(dir, "a.txt")
	dst := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(src, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RenameWithRetry(src, dst); err != nil {
		t.Fatalf("RenameWithRetry: %v", err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAllWithRetry(sub); err != nil {
		t.Fatalf("RemoveAllWithRetry: %v", err)
	}
	if _, err := os.Stat(sub); !os.IsNotExist(err) {
		t.Fatalf("expected sub dir to be removed")
	}
}
