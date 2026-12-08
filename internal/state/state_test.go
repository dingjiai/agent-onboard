package state

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

func TestStateV1ToV2LosslessMigrationAndExclusivePathDiff(t *testing.T) {
	dir := t.TempDir()
	v1JSON := `{
  "schema_version": 1,
  "tool_version": "0.1.0",
  "completed_steps": ["doctor", "install", "configure"],
  "managed_node_dir": "C:\\app\\node",
  "managed_node_version": "v22.14.0",
  "managed_npm_dir": "C:\\app\\npm-global",
  "managed_bin_dir": "C:\\app\\bin",
  "managed_codex": true,
  "added_path_entries": ["C:\\app\\node", "C:\\app\\npm-global", "C:\\app\\bin"],
  "config_backups": {"codex": "C:\\Users\\u\\.codex\\backup-agent-onboard"}
}`
	if err := os.WriteFile(filepath.Join(dir, stateFileName), []byte(v1JSON), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := Load(dir, "0.2.0")
	if err != nil {
		t.Fatalf("Load v1: %v", err)
	}
	if st.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", st.SchemaVersion, CurrentSchemaVersion)
	}
	nodeRT := st.Runtimes["node"]
	if nodeRT == nil || nodeRT.InstallDir != `C:\app\node` || nodeRT.Version != "v22.14.0" {
		t.Fatalf("migrated node runtime = %+v", nodeRT)
	}
	if len(nodeRT.UsedBy) != 1 || nodeRT.UsedBy[0] != "codex" {
		t.Fatalf("node UsedBy = %v, want [codex]", nodeRT.UsedBy)
	}
	codexAg := st.Agents["codex"]
	if codexAg == nil || !codexAg.ManagedInstall || codexAg.InstallDir != `C:\app\npm-global` || codexAg.BackupDir == "" {
		t.Fatalf("migrated codex agent = %+v", codexAg)
	}
	if len(st.SelfPathEntries) != 1 || st.SelfPathEntries[0] != `C:\app\bin` {
		t.Fatalf("SelfPathEntries = %v, want [C:\\app\\bin]", st.SelfPathEntries)
	}

	// Add second agent "claude" sharing node runtime and having its own npm dir.
	claudeAg := st.EnsureAgent("claude")
	claudeAg.InstallKind = "npm"
	claudeAg.ManagedInstall = true
	claudeAg.InstallDir = `C:\app\agents\claude\npm`
	st.AddAgentPathEntry("claude", `C:\app\agents\claude\npm`)
	st.AddAgentPathEntry("claude", `C:\app\agents\claude\npm`) // idempotent
	st.AddRuntimeUser("node", "claude")
	st.AddRuntimeUser("node", "claude") // idempotent
	st.MarkAgentStep("claude", "install")
	st.MarkAgentStep("claude", "install")

	if len(st.Runtimes["node"].UsedBy) != 2 {
		t.Fatalf("node UsedBy = %v, want 2 unique users", st.Runtimes["node"].UsedBy)
	}
	if !st.HasAgentStep("claude", "install") {
		t.Fatalf("expected claude install step recorded")
	}

	// Exclusive PATH for codex must only contain C:\app\npm-global (NOT node, NOT bin, NOT claude).
	codexExcl := st.ExclusivePathEntriesForAgent("codex")
	if len(codexExcl) != 1 || codexExcl[0] != `C:\app\npm-global` {
		t.Fatalf("ExclusivePathEntriesForAgent(codex) = %v, want [C:\\app\\npm-global]", codexExcl)
	}
	// If claude also shared a path with codex, it must not appear in exclusive list.
	st.AddAgentPathEntry("claude", `C:\app\node`)
	if nodeExcl := st.ExclusivePathEntriesForRuntime("node"); len(nodeExcl) != 0 {
		t.Fatalf("node path still referenced by claude, expected empty exclusive list, got %v", nodeExcl)
	}

	// Remove codex from node UsedBy -> 1 user ("claude") remains.
	if rem := st.RemoveRuntimeUser("node", "codex"); rem != 1 {
		t.Fatalf("remaining node users = %d, want 1", rem)
	}
	st.RemoveAgent("codex")
	if st.Agents["codex"] != nil || st.ManagedCodex {
		t.Fatalf("expected codex removed from state")
	}

	// Save & reload v2 state cleanly.
	if err := Save(dir, st); err != nil {
		t.Fatalf("Save v2: %v", err)
	}
	reloaded, err := Load(dir, "0.2.0")
	if err != nil {
		t.Fatalf("Reload v2: %v", err)
	}
	if reloaded.Agents["claude"] == nil || len(reloaded.Runtimes["node"].UsedBy) != 1 || reloaded.Runtimes["node"].UsedBy[0] != "claude" {
		t.Fatalf("reloaded v2 state mismatch: agents=%+v runtimes=%+v", reloaded.Agents, reloaded.Runtimes)
	}
}

func TestDefaultFileOpRetryBudget(t *testing.T) {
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
}

func TestLoadStripsUTF8BOM(t *testing.T) {
	dir := t.TempDir()
	bomJSON := append(
		[]byte{0xEF, 0xBB, 0xBF},
		[]byte(`{"schema_version":2,"tool_version":"0.2.0","managed_bin_dir":"C:\\ao\\bin"}`+"\n")...,
	)
	if err := os.WriteFile(filepath.Join(dir, stateFileName), bomJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := Load(dir, "0.2.0")
	if err != nil {
		t.Fatalf("Load with UTF-8 BOM failed: %v", err)
	}
	if st.ToolVersion != "0.2.0" || st.ManagedBinDir != `C:\ao\bin` {
		t.Fatalf("unexpected BOM-loaded state: %+v", st)
	}
}

func TestLoadCorruptReturnsErrCorruptState(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{name: "truncated_json", data: []byte(`{"schema_version":2,`)},
		{name: "bom_plus_garbage", data: append([]byte{0xEF, 0xBB, 0xBF}, []byte("not-json")...)},
		{name: "empty_file", data: []byte{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, stateFileName), tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(dir, "0.2.0")
			if !errors.Is(err, ErrCorruptState) {
				t.Fatalf("Load(%s) err = %v, want errors.Is(_, ErrCorruptState)", tc.name, err)
			}
		})
	}
}

func TestAppHomeResolvesRelativeOverrideToAbs(t *testing.T) {
	rel := filepath.Join(".", "rel-ao-parent", "..", "rel-ao-home")
	t.Setenv("AGENT_ONBOARD_HOME", rel)

	got, err := AppHome()
	if err != nil {
		t.Fatalf("AppHome: %v", err)
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("AppHome() = %q, want absolute path", got)
	}
	want, err := filepath.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	want = filepath.Clean(want)
	if got != want {
		t.Fatalf("AppHome() = %q, want %q", got, want)
	}
}

func TestFallbackFromDiskReconstructsManagedDirs(t *testing.T) {
	// Empty dir produces an empty State with no fabricated entries.
	emptyDir := t.TempDir()
	emptyState := FallbackFromDisk(emptyDir, "0.2.0", []string{"codex", "claude"})
	if emptyState.ManagedNodeDir != "" || emptyState.ManagedBinDir != "" || len(emptyState.Agents) != 0 || len(emptyState.Runtimes) != 0 || len(emptyState.AllTrackedPathEntries()) != 0 {
		t.Fatalf("expected empty fallback state for empty dir, got %+v", emptyState)
	}

	dir := t.TempDir()
	nodeDir := filepath.Join(dir, "node")
	binDir := filepath.Join(dir, "bin")
	npmGlobalDir := filepath.Join(dir, "npm-global")
	claudeNpmDir := filepath.Join(dir, "agents", "claude", "npm")
	for _, d := range []string{nodeDir, binDir, npmGlobalDir, claudeNpmDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	st := FallbackFromDisk(dir, "0.2.0", []string{"codex", "claude", "missing"})
	if st.ToolVersion != "0.2.0" || st.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("header mismatch: %+v", st)
	}
	if st.ManagedNodeDir != nodeDir {
		t.Fatalf("ManagedNodeDir = %q, want %q", st.ManagedNodeDir, nodeDir)
	}
	nodeRT := st.Runtimes["node"]
	if nodeRT == nil || nodeRT.InstallDir != nodeDir {
		t.Fatalf("Runtimes[node] = %+v, want InstallDir=%q", nodeRT, nodeDir)
	}
	if len(nodeRT.UsedBy) != 2 || !containsString(nodeRT.UsedBy, "codex") || !containsString(nodeRT.UsedBy, "claude") {
		t.Fatalf("node UsedBy = %v, want [codex claude]", nodeRT.UsedBy)
	}
	if st.ManagedBinDir != binDir || len(st.SelfPathEntries) != 1 || st.SelfPathEntries[0] != binDir {
		t.Fatalf("bin mismatch: ManagedBinDir=%q SelfPathEntries=%v", st.ManagedBinDir, st.SelfPathEntries)
	}

	expectedPathFor := func(installDir string) string {
		if runtime.GOOS != "windows" {
			return filepath.Join(installDir, "bin")
		}
		return installDir
	}

	codexAg := st.Agents["codex"]
	if codexAg == nil || !codexAg.ManagedInstall || codexAg.InstallDir != npmGlobalDir || !st.ManagedCodex || st.ManagedNpmDir != npmGlobalDir {
		t.Fatalf("codex mismatch: ag=%+v ManagedCodex=%v ManagedNpmDir=%q", codexAg, st.ManagedCodex, st.ManagedNpmDir)
	}
	wantCodexPath := expectedPathFor(npmGlobalDir)
	if len(codexAg.PathEntries) != 1 || codexAg.PathEntries[0] != wantCodexPath {
		t.Fatalf("codex PathEntries = %v, want [%q]", codexAg.PathEntries, wantCodexPath)
	}

	claudeAg := st.Agents["claude"]
	if claudeAg == nil || !claudeAg.ManagedInstall || claudeAg.InstallDir != claudeNpmDir {
		t.Fatalf("claude mismatch: %+v", claudeAg)
	}
	wantClaudePath := expectedPathFor(claudeNpmDir)
	if len(claudeAg.PathEntries) != 1 || claudeAg.PathEntries[0] != wantClaudePath {
		t.Fatalf("claude PathEntries = %v, want [%q]", claudeAg.PathEntries, wantClaudePath)
	}

	if st.Agents["missing"] != nil {
		t.Fatalf("missing agent should not be populated: %+v", st.Agents["missing"])
	}

	allPaths := st.AllTrackedPathEntries()
	for _, want := range []string{nodeDir, binDir, wantCodexPath, wantClaudePath} {
		if !containsPathFold(allPaths, want) {
			t.Fatalf("AllTrackedPathEntries = %v, missing %q", allPaths, want)
		}
	}
}
