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

	for _, tc := range []struct {
		goos, arch, wantFile string
		wantBytes            []byte
	}{
		{"windows", "amd64", "agy.exe", winBin},
		{"darwin", "arm64", "agy", unixBin},
	} {
		st, ps := state.New("test"), &agyTestPathStore{}
		res, err := InstallAntigravityCLI(context.Background(), st, AntigravityInstallOptions{
			AppHome: t.TempDir(), ManifestBaseURL: srv.URL + "/manifests", TargetOS: tc.goos, TargetArch: tc.arch, HTTPClient: srv.Client(), PathStore: ps,
		})
		if err != nil || res.Version != "1.5.29" || filepath.Base(res.BinaryPath) != tc.wantFile {
			t.Fatalf("%s install = (%+v, %v)", tc.goos, res, err)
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
