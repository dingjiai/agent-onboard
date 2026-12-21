package install

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/state"
)

func TestCleanupStaleOldBinariesStandalonePreservesUserFilesAndDirs(t *testing.T) {
	appHome := t.TempDir()
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	activeManaged := filepath.Join(binDir, "agent-onboard.exe")
	keepManaged := filepath.Join(binDir, "custom-note.txt")
	for _, p := range []string{activeManaged, keepManaged} {
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	managedStaleFiles := []string{
		"agent-onboard.exe.old",
		".agent-onboard-deadbeef",
	}
	for _, name := range managedStaleFiles {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	managedStaleDirs := []string{
		".agent-onboard-stage-dir",
		".agent-onboard.exe.stage-123",
	}
	for _, name := range managedStaleDirs {
		d := filepath.Join(binDir, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "partial.bin"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Simulate a standalone launch directory such as Downloads or $HOME containing directories and atomic temp files.
	standaloneDir := t.TempDir()
	standaloneExe := filepath.Join(standaloneDir, "agent-onboard.exe")
	keepAtomicTmp := filepath.Join(standaloneDir, ".agent-onboard-123456")
	keepNote := filepath.Join(standaloneDir, "notes.txt")
	for _, p := range []string{standaloneExe, keepAtomicTmp, keepNote} {
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keepDirs := []string{
		".agent-onboard-notes",
		"agent-onboard.exe.old",
		"agent-onboard.exe.new",
		"agent-onboard.exe.new.part",
		"agent-onboard.exe.part",
		"agent-onboard.exe.tmp.1",
		".agent-onboard.exe.stage-abc",
	}
	for _, name := range keepDirs {
		d := filepath.Join(standaloneDir, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "keep.txt"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	CleanupStaleOldBinaries(appHome, standaloneExe)

	for _, name := range managedStaleFiles {
		if _, err := os.Stat(filepath.Join(binDir, name)); !os.IsNotExist(err) {
			t.Fatalf("expected managed bin stale file %q removed, err=%v", name, err)
		}
	}
	for _, name := range managedStaleDirs {
		if _, err := os.Stat(filepath.Join(binDir, name)); !os.IsNotExist(err) {
			t.Fatalf("expected managed bin stale dir %q removed, err=%v", name, err)
		}
	}
	for _, p := range []string{activeManaged, keepManaged, standaloneExe, keepAtomicTmp, keepNote} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %q preserved, err=%v", p, err)
		}
	}
	for _, name := range keepDirs {
		if _, err := os.Stat(filepath.Join(standaloneDir, name, "keep.txt")); err != nil {
			t.Fatalf("expected standalone dir %q and its contents preserved, err=%v", name, err)
		}
	}

	// Verify legitimate stale regular files are still removed in standalone dirs while .agent-onboard-* files remain.
	standaloneFilesDir := t.TempDir()
	standaloneExe2 := filepath.Join(standaloneFilesDir, "agent-onboard.exe")
	keepAtomicTmp2 := filepath.Join(standaloneFilesDir, ".agent-onboard-999999")
	for _, p := range []string{standaloneExe2, keepAtomicTmp2} {
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	staleFiles := []string{
		"agent-onboard.exe.old",
		"agent-onboard.exe.new",
		"agent-onboard.exe.new.part",
		"agent-onboard.exe.part",
		"agent-onboard.exe.tmp.42",
		".agent-onboard.exe.stage-77",
	}
	for _, name := range staleFiles {
		if err := os.WriteFile(filepath.Join(standaloneFilesDir, name), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	CleanupStaleOldBinaries("", standaloneExe2)

	for _, name := range staleFiles {
		if _, err := os.Stat(filepath.Join(standaloneFilesDir, name)); !os.IsNotExist(err) {
			t.Fatalf("expected standalone stale regular file %q removed, err=%v", name, err)
		}
	}
	for _, p := range []string{standaloneExe2, keepAtomicTmp2} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %q preserved, err=%v", p, err)
		}
	}
}

func TestUninstallSelfOnlyStandalonePreservesAtomicTempAndDirs(t *testing.T) {
	appHome := t.TempDir()
	standaloneDir := t.TempDir()
	exePath := filepath.Join(standaloneDir, "agent-onboard.exe")
	keepAtomicTmp := filepath.Join(standaloneDir, ".agent-onboard-123456")
	staleNew := exePath + ".new"
	for _, p := range []string{exePath, keepAtomicTmp, staleNew} {
		if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, dirName := range []string{".agent-onboard-notes", "agent-onboard.exe.old"} {
		d := filepath.Join(standaloneDir, dirName)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "keep.txt"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var deferred bool
	if err := UninstallSelfOnly(appHome, state.New("0.1.0"), UninstallOptions{
		PathStore:  &memPathStore{},
		CurrentExe: exePath,
		DeferredSelfDelete: func(string, string, string) error {
			deferred = true
			return nil
		},
	}); err != nil {
		t.Fatalf("UninstallSelfOnly: %v", err)
	}
	if !deferred {
		t.Fatalf("expected deferred self-delete callback invoked")
	}
	if _, err := os.Stat(staleNew); !os.IsNotExist(err) {
		t.Fatalf("expected stale regular file %q removed, err=%v", staleNew, err)
	}
	if _, err := os.Stat(keepAtomicTmp); err != nil {
		t.Fatalf("expected atomic temp file %q preserved, err=%v", keepAtomicTmp, err)
	}
	for _, dirName := range []string{".agent-onboard-notes", "agent-onboard.exe.old"} {
		if _, err := os.Stat(filepath.Join(standaloneDir, dirName, "keep.txt")); err != nil {
			t.Fatalf("expected standalone dir %q preserved, err=%v", dirName, err)
		}
	}
}

func TestSweepStaleDirSkipsSymlinksAndManagedBinSymlinkEscape(t *testing.T) {
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "important.txt")
	outsideAtomic := filepath.Join(outsideDir, ".agent-onboard-123456")
	outsideAtomicDir := filepath.Join(outsideDir, ".agent-onboard-folder")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideAtomic, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideAtomicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideAtomicDir, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	appHome := t.TempDir()
	otherSub := filepath.Join(appHome, "other")
	if err := os.MkdirAll(otherSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if isManagedBinDir("", filepath.Join(appHome, "bin")) {
		t.Fatalf("expected empty appHome rejected")
	}
	if isManagedBinDir(appHome, appHome) {
		t.Fatalf("expected appHome itself rejected")
	}
	if isManagedBinDir(appHome, otherSub) {
		t.Fatalf("expected non-bin subdir rejected")
	}
	if isManagedBinDir(appHome, outsideDir) {
		t.Fatalf("expected outside dir rejected")
	}
	if isManagedBinDir(appHome, "bin") {
		t.Fatalf("expected relative binDir rejected")
	}
	if isManagedBinDir(appHome, otherSub+string(filepath.Separator)+".."+string(filepath.Separator)+"bin") {
		t.Fatalf("expected binDir with parent segment rejected")
	}

	t.Run("StandaloneSymlinkAndBinSymlink", func(t *testing.T) {
		standaloneDir := t.TempDir()
		linkOld := filepath.Join(standaloneDir, "agent-onboard.exe.old")
		if err := os.Symlink(outsideFile, linkOld); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		sweepStaleDir(standaloneDir, "agent-onboard.exe", false)
		if _, err := os.Lstat(linkOld); err != nil {
			t.Fatalf("expected symlink %q preserved, err=%v", linkOld, err)
		}
		if _, err := os.Stat(outsideFile); err != nil {
			t.Fatalf("expected symlink target %q preserved, err=%v", outsideFile, err)
		}

		symBin := filepath.Join(appHome, "bin")
		if err := os.Symlink(outsideDir, symBin); err != nil {
			t.Skipf("directory symlink creation unavailable: %v", err)
		}
		if isManagedBinDir(appHome, symBin) {
			t.Fatalf("expected symlinked bin dir rejected")
		}
		CleanupStaleOldBinaries(appHome, filepath.Join(symBin, "agent-onboard.exe"))
		if _, err := os.Stat(outsideAtomic); err != nil {
			t.Fatalf("expected %q preserved through symlinked bin, err=%v", outsideAtomic, err)
		}
		if _, err := os.Stat(filepath.Join(outsideAtomicDir, "keep.txt")); err != nil {
			t.Fatalf("expected %q preserved through symlinked bin, err=%v", outsideAtomicDir, err)
		}
	})
}

func TestCleanupStaleOldBinariesCleansNpmCacheAndAgentStaging(t *testing.T) {
	appHome := t.TempDir()
	npmCache := filepath.Join(appHome, "cache", "npm-cache", "pkg")
	emptyNpmrc := filepath.Join(appHome, "cache", "empty.npmrc")
	agentLive := filepath.Join(appHome, "agents", "codex-cli", "npm", "bin")
	agentStage := filepath.Join(appHome, "agents", "codex-cli", "npm.staging", "tmp")
	for _, dir := range []string{npmCache, agentLive, agentStage} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{
		filepath.Join(npmCache, "big.tgz"),
		emptyNpmrc,
		filepath.Join(agentLive, "codex"),
		filepath.Join(agentStage, "partial"),
	} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	CleanupStaleOldBinaries(appHome, "")

	for _, gone := range []string{filepath.Join(appHome, "cache", "npm-cache"), filepath.Join(appHome, "agents", "codex-cli", "npm.staging")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected stale path %q removed, stat err=%v", gone, err)
		}
	}
	for _, kept := range []string{emptyNpmrc, filepath.Join(agentLive, "codex")} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected %q preserved, stat err=%v", kept, err)
		}
	}

	// Stale (>24h) installer cache packages/parts under cache/codex-app are swept while recent (<24h) ones remain for retry/resume.
	codexCache := filepath.Join(appHome, "cache", "codex-app")
	if err := os.MkdirAll(codexCache, 0o755); err != nil {
		t.Fatal(err)
	}
	staleMSIX := filepath.Join(codexCache, "codex-app-26.1215.2850.0-x64.msix")
	stalePart := filepath.Join(codexCache, "codex-app-26.1215.2850.0-x64.msix.part")
	freshPart := filepath.Join(codexCache, "codex-app-26.1216.1000.0-x64.msix.part")
	for _, p := range []string{staleMSIX, stalePart, freshPart} {
		if err := os.WriteFile(p, []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{staleMSIX, stalePart} {
		if err := os.Chtimes(p, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	CleanupStaleOldBinaries(appHome, "")
	for _, gone := range []string{staleMSIX, stalePart} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected stale installer cache %q removed, stat err=%v", gone, err)
		}
	}
	if _, err := os.Stat(freshPart); err != nil {
		t.Fatalf("expected recent installer cache %q preserved for resume/retry, err=%v", freshPart, err)
	}
}
