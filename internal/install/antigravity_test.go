package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type agyTestPathStore struct{ val string }

func (s *agyTestPathStore) Get() (string, error) { return s.val, nil }
func (s *agyTestPathStore) Set(v string) error   { s.val = v; return nil }

func TestAntigravityPlatformKeyAndInstall(t *testing.T) {
	for _, tc := range []struct {
		goos, arch, want string
		musl             bool
	}{
		{"windows", "amd64", "windows_amd64", false},
		{"darwin", "arm64", "darwin_arm64", false},
		{"linux", "arm64", "linux_arm64_musl", true},
	} {
		if got, err := AntigravityPlatformKey(tc.goos, tc.arch, tc.musl); err != nil || got != tc.want {
			t.Fatalf("AntigravityPlatformKey(%q,%q,%v) = (%q,%v), want %q", tc.goos, tc.arch, tc.musl, got, err, tc.want)
		}
	}

	winBin := []byte("MZ-fake-agy-exe")
	winSum := sha512.Sum512(winBin)

	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	unixBin := []byte("#!/bin/sh\necho 1.5.29\n")
	_ = tw.WriteHeader(&tar.Header{Name: "antigravity", Mode: 0o755, Size: int64(len(unixBin))})
	_, _ = tw.Write(unixBin)
	_ = tw.Close()
	_ = gz.Close()
	unixTar := tarBuf.Bytes()
	unixSum := sha512.Sum512(unixTar)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/windows_amd64.json":
			_ = json.NewEncoder(w).Encode(AntigravityManifest{Version: "1.5.29", URL: srv.URL + "/agy.exe", SHA512: hex.EncodeToString(winSum[:])})
		case "/agy.exe":
			_, _ = w.Write(winBin)
		case "/manifests/darwin_arm64.json":
			_ = json.NewEncoder(w).Encode(AntigravityManifest{Version: "1.5.29", URL: srv.URL + "/agy.tar.gz", SHA512: hex.EncodeToString(unixSum[:])})
		case "/agy.tar.gz":
			_, _ = w.Write(unixTar)
		case "/manifests/linux_amd64.json":
			_ = json.NewEncoder(w).Encode(AntigravityManifest{Version: "1.5.29", URL: srv.URL + "/agy.exe", SHA512: strings.Repeat("0", 128)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	spec, _ := catalog.GetComponent(catalog.ComponentAntigravityCLI)
	for _, tc := range []struct {
		goos, arch, wantFile string
		wantBytes            []byte
	}{
		{"windows", "amd64", "agy.exe", winBin},
		{"darwin", "arm64", "agy", unixBin},
	} {
		appHome := t.TempDir()
		staleStage := filepath.Join(ManagedInstallDir(appHome, spec.ManagedSubdir), ".agy-stage-orphaned")
		if err := os.MkdirAll(staleStage, 0o755); err != nil {
			t.Fatalf("mkdir stale stage: %v", err)
		}
		if err := os.WriteFile(filepath.Join(staleStage, "payload"), []byte("partial"), 0o644); err != nil {
			t.Fatalf("write stale payload: %v", err)
		}
		st, ps := state.New("test"), &agyTestPathStore{}
		var lastDone int64
		res, err := InstallAntigravityCLI(context.Background(), st, AntigravityInstallOptions{
			AppHome: appHome, ManifestBaseURL: srv.URL + "/manifests", TargetOS: tc.goos, TargetArch: tc.arch, HTTPClient: srv.Client(), PathStore: ps,
			Progress: func(done, _ int64) { lastDone = done },
		})
		if err != nil || res.Version != "1.5.29" || filepath.Base(res.BinaryPath) != tc.wantFile {
			t.Fatalf("%s install = (%+v, %v)", tc.goos, res, err)
		}
		if _, err := os.Stat(staleStage); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s expected stale stage dir removed, stat err=%v", tc.goos, err)
		}
		if lastDone <= 0 {
			t.Fatalf("%s expected progress callback to report downloaded bytes", tc.goos)
		}
		got, err := os.ReadFile(res.BinaryPath)
		if err != nil || !bytes.Equal(got, tc.wantBytes) || !strings.Contains(ps.val, res.InstallDir) {
			t.Fatalf("%s binary/PATH mismatch: err=%v path=%q", tc.goos, err, ps.val)
		}
		if tg := st.Targets[catalog.ComponentAntigravityCLI]; tg == nil || !tg.ManagedInstall {
			t.Fatalf("%s target state missing: %+v", tc.goos, tg)
		}
	}

	if _, err := InstallAntigravityCLI(context.Background(), state.New("test"), AntigravityInstallOptions{
		AppHome: t.TempDir(), ManifestBaseURL: srv.URL + "/manifests", TargetOS: "linux", TargetArch: "amd64", HTTPClient: srv.Client(), PathStore: &agyTestPathStore{},
	}); err == nil || !strings.Contains(err.Error(), "SHA-512") {
		t.Fatalf("expected SHA-512 mismatch error, got %v", err)
	}
}

type agyRoundTripFunc func(*http.Request) (*http.Response, error)

func (f agyRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInstallAntigravityCLINetworkFailureReturnsStructuredUserError(t *testing.T) {
	origDelay := download.RetryBaseDelay
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() { download.RetryBaseDelay = origDelay })

	client := &http.Client{
		Transport: agyRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("read tcp 127.0.0.1:50000->142.251.41.27:443: wsarecv: i/o timeout")
		}),
	}
	_, err := InstallAntigravityCLI(context.Background(), state.New("test"), AntigravityInstallOptions{
		AppHome:    t.TempDir(),
		TargetOS:   "windows",
		TargetArch: "amd64",
		HTTPClient: client,
		PathStore:  &agyTestPathStore{},
	})
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError on network failure, got %T: %v", err, err)
	}
	if len(ue.Fix) < 2 {
		t.Fatalf("expected classified network hint + Google server hint in Fix, got %v", ue.Fix)
	}
}

func TestInstallAntigravityCLIMidStreamDropResumesAndVerifiesSHA512(t *testing.T) {
	origDelay := download.RetryBaseDelay
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() { download.RetryBaseDelay = origDelay })

	payload := bytes.Repeat([]byte("AGY-BIN-PAYLOAD-"), 2048) // 32 KiB
	sum := sha512.Sum512(payload)
	wantHash := hex.EncodeToString(sum[:])

	var dlAttempts atomic.Int32
	var sawRangeHeader atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/windows_amd64.json":
			_ = json.NewEncoder(w).Encode(AntigravityManifest{
				Version: "1.6.0",
				URL:     srv.URL + "/bin/agy.exe",
				SHA512:  wantHash,
			})
		case "/bin/agy.exe":
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				w.WriteHeader(http.StatusOK)
				return
			}
			attempt := dlAttempts.Add(1)
			if attempt == 1 {
				// Advertise full Content-Length then truncate mid-stream (unexpected EOF)
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload[:4096])
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=4096-") {
				sawRangeHeader.Store(true)
				rest := payload[4096:]
				w.Header().Set("Content-Range", "bytes 4096-"+strconv.Itoa(len(payload)-1)+"/"+strconv.Itoa(len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(rest)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(rest)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res, err := InstallAntigravityCLI(context.Background(), state.New("test"), AntigravityInstallOptions{
		AppHome:         t.TempDir(),
		ManifestBaseURL: srv.URL + "/manifests",
		TargetOS:        "windows",
		TargetArch:      "amd64",
		HTTPClient:      srv.Client(),
		PathStore:       &agyTestPathStore{},
	})
	if err != nil {
		t.Fatalf("InstallAntigravityCLI after mid-stream drop failed: %v", err)
	}
	if !sawRangeHeader.Load() || dlAttempts.Load() < 2 {
		t.Fatalf("expected Range resume on attempt >=2, got attempts=%d sawRange=%v", dlAttempts.Load(), sawRangeHeader.Load())
	}
	got, err := os.ReadFile(res.BinaryPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("resumed binary mismatch: err=%v len=%d", err, len(got))
	}
}

func TestFetchAntigravityManifestRetriesTransient5xxAndSetsUserAgent(t *testing.T) {
	origDelay := download.RetryBaseDelay
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() { download.RetryBaseDelay = origDelay })

	var transientHits, notFoundHits atomic.Int32
	var gotUA atomic.Value
	validHash := strings.Repeat("a", 128)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA.Store(r.Header.Get("User-Agent"))
		switch r.URL.Path {
		case "/flaky/windows_amd64.json":
			if transientHits.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(AntigravityManifest{
				Version: "1.6.1",
				URL:     srv.URL + "/agy.exe",
				SHA512:  validHash,
			})
		case "/missing/windows_amd64.json":
			notFoundHits.Add(1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m, err := FetchAntigravityManifest(context.Background(), srv.Client(), srv.URL+"/flaky", "windows", "amd64", false)
	if err != nil || m == nil || m.Version != "1.6.1" {
		t.Fatalf("expected retry on 502 to succeed, got (%+v, %v)", m, err)
	}
	if transientHits.Load() != 2 {
		t.Fatalf("expected 2 attempts on 502->200, got %d", transientHits.Load())
	}
	if ua, _ := gotUA.Load().(string); ua != download.DefaultUserAgent {
		t.Fatalf("User-Agent = %q, want %q", ua, download.DefaultUserAgent)
	}

	_, err = FetchAntigravityManifest(context.Background(), srv.Client(), srv.URL+"/missing", "windows", "amd64", false)
	if err == nil || !strings.Contains(err.Error(), "antigravity manifest HTTP 404") {
		t.Fatalf("expected antigravity manifest HTTP 404 error, got %v", err)
	}
	var se *download.HTTPStatusError
	if !errors.As(err, &se) || se.StatusCode != http.StatusNotFound {
		t.Fatalf("expected wrapped *download.HTTPStatusError(404), got %v", err)
	}
	if notFoundHits.Load() != 1 {
		t.Fatalf("404 must fail fast without retry, got %d hits", notFoundHits.Load())
	}
}

func TestAntigravityRedirectAndRegularFileGuards(t *testing.T) {
	srvLoopToPublic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com/agy.exe", http.StatusFound)
	}))
	defer srvLoopToPublic.Close()

	client := wrapAntigravityHTTPClient(srvLoopToPublic.Client(), srvLoopToPublic.URL+"/agy.exe")
	if _, err := client.Get(srvLoopToPublic.URL + "/agy.exe"); err == nil {
		t.Fatal("expected loopback -> external redirect to be rejected")
	}

	pubClient := wrapAntigravityHTTPClient(http.DefaultClient, "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json")
	pubReq, _ := http.NewRequest(http.MethodGet, "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json", nil)
	for _, target := range []string{
		"http://127.0.0.1:8080/agy.exe",
		"https://127.0.0.1:8080/agy.exe",
		"https://localhost./agy.exe",
		"https://[::ffff:127.0.0.1]/agy.exe",
	} {
		reqLoop, _ := http.NewRequest(http.MethodGet, target, nil)
		if err := pubClient.CheckRedirect(reqLoop, []*http.Request{pubReq}); err == nil {
			t.Fatalf("expected public -> loopback redirect to %s rejected", target)
		}
	}

	if err := validateAntigravityURL("http://127.0.0.1:8080/x", false); err == nil {
		t.Fatal("expected loopback HTTP rejected when allowLoopbackHTTP is false")
	}
	if err := validateAntigravityURL("http://127.0.0.1:8080/x", true); err != nil {
		t.Fatalf("expected loopback HTTP allowed when allowLoopbackHTTP is true, got %v", err)
	}
	for _, bad := range []string{"https://user:pass@example.com/agy.exe", "https:opaque.example.com/agy.exe"} {
		if err := validateAntigravityURL(bad, true); err == nil {
			t.Fatalf("expected %q rejected by validateAntigravityURL", bad)
		}
	}

	extractDir := t.TempDir()
	realTarget := filepath.Join(t.TempDir(), "real-target")
	if err := os.WriteFile(realTarget, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realTarget, filepath.Join(extractDir, "agy")); err == nil {
		if got, err := findExtractedAntigravityBinary(extractDir); err == nil {
			t.Fatalf("expected symlink named agy to be ignored by findExtractedAntigravityBinary, got %q", got)
		}
	}
}

func TestInstallAntigravityPersistsOwnershipWhenPathUpdateFails(t *testing.T) {
	payload := []byte("fake-agy-exe-for-path-failure")
	sum := sha512.Sum512(payload)
	hexSum := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/windows_amd64.json":
			_, _ = w.Write([]byte(`{"version":"1.2.15","url":"` + srv.URL + `/bin/agy.exe","sha512":"` + hexSum + `"}`))
		case "/bin/agy.exe":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	st := state.New("0.2.28")
	_, err := InstallAntigravityCLI(context.Background(), st, AntigravityInstallOptions{
		AppHome:         appHome,
		TargetOS:        "windows",
		TargetArch:      "amd64",
		ManifestBaseURL: srv.URL + "/manifests",
		HTTPClient:      srv.Client(),
		PathStore:       &failingPathStore{setErr: errors.New("registry write denied")},
	})
	if err == nil {
		t.Fatal("expected PATH failure error")
	}
	loaded, lErr := state.Load(appHome, "0.2.28")
	if lErr != nil {
		t.Fatalf("state.Load after PATH failure: %v", lErr)
	}
	tg := loaded.Targets[catalog.ComponentAntigravityCLI]
	if tg == nil || !tg.ManagedInstall || tg.InstallDir == "" {
		t.Fatalf("expected managed ownership persisted despite PATH failure, got %+v", tg)
	}
	if len(tg.PathEntries) != 0 {
		t.Fatalf("expected no PathEntries recorded on failed PATH update, got %v", tg.PathEntries)
	}
}

func TestInstallAntigravityCLIMirrorFailover(t *testing.T) {
	origDelay := download.RetryBaseDelay
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() { download.RetryBaseDelay = origDelay })

	payload := []byte("MZ-official-fallback-agy-exe")
	sum := sha512.Sum512(payload)
	hexSum := hex.EncodeToString(sum[:])

	t.Run("mirror_manifest_404_falls_back_to_official", func(t *testing.T) {
		var mirrorHits, officialHits atomic.Int32
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/windows_amd64.json":
				mirrorHits.Add(1)
				http.NotFound(w, r)
			case "/official/windows_amd64.json":
				officialHits.Add(1)
				_ = json.NewEncoder(w).Encode(AntigravityManifest{
					Version: "1.6.4",
					URL:     srv.URL + "/official/agy.exe",
					SHA512:  hexSum,
				})
			case "/official/agy.exe":
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		var logs []string
		res, err := InstallAntigravityCLI(context.Background(), state.New("test"), AntigravityInstallOptions{
			AppHome:       t.TempDir(),
			ManifestBases: []string{srv.URL + "/mirror", srv.URL + "/official"},
			TargetOS:      "windows",
			TargetArch:    "amd64",
			HTTPClient:    srv.Client(),
			PathStore:     &agyTestPathStore{},
			StatusLog:     func(msg string) { logs = append(logs, msg) },
		})
		if err != nil || res.Version != "1.6.4" {
			t.Fatalf("expected fallback install success, got (%+v, %v)", res, err)
		}
		if mirrorHits.Load() != 1 || officialHits.Load() != 1 {
			t.Fatalf("expected 1 mirror hit and 1 official hit, got mirror=%d official=%d", mirrorHits.Load(), officialHits.Load())
		}
		if len(logs) < 2 {
			t.Fatalf("expected mirror fallback + active source logs, got %v", logs)
		}
		got, err := os.ReadFile(res.BinaryPath)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("fallback binary mismatch: err=%v", err)
		}
	})

	t.Run("mirror_corrupt_binary_falls_back_to_official", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/mirror/windows_amd64.json":
				_ = json.NewEncoder(w).Encode(AntigravityManifest{
					Version: "1.6.4",
					URL:     srv.URL + "/mirror/agy.exe",
					SHA512:  hexSum,
				})
			case "/mirror/agy.exe":
				_, _ = w.Write([]byte("CORRUPTED-PAYLOAD"))
			case "/official/windows_amd64.json":
				_ = json.NewEncoder(w).Encode(AntigravityManifest{
					Version: "1.6.4",
					URL:     srv.URL + "/official/agy.exe",
					SHA512:  hexSum,
				})
			case "/official/agy.exe":
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res, err := InstallAntigravityCLI(context.Background(), state.New("test"), AntigravityInstallOptions{
			AppHome:       t.TempDir(),
			ManifestBases: []string{srv.URL + "/mirror", srv.URL + "/official"},
			TargetOS:      "windows",
			TargetArch:    "amd64",
			HTTPClient:    srv.Client(),
			PathStore:     &agyTestPathStore{},
		})
		if err != nil || res.Version != "1.6.4" {
			t.Fatalf("expected fallback after corrupt mirror binary, got (%+v, %v)", res, err)
		}
		got, err := os.ReadFile(res.BinaryPath)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("fallback binary mismatch: err=%v", err)
		}
	})
}
