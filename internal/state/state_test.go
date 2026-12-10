package state

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestStateRoundTripAndRuntimeRefCounting(t *testing.T) {
	dir := t.TempDir()
	s := New("0.2.0")
	binDir := filepath.Join(dir, "bin")
	nodeDir := filepath.Join(dir, "runtimes", "node")
	codexDir := filepath.Join(dir, "agents", "codex", "npm")
	claudeDir := filepath.Join(dir, "agents", "claude", "npm")

	s.SelfBinDir = binDir
	s.AddSelfPathEntry(binDir)
	s.AddSelfPathEntry(binDir) // idempotent

	rt := s.EnsureRuntime("node")
	rt.Version = "v22.14.0"
	rt.InstallDir = nodeDir
	s.AddRuntimePathEntry("node", nodeDir)

	agCodex := s.EnsureAgent("codex")
	agCodex.InstallKind = InstallKindNpm
	agCodex.ManagedInstall = true
	agCodex.InstallDir = codexDir
	agCodex.BackupDir = filepath.Join(dir, "codex-backup")
	s.AddAgentPathEntry("codex", codexDir)
	s.AddRuntimeUser("node", "codex")
	s.MarkAgentStep("codex", "install")

	agClaude := s.EnsureAgent("claude")
	agClaude.InstallKind = InstallKindNpm
	agClaude.ManagedInstall = true
	agClaude.InstallDir = claudeDir
	s.AddAgentPathEntry("claude", claudeDir)
	s.AddRuntimeUser("node", "claude")
	s.AddRuntimeUser("node", "claude") // idempotent

	if err := Save(dir, s); err != nil {
		t.Fatalf("Save: %v", err)
	}

	loaded, err := Load(dir, "0.2.0")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.SchemaVersion != CurrentSchemaVersion || loaded.SelfBinDir != binDir {
		t.Fatalf("unexpected loaded state: %+v", loaded)
	}
	if len(loaded.SelfPathEntries) != 1 || loaded.SelfPathEntries[0] != binDir {
		t.Fatalf("SelfPathEntries = %v", loaded.SelfPathEntries)
	}
	if ag := loaded.Agents["codex"]; ag == nil || !slices.Contains(ag.CompletedSteps, "install") || !slices.Contains(loaded.CompletedSteps, "install") {
		t.Fatalf("expected agent step recorded")
	}
	if len(loaded.Runtimes["node"].UsedBy) != 2 {
		t.Fatalf("UsedBy = %v, want 2 users", loaded.Runtimes["node"].UsedBy)
	}

	codexExcl := loaded.ExclusivePathEntriesForAgent("codex")
	if len(codexExcl) != 1 || codexExcl[0] != codexDir {
		t.Fatalf("ExclusivePathEntriesForAgent(codex) = %v, want [%s]", codexExcl, codexDir)
	}
	if nodeExcl := loaded.ExclusivePathEntriesForRuntime("node"); len(nodeExcl) != 1 || nodeExcl[0] != nodeDir {
		t.Fatalf("ExclusivePathEntriesForRuntime(node) = %v, want [%s]", nodeExcl, nodeDir)
	}
}

func TestRuntimeExclusivePathsAndRemovalSymmetry(t *testing.T) {
	s := New("0.2.0")
	s.SelfBinDir = `C:\ao\bin`
	s.AddSelfPathEntry(`C:\ao\bin`)
	s.EnsureRuntime("node").InstallDir = `C:\ao\runtimes\node`
	s.AddRuntimePathEntry("node", `C:\ao\runtimes\node`)

	s.EnsureAgent("codex").InstallDir = `C:\ao\agents\codex\npm`
	s.AddAgentPathEntry("codex", `C:\ao\agents\codex\npm`)
	s.AddRuntimeUser("node", "codex")

	s.EnsureAgent("claude").InstallDir = `C:\ao\agents\claude\npm`
	s.AddAgentPathEntry("claude", `C:\ao\agents\claude\npm`)
	s.AddRuntimeUser("node", "claude")

	// RemoveAgent cleans UsedBy reference automatically.
	s.RemoveAgent("codex")
	if s.Agents["codex"] != nil || slices.Contains(s.Runtimes["node"].UsedBy, "codex") {
		t.Fatalf("RemoveAgent(codex) left residue: %+v", s.Runtimes["node"])
	}

	if rem := s.RemoveRuntimeUser("node", "claude"); rem != 0 {
		t.Fatalf("RemoveRuntimeUser remaining = %d, want 0", rem)
	}
	if slices.Contains(s.Agents["claude"].RequiredRuntimes, "node") {
		t.Fatalf("RequiredRuntimes still contains node: %v", s.Agents["claude"].RequiredRuntimes)
	}

	s.AddRuntimeUser("node", "claude")
	s.RemoveRuntime("node")
	if s.Runtimes["node"] != nil || slices.Contains(s.Agents["claude"].RequiredRuntimes, "node") {
		t.Fatalf("RemoveRuntime(node) left residue")
	}
}

func TestFutureSchemaFailClosedAndCorruptDetection(t *testing.T) {
	dir := t.TempDir()
	futureJSON := `{
  "schema_version": 99,
  "tool_version": "0.9.0",
  "agents": {
    "codex": {"id": "codex", "install_dir": "C:\\ao\\agents\\codex\\npm"}
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(futureJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(dir, "0.2.0"); !errors.Is(err, ErrFutureSchemaVersion) {
		t.Fatalf("Load on v99 = %v, want ErrFutureSchemaVersion", err)
	}

	ro, err := LoadReadOnly(dir, "0.2.0")
	if !errors.Is(err, ErrFutureSchemaVersion) || ro == nil || ro.Agents["codex"] == nil {
		t.Fatalf("LoadReadOnly = (%+v, %v)", ro, err)
	}

	if err := Save(dir, New("0.2.0")); !errors.Is(err, ErrFutureSchemaVersion) {
		t.Fatalf("Save over future schema on disk = %v, want ErrFutureSchemaVersion", err)
	}

	for name, payload := range map[string][]byte{
		"empty":   {},
		"null":    []byte("null"),
		"array":   []byte("[]"),
		"invalid": []byte("{bad"),
		"utf16le": {0xFF, 0xFE, '{', 0x00, '}', 0x00},
	} {
		sub := t.TempDir()
		if err := os.WriteFile(filepath.Join(sub, "state.json"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(sub, "0.2.0"); !errors.Is(err, ErrCorruptState) {
			t.Fatalf("case %s: Load err = %v, want ErrCorruptState", name, err)
		}
	}

	// UTF-8 BOM is accepted cleanly.
	bomDir := t.TempDir()
	bomPayload := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"schema_version":2,"tool_version":"0.2.0","self_bin_dir":"C:\\ao\\bin"}`)...)
	if err := os.WriteFile(filepath.Join(bomDir, "state.json"), bomPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Load(bomDir, "0.2.0")
	if err != nil || st.SelfBinDir != `C:\ao\bin` {
		t.Fatalf("UTF-8 BOM Load: st=%+v err=%v", st, err)
	}
}

func TestFallbackFromDiskScansSymmetricV2Layout(t *testing.T) {
	dir := t.TempDir()
	empty := FallbackFromDisk(dir, "0.2.0", []string{"codex", "claude"})
	if empty.SelfBinDir != "" || len(empty.Agents) != 0 || len(empty.Runtimes) != 0 {
		t.Fatalf("expected empty fallback state, got %+v", empty)
	}

	binDir := filepath.Join(dir, "bin")
	nodeDir := filepath.Join(dir, "runtimes", "node")
	codexDir := filepath.Join(dir, "agents", "codex", "npm")
	claudeDir := filepath.Join(dir, "agents", "claude", "npm")
	for _, d := range []string{binDir, nodeDir, codexDir, claudeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	st := FallbackFromDisk(dir, "0.2.0", []string{"codex", "claude"})
	if st.SelfBinDir != binDir || len(st.SelfPathEntries) != 1 || st.SelfPathEntries[0] != binDir {
		t.Fatalf("bin mismatch: %+v", st)
	}
	if rt := st.Runtimes["node"]; rt == nil || rt.InstallDir != nodeDir || len(rt.UsedBy) != 2 {
		t.Fatalf("node runtime mismatch: %+v", rt)
	}
	for _, id := range []string{"codex", "claude"} {
		ag := st.Agents[id]
		wantDir := filepath.Join(dir, "agents", id, "npm")
		if ag == nil || !ag.ManagedInstall || ag.InstallDir != wantDir {
			t.Fatalf("agent %s mismatch: %+v", id, ag)
		}
		wantPath := wantDir
		if runtime.GOOS != "windows" {
			wantPath = filepath.Join(wantDir, "bin")
		}
		if len(ag.PathEntries) != 1 || !strings.EqualFold(ag.PathEntries[0], wantPath) {
			t.Fatalf("agent %s PathEntries = %v, want [%s]", id, ag.PathEntries, wantPath)
		}
	}
}

func TestFallbackFromDiskIncludesGitRuntime(t *testing.T) {
	home := t.TempDir()
	for _, rel := range []string{"runtimes/node", "runtimes/git/cmd", "agents/claude/npm"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st := FallbackFromDisk(home, "0.2.0", []string{"codex", "claude"})
	gitRT := st.Runtimes["git"]
	if gitRT == nil || gitRT.InstallDir != filepath.Join(home, "runtimes", "git") {
		t.Fatalf("missing git runtime in fallback state: %+v", gitRT)
	}
	if !slices.Contains(gitRT.UsedBy, "claude") {
		t.Fatalf("expected git runtime UsedBy to include claude, got %v", gitRT.UsedBy)
	}
	if !containsPathEntry(gitRT.PathEntries, filepath.Join(home, "runtimes", "git", "cmd")) {
		t.Fatalf("expected git/cmd PATH entry, got %v", gitRT.PathEntries)
	}

	// Companion marker written by Save must be restored by FallbackFromDisk when state.json is deleted.
	comp := st.EnsureCompanion("codex-app")
	comp.AgentID = "codex"
	comp.PackageName = "OpenAI.Codex"
	if err := Save(home, st); err != nil {
		t.Fatalf("Save: %v", err)
	}
	_ = os.Remove(filepath.Join(home, stateFileName))
	if !HasManagedDirs(home) {
		t.Fatal("expected HasManagedDirs == true")
	}
	recovered := FallbackFromDisk(home, "0.2.0", []string{"codex", "claude"})
	if recovered.Companions["codex-app"] == nil || recovered.Companions["codex-app"].PackageName != "OpenAI.Codex" {
		t.Fatalf("expected companion restored from marker, got %+v", recovered.Companions)
	}
}
