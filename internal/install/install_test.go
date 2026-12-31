package install

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type memPathStore struct {
	val string
}

func (m *memPathStore) Get() (string, error) { return m.val, nil }
func (m *memPathStore) Set(v string) error   { m.val = v; return nil }

func TestUserPathAddAndRemoveIdempotent(t *testing.T) {
	base := t.TempDir()
	existing := filepath.Join(base, "existing")
	nodeDir := filepath.Join(base, "agent-onboard", "node")
	npmDir := filepath.Join(base, "agent-onboard", "npm-global")

	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	store := &memPathStore{val: existing}
	added, err := PromoteUserPathEntries(store, []string{nodeDir, npmDir})
	if err != nil {
		t.Fatalf("AddUserPathEntries: %v", err)
	}
	if len(added) != 2 {
		t.Fatalf("expected 2 added entries, got %v", added)
	}

	// Second add should be idempotent.
	added2, err := PromoteUserPathEntries(store, []string{nodeDir})
	if err != nil {
		t.Fatalf("second AddUserPathEntries: %v", err)
	}
	if len(added2) != 0 {
		t.Fatalf("expected 0 added on repeat, got %v", added2)
	}

	if err := RemoveUserPathEntries(store, added); err != nil {
		t.Fatalf("RemoveUserPathEntries: %v", err)
	}
	if store.val != existing {
		t.Fatalf("after remove PATH = %q, want %q", store.val, existing)
	}
}

func TestNodeInstallerAndIndividualUninstallIsolated(t *testing.T) {
	// Build a fake portable Node zip archive.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("node-v22.14.0-win-x64/node.exe")
	_, _ = f1.Write([]byte("fake-node-exe"))
	f2, _ := zw.Create("node-v22.14.0-win-x64/npm.cmd")
	_, _ = f2.Write([]byte("fake-npm-cmd"))
	_ = zw.Close()

	zipBytes := zipBuf.Bytes()
	sum := sha256.Sum256(zipBytes)
	zipHash := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`[{"version":"v23.1.0","lts":false,"files":["win-x64-zip"]},{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n"))
		case "/v22.14.0/node-v22.14.0-win-x64.zip":
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "sysbin")
	st := state.New("0.1.0")
	pathStore := &memPathStore{val: existingPath}

	// Protect current process PATH across test.
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	nodeInst := &NodeInstaller{
		AppHome:       appHome,
		State:         st,
		MirrorBaseURL: srv.URL,
		HTTPClient:    srv.Client(),
		PathStore:     pathStore,
		TargetOS:      "windows",
		TargetArch:    "amd64",
		Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
			if strings.HasSuffix(name, "node.exe") && len(args) == 1 && args[0] == "-v" {
				return "v22.14.0\n", nil
			}
			return "", nil
		},
	}

	if err := nodeInst.Install(context.Background()); err != nil {
		t.Fatalf("NodeInstaller.Install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(RuntimeDir(appHome, "node"), "node.exe")); err != nil {
		t.Fatalf("expected extracted node.exe: %v", err)
	}
	if st.Runtimes["node"] == nil || st.Runtimes["node"].Version != "v22.14.0" {
		t.Fatalf("Runtimes[node] = %+v", st.Runtimes["node"])
	}

	// Install npm CLI via mocked runner (never touches real npm or host).
	var npmSawMirror bool
	npmInst := &NpmPackageInstaller{
		AppHome:     appHome,
		InstallDir:  ManagedInstallDir(appHome, "agents/alpha/npm"),
		PackageName: "@vendor/alpha-cli",
		BinaryName:  "alpha",
		AgentID:     "alpha",
		State:       st,
		NpmRegistry: "https://registry.npmmirror.com",
		PathStore:   pathStore,
		Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "install -g @vendor/alpha-cli") {
				if strings.Contains(joined, "--registry=https://registry.npmmirror.com") {
					npmSawMirror = true
				}
				return "added 1 package", nil
			}
			if strings.Contains(joined, "--version") {
				return "alpha-cli 0.174.0\n", nil
			}
			return "", nil
		},
	}
	if err := npmInst.Install(context.Background()); err != nil {
		t.Fatalf("NpmPackageInstaller.Install: %v", err)
	}
	if !npmSawMirror {
		t.Fatalf("expected npm CLI install to use npmmirror registry")
	}

	if err := UninstallTargetOnly(appHome, "alpha", st, UninstallOptions{PathStore: pathStore}); err != nil {
		t.Fatal(err)
	}
	if err := UninstallRuntimeOnly(appHome, "node", "", nil, st, UninstallOptions{PathStore: pathStore}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(RuntimeDir(appHome, "node")); !os.IsNotExist(err) {
		t.Fatalf("expected managed node dir removed")
	}
	if pathStore.val != existingPath {
		t.Fatalf("expected PATH restored cleanly, got %q want %q", pathStore.val, existingPath)
	}
}

func TestInstallRemovesPowerShellShimsForRestrictedPolicy(t *testing.T) {
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, body := range map[string]string{
		"node-v22.14.0-win-x64/node.exe":     "fake-node",
		"node-v22.14.0-win-x64/npm.cmd":      "fake-npm",
		"node-v22.14.0-win-x64/npm.ps1":      "ps1-shim",
		"node-v22.14.0-win-x64/npx.ps1":      "ps1-shim",
		"node-v22.14.0-win-x64/corepack.ps1": "ps1-shim",
	} {
		f, _ := zw.Create(name)
		_, _ = f.Write([]byte(body))
	}
	_ = zw.Close()

	zipBytes := zipBuf.Bytes()
	sum := sha256.Sum256(zipBytes)
	zipHash := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n"))
		case "/v22.14.0/node-v22.14.0-win-x64.zip":
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	appHome := t.TempDir()
	st := state.New("0.1.0")
	pathStore := &memPathStore{val: filepath.Join(t.TempDir(), "sysbin")}

	nodeInst := &NodeInstaller{
		AppHome:       appHome,
		State:         st,
		MirrorBaseURL: srv.URL,
		HTTPClient:    srv.Client(),
		PathStore:     pathStore,
		TargetOS:      "windows",
		TargetArch:    "amd64",
		Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			return "v22.14.0\n", nil
		},
	}
	if err := nodeInst.Install(context.Background()); err != nil {
		t.Fatalf("NodeInstaller.Install: %v", err)
	}
	for _, shim := range []string{"npm.ps1", "npx.ps1", "corepack.ps1"} {
		if _, err := os.Stat(filepath.Join(RuntimeDir(appHome, "node"), shim)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be deleted for default Restricted PowerShell", shim)
		}
	}
	if _, err := os.Stat(filepath.Join(RuntimeDir(appHome, "node"), "npm.cmd")); err != nil {
		t.Fatalf("expected npm.cmd to remain intact: %v", err)
	}

	npmGlobal := ManagedInstallDir(appHome, "agents/alpha/npm")
	npmInst := &NpmPackageInstaller{
		AppHome:     appHome,
		InstallDir:  npmGlobal,
		PackageName: "@vendor/alpha-cli",
		BinaryName:  "alpha",
		AgentID:     "alpha",
		State:       st,
		NpmRegistry: "https://registry.npmmirror.com",
		PathStore:   pathStore,
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				prefix := npmPrefixArg(args, npmGlobal)
				_ = os.WriteFile(filepath.Join(prefix, "alpha.ps1"), []byte("ps1-shim"), 0o644)
				_ = os.WriteFile(filepath.Join(prefix, "alpha.cmd"), []byte("cmd-shim"), 0o644)
				return "added 1 package", nil
			}
			return "alpha-cli 0.174.0\n", nil
		},
	}
	if err := npmInst.Install(context.Background()); err != nil {
		t.Fatalf("NpmPackageInstaller.Install: %v", err)
	}
	if os.PathSeparator == '\\' {
		if _, err := os.Stat(filepath.Join(npmGlobal, "alpha.ps1")); !os.IsNotExist(err) {
			t.Fatalf("expected alpha.ps1 removed on Windows")
		}
		if _, err := os.Stat(filepath.Join(npmGlobal, "alpha.cmd")); err != nil {
			t.Fatalf("expected alpha.cmd preserved on Windows: %v", err)
		}
	}
}

func TestNodeInstallerRejectsBadSHA256AndUnsupportedTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  node-v22.14.0-win-x64.zip\n"))
		case "/v22.14.0/node-v22.14.0-win-x64.zip":
			_, _ = w.Write([]byte("corrupted-zip-bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	origPath := filepath.Join(t.TempDir(), "orig")
	pathStore := &memPathStore{val: origPath}

	inst := &NodeInstaller{
		AppHome:       appHome,
		State:         state.New("0.1.0"),
		MirrorBaseURL: srv.URL,
		HTTPClient:    srv.Client(),
		PathStore:     pathStore,
		TargetOS:      "windows",
		TargetArch:    "amd64",
	}
	if err := inst.Install(context.Background()); err == nil {
		t.Fatalf("expected SHA-256 mismatch failure")
	}
	if _, err := os.Stat(RuntimeDir(appHome, "node")); !os.IsNotExist(err) {
		t.Fatalf("managed node dir must not exist after SHA-256 failure")
	}
	if pathStore.val != origPath {
		t.Fatalf("PATH must not be mutated on SHA-256 failure, got %q", pathStore.val)
	}

	// Unsupported OS and 32-bit arch errors.
	instFreeBSD := &NodeInstaller{AppHome: appHome, TargetOS: "freebsd", TargetArch: "amd64"}
	if err := instFreeBSD.Install(context.Background()); err == nil {
		t.Fatalf("expected unsupported OS error")
	}
	inst386 := &NodeInstaller{AppHome: appHome, TargetOS: "windows", TargetArch: "386"}
	if err := inst386.Install(context.Background()); err == nil {
		t.Fatalf("expected 32-bit arch error")
	}
}

func TestCheckPathShadowingAndUninstallPreservesLogs(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	sysDir := t.TempDir()
	olderUserDir := t.TempDir()
	managedDir := t.TempDir()
	binName := "fakeagenttool"
	if runtime.GOOS == "windows" {
		binName = "fakeagenttool.cmd"
	}
	for _, dir := range []string{sysDir, olderUserDir, managedDir} {
		if err := os.WriteFile(filepath.Join(dir, binName), []byte("echo tool\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	sep := string(os.PathListSeparator)

	// On Windows, new shells evaluate HKLM (machineStore) before HKCU (userStore).
	// On Unix, user rc files prepend userStore ahead of machineStore.
	_ = os.Setenv("PATH", managedDir+sep+sysDir)
	machineStore := &memPathStore{val: sysDir}
	userStore := &memPathStore{val: managedDir}
	shadow, shadowed := CheckPathShadowingWithStores("fakeagenttool", managedDir, machineStore, userStore)
	if runtime.GOOS == "windows" {
		if !shadowed || !strings.Contains(shadow, sysDir) {
			t.Fatalf("expected HKLM shadowing by %s even with mutated process PATH, got shadowed=%v shadow=%q", sysDir, shadowed, shadow)
		}
	} else {
		if shadowed {
			t.Fatalf("expected no shadowing on Unix when userStore prepends managedDir ahead of machineStore, got shadow=%q", shadow)
		}
	}

	// Empty HKLM, managedDir ahead of olderUserDir in HKCU -> not shadowed!
	if shadow, shadowed := CheckPathShadowingWithStores("fakeagenttool", managedDir, &memPathStore{}, &memPathStore{val: managedDir + sep + olderUserDir}); shadowed {
		t.Fatalf("expected no shadowing when managedDir is first in HKCU, got %q", shadow)
	}

	// Empty HKLM, olderUserDir ahead of managedDir in HKCU -> shadowed by olderUserDir!
	shadow, shadowed = CheckPathShadowingWithStores("fakeagenttool", managedDir, &memPathStore{}, &memPathStore{val: olderUserDir + sep + managedDir})
	if !shadowed || !strings.Contains(shadow, olderUserDir) {
		t.Fatalf("expected shadowing by %s, got shadowed=%v shadow=%q", olderUserDir, shadowed, shadow)
	}

	// DefaultMachinePathStore must be read-only.
	if err := DefaultMachinePathStore().Set("should-fail"); err == nil {
		t.Fatalf("expected DefaultMachinePathStore().Set to return read-only error")
	}

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	logDir := filepath.Join(appHome, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "run-1.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := state.New("0.1.0")
	if err := UninstallSelfOnly(appHome, st, UninstallOptions{PathStore: &memPathStore{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(logDir, "run-1.jsonl")); err != nil {
		t.Fatalf("self uninstall removed logs: %v", err)
	}
}

func TestPinNpmCmdToManagedNode(t *testing.T) {
	npmShim := strings.Join([]string{
		"@ECHO off",
		"GOTO start",
		":find_dp0",
		"SET dp0=%~dp0",
		"EXIT /b",
		":start",
		"SETLOCAL",
		"CALL :find_dp0",
		"",
		`IF EXIST "%dp0%\node.exe" (`,
		`  SET "_prog=%dp0%\node.exe"`,
		`) ELSE (`,
		`  SET "_prog=node"`,
		`  SET PATHEXT=%PATHEXT:;.JS;=;%`,
		`)`,
		"",
		`endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\node_modules\@vendor\alpha\bin\alpha.js" %*`,
		"",
	}, "\r\n")

	// 1. Symmetric layout (<appHome>\agents\alpha\npm\alpha.cmd + <appHome>\runtimes\node) emits pure ASCII relative %dp0%..\..\..\runtimes\node\node.exe.
	appHome := filepath.Join(t.TempDir(), "测试)dir!OS!1 & a^b 100%")
	npmDir := ManagedInstallDir(appHome, "agents/alpha/npm")
	nodeDir := RuntimeDir(appHome, "node")
	if err := os.MkdirAll(npmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	siblingCmd := filepath.Join(npmDir, "alpha.cmd")
	if err := os.WriteFile(siblingCmd, []byte(npmShim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PinNpmCmdToManagedNode(siblingCmd, nodeDir); err != nil {
		t.Fatalf("PinNpmCmdToManagedNode (sibling): %v", err)
	}
	siblingFirstRaw, err := os.ReadFile(siblingCmd)
	if err != nil {
		t.Fatal(err)
	}
	siblingFirst := string(siblingFirstRaw)
	for i := 0; i < len(siblingFirst); i++ {
		if siblingFirst[i] >= 0x80 {
			t.Fatalf("sibling patched alpha.cmd must be pure 7-bit ASCII, got:\n%s", siblingFirst)
		}
	}
	for _, want := range []string{
		"SETLOCAL DISABLEDELAYEDEXPANSION\r\n",
		"SET \"dp0=%~dp0\"\r\n",
		managedNodeShimMarker + "\r\n",
		`%dp0%..\..\..\runtimes\node\node.exe`,
		`"%dp0%\node_modules\@vendor\alpha\bin\alpha.js" %*`,
	} {
		if !strings.Contains(siblingFirst, want) {
			t.Fatalf("sibling patched alpha.cmd missing %q:\n%s", want, siblingFirst)
		}
	}

	// Re-running with same sibling path must be byte-for-byte idempotent.
	if err := PinNpmCmdToManagedNode(siblingCmd, nodeDir); err != nil {
		t.Fatalf("second PinNpmCmdToManagedNode (sibling): %v", err)
	}
	siblingSecondRaw, _ := os.ReadFile(siblingCmd)
	if string(siblingSecondRaw) != siblingFirst {
		t.Fatalf("sibling PinNpmCmdToManagedNode not byte-idempotent:\nfirst:\n%s\nsecond:\n%s", siblingFirst, string(siblingSecondRaw))
	}

	// 2. Non-sibling fallback must NOT climb to drive root via ..\..\..; doubles '%' in absolute path.
	dir := t.TempDir()
	cmdPath := filepath.Join(dir, "alpha.cmd")
	if err := os.WriteFile(cmdPath, []byte(npmShim), 0o755); err != nil {
		t.Fatal(err)
	}
	managedDir := `C:\Users\alice 100%\AppData\Local\agent-onboard\node`
	if err := PinNpmCmdToManagedNode(cmdPath, managedDir); err != nil {
		t.Fatalf("PinNpmCmdToManagedNode (non-sibling): %v", err)
	}
	firstRaw, err := os.ReadFile(cmdPath)
	if err != nil {
		t.Fatal(err)
	}
	first := string(firstRaw)
	wantEscaped := `C:\Users\alice 100%%\AppData\Local\agent-onboard\node\node.exe`
	if !strings.Contains(first, wantEscaped) {
		t.Fatalf("non-sibling patched alpha.cmd missing escaped absolute node path:\n%s", first)
	}
	if strings.Contains(first, `..\..\`) {
		t.Fatalf("non-sibling patched alpha.cmd must not emit multi-level relative traversal:\n%s", first)
	}

	// Re-running with same path must be byte-for-byte idempotent.
	if err := PinNpmCmdToManagedNode(cmdPath, managedDir); err != nil {
		t.Fatalf("second PinNpmCmdToManagedNode: %v", err)
	}
	secondRaw, _ := os.ReadFile(cmdPath)
	if string(secondRaw) != first {
		t.Fatalf("PinNpmCmdToManagedNode not idempotent:\nfirst:\n%s\nsecond:\n%s", first, string(secondRaw))
	}

	// Re-running with a different managedNodeDir updates the single V3 block without duplication.
	newDir := `D:\portable\node`
	if err := PinNpmCmdToManagedNode(cmdPath, newDir); err != nil {
		t.Fatalf("update PinNpmCmdToManagedNode: %v", err)
	}
	thirdRaw, _ := os.ReadFile(cmdPath)
	third := string(thirdRaw)
	if strings.Count(third, managedNodeShimMarker+"\r\n") != 1 {
		t.Fatalf("expected exactly 1 managed node marker after update, got:\n%s", third)
	}
	if !strings.Contains(third, `D:\portable\node\node.exe`) || strings.Contains(third, `alice 100%%`) {
		t.Fatalf("expected updated managed node path, got:\n%s", third)
	}

	// 3. Legacy-to-V3 migration cleanly strips the old legacy pin block and upgrades boilerplate.
	legacyCmd := filepath.Join(npmDir, "alpha-legacy.cmd")
	legacyContent := strings.Join([]string{
		"@ECHO off",
		"GOTO start",
		":find_dp0",
		"SET dp0=%~dp0",
		"EXIT /b",
		":start",
		"SETLOCAL",
		"CALL :find_dp0",
		"",
		`IF EXIST "%dp0%\node.exe" (`,
		`  SET "_prog=%dp0%\node.exe"`,
		`) ELSE (`,
		`  SET "_prog=node"`,
		`  SET PATHEXT=%PATHEXT:;.JS;=;%`,
		`)`,
		"",
		managedNodeShimMarker,
		`IF /I "%_prog%"=="node" IF EXIST "C:\old\node\node.exe" (SET "_prog=C:\old\node\node.exe")`,
		`endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\node_modules\@vendor\alpha\bin\alpha.js" %*`,
		"",
	}, "\r\n")
	if err := os.WriteFile(legacyCmd, []byte(legacyContent), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PinNpmCmdToManagedNode(legacyCmd, nodeDir); err != nil {
		t.Fatalf("legacy upgrade PinNpmCmdToManagedNode: %v", err)
	}
	upgradedRaw, _ := os.ReadFile(legacyCmd)
	upgraded := string(upgradedRaw)
	if strings.Contains(upgraded, `C:\old\node\node.exe`) || strings.Contains(upgraded, `(SET "_prog=`) {
		t.Fatalf("legacy pin block was not stripped:\n%s", upgraded)
	}
	if upgraded != siblingFirst {
		t.Fatalf("legacy-to-V3 upgraded script should match fresh V3 output:\nupgraded:\n%s\nwant:\n%s", upgraded, siblingFirst)
	}

	// 4. Unrecognized custom script is left untouched.
	customPath := filepath.Join(dir, "custom.cmd")
	if err := os.WriteFile(customPath, []byte("@echo custom\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PinNpmCmdToManagedNode(customPath, newDir); err != nil {
		t.Fatalf("custom PinNpmCmdToManagedNode: %v", err)
	}
	customAfter, _ := os.ReadFile(customPath)
	if string(customAfter) != "@echo custom\r\n" {
		t.Fatalf("custom script should not be modified, got %q", string(customAfter))
	}
}

func TestResolveInstalledBinaryPrefersExeOverCmd(t *testing.T) {
	binDir := t.TempDir()
	inst := &NpmPackageInstaller{BinaryName: "alpha"}

	cmdPath := filepath.Join(binDir, "alpha.cmd")
	if err := os.WriteFile(cmdPath, []byte("@echo cmd\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if got := inst.resolveInstalledBinary(binDir); got != cmdPath {
			t.Fatalf("resolveInstalledBinary with only alpha.cmd = %q, want %q", got, cmdPath)
		}
		exePath := filepath.Join(binDir, "alpha.exe")
		if err := os.WriteFile(exePath, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := inst.resolveInstalledBinary(binDir); got != exePath {
			t.Fatalf("resolveInstalledBinary with alpha.exe + alpha.cmd = %q, want %q", got, exePath)
		}
	} else {
		want := filepath.Join(binDir, "alpha")
		if got := inst.resolveInstalledBinary(binDir); got != want {
			t.Fatalf("resolveInstalledBinary on unix = %q, want %q", got, want)
		}
	}
}

func TestNpmInstallerDirectNodeNpmCliAndIsolation(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	// Case 1: Managed AppHome\node\node.exe + npm-cli.js -> invoked directly (bypassing cmd.exe),
	// with isolated empty.npmrc and npm-cache in extraEnv.
	appHome := t.TempDir()
	managedNodeDir := RuntimeDir(appHome, "node")
	managedNodeExe := filepath.Join(managedNodeDir, "node.exe")
	managedNpmCli := filepath.Join(managedNodeDir, "node_modules", "npm", "bin", "npm-cli.js")
	if err := os.MkdirAll(filepath.Dir(managedNpmCli), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedNodeExe, []byte("fake-node"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedNpmCli, []byte("fake-npm-cli"), 0o644); err != nil {
		t.Fatal(err)
	}

	st := state.New("0.2.0")
	st.EnsureRuntime("node").InstallDir = managedNodeDir
	var gotCmd string
	var gotArgs []string
	var gotEnv []string

	npmInst := &NpmPackageInstaller{
		AppHome:     appHome,
		InstallDir:  ManagedInstallDir(appHome, "agents/alpha/npm"),
		PackageName: "@vendor/alpha",
		BinaryName:  "alpha",
		AgentID:     "alpha",
		State:       st,
		NpmRegistry: "https://registry.npmmirror.com",
		PathStore:   &memPathStore{},
		Runner: func(_ context.Context, name string, args []string, extraEnv []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				gotCmd = name
				gotArgs = append([]string{}, args...)
				gotEnv = append([]string{}, extraEnv...)
				// Verify npm-cache exists during npm install and simulate a downloaded tarball inside it.
				cacheDir := filepath.Join(appHome, "cache", "npm-cache")
				if info, statErr := os.Stat(cacheDir); statErr != nil || !info.IsDir() {
					return "", errors.New("expected npm-cache dir during install")
				}
				_ = os.WriteFile(filepath.Join(cacheDir, "dummy.tgz"), []byte("tarball"), 0o600)
				if runtime.GOOS == "windows" {
					alphaDir := npmPrefixArg(args, ManagedInstallDir(appHome, "agents/alpha/npm"))
					_ = os.WriteFile(filepath.Join(alphaDir, "alpha.ps1"), []byte("ps1"), 0o644)
					_ = os.WriteFile(filepath.Join(alphaDir, "alpha.cmd"), []byte("@ECHO off\r\nSET dp0=%~dp0\r\nSETLOCAL\r\nIF EXIST \"%dp0%\\node.exe\" (\r\n  SET \"_prog=%dp0%\\node.exe\"\r\n) ELSE (\r\n  SET \"_prog=node\"\r\n)\r\nendLocal & \"%_prog%\" \"%dp0%\\node_modules\\@vendor\\alpha\\bin\\alpha.js\" %*\r\n"), 0o755)
				}
				return "added 1 package", nil
			}
			return "alpha-cli 0.174.0\n", nil
		},
	}
	if err := npmInst.Install(context.Background()); err != nil {
		t.Fatalf("NpmPackageInstaller.Install (managed direct): %v", err)
	}
	if gotCmd != managedNodeExe {
		t.Fatalf("expected direct node.exe %q, got %q", managedNodeExe, gotCmd)
	}
	if len(gotArgs) == 0 || gotArgs[0] != managedNpmCli {
		t.Fatalf("expected args[0] = npm-cli.js %q, got %v", managedNpmCli, gotArgs)
	}
	wantNpmrc := "npm_config_userconfig=" + filepath.Join(appHome, "cache", "empty.npmrc")
	wantCache := "npm_config_cache=" + filepath.Join(appHome, "cache", "npm-cache")
	joinedEnv := strings.Join(gotEnv, "\n")
	if !strings.Contains(joinedEnv, wantNpmrc) || !strings.Contains(joinedEnv, wantCache) {
		t.Fatalf("expected isolated npmrc & cache env, got:\n%s", joinedEnv)
	}
	info, err := os.Stat(filepath.Join(appHome, "cache", "empty.npmrc"))
	if err != nil || info.Size() != 0 {
		t.Fatalf("expected empty.npmrc to exist and be 0 bytes, err=%v info=%v", err, info)
	}
	if _, err := os.Stat(filepath.Join(appHome, "cache", "npm-cache")); !os.IsNotExist(err) {
		t.Fatalf("expected npm-cache cleaned up after install, stat err=%v", err)
	}
	if runtime.GOOS == "windows" {
		patchedCmd, err := os.ReadFile(filepath.Join(ManagedInstallDir(appHome, "agents/alpha/npm"), "alpha.cmd"))
		if err != nil {
			t.Fatalf("read alpha.cmd: %v", err)
		}
		if !strings.Contains(string(patchedCmd), `%dp0%..\..\..\runtimes\node\node.exe`) {
			t.Fatalf("expected alpha.cmd pinned to symmetric relative managed node, got:\n%s", string(patchedCmd))
		}
	}

	// Case 2: System node + sibling npm-cli.js (when no managed AppHome\node exists).
	sysAppHome := t.TempDir()
	sysNodeDir := t.TempDir()
	sysNodeExe := filepath.Join(sysNodeDir, "node.exe")
	sysNpmCli := filepath.Join(sysNodeDir, "node_modules", "npm", "bin", "npm-cli.js")
	if err := os.MkdirAll(filepath.Dir(sysNpmCli), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(sysNodeExe, []byte("sys-node"), 0o755)
	_ = os.WriteFile(sysNpmCli, []byte("sys-npm-cli"), 0o644)

	npmSys := &NpmPackageInstaller{
		AppHome: sysAppHome,
		LookPath: func(file string) (string, error) {
			if file == "node" {
				return sysNodeExe, nil
			}
			return "", errors.New("not found")
		},
	}
	cmdBin, prefixArgs, err := npmSys.findNpmCommand()
	if err != nil {
		t.Fatalf("findNpmCommand (sys node): %v", err)
	}
	if cmdBin != sysNodeExe || len(prefixArgs) != 1 || prefixArgs[0] != sysNpmCli {
		t.Fatalf("expected sys node + npm-cli.js, got bin=%q prefix=%v", cmdBin, prefixArgs)
	}

	// Case 3: Fallback to npm.cmd / npm when npm-cli.js cannot be found.
	fallbackDir := t.TempDir()
	fallbackNpm := filepath.Join(fallbackDir, "npm.cmd")
	_ = os.WriteFile(fallbackNpm, []byte("npm"), 0o755)
	npmFallback := &NpmPackageInstaller{
		AppHome: t.TempDir(),
		LookPath: func(file string) (string, error) {
			if file == "npm" {
				return fallbackNpm, nil
			}
			return "", errors.New("not found")
		},
	}
	cmdBin, prefixArgs, err = npmFallback.findNpmCommand()
	if err != nil {
		t.Fatalf("findNpmCommand (fallback): %v", err)
	}
	if cmdBin != fallbackNpm || len(prefixArgs) != 0 {
		t.Fatalf("expected fallback npm %q with no prefix args, got bin=%q prefix=%v", fallbackNpm, cmdBin, prefixArgs)
	}
}

func TestNodeInstallerMultiMirrorFailoverAndExplicitNoFailover(t *testing.T) {
	origTextDelay := fetchTextRetryDelay
	origDLDelay := download.RetryBaseDelay
	fetchTextRetryDelay = time.Millisecond
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() {
		fetchTextRetryDelay = origTextDelay
		download.RetryBaseDelay = origDLDelay
	})

	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("node-v22.14.0-win-x64/node.exe")
	_, _ = f1.Write([]byte("good-node-from-m3"))
	_ = zw.Close()
	zipBytes := zipBuf.Bytes()
	sum := sha256.Sum256(zipBytes)
	zipHash := hex.EncodeToString(sum[:])

	var m1Hits, m2ZipHits, m3Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m1/index.json":
			m1Hits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case "/m2/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/m2/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n"))
		case "/m2/v22.14.0/node-v22.14.0-win-x64.zip":
			m2ZipHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "/m3/index.json":
			m3Hits.Add(1)
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/m3/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n"))
		case "/m3/v22.14.0/node-v22.14.0-win-x64.zip":
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Multi-mirror failover: m1 fails index (3 retries), m2 fails zip, m3 succeeds.
	appHome := t.TempDir()
	st := state.New("0.1.0")
	inst := &NodeInstaller{
		AppHome:    appHome,
		State:      st,
		Mirrors:    []string{srv.URL + "/m1", srv.URL + "/m2", srv.URL + "/m3"},
		HTTPClient: srv.Client(),
		PathStore:  &memPathStore{},
		TargetOS:   "windows",
		TargetArch: "amd64",
		Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			return "v22.14.0\n", nil
		},
	}
	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("expected failover to m3 to succeed, got: %v", err)
	}
	if m1Hits.Load() != 3 {
		t.Fatalf("expected 3 retry attempts against m1 index.json, got %d", m1Hits.Load())
	}
	if m2ZipHits.Load() < 1 || m3Hits.Load() != 1 {
		t.Fatalf("expected m2 zip attempt and m3 success, got m2Zip=%d m3=%d", m2ZipHits.Load(), m3Hits.Load())
	}

	// 2. Explicit MirrorBaseURL must NOT silently fail over to Mirrors/DefaultNodeMirrors.
	m1Hits.Store(0)
	m3Hits.Store(0)
	explicitInst := &NodeInstaller{
		AppHome:       t.TempDir(),
		State:         state.New("0.1.0"),
		MirrorBaseURL: srv.URL + "/m1",
		Mirrors:       []string{srv.URL + "/m3"},
		HTTPClient:    srv.Client(),
		PathStore:     &memPathStore{},
		TargetOS:      "windows",
		TargetArch:    "amd64",
	}
	if err := explicitInst.Install(context.Background()); err == nil {
		t.Fatalf("expected explicit MirrorBaseURL failure without failover")
	}
	if m3Hits.Load() != 0 {
		t.Fatalf("explicit MirrorBaseURL must never fail over to other mirrors, got m3Hits=%d", m3Hits.Load())
	}
}

func TestNpmInstallerMultiRegistryFailoverAndExplicitNoFailover(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	_ = os.MkdirAll(nodeDir, 0o755)
	_ = os.WriteFile(filepath.Join(nodeDir, "npm.cmd"), []byte("npm"), 0o755)

	// 1. Multi-registry failover succeeds on 3rd registry.
	var tried []string
	inst := &NpmPackageInstaller{
		AppHome:       appHome,
		PackageName:   "@vendor/alpha",
		BinaryName:    "alpha",
		AgentID:       "alpha",
		State:         state.New("0.1.0"),
		NpmRegistries: []string{"https://r1.example", "https://r2.example", "https://r3.example"},
		PathStore:     &memPathStore{},
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "--version") {
				return "0.174.0\n", nil
			}
			for _, a := range args {
				if strings.HasPrefix(a, "--registry=") {
					reg := strings.TrimPrefix(a, "--registry=")
					tried = append(tried, reg)
					if reg != "https://r3.example" {
						return "npm ERR! network timeout", errors.New("exit status 1")
					}
				}
			}
			return "added 1 package", nil
		},
	}
	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("expected registry failover to r3 to succeed, got: %v", err)
	}
	if strings.Join(tried, ",") != "https://r1.example,https://r2.example,https://r3.example" {
		t.Fatalf("unexpected registry attempt order: %v", tried)
	}

	// 2. All fail -> combined UserError with redacted stderr (no plaintext secret leak).
	secret := "sk-npm-leak-secret-1234567890"
	instAllFail := &NpmPackageInstaller{
		AppHome:       appHome,
		PackageName:   "@vendor/alpha",
		BinaryName:    "alpha",
		AgentID:       "alpha",
		State:         state.New("0.1.0"),
		NpmRegistries: []string{"https://r1.example", "https://r2.example"},
		PathStore:     &memPathStore{},
		Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			return "npm ERR! 401 auth Bearer " + secret, errors.New("exit status 1")
		},
	}
	err := instAllFail.Install(context.Background())
	if err == nil {
		t.Fatalf("expected failure when all registries fail")
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error output leaked secret: %s", err.Error())
	}

	// 3. Explicit NpmRegistry must NOT fail over to NpmRegistries.
	tried = nil
	instExplicit := &NpmPackageInstaller{
		AppHome:       appHome,
		PackageName:   "@vendor/alpha",
		BinaryName:    "alpha",
		AgentID:       "alpha",
		State:         state.New("0.1.0"),
		NpmRegistry:   "https://custom.only",
		NpmRegistries: []string{"https://r3.example"},
		PathStore:     &memPathStore{},
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			for _, a := range args {
				if strings.HasPrefix(a, "--registry=") {
					tried = append(tried, strings.TrimPrefix(a, "--registry="))
				}
			}
			return "fail", errors.New("exit status 1")
		},
	}
	if err := instExplicit.Install(context.Background()); err == nil {
		t.Fatalf("expected explicit NpmRegistry failure")
	}
	if len(tried) != 1 || tried[0] != "https://custom.only" {
		t.Fatalf("explicit NpmRegistry must not fail over, tried=%v", tried)
	}
}

func TestNodeAtomicDirectorySwapAndRollback(t *testing.T) {
	base := t.TempDir()
	nodeDir := filepath.Join(base, "node")
	stageDir := filepath.Join(base, "node.staging")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "old.txt"), []byte("working-v20"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "new.txt"), []byte("staged-v22"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Inject failure when moving stageDir -> nodeDir: must roll back node.old -> nodeDir!
	err := replaceDirectoryAtomically(stageDir, nodeDir, func(oldpath, newpath string) error {
		if oldpath == stageDir && newpath == nodeDir {
			return errors.New("simulated AV lock on stage rename")
		}
		return os.Rename(oldpath, newpath)
	})
	if err == nil {
		t.Fatalf("expected swap error on injected rename failure")
	}
	gotOld, readErr := os.ReadFile(filepath.Join(nodeDir, "old.txt"))
	if readErr != nil || string(gotOld) != "working-v20" {
		t.Fatalf("expected original nodeDir rolled back intact, err=%v content=%q", readErr, string(gotOld))
	}
	if _, statErr := os.Stat(nodeDir + ".old"); !os.IsNotExist(statErr) {
		t.Fatalf("expected node.old restored back to nodeDir")
	}

	// 2. Normal atomic swap replaces nodeDir and removes node.old cleanly.
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "new.txt"), []byte("staged-v22"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replaceDirectoryAtomically(stageDir, nodeDir, fsutil.RenameWithRetry); err != nil {
		t.Fatalf("replaceDirectoryAtomically: %v", err)
	}
	gotNew, readErr := os.ReadFile(filepath.Join(nodeDir, "new.txt"))
	if readErr != nil || string(gotNew) != "staged-v22" {
		t.Fatalf("expected swapped new.txt, err=%v content=%q", readErr, string(gotNew))
	}
	if _, statErr := os.Stat(filepath.Join(nodeDir, "old.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("old.txt should not exist after successful swap")
	}
	if _, statErr := os.Stat(nodeDir + ".old"); !os.IsNotExist(statErr) {
		t.Fatalf("node.old should be cleaned up after successful swap")
	}
}

func TestSelfInstallCleanupAndUninstallDirectAndDeferred(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetExe := filepath.Join(binDir, "agent-onboard.exe")
	if err := os.WriteFile(targetExe, []byte("v2-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	existingPath := filepath.Join(t.TempDir(), "existing")
	pathStore := &memPathStore{val: existingPath + string(os.PathListSeparator) + binDir}
	st := state.New("0.1.0")

	// CleanupStaleOldBinaries removes leftover .old files and node/pwsh .old dirs.
	staleBinOld := targetExe + ".old"
	staleNodeOld := RuntimeDir(appHome, "node") + ".old"
	stalePwshOld := RuntimeDir(appHome, "pwsh") + ".old"
	_ = os.WriteFile(staleBinOld, []byte("old"), 0o644)
	_ = os.MkdirAll(staleNodeOld, 0o755)
	_ = os.MkdirAll(stalePwshOld, 0o755)
	CleanupStaleOldBinaries(appHome, targetExe)
	if _, err := os.Stat(staleBinOld); !os.IsNotExist(err) {
		t.Fatalf("expected stale bin .old cleaned up")
	}
	if _, err := os.Stat(stalePwshOld); !os.IsNotExist(err) {
		t.Fatalf("expected stale pwsh .old cleaned up")
	}
	if _, err := os.Stat(staleNodeOld); !os.IsNotExist(err) {
		t.Fatalf("expected stale node.old cleaned up")
	}

	_ = os.MkdirAll(filepath.Join(appHome, "cache"), 0o755)
	_ = os.WriteFile(filepath.Join(appHome, "state.json"), []byte("{}"), 0o600)
	var deferredCalled bool
	var gotExe, gotBin, gotHome string
	if err := UninstallSelfOnly(appHome, st, UninstallOptions{
		PathStore:  pathStore,
		CurrentExe: targetExe,
		DeferredSelfDelete: func(exePath, bDir, aHome string) error {
			deferredCalled = true
			gotExe, gotBin, gotHome = exePath, bDir, aHome
			if _, err := os.Stat(filepath.Join(appHome, "cache")); err != nil {
				t.Errorf("cache must be preserved: %v", err)
			}
			if _, err := os.Stat(filepath.Join(appHome, "state.json")); !os.IsNotExist(err) {
				t.Errorf("state.json must be removed before deferred self-delete")
			}
			if pathStore.val != existingPath {
				t.Errorf("PATH must be restored before deferred self-delete, got %q", pathStore.val)
			}
			return nil
		},
	}); err != nil {
		t.Fatalf("UninstallSelfOnly (deferred): %v", err)
	}
	if !deferredCalled || gotExe != targetExe || gotBin != binDir || gotHome != appHome {
		t.Fatalf("unexpected deferred self-delete call: called=%v exe=%q bin=%q home=%q", deferredCalled, gotExe, gotBin, gotHome)
	}

	stDirect := state.New("0.1.0")
	stDirect.SelfBinDir = binDir
	deferredCalled = false
	if err := UninstallSelfOnly(appHome, stDirect, UninstallOptions{
		PathStore:  pathStore,
		CurrentExe: filepath.Join(t.TempDir(), "agent-onboard.test.exe"),
		DeferredSelfDelete: func(string, string, string) error {
			deferredCalled = true
			return nil
		},
	}); err != nil {
		t.Fatalf("UninstallSelfOnly (direct): %v", err)
	}
	if deferredCalled {
		t.Fatalf("deferred self-delete must not run when uninstalling from outside binDir")
	}
	if _, err := os.Stat(binDir); !os.IsNotExist(err) {
		t.Fatalf("expected binDir removed directly")
	}
	if _, err := os.Stat(filepath.Join(appHome, "cache")); err != nil {
		t.Fatal(err)
	}
}

func TestNpmPackageInstallerProxyEnvPropagation(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	runWithProxy := func(t *testing.T, proxyCfg netutil.ProxyConfig) []string {
		t.Helper()
		appHome := t.TempDir()
		nodeDir := RuntimeDir(appHome, "node")
		npmCliDir := filepath.Join(nodeDir, "node_modules", "npm", "bin")
		if err := os.MkdirAll(npmCliDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("fake"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(npmCliDir, "npm-cli.js"), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}

		var capturedEnv []string
		inst := &NpmPackageInstaller{
			AppHome:     appHome,
			PackageName: "@vendor/alpha",
			BinaryName:  "alpha",
			AgentID:     "alpha",
			State:       state.New("0.1.0"),
			NpmRegistry: "https://registry.npmmirror.com",
			ProxyConfig: &proxyCfg,
			PathStore:   &memPathStore{val: filepath.Join(t.TempDir(), "sysbin")},
			Runner: func(_ context.Context, _ string, args []string, extraEnv []string) (string, error) {
				if strings.Contains(strings.Join(args, " "), "install -g") {
					capturedEnv = append([]string(nil), extraEnv...)
					return "added 1 package", nil
				}
				return "alpha-cli 0.174.0\n", nil
			},
		}
		if err := inst.Install(context.Background()); err != nil {
			t.Fatalf("Install failed: %v", err)
		}
		return capturedEnv
	}

	// 1. Alive WinINET proxy must inject HTTP_PROXY, HTTPS_PROXY, and NO_PROXY into npm child env.
	aliveEnv := runWithProxy(t, netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINET,
		Source:      "wininet",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		Bypass:      "<local>;*.corp.local",
		Alive:       true,
		ProbeTarget: "127.0.0.1:7890",
	})
	joinedAlive := strings.Join(aliveEnv, "\n")
	if !strings.Contains(joinedAlive, "HTTP_PROXY=http://127.0.0.1:7890") ||
		!strings.Contains(joinedAlive, "HTTPS_PROXY=http://127.0.0.1:7890") ||
		!strings.Contains(joinedAlive, "NO_PROXY=") {
		t.Fatalf("expected ChildProxyEnv entries for alive WinINET proxy, got:\n%s", joinedAlive)
	}

	// 2. Dead zombie WinINET proxy must NOT inject HTTP_PROXY / HTTPS_PROXY into npm child env.
	deadEnv := runWithProxy(t, netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINETDead,
		Source:      "direct",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		Alive:       false,
		ProbeTarget: "127.0.0.1:7890",
		Warning:     "dead proxy",
	})
	for _, kv := range deadEnv {
		if strings.HasPrefix(kv, "HTTP_PROXY=") || strings.HasPrefix(kv, "HTTPS_PROXY=") || strings.HasPrefix(kv, "NO_PROXY=") {
			t.Fatalf("dead WinINET proxy must not pass proxy env to npm, found %q", kv)
		}
	}
}

func TestNpmPackageInstallerAndIndependentUninstalls(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	appHome := filepath.Join(t.TempDir(), "测试appHome")
	nodeDir := RuntimeDir(appHome, "node")
	if err := os.MkdirAll(filepath.Join(nodeDir, "node_modules", "npm", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("fake-node"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "node_modules", "npm", "bin", "npm-cli.js"), []byte("fake-npm"), 0o644); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	existingPath := filepath.Join(t.TempDir(), "sysbin")
	pathStore := &memPathStore{val: existingPath}
	st := state.New("0.2.0")
	rt := st.EnsureRuntime("node")
	rt.InstallDir = nodeDir
	rt.Version = "v22.14.0"
	st.AddRuntimePathEntry("node", nodeDir)
	st.SelfBinDir = binDir
	st.AddSelfPathEntry(binDir)
	_, _ = PromoteUserPathEntries(pathStore, []string{nodeDir, binDir})

	npmShim := func(pkgJS string) string {
		return strings.Join([]string{
			"@ECHO off",
			"GOTO start",
			":find_dp0",
			"SET dp0=%~dp0",
			"EXIT /b",
			":start",
			"SETLOCAL",
			"CALL :find_dp0",
			"",
			`IF EXIST "%dp0%\node.exe" (`,
			`  SET "_prog=%dp0%\node.exe"`,
			`) ELSE (`,
			`  SET "_prog=node"`,
			`  SET PATHEXT=%PATHEXT:;.JS;=;%`,
			`)`,
			"",
			`endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "` + pkgJS + `" %*`,
			"",
		}, "\r\n")
	}

	// 1. Install primary CLI into <appHome>/agents/alpha/npm
	alphaDir := ManagedInstallDir(appHome, "agents/alpha/npm")
	alphaInst := &NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     alphaDir,
		PackageName:    "@vendor/alpha-cli",
		BinaryName:     "alpha",
		DisplayNameStr: "Alpha CLI",
		AgentID:        "alpha",
		State:          st,
		NpmRegistry:    "https://registry.npmmirror.com",
		PathStore:      pathStore,
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				if runtime.GOOS == "windows" {
					prefix := npmPrefixArg(args, alphaDir)
					_ = os.WriteFile(filepath.Join(prefix, "alpha.cmd"), []byte(npmShim(`%dp0%\node_modules\@vendor\alpha-cli\bin\alpha.js`)), 0o755)
				}
				return "added 1 package", nil
			}
			return "alpha 0.174.0\n", nil
		},
	}
	if err := alphaInst.Install(context.Background()); err != nil {
		t.Fatalf("alpha install: %v", err)
	}

	// 2. Install Claude CLI into <appHome>/agents/claude/npm via NpmPackageInstaller
	claudeDir := ManagedInstallDir(appHome, "agents/claude/npm")
	claudeInst := &NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     claudeDir,
		PackageName:    "@anthropic-ai/claude-code",
		BinaryName:     "claude",
		DisplayNameStr: "Claude Code CLI",
		AgentID:        "claude",
		State:          st,
		NpmRegistry:    "https://registry.npmmirror.com",
		PathStore:      pathStore,
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				if runtime.GOOS == "windows" {
					prefix := npmPrefixArg(args, claudeDir)
					_ = os.WriteFile(filepath.Join(prefix, "claude.ps1"), []byte("ps1"), 0o644)
					_ = os.WriteFile(filepath.Join(prefix, "claude.cmd"), []byte(npmShim(`%dp0%\node_modules\@anthropic-ai\claude-code\cli.js`)), 0o755)
				}
				return "added 1 package", nil
			}
			return "1.0.0 (Claude Code)\n", nil
		},
	}
	if err := claudeInst.Install(context.Background()); err != nil {
		t.Fatalf("claude install: %v", err)
	}
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(filepath.Join(claudeDir, "claude.ps1")); !os.IsNotExist(err) {
			t.Fatalf("expected claude.ps1 removed on Windows")
		}
		patched, err := os.ReadFile(filepath.Join(claudeDir, "claude.cmd"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(patched), `%dp0%..\..\..\runtimes\node\node.exe`) {
			t.Fatalf("expected relative managed node pin for claude.cmd, got:\n%s", string(patched))
		}
	}
	if len(st.Targets) != 2 {
		t.Fatalf("expected 2 managed targets [alpha, claude], got %v", st.Targets)
	}

	// 3. Uninstall ONLY alpha -> shared Node & Claude MUST survive!
	if err := UninstallTargetOnly(appHome, "alpha", st, UninstallOptions{PathStore: pathStore}); err != nil {
		t.Fatalf("UninstallTargetOnly(alpha): %v", err)
	}
	if _, err := os.Stat(alphaDir); !os.IsNotExist(err) {
		t.Fatalf("expected alpha dir removed")
	}
	if _, err := os.Stat(nodeDir); err != nil {
		t.Fatalf("expected shared node preserved while claude uses it: %v", err)
	}
	if _, err := os.Stat(claudeDir); err != nil {
		t.Fatalf("expected claude dir preserved: %v", err)
	}
	if strings.Contains(pathStore.val, alphaDir) {
		t.Fatalf("expected alpha PATH removed, got %q", pathStore.val)
	}
	if !strings.Contains(pathStore.val, nodeDir) || !strings.Contains(pathStore.val, claudeDir) {
		t.Fatalf("expected node & claude PATH preserved, got %q", pathStore.val)
	}

	if err := UninstallTargetOnly(appHome, "claude", st, UninstallOptions{PathStore: pathStore}); err != nil {
		t.Fatalf("UninstallTargetOnly(claude): %v", err)
	}
	if _, err := os.Stat(claudeDir); !os.IsNotExist(err) {
		t.Fatalf("expected claude dir removed")
	}
	if _, err := os.Stat(nodeDir); err != nil {
		t.Fatalf("expected shared node preserved after single-target UninstallTargetOnly: %v", err)
	}
	if err := UninstallRuntimeOnly(appHome, "node", "", nil, st, UninstallOptions{PathStore: pathStore}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pathStore.val, binDir) {
		t.Fatal("uninstalling Node removed agent-onboard from PATH")
	}
	if err := UninstallSelfOnly(appHome, st, UninstallOptions{PathStore: pathStore}); err != nil {
		t.Fatal(err)
	}
	if pathStore.val != existingPath {
		t.Fatalf("expected PATH restored to %q, got %q", existingPath, pathStore.val)
	}
	if _, err := os.Stat(nodeDir); !os.IsNotExist(err) {
		t.Fatal("expected explicit node removal")
	}

	if got := ManagedInstallDir(appHome, "npm-global"); got != filepath.Join(appHome, "npm-global") {
		t.Fatalf("ManagedInstallDir(npm-global) = %q", got)
	}
	if got := ManagedInstallDir(appHome, "agents/claude/npm"); got != filepath.Join(appHome, "agents", "claude", "npm") {
		t.Fatalf("ManagedInstallDir(agents/claude/npm) = %q", got)
	}
	if got := ManagedInstallDir(appHome, "agents/gemini/npm"); got != filepath.Join(appHome, "agents", "gemini", "npm") {
		t.Fatalf("ManagedInstallDir(agents/gemini/npm) = %q", got)
	}
}

func TestSanitizeNpmBaseEnv(t *testing.T) {
	inherited := []string{
		"PATH=/usr/bin",
		"HTTP_PROXY=http://127.0.0.1:7890",
		"HTTPS_PROXY=http://127.0.0.1:7890",
		"NODE_EXTRA_CA_CERTS=/etc/ssl/corp.pem",
		"npm_config_cafile=/etc/ssl/npm-ca.pem",
		"NPM_CONFIG_CA=-----BEGIN CERTIFICATE-----",
		"npm_config_registry=https://hijack.example",
		"NPM_CONFIG_PROXY=http://127.0.0.1:9999",
		"npm_config_https_proxy=http://127.0.0.1:9999",
		"npm_config_@openai:registry=https://scoped.example",
		"npm_config_omit=optional",
		"NPM_CONFIG_OFFLINE=true",
		"npm_config_production=true",
		"NODE_OPTIONS=--require /tmp/evil.js",
		"NODE_ENV=production",
	}

	got := sanitizeNpmBaseEnv(inherited)
	findKey := func(target string) (string, bool) {
		for _, entry := range got {
			idx := strings.IndexByte(entry, '=')
			if idx <= 0 {
				continue
			}
			if strings.EqualFold(entry[:idx], target) {
				return entry[idx+1:], true
			}
		}
		return "", false
	}

	// Must be truly unset (absent, not KEY=).
	for _, removed := range []string{
		"npm_config_registry",
		"NPM_CONFIG_PROXY",
		"npm_config_https_proxy",
		"npm_config_@openai:registry",
		"npm_config_omit",
		"NPM_CONFIG_OFFLINE",
		"npm_config_production",
		"NODE_OPTIONS",
		"NODE_ENV",
	} {
		if val, ok := findKey(removed); ok {
			t.Fatalf("expected %s truly unset, found %s=%q", removed, removed, val)
		}
	}

	// CA & proxy env vars must remain intact.
	for _, kept := range []string{
		"PATH",
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"NODE_EXTRA_CA_CERTS",
		"npm_config_cafile",
		"NPM_CONFIG_CA",
	} {
		if _, ok := findKey(kept); !ok {
			t.Fatalf("expected %s to be preserved in sanitized npm base env", kept)
		}
	}
}

func TestNpmPackageInstallerHygieneArgsAndProxyMatrix(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	runInstall := func(t *testing.T, proxyCfg netutil.ProxyConfig) (appHome string, capturedArgs, capturedExtraEnv []string) {
		t.Helper()
		appHome = t.TempDir()
		nodeDir := RuntimeDir(appHome, "node")
		npmCliDir := filepath.Join(nodeDir, "node_modules", "npm", "bin")
		if err := os.MkdirAll(npmCliDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("fake"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(npmCliDir, "npm-cli.js"), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}

		inst := &NpmPackageInstaller{
			AppHome:     appHome,
			PackageName: "@vendor/alpha",
			BinaryName:  "alpha",
			AgentID:     "alpha",
			State:       state.New("0.1.0"),
			NpmRegistry: "https://registry.npmmirror.com",
			ProxyConfig: &proxyCfg,
			PathStore:   &memPathStore{val: filepath.Join(t.TempDir(), "sysbin")},
			Runner: func(_ context.Context, _ string, args []string, extraEnv []string) (string, error) {
				if strings.Contains(strings.Join(args, " "), "install -g") {
					capturedArgs = append([]string(nil), args...)
					capturedExtraEnv = append([]string(nil), extraEnv...)
					return "added 1 package", nil
				}
				return "alpha-cli 0.174.0\n", nil
			},
		}
		if err := inst.Install(context.Background()); err != nil {
			t.Fatalf("Install failed: %v", err)
		}
		return appHome, capturedArgs, capturedExtraEnv
	}

	inherited := []string{
		"PATH=/usr/bin",
		"npm_config_proxy=http://127.0.0.1:9999",
		"NPM_CONFIG_HTTPS_PROXY=http://127.0.0.1:9999",
		"npm_config_@openai:registry=https://bad.example",
		"npm_config_cafile=/etc/ssl/corp-ca.pem",
		"NODE_EXTRA_CA_CERTS=/etc/ssl/corp-extra.pem",
		"NODE_OPTIONS=--inspect=127.0.0.1:9999",
		"NODE_ENV=production",
	}

	findEnv := func(env []string, key string) (string, bool) {
		for _, entry := range env {
			idx := strings.IndexByte(entry, '=')
			if idx <= 0 {
				continue
			}
			if strings.EqualFold(entry[:idx], key) {
				return entry[idx+1:], true
			}
		}
		return "", false
	}

	// 1. ProxyModeWinINETDead + inherited npm_config_proxy -> NO proxy env vars at all,
	//    --include=optional in args, npm_config_globalconfig=emptyNpmrc in extraEnv.
	appHomeDead, argsDead, extraDead := runInstall(t, netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINETDead,
		Source:      "direct",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		Alive:       false,
		ProbeTarget: "127.0.0.1:7890",
	})
	var sawIncludeOptional bool
	for _, a := range argsDead {
		if a == "--include=optional" {
			sawIncludeOptional = true
		}
	}
	if !sawIncludeOptional {
		t.Fatalf("expected --include=optional in npm args, got %v", argsDead)
	}
	wantUserNpmrc := filepath.Join(appHomeDead, "cache", "empty.npmrc")
	wantGlobalNpmrc := filepath.Join(appHomeDead, "cache", "empty-global.npmrc")
	if v, ok := findEnv(extraDead, "npm_config_userconfig"); !ok || v != wantUserNpmrc {
		t.Fatalf("npm_config_userconfig = (%q, ok=%v), want %q", v, ok, wantUserNpmrc)
	}
	if v, ok := findEnv(extraDead, "npm_config_globalconfig"); !ok || v != wantGlobalNpmrc {
		t.Fatalf("npm_config_globalconfig = (%q, ok=%v), want %q", v, ok, wantGlobalNpmrc)
	}
	if wantUserNpmrc == wantGlobalNpmrc {
		t.Fatalf("npm_config_userconfig and npm_config_globalconfig must be distinct paths for npm v11+")
	}
	if info, err := os.Stat(wantGlobalNpmrc); err != nil || info.Size() != 0 {
		t.Fatalf("expected empty-global.npmrc to exist and be 0 bytes, err=%v info=%v", err, info)
	}

	finalDead := cmdutil.MergeEnv(sanitizeNpmBaseEnv(inherited), extraDead)
	for _, forbidden := range []string{
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"NO_PROXY",
		"npm_config_proxy",
		"npm_config_https_proxy",
		"npm_config_@openai:registry",
		"NODE_OPTIONS",
		"NODE_ENV",
	} {
		if v, ok := findEnv(finalDead, forbidden); ok {
			t.Fatalf("ProxyModeWinINETDead child env must not contain %s (got %q)", forbidden, v)
		}
	}
	if v, ok := findEnv(finalDead, "npm_config_cafile"); !ok || v != "/etc/ssl/corp-ca.pem" {
		t.Fatalf("expected npm_config_cafile preserved, got (%q, ok=%v)", v, ok)
	}

	// 2. ProxyModeWinINET + inherited npm_config_proxy -> ONLY ChildProxyEnv() HTTP_PROXY/HTTPS_PROXY/NO_PROXY.
	_, _, extraAlive := runInstall(t, netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINET,
		Source:      "wininet",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		Bypass:      "<local>;*.corp.local",
		Alive:       true,
		ProbeTarget: "127.0.0.1:7890",
	})
	finalAlive := cmdutil.MergeEnv(sanitizeNpmBaseEnv(inherited), extraAlive)
	for _, wantKey := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		if v, ok := findEnv(finalAlive, wantKey); !ok || v == "" {
			t.Fatalf("ProxyModeWinINET child env missing %s", wantKey)
		}
	}
	for _, forbidden := range []string{"npm_config_proxy", "npm_config_https_proxy", "npm_config_@openai:registry"} {
		if v, ok := findEnv(finalAlive, forbidden); ok {
			t.Fatalf("ProxyModeWinINET child env must scrub stale %s (got %q)", forbidden, v)
		}
	}
}

func TestDefaultCommandRunner_UnsetsNodeOptions(t *testing.T) {
	t.Setenv("NODE_OPTIONS", "--inspect=127.0.0.1:9999")
	dir := t.TempDir()
	var script string
	if runtime.GOOS == "windows" {
		script = filepath.Join(dir, "check_node_opts.cmd")
		body := strings.Join([]string{
			"@echo off",
			"if defined NODE_OPTIONS (",
			"  echo NODE_OPTIONS_LEAKED",
			"  exit /b 1",
			")",
			"echo CLEAN_OK",
			"",
		}, "\r\n")
		if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		script = filepath.Join(dir, "check_node_opts.sh")
		body := "#!/bin/sh\nif [ -n \"$NODE_OPTIONS\" ]; then echo NODE_OPTIONS_LEAKED; exit 1; fi\necho CLEAN_OK\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	out, err := DefaultCommandRunner(context.Background(), script, nil, nil)
	if err != nil {
		t.Fatalf("DefaultCommandRunner failed (%v): %s", err, out)
	}
	if !strings.Contains(out, "CLEAN_OK") {
		t.Fatalf("unexpected output: %q", out)
	}
}

type failingPathStore struct {
	val    string
	setErr error
}

func (f *failingPathStore) Get() (string, error) { return f.val, nil }
func (f *failingPathStore) Set(v string) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.val = v
	return nil
}

func makeFakeNodeZip(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, body := range files {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()
	sum := sha256.Sum256(zipBytes)
	return zipBytes, hex.EncodeToString(sum[:])
}

func TestNodeInstallerVerifyBeforePathAndNoMutationOnProbeFail(t *testing.T) {
	zipBytes, zipHash := makeFakeNodeZip(t, map[string]string{
		"node-v22.14.0-win-x64/node.exe":     "new-node-exe",
		"node-v22.14.0-win-x64/npm.cmd":      "new-npm-cmd",
		"node-v22.14.0-win-x64/npm.ps1":      "ps1-shim",
		"node-v22.14.0-win-x64/npx.ps1":      "ps1-shim",
		"node-v22.14.0-win-x64/corepack.ps1": "ps1-shim",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n"))
		case "/v22.14.0/node-v22.14.0-win-x64.zip":
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	t.Run("probe_fails_in_staging_no_path_or_dir_mutation_and_keeps_zip", func(t *testing.T) {
		appHome := t.TempDir()
		nodeDir := RuntimeDir(appHome, "node")
		stageDir := nodeDir + ".staging"
		if err := os.MkdirAll(nodeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("old-working-node"), 0o755); err != nil {
			t.Fatal(err)
		}

		existingPath := filepath.Join(t.TempDir(), "sysbin")
		pathStore := &memPathStore{val: existingPath}
		st := state.New("0.1.0")

		var probedExe string
		inst := &NodeInstaller{
			AppHome:       appHome,
			State:         st,
			MirrorBaseURL: srv.URL,
			HTTPClient:    srv.Client(),
			PathStore:     pathStore,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
				probedExe = name
				if pathStore.val != existingPath {
					t.Errorf("PATH was mutated before node -v verification: %q", pathStore.val)
				}
				// .ps1 shims must already be stripped from stageDir before node -v runs.
				if _, err := os.Stat(filepath.Join(stageDir, "npm.ps1")); !os.IsNotExist(err) {
					t.Errorf("expected npm.ps1 stripped in stageDir before probe")
				}
				return "", errors.New("blocked by AV")
			},
		}

		if err := inst.Install(context.Background()); err == nil {
			t.Fatalf("expected Install to fail when node -v fails")
		}
		wantStageExe := filepath.Join(stageDir, "node.exe")
		if !fsutil.SamePath(probedExe, wantStageExe) {
			t.Fatalf("probed exe = %q, want %q", probedExe, wantStageExe)
		}
		if pathStore.val != existingPath {
			t.Fatalf("pathStore mutated on probe fail: got %q want %q", pathStore.val, existingPath)
		}
		if _, err := os.Stat(stageDir); !os.IsNotExist(err) {
			t.Fatalf("expected stageDir removed after probe fail")
		}
		gotOld, err := os.ReadFile(filepath.Join(nodeDir, "node.exe"))
		if err != nil || string(gotOld) != "old-working-node" {
			t.Fatalf("expected previous node.exe preserved, err=%v got=%q", err, string(gotOld))
		}
		zipPath := filepath.Join(appHome, "cache", "node-v22.14.0-win-x64.zip")
		if _, err := os.Stat(zipPath); err != nil {
			t.Fatalf("expected cached zip preserved on probe failure for retry: %v", err)
		}
		if st.Runtimes["node"] != nil {
			t.Fatalf("expected state unmutated on probe fail, got rt=%+v", st.Runtimes["node"])
		}
	})

	t.Run("path_store_fail_saves_state_for_uninstall_and_removes_zip", func(t *testing.T) {
		appHome := t.TempDir()
		st := state.New("0.1.0")
		badStore := &failingPathStore{
			val:    filepath.Join(t.TempDir(), "sysbin"),
			setErr: errors.New("registry write denied"),
		}
		inst := &NodeInstaller{
			AppHome:       appHome,
			State:         st,
			MirrorBaseURL: srv.URL,
			HTTPClient:    srv.Client(),
			PathStore:     badStore,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
				return "v22.14.0\n", nil
			},
		}

		if err := inst.Install(context.Background()); err == nil {
			t.Fatalf("expected error when PathStore.Set fails")
		}
		loaded, err := state.Load(appHome, "0.1.0")
		if err != nil {
			t.Fatalf("state.Load after PATH failure: %v", err)
		}
		wantNodeDir := RuntimeDir(appHome, "node")
		if loaded.Runtimes["node"] == nil || loaded.Runtimes["node"].InstallDir != wantNodeDir {
			t.Fatalf("expected persisted state tracking nodeDir for uninstall, got %+v", loaded)
		}
		zipPath := filepath.Join(appHome, "cache", "node-v22.14.0-win-x64.zip")
		if _, err := os.Stat(zipPath); !os.IsNotExist(err) {
			t.Fatalf("expected cached zip removed after atomic swap succeeded")
		}
	})

	t.Run("atomic_swap_fail_removes_cached_zip", func(t *testing.T) {
		origSwap := replaceNodeDirFn
		replaceNodeDirFn = func(stageDir, targetDir string, _ func(string, string) error) error {
			_ = os.RemoveAll(stageDir)
			return errors.New("Access is denied.")
		}
		t.Cleanup(func() { replaceNodeDirFn = origSwap })

		appHome := t.TempDir()
		st := state.New("0.1.0")
		pathStore := &memPathStore{val: filepath.Join(t.TempDir(), "sysbin")}
		inst := &NodeInstaller{
			AppHome:       appHome,
			State:         st,
			MirrorBaseURL: srv.URL,
			HTTPClient:    srv.Client(),
			PathStore:     pathStore,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
				return "v22.14.0\n", nil
			},
		}

		err := inst.Install(context.Background())
		if err == nil {
			t.Fatalf("expected error when atomic directory swap fails")
		}
		if runtime.GOOS == "windows" {
			var ue *ui.UserError
			if !errors.As(err, &ue) || (!strings.Contains(ue.Title, "安装托管 Node.js 失败") && !strings.Contains(ue.Title, "Failed to install managed Node.js")) {
				t.Fatalf("expected fresh-install error title, got err=%v", err)
			}
		}
		zipPath := filepath.Join(appHome, "cache", "node-v22.14.0-win-x64.zip")
		if _, err := os.Stat(zipPath); !os.IsNotExist(err) {
			t.Fatalf("expected cached zip removed when atomic swap fails, stat err=%v", err)
		}
		if st.Runtimes["node"] != nil {
			t.Fatalf("expected state unmutated on atomic swap failure, got rt=%+v", st.Runtimes["node"])
		}

		// When managed Node.js directory already exists, swap failure should report "update".
		if mkErr := os.MkdirAll(filepath.Join(appHome, "runtimes", "node"), 0o755); mkErr != nil {
			t.Fatalf("mkdir existing runtime dir: %v", mkErr)
		}
		updErr := inst.Install(context.Background())
		if updErr == nil {
			t.Fatalf("expected error when atomic directory swap fails on update")
		}
		if runtime.GOOS == "windows" {
			var ue *ui.UserError
			if !errors.As(updErr, &ue) || (!strings.Contains(ue.Title, "更新托管 Node.js 失败") && !strings.Contains(ue.Title, "Failed to update managed Node.js")) {
				t.Fatalf("expected update error title, got err=%v", updErr)
			}
		}
	})
}

func TestNpmPackageInstallerVerifyBeforePathForMultipleAgents(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	cases := []struct {
		agentID string
		subdir  string
		pkg     string
		bin     string
	}{
		{agentID: "codex-cli", subdir: "agents/codex-cli/npm", pkg: "@openai/codex", bin: "codex"},
		{agentID: "claude-cli", subdir: "agents/claude-cli/npm", pkg: "@anthropic-ai/claude-code", bin: "claude"},
	}

	setupManagedNode := func(t *testing.T, appHome string) {
		t.Helper()
		nodeDir := RuntimeDir(appHome, "node")
		npmCliDir := filepath.Join(nodeDir, "node_modules", "npm", "bin")
		if err := os.MkdirAll(npmCliDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("fake"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(npmCliDir, "npm-cli.js"), []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range cases {
		t.Run(tc.agentID+"_version_probe_fails", func(t *testing.T) {
			appHome := t.TempDir()
			setupManagedNode(t, appHome)
			installDir := ManagedInstallDir(appHome, tc.subdir)
			existingPath := filepath.Join(t.TempDir(), "sysbin")
			pathStore := &memPathStore{val: existingPath}
			st := state.New("0.1.0")

			inst := &NpmPackageInstaller{
				AppHome:     appHome,
				InstallDir:  installDir,
				PackageName: tc.pkg,
				BinaryName:  tc.bin,
				AgentID:     tc.agentID,
				State:       st,
				NpmRegistry: "https://registry.npmmirror.com",
				PathStore:   pathStore,
				Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
					if strings.Contains(strings.Join(args, " "), "install -g") {
						return "added 1 package", nil
					}
					if pathStore.val != existingPath {
						t.Errorf("PATH was mutated before --version check: %q", pathStore.val)
					}
					return "fatal: Authorization: Bearer sk-npm-ver-secret-1234567890", errors.New("probe failed")
				},
			}

			err := inst.Install(context.Background())
			if err == nil {
				t.Fatalf("expected %s Install to fail on --version error", tc.agentID)
			}
			var ue *ui.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("expected *ui.UserError on --version error, got %T", err)
			}
			if strings.Contains(ue.Cause, "sk-npm-ver-secret-1234567890") {
				t.Fatalf("UserError.Cause leaked secret from --version output: %q", ue.Cause)
			}
			if pathStore.val != existingPath {
				t.Fatalf("pathStore mutated on --version fail: got %q want %q", pathStore.val, existingPath)
			}
			if _, err := os.Stat(installDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected installDir not created on --version failure, stat err=%v", err)
			}
			if _, err := os.Stat(installDir + ".staging"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected stageDir cleaned up on --version failure, stat err=%v", err)
			}
			if st.Targets[tc.agentID] != nil {
				t.Fatalf("expected in-memory state unmutated on --version failure, got %+v", st.Targets[tc.agentID])
			}
			loaded, err := state.Load(appHome, "0.1.0")
			if err != nil {
				t.Fatalf("state.Load: %v", err)
			}
			if ag := loaded.Targets[tc.agentID]; ag != nil {
				t.Fatalf("expected no persisted target state on --version failure, got %+v", ag)
			}
		})

		t.Run(tc.agentID+"_path_store_fails_saves_state", func(t *testing.T) {
			appHome := t.TempDir()
			setupManagedNode(t, appHome)
			installDir := ManagedInstallDir(appHome, tc.subdir)
			badStore := &failingPathStore{
				val:    filepath.Join(t.TempDir(), "sysbin"),
				setErr: errors.New("path write blocked"),
			}
			st := state.New("0.1.0")

			inst := &NpmPackageInstaller{
				AppHome:     appHome,
				InstallDir:  installDir,
				PackageName: tc.pkg,
				BinaryName:  tc.bin,
				AgentID:     tc.agentID,
				State:       st,
				NpmRegistry: "https://registry.npmmirror.com",
				PathStore:   badStore,
				Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
					if strings.Contains(strings.Join(args, " "), "install -g") {
						return "added 1 package", nil
					}
					return "1.0.0\n", nil
				},
			}
			if err := inst.Install(context.Background()); err == nil {
				t.Fatalf("expected %s Install to fail on PathStore.Set error", tc.agentID)
			}
			loaded, err := state.Load(appHome, "0.1.0")
			if err != nil {
				t.Fatalf("state.Load: %v", err)
			}
			ag := loaded.Targets[tc.agentID]
			if ag == nil || !ag.ManagedInstall || ag.InstallDir != installDir {
				t.Fatalf("expected persisted agent InstallDir on PATH failure, got %+v", ag)
			}
		})

		if runtime.GOOS == "windows" {
			t.Run(tc.agentID+"_pin_cmd_fails_no_state", func(t *testing.T) {
				appHome := t.TempDir()
				setupManagedNode(t, appHome)
				installDir := ManagedInstallDir(appHome, tc.subdir)
				existingPath := filepath.Join(t.TempDir(), "sysbin")
				pathStore := &memPathStore{val: existingPath}
				st := state.New("0.1.0")
				st.EnsureRuntime("node").InstallDir = RuntimeDir(appHome, "node")

				inst := &NpmPackageInstaller{
					AppHome:     appHome,
					InstallDir:  installDir,
					PackageName: tc.pkg,
					BinaryName:  tc.bin,
					AgentID:     tc.agentID,
					State:       st,
					NpmRegistry: "https://registry.npmmirror.com",
					PathStore:   pathStore,
					Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
						if strings.Contains(strings.Join(args, " "), "install -g") {
							// Make <bin>.cmd a directory inside staging so os.ReadFile inside PinNpmCmdToManagedNode fails.
							prefix := npmPrefixArg(args, installDir)
							if err := os.MkdirAll(filepath.Join(prefix, tc.bin+".cmd"), 0o755); err != nil {
								return "", err
							}
							return "added 1 package", nil
						}
						return "1.0.0\n", nil
					},
				}
				if err := inst.Install(context.Background()); err == nil {
					t.Fatalf("expected %s Install to fail on PinNpmCmdToManagedNode error", tc.agentID)
				}
				if pathStore.val != existingPath {
					t.Fatalf("expected PATH untouched on pin failure, got %q", pathStore.val)
				}
				if _, err := os.Stat(installDir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected installDir not created on pin failure, stat err=%v", err)
				}
				if _, err := os.Stat(installDir + ".staging"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected stageDir cleaned up on pin failure, stat err=%v", err)
				}
				loaded, err := state.Load(appHome, "0.1.0")
				if err != nil {
					t.Fatalf("state.Load: %v", err)
				}
				if ag := loaded.Targets[tc.agentID]; ag != nil {
					t.Fatalf("expected no persisted target state on pin failure, got %+v", ag)
				}
			})
		}
	}
}

func TestNpmPackageInstallerNodeUseSystemCA(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	findEnv := func(env []string, key string) (string, bool) {
		for _, entry := range env {
			idx := strings.IndexByte(entry, '=')
			if idx <= 0 {
				continue
			}
			if strings.EqualFold(entry[:idx], key) {
				return entry[idx+1:], true
			}
		}
		return "", false
	}

	runCapture := func(t *testing.T, agentID, pkg, bin string) []string {
		t.Helper()
		appHome := t.TempDir()
		nodeDir := RuntimeDir(appHome, "node")
		npmCliDir := filepath.Join(nodeDir, "node_modules", "npm", "bin")
		if err := os.MkdirAll(npmCliDir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("fake"), 0o755)
		_ = os.WriteFile(filepath.Join(npmCliDir, "npm-cli.js"), []byte("fake"), 0o644)

		var captured []string
		inst := &NpmPackageInstaller{
			AppHome:     appHome,
			PackageName: pkg,
			BinaryName:  bin,
			AgentID:     agentID,
			State:       state.New("0.1.0"),
			NpmRegistry: "https://registry.npmmirror.com",
			ProxyConfig: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			PathStore:   &memPathStore{val: filepath.Join(t.TempDir(), "sysbin")},
			Runner: func(_ context.Context, _ string, args []string, extraEnv []string) (string, error) {
				if strings.Contains(strings.Join(args, " "), "install -g") {
					captured = append([]string(nil), extraEnv...)
					return "added 1 package", nil
				}
				return "1.0.0\n", nil
			},
		}
		if err := inst.Install(context.Background()); err != nil {
			t.Fatalf("Install(%s): %v", agentID, err)
		}
		return captured
	}

	unsetEnvForTest := func(t *testing.T, key string) {
		t.Helper()
		orig, existed := os.LookupEnv(key)
		_ = os.Unsetenv(key)
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(key, orig)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}

	t.Run("unset_injects_1_for_multiple_agents", func(t *testing.T) {
		unsetEnvForTest(t, "NODE_USE_SYSTEM_CA")
		for _, tc := range []struct{ id, pkg, bin string }{
			{"alpha", "@vendor/alpha", "alpha"},
			{"claude", "@anthropic-ai/claude-code", "claude"},
		} {
			extra := runCapture(t, tc.id, tc.pkg, tc.bin)
			if v, ok := findEnv(extra, "NODE_USE_SYSTEM_CA"); !ok || v != "1" {
				t.Fatalf("%s: expected NODE_USE_SYSTEM_CA=1 in extraEnv, got (%q, ok=%v)", tc.id, v, ok)
			}
		}
	})

	t.Run("explicit_0_is_honored", func(t *testing.T) {
		t.Setenv("NODE_USE_SYSTEM_CA", "0")
		extra := runCapture(t, "alpha", "@vendor/alpha", "alpha")
		if v, ok := findEnv(extra, "NODE_USE_SYSTEM_CA"); ok {
			t.Fatalf("expected NODE_USE_SYSTEM_CA not injected when explicitly set, got %q", v)
		}
	})

	t.Run("additive_with_NODE_EXTRA_CA_CERTS", func(t *testing.T) {
		unsetEnvForTest(t, "NODE_USE_SYSTEM_CA")
		t.Setenv("NODE_EXTRA_CA_CERTS", "/corp.pem")
		extra := runCapture(t, "claude", "@anthropic-ai/claude-code", "claude")
		if v, ok := findEnv(extra, "NODE_USE_SYSTEM_CA"); !ok || v != "1" {
			t.Fatalf("expected NODE_USE_SYSTEM_CA=1 alongside NODE_EXTRA_CA_CERTS, got (%q, ok=%v)", v, ok)
		}
		merged := cmdutil.MergeEnv(sanitizeNpmBaseEnv(os.Environ()), extra)
		if v, ok := findEnv(merged, "NODE_EXTRA_CA_CERTS"); !ok || v != "/corp.pem" {
			t.Fatalf("expected NODE_EXTRA_CA_CERTS preserved, got (%q, ok=%v)", v, ok)
		}
		if v, ok := findEnv(merged, "NODE_USE_SYSTEM_CA"); !ok || v != "1" {
			t.Fatalf("expected NODE_USE_SYSTEM_CA=1 in merged env, got (%q, ok=%v)", v, ok)
		}
	})
}

func TestAddUserPathEntriesPreservesPrependOrder(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	sep := string(os.PathListSeparator)
	base := t.TempDir()
	dirA := filepath.Join(base, "dirA")
	dirB := filepath.Join(base, "dirB")
	dirC := filepath.Join(base, "dirC")

	store := &memPathStore{val: dirC}
	t.Setenv("PATH", dirC)

	added, err := PromoteUserPathEntries(store, []string{dirA, dirA, dirB})
	if err != nil {
		t.Fatalf("AddUserPathEntries: %v", err)
	}
	if len(added) != 2 || added[0] != dirA || added[1] != dirB {
		t.Fatalf("added = %v, want [%s %s]", added, dirA, dirB)
	}
	want := strings.Join([]string{dirA, dirB, dirC}, sep)
	if store.val != want {
		t.Fatalf("store.val = %q, want %q", store.val, want)
	}
	if gotProc := os.Getenv("PATH"); gotProc != want {
		t.Fatalf("process PATH = %q, want %q", gotProc, want)
	}
}

func TestContainsPathStripsQuotesAndExpandsEnvVars(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	base := t.TempDir()
	nodeDir := filepath.Join(base, "ao", "node")
	otherDir := filepath.Join(base, "other")
	sep := string(os.PathListSeparator)

	// Quoted entry matches unquoted target on all platforms.
	quotedEntry := `"` + nodeDir + `"`
	store := &memPathStore{val: quotedEntry + sep + otherDir}
	added, err := PromoteUserPathEntries(store, []string{nodeDir})
	if err != nil {
		t.Fatalf("AddUserPathEntries quoted: %v", err)
	}
	if len(added) != 0 {
		t.Fatalf("expected quoted entry to match and dedup, got added=%v", added)
	}
	if err := RemoveUserPathEntries(store, []string{nodeDir}); err != nil {
		t.Fatalf("RemoveUserPathEntries quoted: %v", err)
	}
	if store.val != otherDir {
		t.Fatalf("expected quoted entry removed, got %q want %q", store.val, otherDir)
	}

	// On Windows, %VAR% expansion inside quoted PATH entries also matches expanded path.
	if runtime.GOOS == "windows" {
		t.Setenv("AO_TEST_LOCALAPP", base)
		envQuoted := `"%AO_TEST_LOCALAPP%\ao\node"`
		storeWin := &memPathStore{val: envQuoted + sep + otherDir}
		addedWin, err := PromoteUserPathEntries(storeWin, []string{nodeDir})
		if err != nil {
			t.Fatalf("AddUserPathEntries env-quoted: %v", err)
		}
		if len(addedWin) != 0 {
			t.Fatalf("expected %%VAR%% quoted entry to match %q, got added=%v", nodeDir, addedWin)
		}
		if err := RemoveUserPathEntries(storeWin, []string{nodeDir}); err != nil {
			t.Fatalf("RemoveUserPathEntries env-quoted: %v", err)
		}
		if storeWin.val != otherDir {
			t.Fatalf("expected %%VAR%% quoted entry removed, got %q want %q", storeWin.val, otherDir)
		}
	}
}

func TestCheckPathShadowingDetectsPS1(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only .ps1 shadowing check")
	}
	earlier := filepath.Join(t.TempDir(), "earlier")
	expected := filepath.Join(t.TempDir(), "managed")
	if err := os.MkdirAll(earlier, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(expected, 0o755); err != nil {
		t.Fatal(err)
	}
	ps1Path := filepath.Join(earlier, "alpha.ps1")
	if err := os.WriteFile(ps1Path, []byte("Write-Host 'shadow'"), 0o644); err != nil {
		t.Fatal(err)
	}

	shadow, ok := CheckPathShadowingWithStores(
		"alpha",
		expected,
		&memPathStore{val: earlier},
		&memPathStore{val: expected},
	)
	if !ok || !fsutil.SamePath(shadow, ps1Path) {
		t.Fatalf("expected .ps1 shadow %q, got (%q, %v)", ps1Path, shadow, ok)
	}
}

func TestFetchLatestNodeLTSRejectsInvalidVersionAndFailsOver(t *testing.T) {
	origTextDelay := fetchTextRetryDelay
	fetchTextRetryDelay = time.Millisecond
	t.Cleanup(func() { fetchTextRetryDelay = origTextDelay })

	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	for _, badVer := range []string{"../evil", "v22.14.0/../../pwn", "22.14.0", "v22.14", "v22.14.0-rc1"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`[{"version":"` + badVer + `","lts":"Jod","files":["win-x64-zip"]},{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		}))
		ver, err := fetchLatestNodeLTS(context.Background(), srv.Client(), srv.URL, "win-x64-zip")
		srv.Close()
		if err == nil {
			t.Fatalf("fetchLatestNodeLTS accepted invalid version %q (returned %q); must fail closed", badVer, ver)
		}
	}

	// Verify multi-mirror failover succeeds when mirror 1 returns a traversal version and mirror 2 is clean.
	zipBytes, zipHash := makeFakeNodeZip(t, map[string]string{
		"node-v22.14.0-win-x64/node.exe": "good-node",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad/index.json":
			_, _ = w.Write([]byte(`[{"version":"../evil","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/good/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/good/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n"))
		case "/good/v22.14.0/node-v22.14.0-win-x64.zip":
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	inst := &NodeInstaller{
		AppHome:    t.TempDir(),
		State:      state.New("0.1.0"),
		Mirrors:    []string{srv.URL + "/bad", srv.URL + "/good"},
		HTTPClient: srv.Client(),
		PathStore:  &memPathStore{},
		TargetOS:   "windows",
		TargetArch: "amd64",
		Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			return "v22.14.0\n", nil
		},
	}
	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("expected failover from tampered mirror to good mirror, got: %v", err)
	}
}

func TestFetchText4xxFailsFastWithoutRetry(t *testing.T) {
	origTextDelay := fetchTextRetryDelay
	fetchTextRetryDelay = time.Millisecond
	t.Cleanup(func() { fetchTextRetryDelay = origTextDelay })

	cases := []struct {
		name     string
		status   int
		wantHits int32
	}{
		{name: "404_no_retry", status: http.StatusNotFound, wantHits: 1},
		{name: "403_no_retry", status: http.StatusForbidden, wantHits: 1},
		{name: "429_retries_3x", status: http.StatusTooManyRequests, wantHits: 3},
		{name: "502_retries_3x", status: http.StatusBadGateway, wantHits: 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			_, err := fetchText(context.Background(), srv.Client(), srv.URL+"/index.json")
			if err == nil {
				t.Fatalf("expected error for HTTP %d", tc.status)
			}
			var se *download.HTTPStatusError
			if !errors.As(err, &se) || se.StatusCode != tc.status {
				t.Fatalf("expected *download.HTTPStatusError(%d), got %v", tc.status, err)
			}
			if got := hits.Load(); got != tc.wantHits {
				t.Fatalf("HTTP %d hits = %d, want %d", tc.status, got, tc.wantHits)
			}
		})
	}
}

func TestUninstallSelfPreservesStateJSONCorrupt(t *testing.T) {
	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	if err := os.MkdirAll(appHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appHome, "state.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appHome, "state.json.corrupt"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	st := state.New("0.1.0")
	if err := UninstallSelfOnly(appHome, st, UninstallOptions{
		PathStore:  &memPathStore{},
		CurrentExe: filepath.Join(t.TempDir(), "outside.exe"),
	}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(appHome, "state.json.corrupt")); err != nil || string(data) != "{corrupt" {
		t.Fatal("expected corrupt state preserved")
	}
}

func buildTestNodeTarGz(t *testing.T, topDir string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\necho v22.14.0\n")
	hdr := &tar.Header{Name: topDir + "/bin/node", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestNodeInstallerUnixTarGzDarwinAndLinux(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	cases := []struct {
		name        string
		targetOS    string
		targetArch  string
		indexTag    string
		archiveName string
		topDir      string
	}{
		{
			name:        "darwin/arm64",
			targetOS:    "darwin",
			targetArch:  "arm64",
			indexTag:    "osx-arm64-tar",
			archiveName: "node-v22.14.0-darwin-arm64.tar.gz",
			topDir:      "node-v22.14.0-darwin-arm64",
		},
		{
			name:        "linux/amd64",
			targetOS:    "linux",
			targetArch:  "amd64",
			indexTag:    "linux-x64",
			archiveName: "node-v22.14.0-linux-x64.tar.gz",
			topDir:      "node-v22.14.0-linux-x64",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tgzBytes, tgzHash := buildTestNodeTarGz(t, tc.topDir)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/index.json":
					_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["` + tc.indexTag + `"]}]`))
				case "/v22.14.0/SHASUMS256.txt":
					_, _ = w.Write([]byte(tgzHash + "  " + tc.archiveName + "\n"))
				case "/v22.14.0/" + tc.archiveName:
					_, _ = w.Write(tgzBytes)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			appHome := filepath.Join(t.TempDir(), "agent-onboard")
			st := state.New("0.2.0")
			pathStore := &memPathStore{}
			var probedBin string
			inst := &NodeInstaller{
				AppHome:       appHome,
				State:         st,
				MirrorBaseURL: srv.URL,
				HTTPClient:    srv.Client(),
				PathStore:     pathStore,
				TargetOS:      tc.targetOS,
				TargetArch:    tc.targetArch,
				Runner: func(_ context.Context, name string, args, _ []string) (string, error) {
					probedBin = name
					return "v22.14.0\n", nil
				},
			}
			if err := inst.Install(context.Background()); err != nil {
				t.Fatalf("Install(%s): %v", tc.name, err)
			}
			wantBinDir := filepath.Join(RuntimeDir(appHome, "node"), "bin")
			if !strings.HasSuffix(filepath.ToSlash(probedBin), "/bin/node") {
				t.Fatalf("probed binary = %q, want suffix /bin/node", probedBin)
			}
			if _, err := os.Stat(filepath.Join(wantBinDir, "node")); err != nil {
				t.Fatalf("missing extracted bin/node: %v", err)
			}
			if !strings.Contains(pathStore.val, wantBinDir) {
				t.Fatalf("PathStore = %q, want %q", pathStore.val, wantBinDir)
			}
		})
	}
}

func TestNpmPackageInstallerVerifyFailureFailoverToNextRegistry(t *testing.T) {
	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	npmCliDir := filepath.Join(nodeDir, "node_modules", "npm", "bin")
	if err := os.MkdirAll(npmCliDir, 0o755); err != nil {
		t.Fatal(err)
	}
	nodeBin := "node"
	if runtime.GOOS == "windows" {
		nodeBin = "node.exe"
	} else {
		if err := os.MkdirAll(filepath.Join(nodeDir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		nodeBin = filepath.Join("bin", "node")
	}
	if err := os.WriteFile(filepath.Join(nodeDir, nodeBin), []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(npmCliDir, "npm-cli.js"), []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	installDir := ManagedInstallDir(appHome, "agents/codex-cli/npm")
	pathStore := &memPathStore{}
	st := state.New("0.2.0")

	var triedRegistries []string
	var sawCleanDirOnSecond bool
	inst := &NpmPackageInstaller{
		AppHome:       appHome,
		InstallDir:    installDir,
		PackageName:   "@openai/codex",
		BinaryName:    "codex",
		AgentID:       "codex-cli",
		State:         st,
		NpmRegistries: []string{"https://mirror1.example/npm", "https://mirror2.example/npm"},
		PathStore:     pathStore,
		Runner: func(_ context.Context, _ string, args, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "install -g") {
				prefix := npmPrefixArg(args, installDir)
				marker := filepath.Join(prefix, "broken-optional-dep.txt")
				for _, a := range args {
					if strings.HasPrefix(a, "--registry=") {
						reg := strings.TrimPrefix(a, "--registry=")
						triedRegistries = append(triedRegistries, reg)
						if reg == "https://mirror1.example/npm" {
							if err := os.WriteFile(marker, []byte("corrupt"), 0o644); err != nil {
								return "", err
							}
						} else if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
							sawCleanDirOnSecond = true
						}
					}
				}
				return "added 1 package", nil
			}
			if len(triedRegistries) == 1 {
				return "Error: Missing optional dependency @openai/codex-linux-x64", errors.New("exit status 1")
			}
			return "codex-cli 0.1.0\n", nil
		},
	}

	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("Install should fail over to mirror2 after verify failure, got: %v", err)
	}
	if len(triedRegistries) != 2 || triedRegistries[0] != "https://mirror1.example/npm" || triedRegistries[1] != "https://mirror2.example/npm" {
		t.Fatalf("triedRegistries = %v, want [mirror1, mirror2]", triedRegistries)
	}
	if !sawCleanDirOnSecond {
		t.Fatalf("expected broken staging dir to be cleaned before retrying mirror2")
	}
	if !strings.Contains(pathStore.val, installDir) {
		t.Fatalf("expected PATH updated after mirror2 verified, got %q", pathStore.val)
	}
}

func npmPrefixArg(args []string, fallback string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--prefix" {
			return args[i+1]
		}
	}
	return fallback
}

func TestNpmPackageInstallerRanksDefaultRegistriesWithPingProbe(t *testing.T) {
	netutil.ResetMirrorRankCache()
	t.Cleanup(netutil.ResetMirrorRankCache)

	var pingHits atomic.Int32
	tencentLike := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/-/ping" {
			pingHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer tencentLike.Close()

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer slowSrv.Close()

	origDefaults := DefaultNpmRegistries
	DefaultNpmRegistries = []string{slowSrv.URL, tencentLike.URL}
	t.Cleanup(func() { DefaultNpmRegistries = origDefaults })

	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "npm.cmd"), []byte("npm"), 0o755); err != nil {
		t.Fatal(err)
	}

	var firstRegistry string
	directProxy := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	inst := &NpmPackageInstaller{
		AppHome:     appHome,
		PackageName: "@openai/codex",
		BinaryName:  "codex",
		AgentID:     "codex-cli",
		State:       state.New("0.2.0"),
		HTTPClient:  tencentLike.Client(),
		ProxyConfig: &directProxy,
		PathStore:   &memPathStore{},
		Runner: func(_ context.Context, _ string, args, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				for _, a := range args {
					if strings.HasPrefix(a, "--registry=") {
						firstRegistry = strings.TrimPrefix(a, "--registry=")
					}
				}
				return "added 1 package", nil
			}
			return "codex 0.1.0\n", nil
		},
	}
	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if pingHits.Load() == 0 {
		t.Fatalf("expected RankMirrors to probe /-/ping via catalog.NpmRegistryProbeURL")
	}
	if firstRegistry != tencentLike.URL {
		t.Fatalf("first registry tried = %q, want fast /-/ping mirror %q", firstRegistry, tencentLike.URL)
	}
	cached := netutil.RankMirrors(context.Background(), tencentLike.Client(), DefaultNpmRegistries, nil, netutil.RankOptions{
		CacheKey: directProxy.CacheKey(),
	})
	if len(cached) != 2 || cached[0] != tencentLike.URL {
		t.Fatalf("expected shared mirror rank cache to keep %q first, got %v", tencentLike.URL, cached)
	}
}

func TestFetchLatestNodeLTSVersionRacesMirrors(t *testing.T) {
	netutil.ResetMirrorRankCache()
	t.Cleanup(netutil.ResetMirrorRankCache)

	origTextDelay := fetchTextRetryDelay
	fetchTextRetryDelay = time.Millisecond
	t.Cleanup(func() { fetchTextRetryDelay = origTextDelay })

	slowDone := make(chan struct{})
	defer close(slowDone)
	hangingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-slowDone:
		case <-time.After(5 * time.Second):
		}
	}))
	defer hangingSrv.Close()

	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"version":"v24.11.0","lts":"Krypton","files":["win-x64-zip","linux-x64","osx-arm64-tar"]}]`))
	}))
	defer fastSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	ver, err := FetchLatestNodeLTSVersion(ctx, fastSrv.Client(), "", []string{hangingSrv.URL, fastSrv.URL}, "windows", "amd64")
	if err != nil {
		t.Fatalf("FetchLatestNodeLTSVersion should race past hanging mirror, got error: %v", err)
	}
	if ver != "24.11.0" {
		t.Fatalf("version = %q, want 24.11.0", ver)
	}
}

func TestNpmPackageInstallerUpgradePreservesExistingOnFailAndSetsFetchTimeouts(t *testing.T) {
	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "npm.cmd"), []byte("npm"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Upgrade failure after mirror1 verify-fail + mirror2 install-fail preserves pre-existing CLI & state.
	installDir := ManagedInstallDir(appHome, "agents/codex-cli/npm")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldSentinel := filepath.Join(installDir, "codex.cmd")
	if err := os.WriteFile(oldSentinel, []byte("v1-working"), 0o755); err != nil {
		t.Fatal(err)
	}

	st := state.New("0.2.0")
	tg := st.EnsureTarget("codex-cli")
	tg.InstallKind, tg.ManagedInstall, tg.InstallDir = state.InstallKindNpm, true, installDir

	var capturedEnv []string
	var installCalls int
	inst := &NpmPackageInstaller{
		AppHome:       appHome,
		InstallDir:    installDir,
		PackageName:   "@openai/codex",
		BinaryName:    "codex",
		AgentID:       "codex-cli",
		State:         st,
		NpmRegistries: []string{"https://mirror1.example/npm", "https://mirror2.example/npm"},
		PathStore:     &memPathStore{},
		Runner: func(_ context.Context, _ string, args, extraEnv []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				installCalls++
				if capturedEnv == nil {
					capturedEnv = append([]string(nil), extraEnv...)
				}
				if installCalls == 1 {
					prefix := npmPrefixArg(args, "")
					_ = os.WriteFile(filepath.Join(prefix, "codex.cmd"), []byte("v2-broken"), 0o755)
					return "added 1 package", nil
				}
				return "npm ERR! network timeout", errors.New("exit status 1")
			}
			return "missing optional dep", errors.New("exit status 1")
		},
	}

	if err := inst.InstallVersion(context.Background(), "0.2.0"); err == nil {
		t.Fatalf("expected upgrade to fail when mirror1 fails verify and mirror2 fails install")
	}
	gotOld, err := os.ReadFile(oldSentinel)
	if err != nil || string(gotOld) != "v1-working" {
		t.Fatalf("expected pre-existing working CLI preserved, err=%v content=%q", err, string(gotOld))
	}
	if _, err := os.Stat(installDir + ".staging"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stageDir cleaned up, stat err=%v", err)
	}
	for _, want := range []string{
		"npm_config_fetch_timeout=60000",
		"npm_config_fetch_retries=1",
		"npm_config_fetch_retry_mintimeout=2000",
		"npm_config_fetch_retry_maxtimeout=5000",
	} {
		found := false
		for _, e := range capturedEnv {
			if e == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected %q in npm extraEnv, got %v", want, capturedEnv)
		}
	}

	// 2. Fresh install failure leaves zero installDir and zero state pollution.
	freshHome := t.TempDir()
	freshNodeDir := RuntimeDir(freshHome, "node")
	_ = os.MkdirAll(freshNodeDir, 0o755)
	_ = os.WriteFile(filepath.Join(freshNodeDir, "npm.cmd"), []byte("npm"), 0o755)
	freshDir := ManagedInstallDir(freshHome, "agents/codex-cli/npm")
	freshSt := state.New("0.2.0")
	freshCalls := 0
	freshInst := &NpmPackageInstaller{
		AppHome:       freshHome,
		InstallDir:    freshDir,
		PackageName:   "@openai/codex",
		BinaryName:    "codex",
		AgentID:       "codex-cli",
		State:         freshSt,
		NpmRegistries: []string{"https://mirror1.example/npm", "https://mirror2.example/npm"},
		PathStore:     &memPathStore{},
		Runner: func(_ context.Context, _ string, args, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				freshCalls++
				if freshCalls == 1 {
					return "added 1 package", nil
				}
				return "network error", errors.New("exit status 1")
			}
			return "broken binary", errors.New("exit status 1")
		},
	}
	if err := freshInst.Install(context.Background()); err == nil {
		t.Fatalf("expected fresh install failure")
	}
	if freshSt.Targets["codex-cli"] != nil {
		t.Fatalf("expected fresh state unmutated on failed install, got %+v", freshSt.Targets["codex-cli"])
	}
	if _, err := os.Stat(freshDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected fresh installDir not created on failure, stat err=%v", err)
	}
}

func TestUninstallExternalSingleBinaryMismatchFormatZHAndEN(t *testing.T) {
	origLocale := i18n.Current()
	t.Cleanup(func() { i18n.Set(origLocale) })

	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	wrongBin := filepath.Join(root, "other.exe")

	for _, loc := range []string{i18n.LocaleZHCN, i18n.LocaleEN} {
		i18n.Set(loc)
		err := UninstallExternalSingleBinary(context.Background(), appHome, "agy", wrongBin, "windows", nil)
		if err == nil {
			t.Fatalf("[%s] expected mismatch error, got nil", loc)
		}
		msg := err.Error()
		if strings.Contains(msg, "%!") {
			t.Fatalf("[%s] format verb mismatch in error: %s", loc, msg)
		}
		if !strings.Contains(msg, "agy") || !strings.Contains(msg, wrongBin) {
			t.Fatalf("[%s] expected both expectedBase and path in error, got: %s", loc, msg)
		}
	}
}

func TestRunBoundedVersionProbeForwardsExtraEnvWhenRunnerNil(t *testing.T) {
	dir := t.TempDir()
	var script string
	if runtime.GOOS == "windows" {
		script = filepath.Join(dir, "echo_probe_env.cmd")
		body := "@echo off\r\necho %AO_PROBE_MARKER%\r\n"
		if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		script = filepath.Join(dir, "echo_probe_env.sh")
		body := "#!/bin/sh\necho \"$AO_PROBE_MARKER\"\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	out, err := runBoundedVersionProbe(context.Background(), nil, 5*time.Second, script, nil, []string{"AO_PROBE_MARKER=forwarded-ok"})
	if err != nil {
		t.Fatalf("runBoundedVersionProbe failed: %v (out=%q)", err, out)
	}
	if out != "forwarded-ok" {
		t.Fatalf("runBoundedVersionProbe out = %q, want %q", out, "forwarded-ok")
	}
}

func TestDefaultMirrorBaseConstantsBelongToCatalogPools(t *testing.T) {
	checks := []struct {
		name string
		base string
		pool []string
	}{
		{"DefaultNpmRegistry", DefaultNpmRegistry, catalog.DefaultNpmRegistries},
		{"DefaultNodeMirrorBase", DefaultNodeMirrorBase, catalog.DefaultNodeMirrors},
		{"DefaultGitMirrorBase", DefaultGitMirrorBase, catalog.DefaultGitMirrors},
		{"DefaultPwshMirrorBase", DefaultPwshMirrorBase, catalog.DefaultPwshMirrors},
		{"DefaultAntigravityManifestBase", DefaultAntigravityManifestBase, catalog.DefaultAntigravityMirrors},
	}
	for _, tc := range checks {
		if !slices.Contains(tc.pool, tc.base) {
			t.Errorf("%s (%q) is not present in catalog pool %v", tc.name, tc.base, tc.pool)
		}
	}
}
