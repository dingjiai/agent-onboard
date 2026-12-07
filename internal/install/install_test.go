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
	store := &memPathStore{val: `C:\Existing\Bin`}
	added, err := AddUserPathEntries(store, []string{`C:\Users\demo\agent-onboard\node`, `C:\Users\demo\agent-onboard\npm-global`})
	if err != nil {
		t.Fatalf("AddUserPathEntries: %v", err)
	}
	if len(added) != 2 {
		t.Fatalf("expected 2 added entries, got %v", added)
	}

	// Second add should be idempotent.
	added2, err := AddUserPathEntries(store, []string{`C:\Users\demo\agent-onboard\node`})
	if err != nil {
		t.Fatalf("second AddUserPathEntries: %v", err)
	}
	if len(added2) != 0 {
		t.Fatalf("expected 0 added on repeat, got %v", added2)
	}

	if err := RemoveUserPathEntries(store, added); err != nil {
		t.Fatalf("RemoveUserPathEntries: %v", err)
	}
	if store.val != `C:\Existing\Bin` {
		t.Fatalf("after remove PATH = %q, want C:\\Existing\\Bin", store.val)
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
	st := state.New("0.1.0")
	pathStore := &memPathStore{val: `C:\Windows\System32`}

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
	if pathStore.val != `C:\Windows\System32` {
		t.Fatalf("expected PATH restored cleanly, got %q", pathStore.val)
	}
}
