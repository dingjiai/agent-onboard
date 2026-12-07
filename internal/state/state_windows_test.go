//go:build windows

package state

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsTransientFileLockClassification(t *testing.T) {
	transient := []error{
		windows.ERROR_ACCESS_DENIED,
		windows.ERROR_SHARING_VIOLATION,
		windows.ERROR_LOCK_VIOLATION,
		&os.PathError{Op: "remove", Path: `C:\tmp\foo`, Err: windows.ERROR_SHARING_VIOLATION},
		&os.LinkError{Op: "rename", Old: "a", New: "b", Err: windows.ERROR_ACCESS_DENIED},
		fmt.Errorf("wrapped: %w", windows.ERROR_LOCK_VIOLATION),
	}
	for _, err := range transient {
		if !isTransientFileLockErr(err) {
			t.Fatalf("expected transient classification for %v", err)
		}
	}

	nonTransient := []error{
		nil,
		windows.ERROR_FILE_NOT_FOUND,
		os.ErrNotExist,
	}
	for _, err := range nonTransient {
		if isTransientFileLockErr(err) {
			t.Fatalf("expected non-transient classification for %v", err)
		}
	}
}

func TestWindowsInstanceLockLeavesZeroFilesAndIsCaseInsensitive(t *testing.T) {
	home := t.TempDir()
	name1 := windowsMutexName(home)
	name2 := windowsMutexName(strings.ToUpper(home) + string(os.PathSeparator))
	if name1 != name2 {
		t.Fatalf("mutex names should be case/slash-normalized: %q vs %q", name1, name2)
	}
	if !strings.HasPrefix(name1, `Local\agent-onboard-`) {
		t.Fatalf("unexpected mutex name: %q", name1)
	}

	release, err := AcquireInstanceLock(home)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer release()

	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("Windows mutex lock must leave zero files on disk, found: %v", entries)
	}

	// Verify case-variant path still hits the same mutex.
	if rel2, err := AcquireInstanceLock(filepath.Clean(strings.ToUpper(home))); err != ErrAlreadyRunning {
		if rel2 != nil {
			rel2()
		}
		t.Fatalf("expected ErrAlreadyRunning for case-variant path, got %v", err)
	}
}
