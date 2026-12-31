package fsutil

import (
	"context"
	"errors"
	"os"
	"os/exec"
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

	// Refuses non-regular target (directory) and leaves no temp sibling files behind.
	dirTarget := filepath.Join(dir, "existing-dir")
	if err := os.MkdirAll(dirTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWriteFile(dirTarget, []byte("bad"), 0o600); err == nil {
		t.Fatal("expected AtomicWriteFile to reject directory target")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if len(ent.Name()) > 0 && ent.Name()[0] == '.' {
			t.Fatalf("unexpected leftover temp file %q after failed AtomicWriteFile", ent.Name())
		}
	}
}

func TestSwapFileWithOldSuccessAndRollback(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "app.bin")
	src := filepath.Join(dir, "app.new")
	if err := os.WriteFile(dst, []byte("old-binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new-binary"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulated replacement failure must roll back dst from dst.old cleanly.
	_, err := SwapFileWithOld(
		src,
		dst,
		os.Rename,
		func(string, string) error { return errors.New("disk full") },
		os.Remove,
	)
	if err == nil {
		t.Fatal("expected SwapFileWithOld to fail when replaceFn fails")
	}
	gotDst, readErr := os.ReadFile(dst)
	if readErr != nil || string(gotDst) != "old-binary" {
		t.Fatalf("expected dst rolled back to old-binary, got %q (err=%v)", string(gotDst), readErr)
	}

	// Successful swap moves old binary to dst.old and installs new binary at dst.
	backupPath, err := SwapFileWithOld(src, dst, os.Rename, ReplaceFile, os.Remove)
	if err != nil {
		t.Fatalf("SwapFileWithOld success path failed: %v", err)
	}
	if backupPath != dst+".old" {
		t.Fatalf("backupPath = %q, want %q", backupPath, dst+".old")
	}
	gotDst, readErr = os.ReadFile(dst)
	if readErr != nil || string(gotDst) != "new-binary" {
		t.Fatalf("expected dst=new-binary, got %q (err=%v)", string(gotDst), readErr)
	}
	gotBak, bakErr := os.ReadFile(backupPath)
	if bakErr != nil || string(gotBak) != "old-binary" {
		t.Fatalf("expected backup=old-binary, got %q (err=%v)", string(gotBak), bakErr)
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
	var fileTotal, dirTotal time.Duration
	for _, d := range fileOpRetryDelays {
		fileTotal += d
	}
	for _, d := range dirOpRetryDelays {
		dirTotal += d
	}
	if fileTotal != 5050*time.Millisecond {
		t.Fatalf("fileOpRetryDelays total = %v, want 5.05s", fileTotal)
	}
	if dirTotal < 13*time.Second || dirTotal > 16*time.Second {
		t.Fatalf("dirOpRetryDelays total = %v, want within 13s..16s", dirTotal)
	}

	origCheck := isTransientFileLockFn
	origDelays := fileOpRetryDelays
	origDirDelays := dirOpRetryDelays
	t.Cleanup(func() {
		isTransientFileLockFn = origCheck
		fileOpRetryDelays = origDelays
		dirOpRetryDelays = origDirDelays
	})
	fileOpRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	dirOpRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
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

	dirAttempts := 0
	if err := retryFileOpWithDelays(nil, dirOpRetryDelays, func() error {
		dirAttempts++
		if dirAttempts < 4 {
			return tempErr
		}
		return nil
	}); err != nil || dirAttempts != 4 {
		t.Fatalf("dir retry expected 4 attempts nil err, got attempts=%d err=%v", dirAttempts, err)
	}

	srcDir := filepath.Join(t.TempDir(), "stage")
	dstDir := filepath.Join(filepath.Dir(srcDir), "final")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RenameDirWithRetry(srcDir, dstDir); err != nil {
		t.Fatalf("RenameDirWithRetry failed: %v", err)
	}
	if _, err := os.Stat(dstDir); err != nil {
		t.Fatalf("expected renamed dir at %s: %v", dstDir, err)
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

func TestResolveWorkspaceDirRedirectedCustomNoDesktopAndReset(t *testing.T) {
	root := t.TempDir()
	oneDriveDesktop := filepath.Join(root, "OneDrive", "Desktop")
	if err := os.MkdirAll(oneDriveDesktop, 0o755); err != nil {
		t.Fatal(err)
	}
	homeNoDesktop := filepath.Join(root, "home-no-desktop")
	if err := os.MkdirAll(homeNoDesktop, 0o755); err != nil {
		t.Fatal(err)
	}
	homeWithDesktop := filepath.Join(root, "home-with-desktop")
	if err := os.MkdirAll(filepath.Join(homeWithDesktop, "Desktop"), 0o755); err != nil {
		t.Fatal(err)
	}
	customDir := filepath.Join(root, "projects", "my-repo")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}

	desktopOK := func() (string, error) { return oneDriveDesktop, nil }
	desktopErr := func() (string, error) { return "", errors.New("no desktop") }
	homeNoDeskFn := func() (string, error) { return homeNoDesktop, nil }
	homeWithDeskFn := func() (string, error) { return homeWithDesktop, nil }

	// 1. Redirected desktop (e.g. OneDrive Desktop).
	got, custom, err := ResolveEffectiveWorkspaceDir("", desktopOK, homeNoDeskFn)
	want := filepath.Join(oneDriveDesktop, DefaultWorkspaceFolderName)
	if err != nil || custom || got != want {
		t.Fatalf("redirected desktop = (%q, %v, %v), want (%q, false, nil)", got, custom, err, want)
	}

	// 2. Existing custom directory overrides default.
	got, custom, err = ResolveEffectiveWorkspaceDir(customDir, desktopOK, homeNoDeskFn)
	if err != nil || !custom || got != customDir {
		t.Fatalf("custom dir = (%q, %v, %v), want (%q, true, nil)", got, custom, err, customDir)
	}

	// 3. Deleted custom directory falls back to default.
	if err := os.RemoveAll(customDir); err != nil {
		t.Fatal(err)
	}
	got, custom, err = ResolveEffectiveWorkspaceDir(customDir, desktopOK, homeNoDeskFn)
	if err != nil || custom || got != want {
		t.Fatalf("deleted custom fallback = (%q, %v, %v), want (%q, false, nil)", got, custom, err, want)
	}

	// 4. No Desktop directory on disk -> falls back to Home/AI-Workspace.
	got, custom, err = ResolveEffectiveWorkspaceDir("", desktopErr, homeNoDeskFn)
	wantHome := filepath.Join(homeNoDesktop, DefaultWorkspaceFolderName)
	if err != nil || custom || got != wantHome {
		t.Fatalf("no desktop fallback = (%q, %v, %v), want (%q, false, nil)", got, custom, err, wantHome)
	}

	// 5. Home with existing Desktop directory -> uses Home/Desktop/AI-Workspace.
	got, custom, err = ResolveEffectiveWorkspaceDir("", nil, homeWithDeskFn)
	wantHomeDesk := filepath.Join(homeWithDesktop, "Desktop", DefaultWorkspaceFolderName)
	if err != nil || custom || got != wantHomeDesk {
		t.Fatalf("home with desktop = (%q, %v, %v), want (%q, false, nil)", got, custom, err, wantHomeDesk)
	}
}

func TestResolveXDGDesktopDirQuotesHomeExpansionAndUserDirsFile(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cfgDir := filepath.Join(root, "xdg-config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "user-dirs.dirs"), []byte("# comment\nXDG_DOWNLOAD_DIR=\"$HOME/Downloads\"\nXDG_DESKTOP_DIR=\"$HOME/桌面\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Quoted $HOME in XDG_DESKTOP_DIR env var.
	if got, want := resolveXDGDesktopDir(home, `"$HOME/桌面"`, cfgDir), filepath.Join(home, "桌面"); got != want {
		t.Fatalf("quoted $HOME = %q, want %q", got, want)
	}
	// 2. ${HOME} and ~ expansion.
	if got, want := resolveXDGDesktopDir(home, `${HOME}/MyDesktop`, cfgDir), filepath.Join(home, "MyDesktop"); got != want {
		t.Fatalf("${HOME} = %q, want %q", got, want)
	}
	if got, want := resolveXDGDesktopDir(home, `'~/Desk'`, cfgDir), filepath.Join(home, "Desk"); got != want {
		t.Fatalf("tilde = %q, want %q", got, want)
	}
	// 3. Unquoted absolute path.
	absDesk := filepath.Join(root, "custom-desktop")
	if got := resolveXDGDesktopDir(home, absDesk, cfgDir); got != absDesk {
		t.Fatalf("absolute path = %q, want %q", got, absDesk)
	}
	// 4. Falls back to XDG_CONFIG_HOME/user-dirs.dirs when env var is empty.
	if got, want := resolveXDGDesktopDir(home, "", cfgDir), filepath.Join(home, "桌面"); got != want {
		t.Fatalf("user-dirs.dirs = %q, want %q", got, want)
	}
	// 5. Falls back to home/Desktop when neither env nor user-dirs.dirs defines XDG_DESKTOP_DIR.
	emptyCfg := filepath.Join(root, "empty-cfg")
	if got, want := resolveXDGDesktopDir(home, "", emptyCfg), filepath.Join(home, "Desktop"); got != want {
		t.Fatalf("default home/Desktop = %q, want %q", got, want)
	}
}

func TestHasParentSegment(t *testing.T) {
	for _, yes := range []string{"..", "../shared/settings.json", `..\shared\settings.json`, "a/../b", "a/.."} {
		if !hasParentSegment(yes) {
			t.Fatalf("hasParentSegment(%q) = false, want true", yes)
		}
	}
	for _, no := range []string{"", "settings.json", "foo..bar.json", "a/b..c/d.json", ".../file.json"} {
		if hasParentSegment(no) {
			t.Fatalf("hasParentSegment(%q) = true, want false", no)
		}
	}
}

func TestAtomicWriteFileRelativeSymlinkUnderSymlinkedParentDir(t *testing.T) {
	base := t.TempDir()
	realSub := filepath.Join(base, "real", "sub")
	realShared := filepath.Join(base, "real", "shared")
	if err := os.MkdirAll(realSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realShared, 0o755); err != nil {
		t.Fatal(err)
	}
	realTarget := filepath.Join(realShared, "settings.json")
	if err := os.WriteFile(realTarget, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Directory symlink: base/alias -> base/real/sub
	aliasDir := filepath.Join(base, "alias")
	if err := os.Symlink(realSub, aliasDir); err != nil {
		t.Skipf("symlink creation unavailable in this environment: %v", err)
	}
	// File symlink inside realSub: settings.json -> ../shared/settings.json
	linkInSub := filepath.Join(realSub, "settings.json")
	if err := os.Symlink(filepath.Join("..", "shared", "settings.json"), linkInSub); err != nil {
		t.Skipf("file symlink creation unavailable in this environment: %v", err)
	}

	// Writing via base/alias/settings.json must resolve ".." against realSub (=> base/real/shared/settings.json),
	// NOT literally against base/alias (which would wrongly write to base/shared/settings.json).
	viaAlias := filepath.Join(aliasDir, "settings.json")
	if err := AtomicWriteFile(viaAlias, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFile via symlinked parent failed: %v", err)
	}
	got, err := os.ReadFile(realTarget)
	if err != nil || string(got) != `{"v":2}` {
		t.Fatalf("real target = (%q, %v), want {\"v\":2}", string(got), err)
	}
	wrongTarget := filepath.Join(base, "shared", "settings.json")
	if _, err := os.Stat(wrongTarget); !os.IsNotExist(err) {
		t.Fatalf("unexpected write to literal parent path %s (err=%v)", wrongTarget, err)
	}
}

func TestContainmentRejectsIntermediateDirSymlinkAndJunctionEscape(t *testing.T) {
	checkEscapedLink := func(t *testing.T, root, outside, linkDir string) {
		t.Helper()
		victim := filepath.Join(outside, "sub", "victim.txt")
		keep := filepath.Join(outside, "keep.txt")
		if err := os.MkdirAll(filepath.Dir(victim), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(victim, []byte("keep-victim"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keep, []byte("keep-root"), 0o600); err != nil {
			t.Fatal(err)
		}

		for _, escaped := range []string{
			filepath.Join(linkDir, "sub", "victim.txt"),
			filepath.Join(linkDir, "missing-child"),
		} {
			if _, err := EnsureStrictDescendant(root, escaped); !errors.Is(err, ErrContainmentViolation) {
				t.Fatalf("EnsureStrictDescendant(%q) = %v, want ErrContainmentViolation", escaped, err)
			}
			if IsSameOrDescendant(root, escaped) {
				t.Fatalf("IsSameOrDescendant(%q) = true, want false", escaped)
			}
		}

		escapedSub := filepath.Join(linkDir, "sub")
		if err := RemoveStrictDescendant(root, escapedSub); !errors.Is(err, ErrContainmentViolation) {
			t.Fatalf("RemoveStrictDescendant(%q) = %v, want ErrContainmentViolation", escapedSub, err)
		}
		if _, err := os.Stat(victim); err != nil {
			t.Fatalf("external victim must remain untouched, stat err=%v", err)
		}

		// Removing the link itself inside a real parent dir inside root must succeed without touching outside.
		if err := RemoveStrictDescendant(root, linkDir); err != nil {
			t.Fatalf("RemoveStrictDescendant(leaf link %q) failed: %v", linkDir, err)
		}
		if _, err := os.Lstat(linkDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected leaf link removed, lstat err=%v", err)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("external keep.txt must remain untouched after removing leaf link, stat err=%v", err)
		}
		if _, err := os.Stat(victim); err != nil {
			t.Fatalf("external victim must remain untouched after removing leaf link, stat err=%v", err)
		}
	}

	t.Run("symlink", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "ao")
		outside := filepath.Join(base, "outside")
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		linkDir := filepath.Join(root, "runtimes")
		if err := os.Symlink(outside, linkDir); err != nil {
			t.Skipf("symlink creation unavailable in this environment: %v", err)
		}
		checkEscapedLink(t, root, outside, linkDir)

		// Removing a leaf symlink pointing inside root must unlink only the symlink, not its target.
		realFile := filepath.Join(root, "real", "data.txt")
		if err := os.MkdirAll(filepath.Dir(realFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(realFile, []byte("stay"), 0o600); err != nil {
			t.Fatal(err)
		}
		binDir := filepath.Join(root, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		inRootLink := filepath.Join(binDir, "link")
		if err := os.Symlink(realFile, inRootLink); err != nil {
			t.Skipf("file symlink creation unavailable in this environment: %v", err)
		}
		if err := RemoveStrictDescendant(root, inRootLink); err != nil {
			t.Fatalf("RemoveStrictDescendant(in-root symlink) failed: %v", err)
		}
		if _, err := os.Lstat(inRootLink); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected in-root symlink removed, lstat err=%v", err)
		}
		if _, err := os.Stat(realFile); err != nil {
			t.Fatalf("in-root target must remain untouched, stat err=%v", err)
		}
	})

	if runtime.GOOS == "windows" {
		t.Run("windows_junction", func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "ao")
			outside := filepath.Join(base, "outside")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(outside, 0o755); err != nil {
				t.Fatal(err)
			}
			juncDir := filepath.Join(root, "runtimes")
			out, err := exec.Command("cmd", "/c", "mklink", "/J", juncDir, outside).CombinedOutput()
			if err != nil {
				t.Skipf("junction creation unavailable: %v (%s)", err, string(out))
			}
			checkEscapedLink(t, root, outside, juncDir)
		})
	}
}

func TestContainmentRejectsDanglingSymlinksAndLoops(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "ao")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	// Non-existent normal nested path stays valid.
	missingNormal := filepath.Join(root, "missing-a", "missing-b")
	if exists, err := EnsureStrictDescendant(root, missingNormal); err != nil || exists {
		t.Fatalf("EnsureStrictDescendant(missing normal) = (%v, %v), want (false, nil)", exists, err)
	}
	if !IsSameOrDescendant(root, missingNormal) {
		t.Fatalf("IsSameOrDescendant(missing normal) = false, want true")
	}

	// AtomicWriteFileNoFollow handles regular create/overwrite and rejects directories.
	reg := filepath.Join(root, "no-follow.json")
	if err := AtomicWriteFileNoFollow(reg, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFileNoFollow first write: %v", err)
	}
	if err := AtomicWriteFileNoFollow(reg, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatalf("AtomicWriteFileNoFollow overwrite: %v", err)
	}
	if got, err := os.ReadFile(reg); err != nil || string(got) != `{"v":2}` {
		t.Fatalf("AtomicWriteFileNoFollow got (%q, %v), want {\"v\":2}", string(got), err)
	}
	dirTarget := filepath.Join(root, "dir-target")
	if err := os.MkdirAll(dirTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWriteFileNoFollow(dirTarget, []byte("bad"), 0o600); err == nil {
		t.Fatal("expected AtomicWriteFileNoFollow to reject directory target")
	}

	// Dangling leaf symlink pointing outside root.
	danglingTarget := filepath.Join(outside, "missing.json")
	danglingLeaf := filepath.Join(root, "dangling.json")
	if err := os.Symlink(danglingTarget, danglingLeaf); err != nil {
		t.Skipf("symlink creation unavailable in this environment: %v", err)
	}
	if _, err := EnsureStrictDescendant(root, danglingLeaf); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("EnsureStrictDescendant(dangling leaf) = %v, want ErrContainmentViolation", err)
	}
	if IsSameOrDescendant(root, danglingLeaf) {
		t.Fatal("IsSameOrDescendant(dangling leaf) = true, want false")
	}
	if err := AtomicWriteFileNoFollow(danglingLeaf, []byte("bad"), 0o600); err == nil {
		t.Fatal("expected AtomicWriteFileNoFollow to reject dangling leaf symlink")
	}
	if _, err := os.Stat(danglingTarget); !os.IsNotExist(err) {
		t.Fatalf("dangling leaf target must not be created, stat err=%v", err)
	}
	// RemoveStrictDescendant must still unlink a dangling leaf symlink inside a valid parent.
	if err := RemoveStrictDescendant(root, danglingLeaf); err != nil {
		t.Fatalf("RemoveStrictDescendant(dangling leaf) failed: %v", err)
	}
	if _, err := os.Lstat(danglingLeaf); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected dangling leaf removed, lstat err=%v", err)
	}

	// Dangling intermediate symlink pointing outside root.
	danglingDir := filepath.Join(root, "dangling-sub")
	if err := os.Symlink(filepath.Join(outside, "missing-dir"), danglingDir); err != nil {
		t.Fatal(err)
	}
	danglingChild := filepath.Join(danglingDir, "child")
	if _, err := EnsureStrictDescendant(root, danglingChild); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("EnsureStrictDescendant(dangling intermediate) = %v, want ErrContainmentViolation", err)
	}
	if IsSameOrDescendant(root, danglingChild) {
		t.Fatal("IsSameOrDescendant(dangling intermediate) = true, want false")
	}
	if err := RemoveStrictDescendant(root, danglingChild); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("RemoveStrictDescendant(dangling intermediate) = %v, want ErrContainmentViolation", err)
	}

	// Symlink loop.
	loopA := filepath.Join(root, "loop-a")
	loopB := filepath.Join(root, "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureStrictDescendant(root, loopA); !errors.Is(err, ErrContainmentViolation) {
		t.Fatalf("EnsureStrictDescendant(symlink loop) = %v, want ErrContainmentViolation", err)
	}
	if IsSameOrDescendant(root, loopA) {
		t.Fatal("IsSameOrDescendant(symlink loop) = true, want false")
	}
}

func TestRemoveAllWithRetryClearsNestedReadOnly(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tree")
	nestedDir := filepath.Join(root, ".git", "objects", "pack")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	roFile := filepath.Join(nestedDir, "pack-readonly.idx")
	if err := os.WriteFile(roFile, []byte("immutable"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roFile, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAllWithRetry(root); err != nil {
		t.Fatalf("RemoveAllWithRetry failed on nested read-only file: %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected root removed, stat err=%v", err)
	}

	if runtime.GOOS == "windows" {
		// Directory junction lexically before a read-only sibling must not abort
		// sibling traversal and must not clear read-only bits outside root.
		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		outsideRO := filepath.Join(outside, "keep-ro.txt")
		if err := os.WriteFile(outsideRO, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(outsideRO, 0o444); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(outsideRO, 0o644) }()

		jRoot := filepath.Join(t.TempDir(), "jtree")
		if err := os.MkdirAll(jRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		junc := filepath.Join(jRoot, "a-junction")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", junc, outside).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
		}
		siblingRO := filepath.Join(jRoot, "z-sibling-ro.txt")
		if err := os.WriteFile(siblingRO, []byte("remove-me"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(siblingRO, 0o444); err != nil {
			t.Fatal(err)
		}
		if err := RemoveAllWithRetry(jRoot); err != nil {
			t.Fatalf("RemoveAllWithRetry with junction + sibling read-only failed: %v", err)
		}
		if _, err := os.Stat(jRoot); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected jRoot removed, stat err=%v", err)
		}
		info, err := os.Stat(outsideRO)
		if err != nil {
			t.Fatalf("outside junction target should still exist: %v", err)
		}
		if info.Mode().Perm()&0o200 != 0 {
			t.Fatalf("junction target read-only bit must not be cleared, mode=%v", info.Mode())
		}
	}
}

func TestRemoveAllWithRetryContextRespectsTimeout(t *testing.T) {
	if err := RemoveAllWithRetryContext(context.Background(), ""); err != nil {
		t.Fatalf("RemoveAllWithRetryContext empty path = %v, want nil", err)
	}
	dir := filepath.Join(t.TempDir(), "removable")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAllWithRetryContext(context.Background(), dir); err != nil {
		t.Fatalf("RemoveAllWithRetryContext normal dir = %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected dir removed, stat err=%v", err)
	}

	if runtime.GOOS == "windows" {
		lockedDir := filepath.Join(t.TempDir(), "locked")
		if err := os.MkdirAll(lockedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		lockFile, err := os.Create(filepath.Join(lockedDir, "lockfile"))
		if err != nil {
			t.Fatal(err)
		}
		defer lockFile.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		start := time.Now()
		err = RemoveAllWithRetryContext(ctx, lockedDir)
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("RemoveAllWithRetryContext(lockedDir) = %v, want context.DeadlineExceeded", err)
		}
		if elapsed >= 2*time.Second {
			t.Fatalf("RemoveAllWithRetryContext took %v, expected prompt abort near 120ms", elapsed)
		}
	}
}

func TestIsUNCOrDevicePath(t *testing.T) {
	for _, p := range []string{`\\server\share`, `//server/share`, `\??\C:\Windows`, `/??/C:/Windows`, `\??/C:/Windows`, `/??\C:\Windows`, `  \\host\c$ `} {
		if !IsUNCOrDevicePath(p) {
			t.Fatalf("IsUNCOrDevicePath(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"", "   ", `C:\Users\demo`, `/Users/demo`, `relative/path`, `\` + "?"} {
		if IsUNCOrDevicePath(p) {
			t.Fatalf("IsUNCOrDevicePath(%q) = true, want false", p)
		}
	}
}
