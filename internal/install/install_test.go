package install

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/state"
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
	added, err := AddUserPathEntries(store, []string{nodeDir, npmDir})
	if err != nil {
		t.Fatalf("AddUserPathEntries: %v", err)
	}
	if len(added) != 2 {
		t.Fatalf("expected 2 added entries, got %v", added)
	}

	// Second add should be idempotent.
	added2, err := AddUserPathEntries(store, []string{nodeDir})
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

func TestNodeInstallerAndCleanUninstallIsolated(t *testing.T) {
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
	if _, err := os.Stat(filepath.Join(appHome, "node", "node.exe")); err != nil {
		t.Fatalf("expected extracted node.exe: %v", err)
	}
	if st.ManagedNodeVer != "v22.14.0" {
		t.Fatalf("ManagedNodeVer = %q", st.ManagedNodeVer)
	}

	// Install Codex CLI via mocked runner (never touches real npm or host).
	var npmSawMirror bool
	codexInst := &CodexCLIInstaller{
		AppHome:     appHome,
		State:       st,
		NpmRegistry: "https://registry.npmmirror.com",
		PathStore:   pathStore,
		Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "install -g @openai/codex") {
				if strings.Contains(joined, "--registry=https://registry.npmmirror.com") {
					npmSawMirror = true
				}
				return "added 1 package", nil
			}
			if strings.Contains(joined, "--version") {
				return "codex-cli 0.174.0\n", nil
			}
			return "", nil
		},
	}
	if err := codexInst.Install(context.Background()); err != nil {
		t.Fatalf("CodexCLIInstaller.Install: %v", err)
	}
	if !npmSawMirror {
		t.Fatalf("expected Codex CLI install to use npmmirror registry")
	}

	// Clean uninstall should remove managed dirs and restore PATH store cleanly.
	if err := CleanUninstall(context.Background(), appHome, st, pathStore); err != nil {
		t.Fatalf("CleanUninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appHome, "node")); !os.IsNotExist(err) {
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
		if _, err := os.Stat(filepath.Join(appHome, "node", shim)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be deleted for default Restricted PowerShell", shim)
		}
	}
	if _, err := os.Stat(filepath.Join(appHome, "node", "npm.cmd")); err != nil {
		t.Fatalf("expected npm.cmd to remain intact: %v", err)
	}

	// Pre-create codex.ps1 inside npm-global as npm would do on Windows, and verify CodexCLIInstaller removes it on Windows.
	npmGlobal := filepath.Join(appHome, "npm-global")
	codexInst := &CodexCLIInstaller{
		AppHome:     appHome,
		State:       st,
		NpmRegistry: "https://registry.npmmirror.com",
		PathStore:   pathStore,
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				_ = os.WriteFile(filepath.Join(npmGlobal, "codex.ps1"), []byte("ps1-shim"), 0o644)
				_ = os.WriteFile(filepath.Join(npmGlobal, "codex.cmd"), []byte("cmd-shim"), 0o644)
				return "added 1 package", nil
			}
			return "codex-cli 0.174.0\n", nil
		},
	}
	if err := codexInst.Install(context.Background()); err != nil {
		t.Fatalf("CodexCLIInstaller.Install: %v", err)
	}
	if os.PathSeparator == '\\' {
		if _, err := os.Stat(filepath.Join(npmGlobal, "codex.ps1")); !os.IsNotExist(err) {
			t.Fatalf("expected codex.ps1 removed on Windows")
		}
		if _, err := os.Stat(filepath.Join(npmGlobal, "codex.cmd")); err != nil {
			t.Fatalf("expected codex.cmd preserved on Windows: %v", err)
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
	if _, err := os.Stat(filepath.Join(appHome, "node")); !os.IsNotExist(err) {
		t.Fatalf("managed node dir must not exist after SHA-256 failure")
	}
	if pathStore.val != origPath {
		t.Fatalf("PATH must not be mutated on SHA-256 failure, got %q", pathStore.val)
	}

	// Unsupported OS and 32-bit arch errors.
	instLinux := &NodeInstaller{AppHome: appHome, TargetOS: "linux", TargetArch: "amd64"}
	if err := instLinux.Install(context.Background()); err == nil {
		t.Fatalf("expected non-Windows error")
	}
	inst386 := &NodeInstaller{AppHome: appHome, TargetOS: "windows", TargetArch: "386"}
	if err := inst386.Install(context.Background()); err == nil {
		t.Fatalf("expected 32-bit arch error")
	}
}

func TestCheckPathShadowingAndUninstallRemovesLogs(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	sysDir := t.TempDir()
	managedDir := t.TempDir()
	binName := "fakeagenttool"
	if os.PathSeparator == '\\' {
		binName = "fakeagenttool.cmd"
	}
	if err := os.WriteFile(filepath.Join(sysDir, binName), []byte("echo sys\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedDir, binName), []byte("echo managed\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// sysDir ahead of managedDir -> shadowed!
	_ = os.Setenv("PATH", sysDir+string(os.PathListSeparator)+managedDir)
	shadow, shadowed := CheckPathShadowing("fakeagenttool", managedDir)
	if !shadowed || !strings.Contains(shadow, sysDir) {
		t.Fatalf("expected shadowing by %s, got shadowed=%v shadow=%q", sysDir, shadowed, shadow)
	}

	// managedDir ahead of sysDir -> not shadowed!
	_ = os.Setenv("PATH", managedDir+string(os.PathListSeparator)+sysDir)
	if shadow, shadowed := CheckPathShadowing("fakeagenttool", managedDir); shadowed {
		t.Fatalf("expected no shadowing when managedDir is first, got %q", shadow)
	}

	// CleanUninstall must also remove logs/ directory cleanly.
	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	logDir := filepath.Join(appHome, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "run-1.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := state.New("0.1.0")
	if err := CleanUninstall(context.Background(), appHome, st, &memPathStore{}); err != nil {
		t.Fatalf("CleanUninstall: %v", err)
	}
	if _, err := os.Stat(logDir); !os.IsNotExist(err) {
		t.Fatalf("expected logs dir removed by CleanUninstall")
	}
}
