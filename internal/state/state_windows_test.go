//go:build windows

package state

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsTransientFileLockClassification(t *testing.T) {
	transient := []error{
		windows.ERROR_ACCESS_DENIED,
		windows.ERROR_SHARING_VIOLATION,
		windows.ERROR_LOCK_VIOLATION,
		windows.ERROR_DIR_NOT_EMPTY,
		windows.ERROR_DELETE_PENDING,
		windows.ERROR_USER_MAPPED_FILE,
		&os.PathError{Op: "remove", Path: `C:\tmp\foo`, Err: windows.ERROR_SHARING_VIOLATION},
		&os.PathError{Op: "remove", Path: `C:\tmp\dir`, Err: windows.ERROR_DIR_NOT_EMPTY},
		&os.LinkError{Op: "rename", Old: "a", New: "b", Err: windows.ERROR_ACCESS_DENIED},
		fmt.Errorf("wrapped: %w", windows.ERROR_LOCK_VIOLATION),
		fmt.Errorf("wrapped: %w", windows.ERROR_DELETE_PENDING),
		fmt.Errorf("wrapped: %w", windows.ERROR_USER_MAPPED_FILE),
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

func TestToExtendedWinPath(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "drive_clean", in: `C:\foo\bar.txt`, want: `\\?\C:\foo\bar.txt`},
		{name: "dot_and_dotdot_and_slashes", in: `C:/foo/bar/../baz/./qux.json`, want: `\\?\C:\foo\baz\qux.json`},
		{name: "unc_with_dotdot", in: `\\server\share\a\..\b`, want: `\\?\UNC\server\share\b`},
		{name: "unc_forward_slashes", in: `//server/share/a/../b`, want: `\\?\UNC\server\share\b`},
		{name: "already_extended", in: `\\?\C:\foo\bar`, want: `\\?\C:\foo\bar`},
		{name: "device_namespace", in: `\\.\pipe\my-pipe`, want: `\\.\pipe\my-pipe`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := toExtendedWinPath(tc.in); got != tc.want {
				t.Fatalf("toExtendedWinPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	shortPath := `C:\short\file.txt`
	if got := fixLongWinPath(shortPath); got != shortPath {
		t.Fatalf("fixLongWinPath(%q) = %q, want unchanged", shortPath, got)
	}
	longPath := `C:\` + strings.Repeat("a", 250) + `\file.txt`
	wantLong := `\\?\` + longPath
	if got := fixLongWinPath(longPath); got != wantLong {
		t.Fatalf("fixLongWinPath(len=%d) = %q, want %q", len(longPath), got, wantLong)
	}
}

func TestReplaceFileOverwritesReadOnlyTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "readonly-target.json")
	source := filepath.Join(dir, "source.tmp")

	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	targetPtr, err := syscall.UTF16PtrFromString(fixLongWinPath(target))
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetFileAttributes(targetPtr, windows.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatalf("SetFileAttributes(READONLY): %v", err)
	}
	t.Cleanup(func() {
		clearReadOnlyAttr(targetPtr)
	})

	attrs, err := windows.GetFileAttributes(targetPtr)
	if err != nil || (attrs&windows.FILE_ATTRIBUTE_READONLY) == 0 {
		t.Fatalf("expected FILE_ATTRIBUTE_READONLY set, attrs=0x%x err=%v", attrs, err)
	}

	if err := os.WriteFile(source, []byte("new-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceFile(source, target); err != nil {
		t.Fatalf("ReplaceFile on read-only target failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-content" {
		t.Fatalf("target content = %q, want %q", string(got), "new-content")
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("expected source removed after ReplaceFile, stat err=%v", err)
	}
}

func TestReplaceFileAndACLLongPath(t *testing.T) {
	base := t.TempDir()
	// Build a deeply nested directory so target paths exceed Win32 MAX_PATH (260).
	seg := strings.Repeat("d", 48)
	longDir := base
	for len(longDir) < 270 {
		longDir = filepath.Join(longDir, seg)
	}
	if err := os.MkdirAll(longDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(longDir len=%d): %v", len(longDir), err)
	}

	// 1. ReplaceFile on >260-char path (initial + read-only overwrite).
	longTarget := filepath.Join(longDir, "state.json")
	longSource1 := filepath.Join(longDir, "state.tmp1")
	longSource2 := filepath.Join(longDir, "state.tmp2")
	if len(longTarget) <= 260 {
		t.Fatalf("test setup bug: len(longTarget)=%d, want >260", len(longTarget))
	}

	if err := os.WriteFile(longSource1, []byte("v1-long"), 0o600); err != nil {
		t.Fatalf("WriteFile(longSource1): %v", err)
	}
	if err := ReplaceFile(longSource1, longTarget); err != nil {
		t.Fatalf("ReplaceFile initial long path (len=%d): %v", len(longTarget), err)
	}

	targetPtr, err := syscall.UTF16PtrFromString(fixLongWinPath(longTarget))
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetFileAttributes(targetPtr, windows.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatalf("SetFileAttributes(READONLY) on long path: %v", err)
	}
	t.Cleanup(func() {
		clearReadOnlyAttr(targetPtr)
	})

	if err := os.WriteFile(longSource2, []byte("v2-long-ro"), 0o600); err != nil {
		t.Fatalf("WriteFile(longSource2): %v", err)
	}
	if err := ReplaceFile(longSource2, longTarget); err != nil {
		t.Fatalf("ReplaceFile overwrite RO long path (len=%d): %v", len(longTarget), err)
	}
	got, err := os.ReadFile(longTarget)
	if err != nil {
		t.Fatalf("ReadFile(longTarget): %v", err)
	}
	if string(got) != "v2-long-ro" {
		t.Fatalf("longTarget content = %q, want %q", string(got), "v2-long-ro")
	}

	// 2. AtomicWritePrivateFileWithReport + NTFS DACL hardening on >260-char path.
	longAuth := filepath.Join(longDir, "auth.json")
	secret := []byte("{\"OPENAI_API_KEY\":\"sk-long-path-secret\"}\n")
	hardened, warnReason, err := AtomicWritePrivateFileWithReport(longAuth, secret, 0o600)
	if err != nil {
		t.Fatalf("AtomicWritePrivateFileWithReport(longAuth len=%d): %v", len(longAuth), err)
	}
	if !hardened || warnReason != "" {
		t.Fatalf("expected NTFS hardening on long path, got hardened=%v warn=%q", hardened, warnReason)
	}
	gotAuth, err := os.ReadFile(longAuth)
	if err != nil {
		t.Fatalf("ReadFile(longAuth): %v", err)
	}
	if !bytes.Equal(gotAuth, secret) {
		t.Fatalf("longAuth content mismatch: got %q, want %q", gotAuth, secret)
	}
	assertPrivateFileACL(t, fixLongWinPath(longAuth))
}
