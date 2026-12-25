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

func TestStateRoundTripAndExclusivePathsV3(t *testing.T) {
	dir := t.TempDir()
	s := New("0.2.0")
	binDir := filepath.Join(dir, "bin")
	nodeDir := filepath.Join(dir, "runtimes", "node")
	codexDir := filepath.Join(dir, "agents", "codex-cli", "npm")
	claudeDir := filepath.Join(dir, "agents", "claude-cli", "npm")

	s.SelfBinDir = binDir
	s.AddSelfPathEntry(binDir)
	s.AddSelfPathEntry(binDir) // idempotent

	rt := s.EnsureRuntime("node")
	rt.Version = "v26.15.0"
	rt.InstallKind = InstallKindPortableZip
	rt.InstallDir = nodeDir
	s.AddRuntimePathEntry("node", nodeDir)

	tgCodex := s.EnsureTarget("codex-cli")
	tgCodex.AuthScope = "codex"
	tgCodex.InstallKind = InstallKindNpm
	tgCodex.ManagedInstall = true
	tgCodex.InstallDir = codexDir
	s.AddTargetPathEntry("codex-cli", codexDir)
	s.MarkTargetStep("codex-cli", "install")

	tgClaude := s.EnsureTarget("claude-cli")
	tgClaude.AuthScope = "claude-cli"
	tgClaude.InstallKind = InstallKindNpm
	tgClaude.ManagedInstall = true
	tgClaude.InstallDir = claudeDir
	s.AddTargetPathEntry("claude-cli", claudeDir)

	tgApp := s.EnsureTarget("codex-app")
	tgApp.AuthScope = "codex"
	tgApp.InstallKind = InstallKindMSStore
	tgApp.ManagedInstall = true
	tgApp.PackageName = "OpenAI.Codex"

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
	if tg := loaded.Targets["codex-cli"]; tg == nil || !slices.Contains(tg.CompletedSteps, "install") || !slices.Contains(loaded.CompletedSteps, "install") {
		t.Fatalf("expected target step recorded")
	}
	if !loaded.HasManagedTarget("codex-app") || loaded.Targets["codex-app"].PackageName != "OpenAI.Codex" {
		t.Fatalf("expected codex-app target preserved: %+v", loaded.Targets["codex-app"])
	}

	codexExcl := loaded.ExclusivePathEntriesForTarget("codex-cli")
	if len(codexExcl) != 1 || codexExcl[0] != codexDir {
		t.Fatalf("ExclusivePathEntriesForTarget(codex-cli) = %v, want [%s]", codexExcl, codexDir)
	}
	if nodeExcl := loaded.ExclusivePathEntriesForRuntime("node"); len(nodeExcl) != 1 || nodeExcl[0] != nodeDir {
		t.Fatalf("ExclusivePathEntriesForRuntime(node) = %v, want [%s]", nodeExcl, nodeDir)
	}
}

func TestTargetAndRuntimeRemovalSymmetry(t *testing.T) {
	s := New("0.2.0")
	s.SelfBinDir = `C:\ao\bin`
	s.AddSelfPathEntry(`C:\ao\bin`)
	s.EnsureRuntime("node").InstallDir = `C:\ao\runtimes\node`
	s.AddRuntimePathEntry("node", `C:\ao\runtimes\node`)

	s.EnsureTarget("codex-cli").InstallDir = `C:\ao\agents\codex-cli\npm`
	s.AddTargetPathEntry("codex-cli", `C:\ao\agents\codex-cli\npm`)

	s.EnsureTarget("claude-cli").InstallDir = `C:\ao\agents\claude-cli\npm`
	s.AddTargetPathEntry("claude-cli", `C:\ao\agents\claude-cli\npm`)

	s.RemoveTarget("codex-cli")
	if s.Targets["codex-cli"] != nil {
		t.Fatalf("RemoveTarget(codex-cli) left residue")
	}
	s.RemoveRuntime("node")
	if s.Runtimes["node"] != nil {
		t.Fatalf("RemoveRuntime(node) left residue")
	}
}

func TestFutureSchemaFailClosedAndCorruptDetection(t *testing.T) {
	dir := t.TempDir()
	futureJSON := `{
  "schema_version": 99,
  "tool_version": "0.9.0",
  "targets": {
    "codex-cli": {"id": "codex-cli", "install_dir": "C:\\ao\\agents\\codex-cli\\npm"}
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(futureJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(dir, "0.2.0"); !errors.Is(err, ErrFutureSchemaVersion) {
		t.Fatalf("Load on v99 = %v, want ErrFutureSchemaVersion", err)
	}

	ro, err := LoadReadOnly(dir, "0.2.0")
	if !errors.Is(err, ErrFutureSchemaVersion) || ro == nil || ro.Targets["codex-cli"] == nil {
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

	bomDir := t.TempDir()
	bomPayload := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"schema_version":3,"tool_version":"0.2.0","self_bin_dir":"C:\\ao\\bin"}`)...)
	if err := os.WriteFile(filepath.Join(bomDir, "state.json"), bomPayload, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Load(bomDir, "0.2.0")
	if err != nil || st.SelfBinDir != `C:\ao\bin` || st.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("UTF-8 BOM Load: st=%+v err=%v", st, err)
	}
}

func TestFallbackFromDiskScansV3LayoutIncludingPwsh(t *testing.T) {
	dir := t.TempDir()
	empty := FallbackFromDisk(dir, "0.2.0", []string{"codex-cli", "claude-cli"})
	if empty.SelfBinDir != "" || len(empty.Targets) != 0 || len(empty.Runtimes) != 0 {
		t.Fatalf("expected empty fallback state, got %+v", empty)
	}

	binDir := filepath.Join(dir, "bin")
	nodeDir := filepath.Join(dir, "runtimes", "node")
	gitCmdDir := filepath.Join(dir, "runtimes", "git", "cmd")
	pwshDir := filepath.Join(dir, "runtimes", "pwsh")
	codexDir := filepath.Join(dir, "agents", "codex-cli", "npm")
	claudeDir := filepath.Join(dir, "agents", "claude-cli", "npm")
	for _, d := range []string{binDir, nodeDir, gitCmdDir, pwshDir, codexDir, claudeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if !HasManagedDirs(dir) {
		t.Fatal("expected HasManagedDirs == true")
	}

	st := FallbackFromDisk(dir, "0.2.0", []string{"codex-cli", "claude-cli"})
	if st.SelfBinDir != binDir || len(st.SelfPathEntries) != 1 || st.SelfPathEntries[0] != binDir {
		t.Fatalf("bin mismatch: %+v", st)
	}
	if rt := st.Runtimes["node"]; rt == nil || rt.InstallDir != nodeDir {
		t.Fatalf("node runtime mismatch: %+v", rt)
	}
	if rt := st.Runtimes["git"]; rt == nil || !containsPathEntry(rt.PathEntries, gitCmdDir) {
		t.Fatalf("git runtime mismatch: %+v", rt)
	}
	if rt := st.Runtimes["pwsh"]; rt == nil || rt.InstallDir != pwshDir || !containsPathEntry(rt.PathEntries, pwshDir) {
		t.Fatalf("pwsh runtime mismatch: %+v", rt)
	}
	for _, id := range []string{"codex-cli", "claude-cli"} {
		tg := st.Targets[id]
		wantDir := filepath.Join(dir, "agents", id, "npm")
		if tg == nil || !tg.ManagedInstall || tg.InstallDir != wantDir {
			t.Fatalf("target %s mismatch: %+v", id, tg)
		}
		wantPath := wantDir
		if runtime.GOOS != "windows" {
			wantPath = filepath.Join(wantDir, "bin")
		}
		if len(tg.PathEntries) != 1 || !strings.EqualFold(tg.PathEntries[0], wantPath) {
			t.Fatalf("target %s PathEntries = %v, want [%s]", id, tg.PathEntries, wantPath)
		}
	}
}

func TestFallbackFromDiskDiscoversAntigravityNativeManifest(t *testing.T) {
	dir := t.TempDir()
	agyDir := filepath.Join(dir, "agents", "antigravity-cli", "bin")
	if err := os.MkdirAll(agyDir, 0o755); err != nil {
		t.Fatal(err)
	}

	st := FallbackFromDisk(dir, "0.2.0", []string{"codex-cli", "antigravity-cli", "codex-app"})
	if st.Targets["codex-cli"] != nil || st.Targets["codex-app"] != nil {
		t.Fatalf("expected non-existent targets omitted, got %+v", st.Targets)
	}
	tg := st.Targets["antigravity-cli"]
	if tg == nil || !tg.ManagedInstall || tg.InstallKind != InstallKindNativeManifest || tg.InstallDir != agyDir {
		t.Fatalf("antigravity-cli mismatch: %+v", tg)
	}
	if len(tg.PathEntries) != 1 || !strings.EqualFold(tg.PathEntries[0], agyDir) {
		t.Fatalf("antigravity-cli PathEntries = %v, want [%s]", tg.PathEntries, agyDir)
	}
}

func TestInstallKindForMacAppAndFallbackFromDiskDarwin(t *testing.T) {
	if got := InstallKindForDriver("macos-app"); got != InstallKindMacApp {
		t.Fatalf("InstallKindForDriver(macos-app) = %q, want %q", got, InstallKindMacApp)
	}
	dir := t.TempDir()
	// Even if a stray agents/codex-app/npm folder exists on darwin, FallbackFromDiskForOS must NOT classify codex-app as npm.
	if err := os.MkdirAll(filepath.Join(dir, "agents", "codex-app", "npm"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := FallbackFromDiskForOS(dir, "darwin", "0.2.0", []string{"codex-app"})
	if st.Targets["codex-app"] != nil {
		t.Fatalf("expected codex-app to be skipped in darwin npm fallback scan, got %+v", st.Targets["codex-app"])
	}
}

func TestStateRejectsOversizedAndSymlinkFiles(t *testing.T) {
	bigDir := t.TempDir()
	bigPath := filepath.Join(bigDir, "state.json")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxStateFileBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := LoadReadOnly(bigDir, "0.2.0"); !errors.Is(err, ErrCorruptState) {
		t.Fatalf("LoadReadOnly oversized = %v, want ErrCorruptState", err)
	}
	if err := Save(bigDir, New("0.2.0")); !errors.Is(err, ErrCorruptState) {
		t.Fatalf("Save over oversized = %v, want ErrCorruptState", err)
	}

	symDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"schema_version":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(symDir, "state.json")); err == nil {
		if _, err := LoadReadOnly(symDir, "0.2.0"); err == nil || errors.Is(err, ErrCorruptState) {
			t.Fatalf("LoadReadOnly symlink = %v, want non-corrupt fail-closed error", err)
		}
		if _, err := LoadOrRecover(symDir, "0.2.0", nil, nil); err == nil {
			t.Fatalf("LoadOrRecover symlink should fail closed")
		}
		if err := Save(symDir, New("0.2.0")); err == nil {
			t.Fatalf("Save over symlink should fail closed")
		}
	}
}

func TestFallbackFromDiskForOSUnixNodePathExcludesBareDir(t *testing.T) {
	dir := t.TempDir()
	nodeDir := filepath.Join(dir, "runtimes", "node")
	if err := os.MkdirAll(filepath.Join(nodeDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, targetOS := range []string{"linux", "darwin"} {
		st := FallbackFromDiskForOS(dir, targetOS, "0.2.0", nil)
		rt := st.Runtimes["node"]
		want := filepath.Join(nodeDir, "bin")
		if rt == nil || len(rt.PathEntries) != 1 || rt.PathEntries[0] != want {
			t.Fatalf("%s node PathEntries = %v, want [%s]", targetOS, rt.PathEntries, want)
		}
	}

	stWin := FallbackFromDiskForOS(dir, "windows", "0.2.0", nil)
	rtWin := stWin.Runtimes["node"]
	if rtWin == nil || len(rtWin.PathEntries) != 1 || rtWin.PathEntries[0] != nodeDir {
		t.Fatalf("windows node PathEntries = %v, want [%s]", rtWin.PathEntries, nodeDir)
	}
}
