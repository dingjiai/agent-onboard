package install

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if !strings.Contains(joined, "--prefix "+installDir+".staging") {
		t.Fatalf("expected --prefix %s.staging in args: %v", installDir, gotArgs)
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

func TestFetchLatestNpmMetaEnginesExtractionAndTolerance(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantVer    string
		wantEngine string
	}{
		{
			name:       "extracts engines.node string",
			body:       `{"name":"@openai/codex","version":"0.200.0","engines":{"node":">=22.12.0"}}`,
			wantVer:    "0.200.0",
			wantEngine: ">=22.12.0",
		},
		{
			name:       "tolerates array engines",
			body:       `{"name":"@openai/codex","version":"0.201.0","engines":["node >= 20"]}`,
			wantVer:    "0.201.0",
			wantEngine: "",
		},
		{
			name:       "tolerates numeric engines.node",
			body:       `{"name":"@openai/codex","version":"0.202.0","engines":{"node":22}}`,
			wantVer:    "0.202.0",
			wantEngine: "",
		},
		{
			name:       "tolerates missing engines",
			body:       `{"name":"@openai/codex","version":"0.203.0"}`,
			wantVer:    "0.203.0",
			wantEngine: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/@openai/codex/latest" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			meta, err := FetchLatestNpmMeta(context.Background(), srv.Client(), []string{srv.URL}, "@openai/codex")
			if err != nil {
				t.Fatalf("FetchLatestNpmMeta failed: %v", err)
			}
			if meta.Version != tc.wantVer || meta.NodeEngine != tc.wantEngine || meta.Registry != srv.URL {
				t.Fatalf("got %+v, want ver=%q engine=%q reg=%q", meta, tc.wantVer, tc.wantEngine, srv.URL)
			}
		})
	}
}

func TestNpmInstallLogsRegistrySwitchAndDirSize(t *testing.T) {
	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	if err := os.MkdirAll(filepath.Join(nodeDir, "node_modules", "npm", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(nodeDir, "node.exe"),
		filepath.Join(nodeDir, "node"),
		filepath.Join(nodeDir, "node_modules", "npm", "bin", "npm-cli.js"),
	} {
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var logs []string
	inst := &NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     ManagedInstallDir(appHome, "agents/codex-cli/npm"),
		PackageName:    "@openai/codex",
		BinaryName:     "codex",
		DisplayNameStr: "Codex CLI",
		AgentID:        "codex-cli",
		NpmRegistries:  []string{"https://r1.example", "https://r2.example"},
		PathStore:      &memTestPathStore{},
		LogInfo:        func(msg string) { logs = append(logs, msg) },
		Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			return "network down", errors.New("boom")
		},
	}
	if err := inst.Install(context.Background()); err == nil {
		t.Fatal("expected error when all registries fail")
	}
	joined := strings.Join(logs, "\n")
	for _, want := range []string{"(1/2)", "https://r1.example", "https://r2.example", "(2/2)"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in logs:\n%s", want, joined)
		}
	}
	sizeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(sizeDir, "a.bin"), make([]byte, 1234), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dirSizeBytes(sizeDir); got != 1234 {
		t.Fatalf("dirSizeBytes = %d, want 1234", got)
	}
}

func TestNpmInstallStallDetectorFailsOverToNextRegistry(t *testing.T) {
	origPoll, origStall := npmProgressPollInterval, npmStallTimeout
	npmProgressPollInterval = 15 * time.Millisecond
	npmStallTimeout = 45 * time.Millisecond
	t.Cleanup(func() {
		npmProgressPollInterval = origPoll
		npmStallTimeout = origStall
	})

	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	if err := os.MkdirAll(filepath.Join(nodeDir, "node_modules", "npm", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(nodeDir, "node.exe"),
		filepath.Join(nodeDir, "node"),
		filepath.Join(nodeDir, "node_modules", "npm", "bin", "npm-cli.js"),
	} {
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var tried []string
	inst := &NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     ManagedInstallDir(appHome, "agents/codex-cli/npm"),
		PackageName:    "@openai/codex",
		BinaryName:     "codex",
		DisplayNameStr: "Codex CLI",
		AgentID:        "codex-cli",
		NpmRegistries:  []string{"https://stalled.example", "https://healthy.example"},
		PathStore:      &memTestPathStore{},
		Runner: func(ctx context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "install -g") {
				if strings.Contains(joined, "stalled.example") {
					tried = append(tried, "stalled")
					<-ctx.Done()
					return "", ctx.Err()
				}
				tried = append(tried, "healthy")
				return "added 1 package", nil
			}
			return "codex-cli 0.175.0", nil
		},
	}
	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("expected failover to healthy registry after stall, got err=%v", err)
	}
	if len(tried) != 2 || tried[0] != "stalled" || tried[1] != "healthy" {
		t.Fatalf("tried registries = %v, want [stalled healthy]", tried)
	}

	// Verify non-monotonic cache size drop (e.g. cacache tmp cleanup) counts as progress and does not trigger false stall.
	// Use a 120ms stall threshold for CI timer jitter resilience while running 8 * 25ms = 200ms below the initial 4096B peak.
	npmStallTimeout = 120 * time.Millisecond
	cacheDir := filepath.Join(appHome, "cache", "npm-cache")
	dropInst := &NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     ManagedInstallDir(appHome, "agents/codex-cli/npm"),
		PackageName:    "@openai/codex",
		BinaryName:     "codex",
		DisplayNameStr: "Codex CLI",
		AgentID:        "codex-cli",
		NpmRegistries:  []string{"https://shrinking.example"},
		PathStore:      &memTestPathStore{},
		Runner: func(ctx context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "install -g") {
				tmpBlob := filepath.Join(cacheDir, "tmp.bin")
				for _, sz := range []int{4096, 3072, 3584, 2048, 2560, 1536, 1024, 512} {
					if err := os.WriteFile(tmpBlob, make([]byte, sz), 0o600); err != nil {
						return "", err
					}
					select {
					case <-ctx.Done():
						return "", ctx.Err()
					case <-time.After(25 * time.Millisecond):
					}
				}
				return "added 1 package", nil
			}
			return "codex-cli 0.175.0", nil
		},
	}
	if err := dropInst.Install(context.Background()); err != nil {
		t.Fatalf("non-monotonic disk progress must not trigger false stall kill, got err=%v", err)
	}
}

func TestDirSizeBytesTracksOpenFileAndFailoverCleansCacacheTmp(t *testing.T) {
	// 1. Live size must reflect bytes written to an still-open handle (Windows NTFS WIN32_FIND_DATA lag).
	liveDir := t.TempDir()
	f, err := os.Create(filepath.Join(liveDir, "streaming.tgz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if _, err := f.Write(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	if got := dirSizeBytes(liveDir); got != 4096 {
		t.Fatalf("dirSizeBytes on open file after first write = %d, want 4096", got)
	}
	if _, err := f.Write(make([]byte, 8192)); err != nil {
		t.Fatal(err)
	}
	if got := dirSizeBytes(liveDir); got != 12288 {
		t.Fatalf("dirSizeBytes on open file after second write = %d, want 12288", got)
	}

	// 2. Failover (i > 0) must purge _cacache/tmp while keeping content-addressed cache entries.
	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	if err := os.MkdirAll(filepath.Join(nodeDir, "node_modules", "npm", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(nodeDir, "node.exe"),
		filepath.Join(nodeDir, "node"),
		filepath.Join(nodeDir, "node_modules", "npm", "bin", "npm-cli.js"),
	} {
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	tmpPart := filepath.Join(appHome, "cache", "npm-cache", "_cacache", "tmp", "partial.tgz")
	contentFile := filepath.Join(appHome, "cache", "npm-cache", "_cacache", "content-v2", "keep.bin")
	var sawTmpCleaned, sawContentKept bool
	inst := &NpmPackageInstaller{
		AppHome:        appHome,
		InstallDir:     ManagedInstallDir(appHome, "agents/codex-cli/npm"),
		PackageName:    "@openai/codex",
		BinaryName:     "codex",
		DisplayNameStr: "Codex CLI",
		AgentID:        "codex-cli",
		NpmRegistries:  []string{"https://r1.example", "https://r2.example"},
		PathStore:      &memTestPathStore{},
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "r1.example") {
				if err := os.MkdirAll(filepath.Dir(tmpPart), 0o755); err != nil {
					return "", err
				}
				if err := os.WriteFile(tmpPart, make([]byte, 2048), 0o600); err != nil {
					return "", err
				}
				if err := os.MkdirAll(filepath.Dir(contentFile), 0o755); err != nil {
					return "", err
				}
				if err := os.WriteFile(contentFile, []byte("ok"), 0o600); err != nil {
					return "", err
				}
				return "", errors.New("registry 1 stalled")
			}
			if strings.Contains(joined, "r2.example") {
				_, tmpErr := os.Stat(tmpPart)
				sawTmpCleaned = os.IsNotExist(tmpErr)
				_, contentErr := os.Stat(contentFile)
				sawContentKept = contentErr == nil
				return "added 1 package", nil
			}
			return "codex-cli 0.175.0", nil
		},
	}
	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("Install failover failed: %v", err)
	}
	if !sawTmpCleaned {
		t.Fatal("expected _cacache/tmp to be purged before second registry attempt")
	}
	if !sawContentKept {
		t.Fatal("expected _cacache/content-v2 to be preserved across registry failover")
	}
}

func TestValidateNpmVersionAndFetchNpmVersions(t *testing.T) {
	if got, err := ValidateNpmVersion(" v0.172.0 "); err != nil || got != "0.172.0" {
		t.Fatalf("ValidateNpmVersion(v0.172.0) = (%q, %v), want 0.172.0", got, err)
	}
	for _, bad := range []string{"", "latest", "0.172", "0.172.0+meta", "../etc"} {
		if _, err := ValidateNpmVersion(bad); err == nil {
			t.Fatalf("expected ValidateNpmVersion(%q) to fail", bad)
		}
	}

	var sawAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/@openai/codex" {
			http.NotFound(w, r)
			return
		}
		sawAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"dist-tags":{"latest":"0.180.0"},
			"versions":{
				"0.170.0":{"version":"0.170.0","engines":{"node":">=18.0.0"}},
				"0.171.0":{"version":"0.171.0","deprecated":"broken release"},
				"0.175.0-alpha.1":{"version":"0.175.0-alpha.1"},
				"0.172.0":{"version":"0.172.0","engines":{"node":">=20.0.0"}},
				"0.180.0":{"version":"0.180.0","engines":{"node":">=22.0.0"},"deprecated":false}
			}
		}`))
	}))
	defer srv.Close()

	versions, reg, err := FetchNpmVersions(context.Background(), srv.Client(), []string{srv.URL}, "@openai/codex", 2)
	if err != nil {
		t.Fatalf("FetchNpmVersions failed: %v", err)
	}
	if reg != srv.URL || !strings.Contains(sawAccept, "application/vnd.npm.install-v1+json") {
		t.Fatalf("unexpected reg=%q accept=%q", reg, sawAccept)
	}
	if len(versions) != 2 || versions[0].Version != "0.180.0" || !versions[0].IsLatest || versions[1].Version != "0.172.0" {
		t.Fatalf("unexpected versions=%+v", versions)
	}
}
