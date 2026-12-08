package selfupdate

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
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
		{"0.1.5-x-y-z.--", "0.1.5-x-y-z.--", "x-y-z.--", ""},
		{"0.1.4+20261208.001", "0.1.4+20261208.001", "", "20261208.001"},
		{"v0.1.5-rc.1+build.007", "0.1.5-rc.1+build.007", "rc.1", "build.007"},
		{"1.0.0-99999999999999999999999999", "1.0.0-99999999999999999999999999", "99999999999999999999999999", ""},
	}
	for _, tc := range validCases {
		got, err := ParseSemVer(tc.raw)
		if err != nil {
			t.Fatalf("ParseSemVer(%q) unexpected error: %v", tc.raw, err)
		}
		if got.String() != tc.wantCanon || got.Prerelease != tc.wantPre || got.Build != tc.wantBuild {
			t.Fatalf("ParseSemVer(%q) = %+v (str=%q), want canon=%q pre=%q build=%q",
				tc.raw, got, got.String(), tc.wantCanon, tc.wantPre, tc.wantBuild)
		}
	}

	invalidCases := []string{
		"",
		"v",
		"dev",
		"latest",
		"0.1",
		"v0.1",
		"1",
		"v1",
		"0.1.2.3",
		"v0.1.2.3",
		"vV0.1.2",
		"vv0.1.2",
		"V0.1.2",
		"+0.+1.+5",
		"+0.1.2",
		"0.+1.2",
		"0.1.+2",
		"-0.1.2",
		"0.-1.2",
		"0.1.-2",
		"01.02.03",
		"01.2.3",
		"0.02.3",
		"0.2.03",
		"00.1.2",
		" 0.1.4",
		"0.1.4 ",
		"0.1.2-",
		"0.1.2+",
		"0.1.2-+",
		"0.1.2-rc..1",
		"0.1.2-.rc",
		"0.1.2-rc.",
		"0.1.2-01",
		"0.1.2-rc.01",
		"0.1.2-rc_1",
		"0.1.2+build..1",
		"0.1.2+.build",
		"0.1.2+build.",
		"0.1.2+build_1",
		"0.1.2+a+b",
		"99999999999999999999999999.0.0",
	}
	for _, raw := range invalidCases {
		if got, err := ParseSemVer(raw); err == nil {
			t.Fatalf("ParseSemVer(%q) succeeded as %+v, expected strict SemVer 2.0.0 rejection", raw, got)
		}
	}

	// SemVer 2.0.0 §11 total-order chain + big numeric prerelease comparison without int overflow.
	ordered := []string{
		"0.1.4",
		"1.0.0-0",
		"1.0.0-99999999999999999999999999",
		"1.0.0-100000000000000000000000000",
		"1.0.0-100000000000000000000000000a",
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0-rc.99999999999999999999999999",
		"1.0.0-rc.100000000000000000000000000",
		"1.0.0",
	}
	for i := 0; i < len(ordered); i++ {
		for j := 0; j < len(ordered); j++ {
			got, err := CompareSemVer(ordered[i], ordered[j])
			if err != nil {
				t.Fatalf("CompareSemVer(%q, %q) unexpected error: %v", ordered[i], ordered[j], err)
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

	// Build metadata must be ignored in precedence.
	if cmp, err := CompareSemVer("v0.1.4+build.1", "0.1.4+build.999"); err != nil || cmp != 0 {
		t.Fatalf("expected build metadata ignored (cmp=0, err=nil), got cmp=%d err=%v", cmp, err)
	}
}

func TestEvaluateUpdateFailClosedAndChannelGuard(t *testing.T) {
	cases := []struct {
		name      string
		cur       string
		rem       string
		allowPre  bool
		wantUpd   bool
		wantError bool
	}{
		// Valid stable upgrades & anti-downgrade
		{"stable_upgrade_no_v", "0.1.4", "0.1.5", false, true, false},
		{"stable_upgrade_with_v", "v0.1.4", "v0.2.0", false, true, false},
		{"stable_same_version", "0.2.0", "v0.2.0", false, false, false},
		{"stable_same_diff_build", "0.2.0", "0.2.0+20261208", false, false, false},
		{"stable_anti_downgrade", "0.2.0", "v0.1.1", false, false, false},
		{"stable_vs_older_rc", "0.2.0", "0.2.0-rc.1", true, false, false},

		// Channel guard: Stable -> Pre-release blocked unless allowPrerelease == true
		{"channel_guard_blocks_rc", "0.1.4", "0.1.5-rc.1", false, false, false},
		{"channel_guard_allows_rc_opt_in", "0.1.4", "0.1.5-rc.1", true, true, false},

		// Pre-release channel users
		{"rc_upgrades_to_stable", "0.1.5-rc.1", "0.1.5", false, true, false},
		{"rc_upgrades_to_next_rc", "0.1.5-rc.1", "0.1.5-rc.2", false, true, false},
		{"rc_refuses_older_stable", "0.2.0-rc.1", "0.1.9", false, false, false},

		// Local dev builds ("dev" and "*-dev")
		{"dev_upgrades_to_stable", "dev", "0.1.4", false, true, false},
		{"dev_blocks_rc_by_default", "dev", "0.1.5-rc.1", false, false, false},
		{"dev_allows_rc_when_opted_in", "dev", "0.1.5-rc.1", true, true, false},
		{"semver_dev_upgrades_to_stable", "0.1.0-dev", "0.1.4", false, true, false},
		{"semver_dev_blocks_rc_by_default", "0.1.0-dev", "0.1.5-rc.1", false, false, false},
		{"semver_dev_allows_alpha_opt_in", "0.1.0-dev", "0.1.0-alpha.1", true, true, false},

		// Fail-closed invalid remote versions (ENG-P0-2)
		{"fail_closed_remote_two_part", "0.1.4", "0.1", false, false, true},
		{"fail_closed_remote_v_two_part", "0.1.4", "v0.1", false, false, true},
		{"fail_closed_remote_double_v", "0.1.4", "vV0.1.2", false, false, true},
		{"fail_closed_remote_plus_signs", "0.1.4", "+0.+1.+5", false, false, true},
		{"fail_closed_remote_leading_zero", "0.1.4", "01.02.03", false, false, true},
		{"fail_closed_remote_latest", "0.1.4", "latest", false, false, true},
		{"fail_closed_remote_empty", "dev", "", false, false, true},
		{"fail_closed_remote_invalid_on_dev", "0.1.0-dev", "0.1", false, false, true},

		// Fail-closed unparseable non-dev current versions
		{"fail_closed_local_two_part", "0.2", "0.2.0", false, false, true},
		{"fail_closed_local_upper_V", "V0.1.4", "0.2.0", false, false, true},
		{"fail_closed_local_unknown", "custom-build", "0.2.0", false, false, true},
		{"fail_closed_local_bare_dash_dev", "-dev", "0.2.0", false, false, true},
		{"fail_closed_local_empty", "", "0.2.0", false, false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvaluateUpdate(tc.cur, tc.rem, tc.allowPre)
			if tc.wantError {
				if err == nil {
					t.Fatalf("EvaluateUpdate(%q, %q, %v) = (%v, nil), expected fail-closed error",
						tc.cur, tc.rem, tc.allowPre, got)
				}
				if got {
					t.Fatalf("EvaluateUpdate returned true alongside error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("EvaluateUpdate(%q, %q, %v) unexpected error: %v",
					tc.cur, tc.rem, tc.allowPre, err)
			}
			if got != tc.wantUpd {
				t.Fatalf("EvaluateUpdate(%q, %q, %v) = %v, want %v",
					tc.cur, tc.rem, tc.allowPre, got, tc.wantUpd)
			}
		})
	}
}

func TestValidateUpdateURLAndManifestPolicy(t *testing.T) {
	// Valid URLs
	for _, okURL := range []struct {
		raw       string
		allowLoop bool
	}{
		{"https://get.dingjiai.com/manifest.json", false},
		{"https://github.com/dingjiai/agent-onboard/releases/download/v0.1.5/agent-onboard.exe", false},
		{"https://nexus.corp.local:8443/@dingjiai/agent-onboard.exe", false},
		{"http://127.0.0.1:8080/manifest.json", true},
		{"http://127.0.0.2:8080/bin.exe", true},
		{"http://[::1]:8080/bin.exe", true},
		{"http://[::ffff:127.0.0.1]:8080/bin.exe", true},
		{"http://localhost:8080/bin.exe", true},
		{"http://LOCALHOST/manifest.json", true},
	} {
		if _, err := ValidateUpdateURL(okURL.raw, okURL.allowLoop); err != nil {
			t.Fatalf("ValidateUpdateURL(%q, %v) unexpected error: %v", okURL.raw, okURL.allowLoop, err)
		}
	}

	// Rejected URLs
	for _, badURL := range []struct {
		raw       string
		allowLoop bool
	}{
		{"", true},
		{"/relative/path.exe", true},
		{"https:opaque.example.com/bin.exe", true},
		{"ftp://get.dingjiai.com/bin.exe", true},
		{"file:///C:/Windows/System32/calc.exe", true},
		{"http://127.0.0.1:8080/bin.exe", false},
		{"http://[::1]:8080/bin.exe", false},
		{"http://localhost:8080/bin.exe", false},
		{"http://0.0.0.0:8080/bin.exe", true},
		{"http://[::]:8080/bin.exe", true},
		{"http://192.168.1.10:8080/bin.exe", true},
		{"http://localhost.evil.example.com/bin.exe", true},
		{"http://external.example.com/bin.exe", true},
		{"https://get.dingjiai.com:99999/bin.exe", true},
		{"https://get.dingjiai.com/bin.exe\r\nX-Injected: 1", true},
	} {
		if u, err := ValidateUpdateURL(badURL.raw, badURL.allowLoop); err == nil {
			t.Fatalf("ValidateUpdateURL(%q, %v) accepted %v, expected rejection", badURL.raw, badURL.allowLoop, u)
		}
	}

	// Embedded userinfo must be rejected AND credentials must never appear in the error text.
	_, credErr := ValidateUpdateURL("https://admin:SuperSecretPass123@get.dingjiai.com/manifest.json", true)
	if credErr == nil {
		t.Fatalf("expected URL with userinfo to be rejected")
	}
	if strings.Contains(credErr.Error(), "SuperSecretPass123") || strings.Contains(credErr.Error(), "admin") {
		t.Fatalf("ValidateUpdateURL error leaked embedded credentials: %v", credErr)
	}

	// ResolveManifestURLs must NEVER promote allowLoopbackHTTP from non-loopback http:// or env vars.
	if _, allow := ResolveManifestURLs(Config{
		ExplicitManifestURL: "http://evil.example.com/manifest.json",
		Getenv:              emptyGetenv,
	}); allow {
		t.Fatalf("non-loopback ExplicitManifestURL must NEVER promote allowLoopbackHTTP")
	}
	if _, allow := ResolveManifestURLs(Config{
		UpdateBaseURL: "http://evil.example.com",
		Getenv:        emptyGetenv,
	}); allow {
		t.Fatalf("non-loopback UpdateBaseURL must NEVER promote allowLoopbackHTTP")
	}
	if _, allow := ResolveManifestURLs(Config{
		UpdateBases: []string{"http://evil.example.com"},
		Getenv:      emptyGetenv,
	}); allow {
		t.Fatalf("non-loopback UpdateBases must NEVER promote allowLoopbackHTTP")
	}
	if _, allow := ResolveManifestURLs(Config{
		Getenv: func(k string) string {
			if k == "AGENT_ONBOARD_MANIFEST_URL" {
				return "http://127.0.0.1:8080/manifest.json"
			}
			return ""
		},
	}); allow {
		t.Fatalf("AGENT_ONBOARD_MANIFEST_URL env var must NOT auto-promote allowLoopbackHTTP")
	}
	if _, allow := ResolveManifestURLs(Config{
		ExplicitManifestURL: "http://127.0.0.1:8080/manifest.json",
		Getenv:              emptyGetenv,
	}); !allow {
		t.Fatalf("strict loopback ExplicitManifestURL should allow loopback HTTP")
	}
}

func TestLoopbackHTTP302RedirectToExternalHTTPBlocked(t *testing.T) {
	fastTimers(t)

	evilPayload := []byte("evil-unencrypted-redirect-payload")
	sum := sha256.Sum256(evilPayload)
	payloadHash := hex.EncodeToString(sum[:])
	platformKey := runtime.GOOS + "/" + runtime.GOARCH

	var externalHits atomic.Int32
	srvExternal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalHits.Add(1)
		_, _ = w.Write(evilPayload)
	}))
	defer srvExternal.Close()

	extAddr := srvExternal.Listener.Addr().String()

	var srvLoopback *httptest.Server
	srvLoopback = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.2.0",
				"artifacts": map[string]any{
					platformKey: map[string]string{
						"url":    srvLoopback.URL + "/download-redir",
						"sha256": payloadHash,
					},
				},
			})
		case "/manifest-redir":
			http.Redirect(w, r, "http://external-mirror.example.com/manifest.json", http.StatusFound)
		case "/download-redir":
			http.Redirect(w, r, "http://external-mirror.example.com/payload.exe", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvLoopback.Close()

	// Route external-mirror.example.com in-process to srvExternal so zero external
	// DNS/network packets are ever emitted even if the redirect guard regressed.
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

	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "agent-onboard.exe")
	origBytes := []byte("original-safe-v0.1.4-binary")
	if err := os.WriteFile(fakeExe, origBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Binary download 302 redirect: http://127.0.0.1 -> http://external-mirror.example.com MUST be blocked!
	_, err := Apply(context.Background(), Config{
		CurrentVersion:      "0.1.4",
		ExplicitManifestURL: srvLoopback.URL + "/manifest.json",
		HTTPClient:          routedClient,
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
	})
	if err == nil {
		t.Fatalf("expected 302 redirect from http://127.0.0.1 to http://external-mirror.example.com to be blocked")
	}
	if externalHits.Load() != 0 {
		t.Fatalf("external server must receive 0 hits when redirect is blocked, got %d", externalHits.Load())
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, origBytes) {
		t.Fatalf("executable must remain untouched when 302 redirect is blocked")
	}

	// 2. Manifest fetch 302 redirect: http://127.0.0.1 -> http://external-mirror.example.com MUST also be blocked!
	_, mErr := Check(context.Background(), Config{
		CurrentVersion:      "0.1.4",
		ExplicitManifestURL: srvLoopback.URL + "/manifest-redir",
		HTTPClient:          routedClient,
		Getenv:              emptyGetenv,
	})
	if mErr == nil {
		t.Fatalf("expected manifest 302 redirect to external HTTP host to be blocked")
	}
	if externalHits.Load() != 0 {
		t.Fatalf("external server must receive 0 hits on manifest redirect block, got %d", externalHits.Load())
	}

	// 3. Legitimate loopback -> loopback 302 redirect succeeds when allowLoopbackHTTP == true.
	goodPayload := []byte("legitimate-v0.2.0-loopback-mirror-binary")
	goodSum := sha256.Sum256(goodPayload)
	goodHash := hex.EncodeToString(goodSum[:])

	srvLoopback2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(goodPayload)
	}))
	defer srvLoopback2.Close()

	var srvLoopback1 *httptest.Server
	srvLoopback1 = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.2.0",
				"artifacts": map[string]any{
					platformKey: map[string]string{
						"url":    srvLoopback1.URL + "/redir-local",
						"sha256": goodHash,
					},
				},
			})
		case "/redir-local":
			http.Redirect(w, r, srvLoopback2.URL+"/bin.exe", http.StatusFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvLoopback1.Close()

	res, okErr := Apply(context.Background(), Config{
		CurrentVersion:      "0.1.4",
		ExplicitManifestURL: srvLoopback1.URL + "/manifest.json",
		HTTPClient:          srvLoopback1.Client(),
		ExePathFunc:         func() (string, error) { return fakeExe, nil },
		TempRoots:           []string{t.TempDir()},
		Getenv:              emptyGetenv,
	})
	if okErr != nil || !res.Applied {
		t.Fatalf("expected loopback->loopback 302 redirect to succeed, res=%+v err=%v", res, okErr)
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, goodPayload) {
		t.Fatalf("expected updated binary after valid loopback redirect")
	}
}

func TestPreDownloadMalformedSHA256RejectedWithZeroBinaryRequests(t *testing.T) {
	fastTimers(t)

	platformKey := runtime.GOOS + "/" + runtime.GOARCH
	var binaryHits atomic.Int32
	var serveHash string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.2.0",
				"artifacts": map[string]any{
					platformKey: map[string]string{
						"url":    srv.URL + "/agent-onboard.exe",
						"sha256": serveHash,
					},
				},
			})
		case "/agent-onboard.exe":
			binaryHits.Add(1)
			_, _ = w.Write([]byte("should-never-be-downloaded"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	fakeExe := filepath.Join(t.TempDir(), "agent-onboard.exe")
	if err := os.WriteFile(fakeExe, []byte("v0.1.4"), 0o755); err != nil {
		t.Fatal(err)
	}

	malformedHashes := []string{
		"not-hex",
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
		strings.Repeat("g", 64),
		" " + strings.Repeat("a", 63),
		strings.Repeat("a", 63) + "\n",
	}

	for _, bad := range malformedHashes {
		serveHash = bad
		_, err := Apply(context.Background(), Config{
			CurrentVersion:    "0.1.4",
			UpdateManifestURL: srv.URL + "/manifest.json",
			HTTPClient:        srv.Client(),
			ExePathFunc:       func() (string, error) { return fakeExe, nil },
			TempRoots:         []string{t.TempDir()},
			Getenv:            emptyGetenv,
		})
		if err == nil {
			t.Fatalf("expected malformed SHA-256 %q to be rejected", bad)
		}
		if !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("expected SHA-256 error message for %q, got: %v", bad, err)
		}
	}

	if binaryHits.Load() != 0 {
		t.Fatalf("expected 0 binary download requests across all malformed SHA-256 cases, got %d", binaryHits.Load())
	}
}

func TestCheckReadOnlyInZipPreviewWhileApplyBlocksBeforeNetwork(t *testing.T) {
	fastTimers(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"version":"0.2.0","artifacts":{}}`))
	}))
	defer srv.Close()

	tempRoot := t.TempDir()
	zipDir := filepath.Join(tempRoot, "Temp1_agent-onboard_v0.1.4.zip")
	if err := os.MkdirAll(zipDir, 0o755); err != nil {
		t.Fatal(err)
	}
	zipExe := filepath.Join(zipDir, "agent-onboard.exe")
	oldMarker := zipExe + ".old"
	if err := os.WriteFile(oldMarker, []byte("keep-old-in-check"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		CurrentVersion:    "0.1.4",
		UpdateManifestURL: srv.URL + "/manifest.json",
		HTTPClient:        srv.Client(),
		AppHome:           t.TempDir(),
		ExePathFunc:       func() (string, error) { return zipExe, nil },
		TempRoots:         []string{tempRoot},
		Getenv:            emptyGetenv,
	}

	// 1. Check must succeed read-only even from a ZIP-preview path and leave .old untouched.
	checkRes, err := Check(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Check in zip-preview should succeed read-only, got error: %v", err)
	}
	if !checkRes.UpdateAvailable || checkRes.RemoteVersion != "0.2.0" {
		t.Fatalf("unexpected CheckResult: %+v", checkRes)
	}
	if _, statErr := os.Stat(oldMarker); statErr != nil {
		t.Fatalf("Check must not delete .old files: %v", statErr)
	}

	// 2. Apply from ZIP-preview must block with ExitEnvBlocked and 0 additional HTTP hits.
	hits.Store(0)
	_, applyErr := Apply(context.Background(), cfg)
	if applyErr == nil {
		t.Fatalf("expected Apply in zip-preview to be blocked")
	}
	if got := ui.ErrorExitCode(applyErr); got != ui.ExitEnvBlocked {
		t.Fatalf("Apply zip-preview exit code = %d, want %d (err=%v)", got, ui.ExitEnvBlocked, applyErr)
	}
	if hits.Load() != 0 {
		t.Fatalf("Apply in zip-preview must make 0 HTTP requests, got %d", hits.Load())
	}
}

func TestApplyFullSwapRollbackSymlinkAndStagingCleanup(t *testing.T) {
	fastTimers(t)

	newPayload := []byte("verified-agent-onboard-v0.2.0-binary")
	sum := sha256.Sum256(newPayload)
	goodHash := hex.EncodeToString(sum[:])
	platformKey := runtime.GOOS + "/" + runtime.GOARCH

	var base1Hits, badBinHits, goodBinHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base1/manifest.json":
			base1Hits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case "/base2/manifest.json":
			_, _ = w.Write([]byte("\xef\xbb\xbf"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "v0.2.0",
				"artifacts": map[string]any{
					platformKey: map[string]any{
						"urls":   []string{srv.URL + "/bad-bin", srv.URL + "/good-bin"},
						"url":    srv.URL + "/bad-bin",
						"sha256": strings.ToUpper(goodHash),
					},
				},
			})
		case "/bad-bin":
			badBinHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "/good-bin":
			goodBinHits.Add(1)
			_, _ = w.Write(newPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "agent-onboard.exe")
	origPayload := []byte("original-agent-onboard-v0.1.4-binary")
	if err := os.WriteFile(fakeExe, origPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-seed stale legacy .new and .new.part debris to verify cleanup on completion.
	if err := os.WriteFile(fakeExe+".new", []byte("stale-new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeExe+".new.part", []byte("stale-part"), 0o644); err != nil {
		t.Fatal(err)
	}

	assertNoStagingDebris := func(dir string) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, ent := range entries {
			name := ent.Name()
			if strings.Contains(name, ".new") || strings.Contains(name, ".part") || strings.Contains(name, ".stage-") {
				t.Fatalf("unexpected leftover staging artifact in %s: %s", dir, name)
			}
		}
	}

	// 1. Simulated swap write failure after .old rename MUST roll back original executable cleanly!
	_, failErr := Apply(context.Background(), Config{
		CurrentVersion:  "0.1.4",
		UpdateBases:     []string{srv.URL + "/base1", srv.URL + "/base2"},
		HTTPClient:      srv.Client(),
		ExePathFunc:     func() (string, error) { return fakeExe, nil },
		TempRoots:       []string{t.TempDir()},
		Getenv:          emptyGetenv,
		ForceBackupSwap: true,
		ReplaceFunc: func(source, target string) error {
			return errors.New("simulated MoveFileEx disk write error")
		},
	})
	if failErr == nil {
		t.Fatalf("expected simulated ReplaceFunc error")
	}
	if got, err := os.ReadFile(fakeExe); err != nil || !bytes.Equal(got, origPayload) {
		t.Fatalf("rollback failed to restore original executable! err=%v got=%q", err, string(got))
	}
	if base1Hits.Load() != 3 {
		t.Fatalf("expected 3 manifest retries on base1, got %d", base1Hits.Load())
	}
	if badBinHits.Load() < 1 || goodBinHits.Load() != 1 {
		t.Fatalf("expected binary mirror failover, bad=%d good=%d", badBinHits.Load(), goodBinHits.Load())
	}
	assertNoStagingDebris(exeDir)

	// 2. Successful full swap replaces executable, preserves .old backup, and leaves zero staging files.
	applyRes, err := Apply(context.Background(), Config{
		CurrentVersion:    "0.1.4",
		UpdateManifestURL: srv.URL + "/base2/manifest.json",
		HTTPClient:        srv.Client(),
		ExePathFunc:       func() (string, error) { return fakeExe, nil },
		TempRoots:         []string{t.TempDir()},
		Getenv:            emptyGetenv,
		ForceBackupSwap:   true,
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !applyRes.Applied || applyRes.RemoteVersion != "v0.2.0" {
		t.Fatalf("unexpected ApplyResult: %+v", applyRes)
	}
	if got, err := os.ReadFile(fakeExe); err != nil || !bytes.Equal(got, newPayload) {
		t.Fatalf("updated executable mismatch: err=%v got=%q", err, string(got))
	}
	if oldGot, err := os.ReadFile(fakeExe + ".old"); err != nil || !bytes.Equal(oldGot, origPayload) {
		t.Fatalf("expected .old backup with original payload: err=%v got=%q", err, string(oldGot))
	}
	assertNoStagingDebris(exeDir)

	// 3. Symlink resolution (filepath.EvalSymlinks): updates real target rather than replacing symlink.
	realDir := t.TempDir()
	linkDir := t.TempDir()
	realExe := filepath.Join(realDir, "agent-onboard.exe")
	linkExe := filepath.Join(linkDir, "agent-onboard-link.exe")
	if err := os.WriteFile(realExe, origPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	if symErr := os.Symlink(realExe, linkExe); symErr == nil {
		symRes, sErr := Apply(context.Background(), Config{
			CurrentVersion:    "0.1.4",
			UpdateManifestURL: srv.URL + "/base2/manifest.json",
			HTTPClient:        srv.Client(),
			ExePathFunc:       func() (string, error) { return linkExe, nil },
			TempRoots:         []string{t.TempDir()},
			Getenv:            emptyGetenv,
		})
		if sErr != nil {
			t.Fatalf("Apply through symlink failed: %v", sErr)
		}
		if got, _ := os.ReadFile(realExe); !bytes.Equal(got, newPayload) {
			t.Fatalf("expected symlink target %s to be updated", realExe)
		}
		if fi, lErr := os.Lstat(linkExe); lErr != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected %s to remain a symlink, fi=%v err=%v", linkExe, fi, lErr)
		}
		_ = symRes
	}
}

func TestAuthenticodeVerificationGate(t *testing.T) {
	fastTimers(t)

	if ExpectedSignerSubject != "" {
		t.Fatalf("ExpectedSignerSubject must default to empty string, got %q", ExpectedSignerSubject)
	}

	unsignedPath := filepath.Join(t.TempDir(), "unsigned-payload.exe")
	unsignedPayload := []byte("MZ-unsigned-test-binary-payload")
	if err := os.WriteFile(unsignedPath, unsignedPayload, 0o755); err != nil {
		t.Fatal(err)
	}

	// Empty expectedSubject MUST be a no-op so dev/community/test builds never break.
	if err := VerifyBinarySignature(unsignedPath, ""); err != nil {
		t.Fatalf("VerifyBinarySignature with empty subject must be no-op, got: %v", err)
	}
	if err := VerifyBinarySignature(unsignedPath, "   "); err != nil {
		t.Fatalf("VerifyBinarySignature with whitespace-only subject must be no-op, got: %v", err)
	}

	// Non-empty expectedSubject MUST fail closed on an unsigned binary.
	if err := VerifyBinarySignature(unsignedPath, "DingJia AI"); err == nil {
		t.Fatalf("VerifyBinarySignature must reject unsigned binary when expectedSubject is non-empty")
	}

	// Literal substring matching must NOT evaluate '*' wildcards.
	subjects := []string{"CN=DingJia AI Official, O=DingJia AI, C=CN"}
	if !matchSignerSubject(subjects, "DingJia AI") {
		t.Fatalf("expected case-insensitive literal substring match")
	}
	if !matchSignerSubject(subjects, "cn=dingjia ai official") {
		t.Fatalf("expected case-insensitive DN match")
	}
	if matchSignerSubject(subjects, "DingJia*Official") {
		t.Fatalf("matchSignerSubject must treat '*' literally, never as a wildcard!")
	}
	if matchSignerSubject(subjects, "Contoso Corp") {
		t.Fatalf("matchSignerSubject matched unrelated subject")
	}

	// End-to-end Apply with ExpectedSignerSubject rejects unsigned download, preserves original exe, and cleans staging.
	sum := sha256.Sum256(unsignedPayload)
	payloadHash := hex.EncodeToString(sum[:])
	platformKey := runtime.GOOS + "/" + runtime.GOARCH

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.2.0",
				"artifacts": map[string]any{
					platformKey: map[string]string{
						"url":    srv.URL + "/unsigned.exe",
						"sha256": payloadHash,
					},
				},
			})
		case "/unsigned.exe":
			_, _ = w.Write(unsignedPayload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "agent-onboard.exe")
	origBytes := []byte("signed-v0.1.4-original")
	if err := os.WriteFile(fakeExe, origBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := Apply(context.Background(), Config{
		CurrentVersion:        "0.1.4",
		UpdateManifestURL:     srv.URL + "/manifest.json",
		HTTPClient:            srv.Client(),
		ExpectedSignerSubject: "DingJia AI",
		ExePathFunc:           func() (string, error) { return fakeExe, nil },
		TempRoots:             []string{t.TempDir()},
		Getenv:                emptyGetenv,
	})
	if err == nil || !strings.Contains(err.Error(), "数字签名") {
		t.Fatalf("expected Authenticode rejection error in Apply, got: %v", err)
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, origBytes) {
		t.Fatalf("original binary must remain intact after Authenticode failure")
	}
	entries, _ := os.ReadDir(exeDir)
	if len(entries) != 1 || entries[0].Name() != "agent-onboard.exe" {
		t.Fatalf("expected all staging files cleaned up after Authenticode failure, found: %v", entries)
	}

	// Verify in-memory X.509 certificate subject extraction helper works cleanly.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject: pkix.Name{
			CommonName:   "DingJia AI Code Signing",
			Organization: []string{"DingJia AI"},
			Country:      []string{"CN"},
		},
		NotBefore: time.Now().Add(-time.Hour),
		NotAfter:  time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	parsedCert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if !matchSignerSubject([]string{parsedCert.Subject.String()}, "DingJia AI Code Signing") {
		t.Fatalf("expected x509 Subject %q to match expected signer", parsedCert.Subject.String())
	}
}

func TestRedirectSchemeDowngradeMaxHopsEmptyPayloadAndCanceledContext(t *testing.T) {
	fastTimers(t)

	// 1. https -> http://127.0.0.1 redirect downgrade must be blocked even when allowLoopbackHTTP == true.
	policy := BuildRedirectPolicy(true, 3)
	prevHTTPS, _ := http.NewRequest(http.MethodGet, "https://get.dingjiai.com/manifest.json", nil)
	nextLoopHTTP, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/manifest.json", nil)
	if err := policy(nextLoopHTTP, []*http.Request{prevHTTPS}); err == nil {
		t.Fatalf("expected https -> http://127.0.0.1 redirect downgrade to be rejected")
	}

	// 2. Max redirect hops cap.
	hop1, _ := http.NewRequest(http.MethodGet, "https://get.dingjiai.com/1", nil)
	hop2, _ := http.NewRequest(http.MethodGet, "https://get.dingjiai.com/2", nil)
	hop3, _ := http.NewRequest(http.MethodGet, "https://get.dingjiai.com/3", nil)
	hop4, _ := http.NewRequest(http.MethodGet, "https://get.dingjiai.com/4", nil)
	if err := policy(hop4, []*http.Request{hop1, hop2, hop3}); err == nil {
		t.Fatalf("expected maxHops=3 cap to block 4th hop")
	}

	// 3. 0-byte payload matching empty SHA-256 must be rejected before replacing executable.
	emptyHash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	platformKey := runtime.GOOS + "/" + runtime.GOARCH
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.2.0",
				"artifacts": map[string]any{
					platformKey: map[string]string{
						"url":    srv.URL + "/empty.exe",
						"sha256": emptyHash,
					},
				},
			})
		case "/empty.exe":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	fakeExe := filepath.Join(t.TempDir(), "agent-onboard.exe")
	origBytes := []byte("non-empty-v0.1.4-binary")
	if err := os.WriteFile(fakeExe, origBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), Config{
		CurrentVersion:    "0.1.4",
		UpdateManifestURL: srv.URL + "/manifest.json",
		HTTPClient:        srv.Client(),
		ExePathFunc:       func() (string, error) { return fakeExe, nil },
		TempRoots:         []string{t.TempDir()},
		Getenv:            emptyGetenv,
	}); err == nil {
		t.Fatalf("expected 0-byte update binary to be rejected")
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, origBytes) {
		t.Fatalf("original binary must survive 0-byte payload rejection")
	}

	// 4. Pre-canceled context returns context.Canceled directly.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, cErr := Check(canceledCtx, Config{
		CurrentVersion:    "0.1.4",
		UpdateManifestURL: srv.URL + "/manifest.json",
		HTTPClient:        srv.Client(),
		Getenv:            emptyGetenv,
	})
	if !errors.Is(cErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got: %v", cErr)
	}
}
