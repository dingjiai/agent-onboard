package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/state"
)

type agyTestPathStore struct{ val string }

func (s *agyTestPathStore) Get() (string, error) { return s.val, nil }
func (s *agyTestPathStore) Set(v string) error   { s.val = v; return nil }

func TestAntigravityPlatformKey(t *testing.T) {
	cases := []struct {
		goos, arch string
		musl       bool
		want       string
	}{
		{"windows", "amd64", false, "windows_amd64"},
		{"windows", "arm64", false, "windows_arm64"},
		{"darwin", "arm64", false, "darwin_arm64"},
		{"linux", "amd64", false, "linux_amd64"},
		{"linux", "arm64", true, "linux_arm64_musl"},
	}
	for _, tc := range cases {
		got, err := AntigravityPlatformKey(tc.goos, tc.arch, tc.musl)
		if err != nil || got != tc.want {
			t.Fatalf("AntigravityPlatformKey(%q,%q,%v) = (%q,%v), want %q", tc.goos, tc.arch, tc.musl, got, err, tc.want)
		}
	}
}

func TestInstallAntigravityCLIWindowsAndUnixTarGz(t *testing.T) {
	winPayload := []byte("MZ-fake-agy-exe-binary")
	winSum := sha512.Sum512(winPayload)
	winHex := hex.EncodeToString(winSum[:])

	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	unixBin := []byte("#!/bin/sh\necho 1.5.29\n")
	if err := tw.WriteHeader(&tar.Header{Name: "antigravity", Mode: 0o755, Size: int64(len(unixBin))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(unixBin); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	unixTar := tarBuf.Bytes()
	unixSum := sha512.Sum512(unixTar)
	unixHex := hex.EncodeToString(unixSum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/windows_amd64.json":
			_ = json.NewEncoder(w).Encode(AntigravityManifest{Version: "1.5.29", URL: srv.URL + "/bin/agy.exe", SHA512: winHex})
		case "/bin/agy.exe":
			_, _ = w.Write(winPayload)
		case "/manifests/darwin_arm64.json":
			_ = json.NewEncoder(w).Encode(AntigravityManifest{Version: "1.5.29", URL: srv.URL + "/bin/agy.tar.gz", SHA512: unixHex})
		case "/bin/agy.tar.gz":
			_, _ = w.Write(unixTar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Windows install
	appHomeWin := t.TempDir()
	stWin := state.New("0.2.0-test")
	psWin := &agyTestPathStore{}
	muslFalse := false
	resWin, err := InstallAntigravityCLI(context.Background(), stWin, AntigravityInstallOptions{
		AppHome:         appHomeWin,
		ManifestBaseURL: srv.URL + "/manifests",
		TargetOS:        "windows",
		TargetArch:      "amd64",
		IsMusl:          &muslFalse,
		HTTPClient:      srv.Client(),
		PathStore:       psWin,
	})
	if err != nil {
		t.Fatalf("InstallAntigravityCLI(windows): %v", err)
	}
	if resWin.Version != "1.5.29" || filepath.Base(resWin.BinaryPath) != "agy.exe" {
		t.Fatalf("unexpected windows result: %+v", resWin)
	}
	gotWin, err := os.ReadFile(resWin.BinaryPath)
	if err != nil || !bytes.Equal(gotWin, winPayload) {
		t.Fatalf("unexpected windows binary content: err=%v len=%d", err, len(gotWin))
	}
	if tg := stWin.Targets[catalog.ComponentAntigravityCLI]; tg == nil || !tg.ManagedInstall || tg.InstallDir != resWin.InstallDir {
		t.Fatalf("expected managed target recorded in state, got %+v", tg)
	}
	if !strings.Contains(psWin.val, resWin.InstallDir) {
		t.Fatalf("expected PATH to contain %q, got %q", resWin.InstallDir, psWin.val)
	}

	// Unix (darwin/arm64) tar.gz install
	appHomeUnix := t.TempDir()
	stUnix := state.New("0.2.0-test")
	psUnix := &agyTestPathStore{}
	resUnix, err := InstallAntigravityCLI(context.Background(), stUnix, AntigravityInstallOptions{
		AppHome:         appHomeUnix,
		ManifestBaseURL: srv.URL + "/manifests",
		TargetOS:        "darwin",
		TargetArch:      "arm64",
		IsMusl:          &muslFalse,
		HTTPClient:      srv.Client(),
		PathStore:       psUnix,
	})
	if err != nil {
		t.Fatalf("InstallAntigravityCLI(darwin): %v", err)
	}
	if filepath.Base(resUnix.BinaryPath) != "agy" {
		t.Fatalf("expected unix binary agy, got %q", resUnix.BinaryPath)
	}
	gotUnix, err := os.ReadFile(resUnix.BinaryPath)
	if err != nil || !bytes.Equal(gotUnix, unixBin) {
		t.Fatalf("unexpected unix binary content: err=%v", err)
	}
}

func TestInstallAntigravityCLIRejectsSHA512Mismatch(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/windows_amd64.json":
			_ = json.NewEncoder(w).Encode(AntigravityManifest{
				Version: "1.5.29",
				URL:     srv.URL + "/bin/agy.exe",
				SHA512:  strings.Repeat("0", 128),
			})
		case "/bin/agy.exe":
			_, _ = w.Write([]byte("tampered"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	muslFalse := false
	_, err := InstallAntigravityCLI(context.Background(), state.New("test"), AntigravityInstallOptions{
		AppHome:         t.TempDir(),
		ManifestBaseURL: srv.URL + "/manifests",
		TargetOS:        "windows",
		TargetArch:      "amd64",
		IsMusl:          &muslFalse,
		HTTPClient:      srv.Client(),
		PathStore:       &agyTestPathStore{},
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-512") {
		t.Fatalf("expected SHA-512 mismatch error, got %v", err)
	}
}
