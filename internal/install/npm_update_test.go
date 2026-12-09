package install

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type memTestPathStore struct{ val string }

func (m *memTestPathStore) Get() (string, error) { return m.val, nil }
func (m *memTestPathStore) Set(v string) error   { m.val = v; return nil }

func TestFetchLatestNpmVersionScopedPathAndMirrorFallback(t *testing.T) {
	var seenPaths []string
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer badSrv.Close()

	goodSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		if r.URL.Path != "/@openai/codex/latest" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"@openai/codex","version":"0.175.0"}`))
	}))
	defer goodSrv.Close()

	ver, reg, err := FetchLatestNpmVersion(
		context.Background(),
		goodSrv.Client(),
		[]string{badSrv.URL, goodSrv.URL},
		"@openai/codex",
	)
	if err != nil {
		t.Fatalf("FetchLatestNpmVersion failed: %v", err)
	}
	if ver != "0.175.0" || reg != goodSrv.URL {
		t.Fatalf("got ver=%q reg=%q, want 0.175.0 from %s", ver, reg, goodSrv.URL)
	}
	for _, p := range seenPaths {
		if p != "/@openai/codex/latest" {
			t.Fatalf("expected literal scoped path /@openai/codex/latest, got %q", p)
		}
	}
}

func TestNpmPackageInstallerInstallVersionUsesCacheAndPinnedSpec(t *testing.T) {
	appHome := t.TempDir()
	installDir := filepath.Join(appHome, "agents", "codex", "npm")
	nodeDir := filepath.Join(appHome, "runtimes", "node")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeNpm := filepath.Join(nodeDir, "npm")
	if err := os.WriteFile(fakeNpm, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	var gotArgs []string
	var gotEnv []string
	inst := &NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     installDir,
		PackageName:    "@openai/codex",
		BinaryName:     "codex",
		DisplayNameStr: "Codex CLI",
		AgentID:        "codex",
		NpmRegistries:  []string{"https://registry.npmmirror.com"},
		PathStore:      &memTestPathStore{},
		Runner: func(_ context.Context, name string, args []string, extraEnv []string) (string, error) {
			if len(args) > 0 && args[0] == "--version" {
				return "codex-cli 0.175.0", nil
			}
			gotArgs = append([]string(nil), args...)
			gotEnv = append([]string(nil), extraEnv...)
			return "added 1 package", nil
		},
	}

	if err := inst.InstallVersion(context.Background(), "0.175.0"); err != nil {
		t.Fatalf("InstallVersion failed: %v", err)
	}

	joined := strings.Join(gotArgs, " ")
	if !strings.Contains(joined, "@openai/codex@0.175.0") {
		t.Fatalf("expected pinned package spec @openai/codex@0.175.0 in args: %v", gotArgs)
	}
	if !strings.Contains(joined, "--prefix "+installDir) {
		t.Fatalf("expected --prefix %s in args: %v", installDir, gotArgs)
	}
	wantCache := "npm_config_cache=" + filepath.Join(appHome, "cache", "npm-cache")
	foundCache := false
	for _, e := range gotEnv {
		if e == wantCache {
			foundCache = true
			break
		}
	}
	if !foundCache {
		t.Fatalf("expected %q in extraEnv: %v", wantCache, gotEnv)
	}
}
