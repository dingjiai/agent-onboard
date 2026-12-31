package selfupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func fastTimers(t *testing.T) {
	t.Helper()
	origManifestDelay := ManifestRetryBaseDelay
	origDownloadDelay := download.RetryBaseDelay
	ManifestRetryBaseDelay = time.Millisecond
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() {
		ManifestRetryBaseDelay = origManifestDelay
		download.RetryBaseDelay = origDownloadDelay
	})
}

func emptyGetenv(string) string { return "" }

func TestParseSemVerStrictMatrixAndPrecedence(t *testing.T) {
	validCases := []struct {
		raw       string
		wantCanon string
		wantPre   string
		wantBuild string
	}{
		{"0.0.0", "0.0.0", "", ""},
		{"0.1.4", "0.1.4", "", ""},
		{"v0.1.4", "0.1.4", "", ""},
		{"12.34.56", "12.34.56", "", ""},
		{"0.1.0-dev", "0.1.0-dev", "dev", ""},
		{"v0.1.5-rc.1", "0.1.5-rc.1", "rc.1", ""},
		{"0.1.5-0", "0.1.5-0", "0", ""},
		{"0.1.5-01a", "0.1.5-01a", "01a", ""},
		{"0.1.4+20261208.001", "0.1.4+20261208.001", "", "20261208.001"},
		{"v0.1.5-rc.1+build.007", "0.1.5-rc.1+build.007", "rc.1", "build.007"},
	}
	for _, tc := range validCases {
		got, err := catalog.ParseSemVer(tc.raw)
		if err != nil {
			t.Fatalf("ParseSemVer(%q) unexpected error: %v", tc.raw, err)
		}
		if got.String() != tc.wantCanon || got.Prerelease != tc.wantPre || got.Build != tc.wantBuild {
			t.Fatalf("ParseSemVer(%q) = %+v", tc.raw, got)
		}
	}

	invalidCases := []string{
		"", "v", "dev", "latest", "0.1", "v0.1", "1", "0.1.2.3",
		"vV0.1.2", "V0.1.2", "+0.1.2", "-0.1.2", "01.2.3", "0.02.3",
		" 0.1.4", "0.1.2-", "0.1.2+", "0.1.2-rc..1", "0.1.2-01", "0.1.2+a+b",
	}
	for _, raw := range invalidCases {
		if got, err := catalog.ParseSemVer(raw); err == nil {
			t.Fatalf("ParseSemVer(%q) succeeded as %+v, expected rejection", raw, got)
		}
	}

	ordered := []string{
		"0.1.4", "1.0.0-0", "1.0.0-alpha", "1.0.0-alpha.1",
		"1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0",
	}
	for i := 0; i < len(ordered); i++ {
		for j := 0; j < len(ordered); j++ {
			got, err := catalog.CompareSemVer(ordered[i], ordered[j])
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got != want {
				t.Fatalf("CompareSemVer(%q, %q) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
}

func TestEvaluateUpdateAndURLPolicy(t *testing.T) {
	if upd, err := EvaluateUpdate("0.1.4", "v0.2.0", false); err != nil || !upd {
		t.Fatalf("expected upgrade: upd=%v err=%v", upd, err)
	}
	if upd, err := EvaluateUpdate("0.2.0", "v0.1.5", false); err != nil || upd {
		t.Fatalf("expected anti-downgrade block: upd=%v err=%v", upd, err)
	}
	if upd, err := EvaluateUpdate("0.1.4", "0.2.0-rc.1", false); err != nil || upd {
		t.Fatalf("expected stable->rc blocked by default")
	}
	if _, err := EvaluateUpdate("0.1.4", "latest", false); err == nil {
		t.Fatalf("expected invalid remote SemVer to fail closed")
	}

	if _, err := ValidateUpdateURL("https://get.dingjiai.com/manifest.json", false); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateUpdateURL("http://127.0.0.1:8080/bin.exe", false); err == nil {
		t.Fatal("expected loopback HTTP rejected when allowLoopbackHTTP=false")
	}
	if _, err := ValidateUpdateURL("http://127.0.0.1:8080/bin.exe", true); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateUpdateURL("https://admin:Secret123@get.dingjiai.com/manifest.json", true); err == nil {
		t.Fatal("expected embedded credentials rejected")
	}

	policy := BuildRedirectPolicy(true, 10)
	pubStart, _ := http.NewRequest(http.MethodGet, "https://get.dingjiai.com/manifest.json", nil)
	loopStart, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/manifest.json", nil)
	for _, target := range []string{"https://127.0.0.1:8080/bin", "http://127.0.0.1:8080/bin", "https://localhost./bin"} {
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		if err := policy(req, []*http.Request{pubStart}); err == nil {
			t.Fatalf("expected public -> loopback redirect to %s blocked even when allowLoopbackHTTP=true", target)
		}
	}
	extHTTPS, _ := http.NewRequest(http.MethodGet, "https://external.example.com/bin", nil)
	if err := policy(extHTTPS, []*http.Request{loopStart}); err == nil {
		t.Fatal("expected loopback -> external HTTPS redirect blocked")
	}
	loopNext, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/bin", nil)
	if err := policy(loopNext, []*http.Request{loopStart}); err != nil {
		t.Fatalf("expected loopback -> loopback HTTP redirect allowed, got %v", err)
	}
	pubNext, _ := http.NewRequest(http.MethodGet, "https://github.com/dingjiai/agent-onboard/releases/download/v1/bin", nil)
	pubNext.Header.Set("Authorization", "Bearer secret")
	pubNext.Header.Set("X-Goog-Api-Key", "AIzaSecret")
	if err := policy(pubNext, []*http.Request{pubStart}); err != nil {
		t.Fatalf("expected public -> public HTTPS redirect allowed, got %v", err)
	}
	if pubNext.Header.Get("Authorization") != "" || pubNext.Header.Get("X-Goog-Api-Key") != "" {
		t.Fatalf("expected sensitive headers stripped across hosts, got %v", pubNext.Header)
	}
}

func TestLoopbackRedirectGuardZipPreviewAndSwapRollback(t *testing.T) {
	fastTimers(t)
	platformKey := runtime.GOOS + "/" + runtime.GOARCH

	newPayload := []byte("verified-agent-onboard-v0.2.0-binary")
	sum := sha256.Sum256(newPayload)
	goodHash := hex.EncodeToString(sum[:])

	var externalHits atomic.Int32
	srvExternal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalHits.Add(1)
		_, _ = w.Write(newPayload)
	}))
	defer srvExternal.Close()
	extAddr := srvExternal.Listener.Addr().String()

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad-redir/manifest.json":
			http.Redirect(w, r, "http://external-mirror.example.com/manifest.json", http.StatusFound)
		case "/good/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "v0.2.0",
				"artifacts": map[string]any{
					platformKey: map[string]any{
						"url":    srv.URL + "/good/bin.exe",
						"sha256": goodHash,
					},
				},
			})
		case "/good/bin.exe":
			_, _ = w.Write(newPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dialer := &net.Dialer{Timeout: 2 * time.Second}
	routedClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, _, err := net.SplitHostPort(addr)
				if err == nil && strings.EqualFold(host, "external-mirror.example.com") {
					return dialer.DialContext(ctx, network, extAddr)
				}
				return dialer.DialContext(ctx, network, addr)
			},
		},
	}

	if _, err := Check(context.Background(), Config{
		CurrentVersion:      "0.1.4",
		ExplicitManifestURL: srv.URL + "/bad-redir/manifest.json",
		HTTPClient:          routedClient,
		Getenv:              emptyGetenv,
	}); err == nil || externalHits.Load() != 0 {
		t.Fatalf("expected external HTTP redirect blocked, err=%v hits=%d", err, externalHits.Load())
	}

	// Zip preview refuses Apply before network while allowing read-only Check.
	tempRoot := t.TempDir()
	zipDir := filepath.Join(tempRoot, "Temp1_agent-onboard.zip")
	_ = os.MkdirAll(zipDir, 0o755)
	zipExe := filepath.Join(zipDir, "agent-onboard.exe")
	if _, applyErr := Apply(context.Background(), Config{
		CurrentVersion:    "0.1.4",
		UpdateManifestURL: srv.URL + "/good/manifest.json",
		HTTPClient:        srv.Client(),
		ExePathFunc:       func() (string, error) { return zipExe, nil },
		TempRoots:         []string{tempRoot},
		Getenv:            emptyGetenv,
	}); ui.ErrorExitCode(applyErr) != ui.ExitEnvBlocked {
		t.Fatalf("expected ExitEnvBlocked on zip preview, got %v", applyErr)
	}

	// Rollback on ReplaceFunc failure, then clean Apply swap.
	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "agent-onboard.exe")
	origPayload := []byte("original-v0.1.4")
	_ = os.WriteFile(fakeExe, origPayload, 0o755)

	if _, err := Apply(context.Background(), Config{
		CurrentVersion:      "0.1.4",
		ExplicitManifestURL: srv.URL + "/good/manifest.json",
		HTTPClient:          srv.Client(),
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
		ForceBackupSwap:     true,
		ReplaceFunc:         func(string, string) error { return errors.New("disk error") },
	}); err == nil {
		t.Fatal("expected ReplaceFunc failure")
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, origPayload) {
		t.Fatalf("expected rollback to preserve original binary, got %q", got)
	}

	res, err := Apply(context.Background(), Config{
		CurrentVersion:      "0.1.4",
		ExplicitManifestURL: srv.URL + "/good/manifest.json",
		HTTPClient:          srv.Client(),
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
		ForceBackupSwap:     true,
	})
	if err != nil || !res.Applied {
		t.Fatalf("Apply failed: res=%+v err=%v", res, err)
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, newPayload) {
		t.Fatalf("updated binary mismatch: %q", got)
	}
}

func buildTestZipBytes(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestStagePrefersZipAndCommitVerifiesTOCTOU(t *testing.T) {
	fastTimers(t)

	newPayload := []byte("new-zipped-binary-v0.3.0")
	binSum := sha256.Sum256(newPayload)
	binSHA := hex.EncodeToString(binSum[:])

	zipEntryName := "agent-onboard"
	if runtime.GOOS == "windows" {
		zipEntryName = "agent-onboard.exe"
	}
	zipBytes := buildTestZipBytes(t, zipEntryName, newPayload)
	zipSum := sha256.Sum256(zipBytes)
	zipSHA := hex.EncodeToString(zipSum[:])

	var rawHits, zipHits atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(Manifest{
				Version: "v0.3.0",
				Artifacts: map[string]Artifact{
					runtime.GOOS + "/" + runtime.GOARCH: {
						URL:    srvURL + "/raw.bin",
						SHA256: binSHA,
						Zip: &Artifact{
							URL:    srvURL + "/update.zip",
							SHA256: zipSHA,
						},
					},
				},
			})
		case "/update.zip":
			zipHits.Add(1)
			_, _ = w.Write(zipBytes)
		case "/raw.bin":
			rawHits.Add(1)
			_, _ = w.Write(newPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, zipEntryName)
	origPayload := []byte("original-v0.2.0")
	if err := os.WriteFile(fakeExe, origPayload, 0o755); err != nil {
		t.Fatal(err)
	}

	if !IsExecutableDirWritable(fakeExe) {
		t.Fatalf("expected temp exe dir to be writable")
	}

	cfg := Config{
		CurrentVersion:      "0.2.0",
		ExplicitManifestURL: srv.URL + "/manifest.json",
		HTTPClient:          srv.Client(),
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
		ForceBackupSwap:     true,
	}

	// 1. Stage prefers art.Zip and does NOT hit raw binary URL.
	staged, err := Stage(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Stage failed: %v", err)
	}
	if !staged.UpdateAvailable || staged.RemoteVersion != "v0.3.0" {
		t.Fatalf("unexpected staged result: %+v", staged)
	}
	if zipHits.Load() != 1 || rawHits.Load() != 0 {
		t.Fatalf("expected zipHits=1 rawHits=0, got zip=%d raw=%d", zipHits.Load(), rawHits.Load())
	}

	// 2. Simulate %TEMP% TOCTOU tampering between Stage and Commit: Commit MUST fail closed.
	if err := os.WriteFile(staged.StagedBinaryPath, []byte("tampered-evil-payload"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(staged, cfg); err == nil {
		t.Fatal("expected Commit to reject tampered staged binary")
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, origPayload) {
		t.Fatalf("expected original binary untouched after TOCTOU rejection, got %q", got)
	}

	// 3. Clean Stage -> Commit succeeds and replaces executable.
	staged2, err := Stage(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Stage #2 failed: %v", err)
	}
	res, err := Commit(staged2, cfg)
	if err != nil || !res.Applied {
		t.Fatalf("Commit #2 failed: res=%+v err=%v", res, err)
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, newPayload) {
		t.Fatalf("expected committed binary %q, got %q", newPayload, got)
	}
	if _, err := os.Stat(staged2.CleanupDir); staged2.CleanupDir != "" && err == nil {
		t.Fatalf("expected staged cleanup dir to be removed after Commit")
	}
}

func TestExtractSemVer(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"2.1.337 (Claude Code)", "2.1.337", true},
		{"codex-cli 0.175.0", "0.175.0", true},
		{"v1.2.3-rc.1 (build)", "1.2.3-rc.1", true},
		{"no version here", "", false},
	}
	for _, tc := range cases {
		got, ok := catalog.ExtractSemVer(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("ExtractSemVer(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestStageRanksMultipleZipArtifactURLs(t *testing.T) {
	fastTimers(t)

	newPayload := []byte("ranked-selfupdate-binary-v0.4.0")
	binSum := sha256.Sum256(newPayload)
	binSHA := hex.EncodeToString(binSum[:])

	zipEntryName := "agent-onboard"
	if runtime.GOOS == "windows" {
		zipEntryName = "agent-onboard.exe"
	}
	zipBytes := buildTestZipBytes(t, zipEntryName, newPayload)
	zipSum := sha256.Sum256(zipBytes)
	zipSHA := hex.EncodeToString(zipSum[:])

	var deadGetHits, fastGetHits atomic.Int32
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			deadGetHits.Add(1)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer deadSrv.Close()

	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		fastGetHits.Add(1)
		_, _ = w.Write(zipBytes)
	}))
	defer fastSrv.Close()

	manifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Manifest{
			Version: "v0.4.0",
			Artifacts: map[string]Artifact{
				runtime.GOOS + "/" + runtime.GOARCH: {
					URL:    fastSrv.URL + "/raw.bin",
					SHA256: binSHA,
					Zip: &Artifact{
						URLs:   []string{deadSrv.URL + "/update.zip", fastSrv.URL + "/update.zip"},
						SHA256: zipSHA,
					},
				},
			},
		})
	}))
	defer manifestSrv.Close()

	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, zipEntryName)
	if err := os.WriteFile(fakeExe, []byte("old-v0.2.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	staged, err := Stage(context.Background(), Config{
		CurrentVersion:      "0.2.0",
		ExplicitManifestURL: manifestSrv.URL + "/manifest.json",
		AllowLoopbackHTTP:   true,
		HTTPClient:          manifestSrv.Client(),
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
	})
	if err != nil {
		t.Fatalf("Stage failed: %v", err)
	}
	defer staged.Cleanup()

	if fastGetHits.Load() != 1 || deadGetHits.Load() != 0 {
		t.Fatalf("expected RankMirrors to pick fast mirror first without GETting dead mirror: fast=%d dead=%d", fastGetHits.Load(), deadGetHits.Load())
	}
}

func TestStageFallsBackToRawBinaryWhenZipDownloadFails(t *testing.T) {
	binPayload := []byte("raw-fallback-binary-v0.5.0")
	binSum := sha256.Sum256(binPayload)
	binSHA := hex.EncodeToString(binSum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(Manifest{
				Version: "v0.5.0",
				Artifacts: map[string]Artifact{
					runtime.GOOS + "/" + runtime.GOARCH: {
						URL:    "http://" + r.Host + "/raw.bin",
						SHA256: binSHA,
						Zip: &Artifact{
							URL:    "http://" + r.Host + "/broken.zip",
							SHA256: binSHA,
						},
					},
				},
			})
		case "/broken.zip":
			w.WriteHeader(http.StatusBadGateway)
		case "/raw.bin":
			_, _ = w.Write(binPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "agent-onboard.exe")
	if err := os.WriteFile(fakeExe, []byte("old-v0.2.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	staged, err := Stage(context.Background(), Config{
		CurrentVersion:      "0.2.0",
		ExplicitManifestURL: srv.URL + "/manifest.json",
		AllowLoopbackHTTP:   true,
		HTTPClient:          srv.Client(),
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
	})
	if err != nil {
		t.Fatalf("expected Stage to fall back to raw binary when zip fails, got %v", err)
	}
	defer staged.Cleanup()

	got, err := os.ReadFile(staged.StagedBinaryPath)
	if err != nil || string(got) != string(binPayload) {
		t.Fatalf("unexpected fallback binary content: %q (err=%v)", string(got), err)
	}
}

func TestBatch3EnvManifestLoopbackPolicy(t *testing.T) {
	urls, allow := ResolveManifestURLs(Config{
		Getenv: func(k string) string {
			if k == "AGENT_ONBOARD_MANIFEST_URL" {
				return "http://127.0.0.1:18080/manifest.json"
			}
			return ""
		},
	})
	if !allow || len(urls) != 1 || urls[0] != "http://127.0.0.1:18080/manifest.json" {
		t.Fatalf("expected loopback AGENT_ONBOARD_MANIFEST_URL allowed, got urls=%v allow=%v", urls, allow)
	}
	_, allowRemote := ResolveManifestURLs(Config{
		Getenv: func(k string) string {
			if k == "AGENT_ONBOARD_MANIFEST_URL" {
				return "http://example.com/manifest.json"
			}
			return ""
		},
	})
	if allowRemote {
		t.Fatal("expected non-loopback HTTP AGENT_ONBOARD_MANIFEST_URL to remain disallowed")
	}
}

// TestEvaluateUpdateIrreducibleSelfUpdateSemantics documents counterexamples where
// self-update evaluation intentionally diverges from catalog.ParseVersion and npm ranges.
func TestEvaluateUpdateIrreducibleSelfUpdateSemantics(t *testing.T) {
	// 1. Dev builds ("dev", "0.2.18-dev") may upgrade to stable releases, but not to prereleases when disallowed.
	if ok, err := EvaluateUpdate("dev", "0.2.18", false); err != nil || !ok {
		t.Fatalf("dev -> 0.2.18 stable = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := EvaluateUpdate("dev", "0.2.19-beta.1", false); err != nil || ok {
		t.Fatalf("dev -> 0.2.19-beta.1 (stable-only) = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := EvaluateUpdate("0.2.18-dev", "0.2.18", false); err != nil || !ok {
		t.Fatalf("0.2.18-dev -> 0.2.18 = (%v, %v), want (true, nil)", ok, err)
	}

	// 2. Anti-downgrade and same-version rejection.
	if ok, err := EvaluateUpdate("0.2.18", "0.2.18", false); err != nil || ok {
		t.Fatalf("same version 0.2.18 -> 0.2.18 = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := EvaluateUpdate("0.2.18", "0.2.17", false); err != nil || ok {
		t.Fatalf("downgrade 0.2.18 -> 0.2.17 = (%v, %v), want (false, nil)", ok, err)
	}

	// 3. Rejects 4-part Windows/MSIX versions and 2-part shorthand (unlike catalog.ParseVersion / x/mod/semver).
	for _, badRemote := range []string{"0.2.18.1", "0.2", ">=0.2.18"} {
		if _, err := EvaluateUpdate("0.2.18", badRemote, false); err == nil {
			t.Fatalf("EvaluateUpdate(0.2.18, %q) expected strict SemVer error, got nil", badRemote)
		}
	}
}

type roundTripErrFunc func(*http.Request) (*http.Response, error)

func (f roundTripErrFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchManifestFastFailsOnProxyError(t *testing.T) {
	var attempts atomic.Int32
	client := &http.Client{
		Transport: roundTripErrFunc(func(req *http.Request) (*http.Response, error) {
			attempts.Add(1)
			return nil, errors.New(`Get "` + req.URL.String() + `": proxyconnect tcp: dial tcp 127.0.0.1:1: connectex: No connection could be made`)
		}),
	}
	start := time.Now()
	_, err := Check(context.Background(), Config{
		CurrentVersion: "0.2.18",
		UpdateBases:    []string{"https://mirror-a.example.com", "https://mirror-b.example.com"},
		HTTPClient:     client,
		TargetPlatform: "windows-amd64",
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error on dead proxy")
	}
	// Fast-fail must NOT spend 3 retries * backoff per mirror: exactly 1 attempt per mirror.
	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected 2 total attempts (1 per mirror without retry), got %d", got)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected fast-fail without retry backoff, took %v", elapsed)
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) || len(ue.Fix) == 0 {
		t.Fatalf("expected *ui.UserError with Fix, got %T: %v", err, err)
	}
	if !strings.Contains(ue.Fix[0], "代理") && !strings.Contains(strings.ToLower(ue.Fix[0]), "proxy") {
		t.Fatalf("expected proxy hint first in Fix, got %v", ue.Fix)
	}
}

func TestStageZipURLPolicyNoFallbackAndUnsafeRawURLRejected(t *testing.T) {
	fastTimers(t)
	binPayload := []byte("raw-binary-payload")
	binSum := sha256.Sum256(binPayload)
	binSHA := hex.EncodeToString(binSum[:])
	plat := runtime.GOOS + "/" + runtime.GOARCH

	// Case 1: zip download hits a redirect URL policy violation -> must abort immediately without falling back to raw.bin.
	var rawHits atomic.Int32
	policySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(Manifest{
				Version: "v0.6.0",
				Artifacts: map[string]Artifact{
					plat: {
						URL:    "http://" + r.Host + "/raw.bin",
						SHA256: binSHA,
						Zip:    &Artifact{URL: "http://" + r.Host + "/redir.zip", SHA256: binSHA},
					},
				},
			})
		case "/redir.zip":
			http.Redirect(w, r, "http://evil.example.com/update.zip", http.StatusFound)
		case "/raw.bin":
			rawHits.Add(1)
			_, _ = w.Write(binPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer policySrv.Close()

	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "agent-onboard.exe")
	if err := os.WriteFile(fakeExe, []byte("old-v0.2.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := Stage(context.Background(), Config{
		CurrentVersion:      "0.2.0",
		ExplicitManifestURL: policySrv.URL + "/manifest.json",
		AllowLoopbackHTTP:   true,
		HTTPClient:          policySrv.Client(),
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
	})
	var policyErr *URLPolicyError
	if !errors.As(err, &policyErr) {
		t.Fatalf("expected *URLPolicyError on zip redirect policy violation, got %v", err)
	}
	if rawHits.Load() != 0 {
		t.Fatalf("expected zip URLPolicyError to short-circuit without falling back to raw.bin, got rawHits=%d", rawHits.Load())
	}

	// Case 2: zip fails with 502 and falls back to an unsafe plaintext non-loopback artifact URL -> rejected before download.
	fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(Manifest{
				Version: "v0.6.0",
				Artifacts: map[string]Artifact{
					plat: {
						URL:    "http://evil.example.com/raw.bin",
						SHA256: binSHA,
						Zip:    &Artifact{URL: "http://" + r.Host + "/broken.zip", SHA256: binSHA},
					},
				},
			})
		case "/broken.zip":
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fallbackSrv.Close()

	_, err = Stage(context.Background(), Config{
		CurrentVersion:      "0.2.0",
		ExplicitManifestURL: fallbackSrv.URL + "/manifest.json",
		AllowLoopbackHTTP:   true,
		HTTPClient:          fallbackSrv.Client(),
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
	})
	if !errors.As(err, &policyErr) {
		t.Fatalf("expected *URLPolicyError when fallback artifact URL is unsafe HTTP, got %v", err)
	}
}
