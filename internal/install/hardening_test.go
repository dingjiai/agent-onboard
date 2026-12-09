package install

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/state"
)

type spyPathStore struct {
	val        string
	expandVars bool
	hasMode    bool
	setCalls   int
}

func (s *spyPathStore) Get() (string, error) { return s.val, nil }
func (s *spyPathStore) Set(v string) error {
	s.setCalls++
	s.val = v
	return nil
}

func (s *spyPathStore) getWithExpandMode() (string, bool, error) {
	if s.hasMode {
		return s.val, s.expandVars, nil
	}
	return s.val, true, nil
}

func TestContainmentRailsRejectOutOfBoundsManagedDirs(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "agent-onboard")
	siblingPrefix := filepath.Join(root, "agent-onboard-sibling")
	outsideVictim := filepath.Join(root, "outside-victim")
	for _, d := range []string{appHome, siblingPrefix, outsideVictim} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	victimFile := filepath.Join(outsideVictim, "precious.txt")
	siblingFile := filepath.Join(siblingPrefix, "precious.txt")
	for _, f := range []string{victimFile, siblingFile} {
		if err := os.WriteFile(f, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	assertUntouched := func(t *testing.T, store *spyPathStore) {
		t.Helper()
		if store.setCalls != 0 {
			t.Fatalf("expected 0 PATH mutations on containment failure, got %d", store.setCalls)
		}
		for _, f := range []string{victimFile, siblingFile} {
			if data, err := os.ReadFile(f); err != nil || string(data) != "keep-me" {
				t.Fatalf("expected external file %q intact, err=%v data=%q", f, err, string(data))
			}
		}
	}

	t.Run("CleanUninstallRejectsOutsideRuntimeDir", func(t *testing.T) {
		st := state.New("0.2.0")
		rt := st.EnsureRuntime("node")
		rt.InstallDir = outsideVictim
		validNodePath := RuntimeDir(appHome, "node")
		st.AddRuntimePathEntry("node", validNodePath)
		store := &spyPathStore{val: validNodePath}

		err := CleanUninstallWithOptions(context.Background(), appHome, st, UninstallOptions{PathStore: store})
		if !errors.Is(err, fsutil.ErrContainmentViolation) {
			t.Fatalf("expected ErrContainmentViolation, got %v", err)
		}
		assertUntouched(t, store)
	})

	t.Run("CleanUninstallRejectsAppHomeItselfAsAgentInstallDir", func(t *testing.T) {
		st := state.New("0.2.0")
		ag := st.EnsureAgent("codex")
		ag.ManagedInstall = true
		ag.InstallDir = appHome
		store := &spyPathStore{val: appHome}

		err := CleanUninstallWithOptions(context.Background(), appHome, st, UninstallOptions{PathStore: store})
		if !errors.Is(err, fsutil.ErrContainmentViolation) {
			t.Fatalf("expected ErrContainmentViolation for non-strict appHome target, got %v", err)
		}
		assertUntouched(t, store)
	})

	t.Run("CleanUninstallRejectsSiblingPrefixSelfBinDir", func(t *testing.T) {
		st := state.New("0.2.0")
		st.SelfBinDir = siblingPrefix
		store := &spyPathStore{val: siblingPrefix}

		err := CleanUninstallWithOptions(context.Background(), appHome, st, UninstallOptions{PathStore: store})
		if !errors.Is(err, fsutil.ErrContainmentViolation) {
			t.Fatalf("expected ErrContainmentViolation for sibling-prefix binDir, got %v", err)
		}
		assertUntouched(t, store)
	})

	t.Run("UninstallAgentRejectsOutOfBoundsAgentInstallDir", func(t *testing.T) {
		st := state.New("0.1.5")
		st.Agents["claude"] = &state.ManagedAgent{
			ID:             "claude",
			ManagedInstall: true,
			InstallDir:     outsideVictim,
			PathEntries:    []string{outsideVictim},
		}
		store := &spyPathStore{val: outsideVictim}

		full, err := UninstallAgent(context.Background(), appHome, "claude", st, UninstallOptions{PathStore: store})
		if full || !errors.Is(err, fsutil.ErrContainmentViolation) {
			t.Fatalf("expected (false, ErrContainmentViolation), got (%v, %v)", full, err)
		}
		assertUntouched(t, store)
	})

	t.Run("NodeAndNpmUninstallRejectOutOfBoundsState", func(t *testing.T) {
		stNode := state.New("0.2.0")
		stNode.EnsureRuntime("node").InstallDir = outsideVictim
		nodeInst := &NodeInstaller{AppHome: appHome, State: stNode}
		if err := nodeInst.Uninstall(context.Background()); !errors.Is(err, fsutil.ErrContainmentViolation) {
			t.Fatalf("NodeInstaller.Uninstall expected ErrContainmentViolation, got %v", err)
		}

		stNpm := state.New("0.2.0")
		ag := stNpm.EnsureAgent("alpha")
		ag.ManagedInstall = true
		ag.InstallDir = siblingPrefix
		npmInst := &NpmPackageInstaller{
			AgentID: "alpha",
			AppHome: appHome,
			State:   stNpm,
		}
		if err := npmInst.Uninstall(context.Background()); !errors.Is(err, fsutil.ErrContainmentViolation) {
			t.Fatalf("NpmPackageInstaller.Uninstall expected ErrContainmentViolation, got %v", err)
		}
		assertUntouched(t, &spyPathStore{})
	})
}

func TestNodeInstallerBoundedVersionProbeTimeoutAndHighestModernLTS(t *testing.T) {
	origTimeout := nodeVersionProbeTimeout
	t.Cleanup(func() { nodeVersionProbeTimeout = origTimeout })
	nodeVersionProbeTimeout = 60 * time.Millisecond

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("node-v22.15.0-win-x64/node.exe")
	_, _ = f1.Write([]byte("fake-node-exe"))
	f2, _ := zw.Create("node-v22.15.0-win-x64/npm.cmd")
	_, _ = f2.Write([]byte("fake-npm-cmd"))
	_ = zw.Close()

	zipBytes := zipBuf.Bytes()
	sum := sha256.Sum256(zipBytes)
	zipHash := hex.EncodeToString(sum[:])

	// index.json intentionally lists an older LTS (v20.18.0) and unsupported LTS (v16.20.2) BEFORE v22.15.0
	// to verify SemVer highest >= 18 LTS selection.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`[
				{"version":"v16.20.2","lts":"Gallium","files":["win-x64-zip"]},
				{"version":"v20.18.0","lts":"Iron","files":["win-x64-zip"]},
				{"version":"v23.5.0","lts":false,"files":["win-x64-zip"]},
				{"version":"v22.15.0","lts":"Jod","files":["win-x64-zip"]}
			]`))
		case "/v22.15.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.15.0-win-x64.zip\n"))
		case "/v22.15.0/node-v22.15.0-win-x64.zip":
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	st := state.New("0.1.5")
	store := &spyPathStore{}

	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	// Simulate a hung `node.exe -v` probe that blocks until ctx's bounded timeout expires.
	hungRunner := func(ctx context.Context, _ string, _ []string, _ []string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}

	inst := &NodeInstaller{
		AppHome:       appHome,
		State:         st,
		MirrorBaseURL: srv.URL,
		HTTPClient:    srv.Client(),
		PathStore:     store,
		Runner:        hungRunner,
		TargetOS:      "windows",
		TargetArch:    "amd64",
	}

	start := time.Now()
	err := inst.Install(context.Background())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected error when node -v probe hangs past nodeVersionProbeTimeout")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("expected bounded node -v probe timeout (~60ms), took %v", elapsed)
	}
	if _, statErr := os.Stat(RuntimeDir(appHome, "node") + ".staging"); !os.IsNotExist(statErr) {
		t.Fatalf("expected node.staging cleaned up after failed probe, statErr=%v", statErr)
	}

	// Reject index.json when only < 18 LTS entries exist.
	srvOld := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"version":"v16.20.2","lts":"Gallium","files":["win-x64-zip"]}]`))
	}))
	defer srvOld.Close()

	if _, err := fetchLatestNodeLTS(context.Background(), srvOld.Client(), srvOld.URL, "win-x64-zip"); err == nil {
		t.Fatalf("expected error when only < 18 Node LTS versions exist")
	}
}

func TestCleanupStaleOldBinariesAndCleanUninstallSweepAllStaleArtifacts(t *testing.T) {
	appHome := t.TempDir()
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	activeExe := filepath.Join(binDir, "agent-onboard.exe")
	keepUserFile := filepath.Join(binDir, "custom-note.txt")
	for _, f := range []string{activeExe, keepUserFile} {
		if err := os.WriteFile(f, []byte("keep"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	staleBinFiles := []string{
		"agent-onboard.exe.old",
		"agent-onboard.exe.new",
		"agent-onboard.exe.new.part",
		"agent-onboard.exe.part",
		"agent-onboard.exe.tmp.9912",
		".agent-onboard.exe.stage-1a2b",
		".agent-onboard-deadbeef",
		"agent-onboard.new",
		"agent-onboard.part",
	}
	for _, name := range staleBinFiles {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	extDir := t.TempDir()
	extExe := filepath.Join(extDir, "agent-onboard-portable.exe")
	if err := os.WriteFile(extExe, []byte("portable"), 0o755); err != nil {
		t.Fatal(err)
	}
	extStale := []string{
		extExe + ".old",
		extExe + ".new",
		extExe + ".new.part",
		extExe + ".part",
		extExe + ".tmp.42",
		filepath.Join(extDir, ".agent-onboard-portable.exe.stage-77"),
	}
	for _, p := range extStale {
		if err := os.WriteFile(p, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, dirName := range []string{"node.old", "node.staging"} {
		d := filepath.Join(appHome, "runtimes", dirName)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "partial.bin"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	CleanupStaleOldBinaries(appHome, extExe)

	for _, name := range staleBinFiles {
		if _, err := os.Stat(filepath.Join(binDir, name)); !os.IsNotExist(err) {
			t.Fatalf("expected stale bin artifact %q removed, err=%v", name, err)
		}
	}
	for _, p := range extStale {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected stale sibling artifact %q removed, err=%v", p, err)
		}
	}
	for _, dirName := range []string{"node.old", "node.staging"} {
		if _, err := os.Stat(filepath.Join(appHome, "runtimes", dirName)); !os.IsNotExist(err) {
			t.Fatalf("expected %q removed by CleanupStaleOldBinaries, err=%v", dirName, err)
		}
	}
	for _, f := range []string{activeExe, keepUserFile, extExe} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("expected active/unrelated file %q preserved, err=%v", f, err)
		}
	}
}

func TestEnsureSelfInstalledSemVerAntiDowngrade(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	origProbe := probeSelfVersionFn
	t.Cleanup(func() { probeSelfVersionFn = origProbe })

	appHome := t.TempDir()
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetExe := filepath.Join(binDir, "agent-onboard.exe")
	if err := os.WriteFile(targetExe, []byte("binary-v0.2.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	downloadsDir := t.TempDir()
	olderExe := filepath.Join(downloadsDir, "agent-onboard-old.exe")
	devExe := filepath.Join(downloadsDir, "agent-onboard-dev.exe")
	newerExe := filepath.Join(downloadsDir, "agent-onboard-new.exe")
	if err := os.WriteFile(olderExe, []byte("binary-v0.1.4"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devExe, []byte("binary-dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newerExe, []byte("binary-v0.2.1"), 0o755); err != nil {
		t.Fatal(err)
	}

	versions := map[string]string{
		filepath.Clean(targetExe): "0.2.0",
		filepath.Clean(olderExe):  "0.1.4",
		filepath.Clean(devExe):    "dev",
		filepath.Clean(newerExe):  "0.2.1",
	}
	probeSelfVersionFn = func(exePath string) string {
		return versions[filepath.Clean(exePath)]
	}

	st := state.New("0.2.0")
	store := &spyPathStore{}

	// 1. Running older 0.1.4 binary from Downloads must NOT overwrite self-updated 0.2.0 in binDir,
	//    while still registering binDir in user PATH.
	if err := EnsureSelfInstalled(appHome, olderExe, st, store); err != nil {
		t.Fatalf("EnsureSelfInstalled(olderExe): %v", err)
	}
	if got, err := os.ReadFile(targetExe); err != nil || string(got) != "binary-v0.2.0" {
		t.Fatalf("anti-downgrade failed: targetExe = %q (err=%v), want binary-v0.2.0", string(got), err)
	}
	if !strings.Contains(store.val, binDir) {
		t.Fatalf("expected binDir registered in PATH even when binary swap skipped, PATH=%q", store.val)
	}

	// 2. Running unversioned "dev" binary must also NOT clobber release 0.2.0.
	if err := EnsureSelfInstalledWithVersion(appHome, devExe, "dev", st, store); err != nil {
		t.Fatalf("EnsureSelfInstalledWithVersion(dev): %v", err)
	}
	if got, err := os.ReadFile(targetExe); err != nil || string(got) != "binary-v0.2.0" {
		t.Fatalf("dev anti-downgrade failed: targetExe = %q (err=%v)", string(got), err)
	}

	// 3. Running prerelease 0.2.0-rc.1 must NOT clobber release 0.2.0.
	if err := EnsureSelfInstalledWithVersion(appHome, olderExe, "0.2.0-rc.1", st, store); err != nil {
		t.Fatalf("EnsureSelfInstalledWithVersion(0.2.0-rc.1): %v", err)
	}
	if got, err := os.ReadFile(targetExe); err != nil || string(got) != "binary-v0.2.0" {
		t.Fatalf("prerelease anti-downgrade failed: targetExe = %q (err=%v)", string(got), err)
	}

	// 4. Running newer 0.2.1 binary DOES upgrade targetExe.
	if err := EnsureSelfInstalled(appHome, newerExe, st, store); err != nil {
		t.Fatalf("EnsureSelfInstalled(newerExe): %v", err)
	}
	if got, err := os.ReadFile(targetExe); err != nil || string(got) != "binary-v0.2.1" {
		t.Fatalf("upgrade failed: targetExe = %q (err=%v), want binary-v0.2.1", string(got), err)
	}
}

func TestPinNpmCmdAtSetlocalAndV1V3IdempotencyAndTrimTailUTF8(t *testing.T) {
	dir := t.TempDir()
	nodeDir := RuntimeDir(dir, "node")
	npmDir := ManagedInstallDir(dir, "agents/claude/npm")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(npmDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Modern npm shim variant using `@SETLOCAL` and `@SET dp0=%~dp0`, pre-infected with a legacy V1 pin block.
	cmdPath := filepath.Join(npmDir, "claude.cmd")
	legacyPlusAtSetlocal := strings.Join([]string{
		"@ECHO off",
		"GOTO start",
		":find_dp0",
		"@SET dp0=%~dp0",
		"EXIT /b",
		":start",
		"@SETLOCAL",
		"CALL :find_dp0",
		`IF EXIST "%dp0%\node.exe" (`,
		`  SET "_prog=%dp0%\node.exe"`,
		`) ELSE (`,
		`  SET "_prog=node"`,
		`  SET PATHEXT=%PATHEXT:;.JS;=;%`,
		`)`,
		managedNodeShimMarker,
		`IF /I "%_prog%"=="node" IF EXIST "C:\old\node.exe" SET "_prog=C:\old\node.exe"`,
		`endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\node_modules\@anthropic-ai\claude-code\cli.js" %*`,
		"",
	}, "\r\n")
	if err := os.WriteFile(cmdPath, []byte(legacyPlusAtSetlocal), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := PinNpmCmdToManagedNode(cmdPath, nodeDir); err != nil {
		t.Fatalf("first PinNpmCmdToManagedNode: %v", err)
	}
	firstBytes, err := os.ReadFile(cmdPath)
	if err != nil {
		t.Fatal(err)
	}
	first := string(firstBytes)
	if !strings.Contains(first, "@SETLOCAL DISABLEDELAYEDEXPANSION") {
		t.Fatalf("expected @SETLOCAL hardened to @SETLOCAL DISABLEDELAYEDEXPANSION:\n%s", first)
	}
	if !strings.Contains(first, `@SET "dp0=%~dp0"`) {
		t.Fatalf("expected @SET dp0 hardened to quoted @SET \"dp0=%%~dp0\":\n%s", first)
	}
	if strings.Contains(first, `C:\old\node.exe`) {
		t.Fatalf("expected legacy V1 pin line stripped cleanly:\n%s", first)
	}
	if strings.Count(first, managedNodeShimMarker+"\r\n") != 1 || strings.Count(first, managedNodeShimTargetMarker+"\r\n") != 1 {
		t.Fatalf("expected exactly one V3 guard + target marker:\n%s", first)
	}

	// Second run must be strictly byte-idempotent (V3 stripping + rewrite produces identical bytes).
	if err := PinNpmCmdToManagedNode(cmdPath, nodeDir); err != nil {
		t.Fatalf("second PinNpmCmdToManagedNode: %v", err)
	}
	secondBytes, err := os.ReadFile(cmdPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(secondBytes) != first {
		t.Fatalf("PinNpmCmdToManagedNode not byte-idempotent:\n--- first ---\n%s\n--- second ---\n%s", first, string(secondBytes))
	}

	// UTF-8 rune-safe trimTail check across multi-byte Chinese characters.
	chineseMsg := strings.Repeat("网络安装输出错误排查信息", 40)
	for maxLen := 1; maxLen <= 25; maxLen++ {
		tail := trimTail(chineseMsg, maxLen)
		if !utf8.ValidString(tail) {
			t.Fatalf("trimTail(%d) produced invalid UTF-8: %q", maxLen, tail)
		}
	}
}

func TestSetDeferredExitHookAndTakePendingSelfDeleteLifecycle(t *testing.T) {
	t.Cleanup(func() { SetDeferredExitHook(nil) })

	var hookedFn func()
	SetDeferredExitHook(func(fn func()) {
		hookedFn = fn
	})

	var calls atomic.Int32
	if err := queueOrRunSelfDelete(func() error {
		calls.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("queueOrRunSelfDelete: %v", err)
	}

	if calls.Load() != 0 {
		t.Fatalf("expected reaper NOT executed before post-pause hook fires, calls=%d", calls.Load())
	}
	if hookedFn == nil {
		t.Fatalf("expected SetDeferredExitHook callback to receive deferred closure")
	}

	taken := TakePendingSelfDelete()
	if taken == nil {
		t.Fatalf("expected TakePendingSelfDelete to return queued closure")
	}
	if again := TakePendingSelfDelete(); again != nil {
		t.Fatalf("expected second TakePendingSelfDelete to return nil")
	}

	// Calling both taken() and hookedFn() must run the reaper strictly once.
	taken()
	hookedFn()
	if calls.Load() != 1 {
		t.Fatalf("expected reaper executed once across TakePendingSelfDelete + hook, calls=%d", calls.Load())
	}

	// Clearing SetDeferredExitHook(nil) restores immediate execution for standalone callers.
	SetDeferredExitHook(nil)
	if err := queueOrRunSelfDelete(func() error {
		calls.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("immediate queueOrRunSelfDelete: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected immediate execution after SetDeferredExitHook(nil), calls=%d", calls.Load())
	}
}
