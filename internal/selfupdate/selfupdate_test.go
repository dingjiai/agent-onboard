package selfupdate

import (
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
		got, err := ParseSemVer(tc.raw)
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
		if got, err := ParseSemVer(raw); err == nil {
			t.Fatalf("ParseSemVer(%q) succeeded as %+v, expected rejection", raw, got)
		}
	}

	ordered := []string{
		"0.1.4", "1.0.0-0", "1.0.0-alpha", "1.0.0-alpha.1",
		"1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0",
	}
	for i := 0; i < len(ordered); i++ {
		for j := 0; j < len(ordered); j++ {
			got, err := CompareSemVer(ordered[i], ordered[j])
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
