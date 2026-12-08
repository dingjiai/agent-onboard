package state

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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

func TestFSUtilForwardingCompatAliases(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sample.txt")

	if err := AtomicWriteFile(target, []byte("v1"), 0o600); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := AtomicWriteFile(target, []byte("v2"), 0o600); err != nil {
		t.Fatalf("second write: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "v2" {
		t.Fatalf("got %q err=%v, want v2", string(got), err)
	}

	privPath := filepath.Join(dir, "priv.json")
	hardened, warn, err := AtomicWritePrivateFileWithReport(privPath, []byte(`{"k":"v"}`), 0o600)
	if err != nil {
		t.Fatalf("AtomicWritePrivateFileWithReport: %v", err)
	}
	if !hardened && warn == "" {
		t.Fatalf("expected either hardened=true or non-empty degradation warning")
	}
	if err := AtomicWritePrivateFile(privPath, []byte(`{"k":"v2"}`), 0o600); err != nil {
		t.Fatalf("AtomicWritePrivateFile: %v", err)
	}

	src := filepath.Join(dir, "src.txt")
	dst := filepath.Join(dir, "dst.txt")
	if err := os.WriteFile(src, []byte("rep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceFile(src, dst); err != nil {
		t.Fatalf("ReplaceFile: %v", err)
	}
	dst2 := filepath.Join(dir, "dst2.txt")
	if err := RenameWithRetry(dst, dst2); err != nil {
		t.Fatalf("RenameWithRetry: %v", err)
	}
	called := false
	if err := RetryFileOp(func() error {
		called = true
		return nil
	}); err != nil || !called {
		t.Fatalf("RetryFileOp: called=%v err=%v", called, err)
	}
	if err := RemoveAllWithRetry(dst2); err != nil {
		t.Fatalf("RemoveAllWithRetry: %v", err)
	}
	if _, err := os.Stat(dst2); !os.IsNotExist(err) {
		t.Fatalf("expected dst2 removed")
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

	// Second acquisition on the same appHome (and relative/case alias) must fail with ErrAlreadyRunning.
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

	// Remove codex from node UsedBy -> 1 user ("claude") remains, and codex.RequiredRuntimes cleaned.
	if rem := st.RemoveRuntimeUser("node", "codex"); rem != 1 {
		t.Fatalf("remaining node users = %d, want 1", rem)
	}
	if containsString(st.Agents["codex"].RequiredRuntimes, "node") {
		t.Fatalf("expected RemoveRuntimeUser to clean RequiredRuntimes, got %v", st.Agents["codex"].RequiredRuntimes)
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

func TestUCI7GoldenV2LegacyFieldsMigratedUnconditionally(t *testing.T) {
	// Golden v0.1.3/v0.1.4 state.json where schema_version is ALREADY 2, yet legacy
	// managed_node_dir / managed_npm_dir / managed_codex were written without populating
	// Agents["codex"] or Runtimes["node"].
	dir := t.TempDir()
	goldenV2WithLegacyOnly := `{
  "schema_version": 2,
  "tool_version": "0.1.4",
  "completed_steps": ["doctor", "install"],
  "managed_node_dir": "C:\\ao\\node",
  "managed_node_version": "v22.14.0",
  "managed_npm_dir": "C:\\ao\\npm-global",
  "managed_bin_dir": "C:\\ao\\bin",
  "managed_codex": true,
  "added_path_entries": ["C:\\ao\\node", "C:\\ao\\npm-global", "C:\\ao\\bin"],
  "config_backups": {"codex": "C:\\Users\\alice\\.codex\\backup-agent-onboard"}
}`
	if err := os.WriteFile(filepath.Join(dir, stateFileName), []byte(goldenV2WithLegacyOnly), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := Load(dir, "0.2.0")
	if err != nil {
		t.Fatalf("Load golden v2 with legacy fields: %v", err)
	}
	codexAg := st.Agents["codex"]
	if codexAg == nil || !codexAg.ManagedInstall || codexAg.InstallDir != `C:\ao\npm-global` {
		t.Fatalf("expected codex agent migrated in v2 state, got %+v", codexAg)
	}
	if codexAg.BackupDir != `C:\Users\alice\.codex\backup-agent-onboard` {
		t.Fatalf("BackupDir = %q", codexAg.BackupDir)
	}
	if !containsString(codexAg.RequiredRuntimes, "node") {
		t.Fatalf("codex RequiredRuntimes = %v, want [node]", codexAg.RequiredRuntimes)
	}
	nodeRT := st.Runtimes["node"]
	if nodeRT == nil || nodeRT.InstallDir != `C:\ao\node` || nodeRT.Version != "v22.14.0" {
		t.Fatalf("expected node runtime migrated in v2 state, got %+v", nodeRT)
	}
	if !containsString(nodeRT.UsedBy, "codex") {
		t.Fatalf("node UsedBy = %v, want [codex]", nodeRT.UsedBy)
	}
	if len(st.SelfPathEntries) != 1 || st.SelfPathEntries[0] != `C:\ao\bin` {
		t.Fatalf("SelfPathEntries = %v, want [C:\\ao\\bin]", st.SelfPathEntries)
	}
}

func TestSymmetricBidirectionalAgentAndRuntimeCleanup(t *testing.T) {
	st := New("0.2.0")
	st.EnsureAgent("codex")
	st.EnsureAgent("claude")
	st.AddRuntimeUser("node", "codex")
	st.AddRuntimeUser("node", "claude")

	// 1. Removing an agent directly (without calling RemoveRuntimeUser first) MUST still
	// clean its ID out of every runtime's UsedBy list so shared Node can be GC'd!
	st.RemoveAgent("codex")
	if containsString(st.Runtimes["node"].UsedBy, "codex") {
		t.Fatalf("RemoveAgent(codex) left dangling reference in Runtimes[node].UsedBy: %v", st.Runtimes["node"].UsedBy)
	}
	if len(st.Runtimes["node"].UsedBy) != 1 || st.Runtimes["node"].UsedBy[0] != "claude" {
		t.Fatalf("Runtimes[node].UsedBy = %v, want [claude]", st.Runtimes["node"].UsedBy)
	}

	// 2. RemoveRuntimeUser cleans BOTH UsedBy and RequiredRuntimes symmetrically.
	rem := st.RemoveRuntimeUser("node", "claude")
	if rem != 0 {
		t.Fatalf("RemoveRuntimeUser remaining = %d, want 0", rem)
	}
	if len(st.Runtimes["node"].UsedBy) != 0 {
		t.Fatalf("Runtimes[node].UsedBy = %v, want empty", st.Runtimes["node"].UsedBy)
	}
	if containsString(st.Agents["claude"].RequiredRuntimes, "node") {
		t.Fatalf("RemoveRuntimeUser left dangling runtime in Agents[claude].RequiredRuntimes: %v", st.Agents["claude"].RequiredRuntimes)
	}

	// 3. RemoveRuntime also cleans RequiredRuntimes on any still-registered agents.
	st.AddRuntimeUser("node", "claude")
	st.RemoveRuntime("node")
	if st.Runtimes["node"] != nil {
		t.Fatalf("expected node runtime deleted")
	}
	if containsString(st.Agents["claude"].RequiredRuntimes, "node") {
		t.Fatalf("RemoveRuntime(node) left dangling RequiredRuntimes: %v", st.Agents["claude"].RequiredRuntimes)
	}
}

func TestLoadFutureSchemaFailsClosedWhileLoadReadOnlyExposesMetadata(t *testing.T) {
	dir := t.TempDir()
	v3Payload := `{
  "schema_version": 3,
  "tool_version": "0.9.0",
  "managed_bin_dir": "C:\\ao\\bin",
  "future_v3_exclusive_field": {"keep": true},
  "agents": {
    "codex": {
      "id": "codex",
      "managed_install": true,
      "install_dir": "C:\\ao\\npm-global"
    }
  }
}` + "\n"
	statePath := filepath.Join(dir, stateFileName)
	if err := os.WriteFile(statePath, []byte(v3Payload), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Load must fail closed with ErrFutureSchemaVersion (and NEVER ErrCorruptState!).
	st, err := Load(dir, "0.1.5")
	if st != nil {
		t.Fatalf("expected nil state from Load on future schema, got %+v", st)
	}
	if !errors.Is(err, ErrFutureSchemaVersion) {
		t.Fatalf("Load err = %v, want errors.Is(_, ErrFutureSchemaVersion)", err)
	}
	if errors.Is(err, ErrCorruptState) {
		t.Fatalf("future schema error MUST NOT match ErrCorruptState (would trigger quarantine/overwrite!)")
	}
	if !strings.Contains(err.Error(), filepath.Join(dir, "bin")) || !strings.Contains(err.Error(), "0.9.0") {
		t.Fatalf("expected guidance pointing to installed bin & tool version, got: %v", err)
	}
	var fe *FutureSchemaError
	if !errors.As(err, &fe) || fe.SchemaVersion != 3 || fe.ReadOnlyState == nil || fe.ReadOnlyState.Agents["codex"] == nil {
		t.Fatalf("expected *FutureSchemaError carrying ReadOnlyState metadata, got %+v", fe)
	}

	// 2. LoadReadOnly returns both the parsed read-only *State AND ErrFutureSchemaVersion.
	ro, roErr := LoadReadOnly(dir, "0.1.5")
	if !errors.Is(roErr, ErrFutureSchemaVersion) {
		t.Fatalf("LoadReadOnly err = %v, want ErrFutureSchemaVersion", roErr)
	}
	if ro == nil || ro.SchemaVersion != 3 || ro.Agents["codex"] == nil || ro.Agents["codex"].InstallDir != `C:\ao\npm-global` {
		t.Fatalf("LoadReadOnly state = %+v, want preserved v3 metadata", ro)
	}

	// 3. Save must refuse BOTH saving a State{SchemaVersion: 3} AND overwriting an on-disk v3 file with a v2 State!
	if saveErr := Save(dir, ro); !errors.Is(saveErr, ErrFutureSchemaVersion) {
		t.Fatalf("Save(v3 struct) err = %v, want ErrFutureSchemaVersion", saveErr)
	}
	if saveErr := Save(dir, New("0.1.5")); !errors.Is(saveErr, ErrFutureSchemaVersion) {
		t.Fatalf("Save(v2 struct over on-disk v3 file) err = %v, want ErrFutureSchemaVersion", saveErr)
	}

	// Verify the original v3 file (including future_v3_exclusive_field) was NEVER modified!
	afterRaw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterRaw) != v3Payload {
		t.Fatalf("v3 state.json was mutated on disk:\ngot:  %s\nwant: %s", string(afterRaw), v3Payload)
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

func TestLoadCorruptAndNonObjectReturnsErrCorruptState(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{name: "truncated_json", data: []byte(`{"schema_version":2,`)},
		{name: "bom_plus_garbage", data: append([]byte{0xEF, 0xBB, 0xBF}, []byte("not-json")...)},
		{name: "empty_file", data: []byte{}},
		{name: "whitespace_only", data: []byte("   \r\n\t ")},
		{name: "json_null", data: []byte("null")},
		{name: "bom_plus_json_null", data: append([]byte{0xEF, 0xBB, 0xBF}, []byte("  null \n")...)},
		{name: "json_array", data: []byte(`[{"schema_version":2}]`)},
		{name: "json_string", data: []byte(`"corrupt"`)},
		{name: "json_number", data: []byte(`42`)},
		{name: "utf16le_bom", data: []byte{0xFF, 0xFE, '{', 0x00, '}', 0x00}},
		{name: "utf16be_bom", data: []byte{0xFE, 0xFF, 0x00, '{', 0x00, '}'}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, stateFileName), tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			st, err := Load(dir, "0.2.0")
			if st != nil {
				t.Fatalf("Load(%s) returned non-nil state: %+v", tc.name, st)
			}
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

func TestFallbackFromDiskReconstructsManagedDirsIncludingDualCodexDirs(t *testing.T) {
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
	codexScopedNpmDir := filepath.Join(dir, "agents", "codex", "npm")
	claudeNpmDir := filepath.Join(dir, "agents", "claude", "npm")
	for _, d := range []string{nodeDir, binDir, npmGlobalDir, codexScopedNpmDir, claudeNpmDir} {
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
	wantCodexPrimary := expectedPathFor(npmGlobalDir)
	wantCodexScoped := expectedPathFor(codexScopedNpmDir)
	if !containsPathEntry(codexAg.PathEntries, wantCodexPrimary) || !containsPathEntry(codexAg.PathEntries, wantCodexScoped) {
		t.Fatalf("codex PathEntries = %v, want both %q and %q", codexAg.PathEntries, wantCodexPrimary, wantCodexScoped)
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
	for _, want := range []string{nodeDir, binDir, wantCodexPrimary, wantCodexScoped, wantClaudePath} {
		if !containsPathEntry(allPaths, want) {
			t.Fatalf("AllTrackedPathEntries = %v, missing %q", allPaths, want)
		}
	}
}
