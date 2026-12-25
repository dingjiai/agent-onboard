package netutil

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProbeURLHeadFallbackAndEdgeCases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/head-405-partial":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if r.Header.Get("Range") == "bytes=0-0" {
				w.Header().Set("Content-Range", "bytes 0-0/10")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte("x"))
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/head-403-empty-200":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusOK) // 0-byte 200 OK
		case "/head-405-416-empty":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if r.Header.Get("Range") != "" {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/head-drop-conn":
			if r.Method == http.MethodHead {
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
						return
					}
				}
			}
			w.WriteHeader(http.StatusOK)
		case "/not-found":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	for _, path := range []string{"/head-405-partial", "/head-403-empty-200", "/head-405-416-empty", "/head-drop-conn"} {
		res := ProbeURL(context.Background(), srv.Client(), srv.URL+path)
		if res.Err != nil {
			t.Fatalf("ProbeURL(%s) unexpected error: %v (status=%d)", path, res.Err, res.StatusCode)
		}
	}

	res404 := ProbeURL(context.Background(), srv.Client(), srv.URL+"/not-found")
	if res404.Err == nil || res404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 to be unreachable, got status=%d err=%v", res404.StatusCode, res404.Err)
	}
}

func TestRankMirrorsOrderingAndGraceWindow(t *testing.T) {
	ResetMirrorRankCache()
	t.Cleanup(ResetMirrorRankCache)

	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer deadSrv.Close()

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(180 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()

	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(10 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer fastSrv.Close()

	blackholeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(4 * time.Second):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer blackholeSrv.Close()

	// 1. Dead (502) + Slow (180ms) + Fast (10ms) -> [Fast, Slow, Dead]
	got := RankMirrors(
		context.Background(),
		fastSrv.Client(),
		[]string{deadSrv.URL, slowSrv.URL, fastSrv.URL},
		nil,
		RankOptions{Timeout: 1500 * time.Millisecond, GraceWindow: 400 * time.Millisecond},
	)
	if len(got) != 3 || got[0] != fastSrv.URL || got[1] != slowSrv.URL || got[2] != deadSrv.URL {
		t.Fatalf("unexpected ranking: got %v, want [%s, %s, %s]", got, fastSrv.URL, slowSrv.URL, deadSrv.URL)
	}

	// 2. Grace window cuts off blackholed mirror instead of stalling for full 1500ms.
	start := time.Now()
	gotGrace := RankMirrors(
		context.Background(),
		fastSrv.Client(),
		[]string{blackholeSrv.URL, fastSrv.URL},
		nil,
		RankOptions{Timeout: 1500 * time.Millisecond, GraceWindow: 150 * time.Millisecond},
	)
	elapsed := time.Since(start)
	if len(gotGrace) != 2 || gotGrace[0] != fastSrv.URL || gotGrace[1] != blackholeSrv.URL {
		t.Fatalf("unexpected grace ranking: got %v", gotGrace)
	}
	if elapsed >= 900*time.Millisecond {
		t.Fatalf("expected grace window to finish quickly, took %v", elapsed)
	}
}

func TestRankMirrorsRedirectPenetration(t *testing.T) {
	ResetMirrorRankCache()
	t.Cleanup(ResetMirrorRankCache)

	badCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer badCDN.Close()

	goodCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer goodCDN.Close()

	mirrorBad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, badCDN.URL+"/pkg.7z.exe", http.StatusFound)
	}))
	defer mirrorBad.Close()

	mirrorGood := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, goodCDN.URL+"/pkg.7z.exe", http.StatusFound)
	}))
	defer mirrorGood.Close()

	got := RankMirrors(
		context.Background(),
		mirrorGood.Client(),
		[]string{mirrorBad.URL, mirrorGood.URL},
		func(base string) string { return strings.TrimRight(base, "/") + "/v1/pkg.7z.exe" },
		RankOptions{Timeout: 1500 * time.Millisecond},
	)
	if len(got) != 2 || got[0] != mirrorGood.URL || got[1] != mirrorBad.URL {
		t.Fatalf("expected redirect to healthy CDN to win: got %v", got)
	}
}

func TestRankMirrorsCacheIsolation(t *testing.T) {
	ResetMirrorRankCache()
	t.Cleanup(ResetMirrorRankCache)

	var hitsA, hitsB atomic.Int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srvA.Close()

	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srvB.Close()

	candidates := []string{srvA.URL, srvB.URL}
	directKey := (ProxyConfig{Mode: ProxyModeDirect, Alive: true}).CacheKey()
	proxyKey := (ProxyConfig{Mode: ProxyModeEnv, HTTPProxy: "http://127.0.0.1:7890", Alive: true}).CacheKey()

	// 1. First rank caches [srvB, srvA].
	r1 := RankMirrors(context.Background(), srvB.Client(), candidates, nil, RankOptions{
		CacheKey:    directKey,
		GraceWindow: 300 * time.Millisecond,
	})
	if len(r1) != 2 || r1[0] != srvB.URL {
		t.Fatalf("expected srvB first, got %v", r1)
	}
	a1, b1 := hitsA.Load(), hitsB.Load()

	// 2. Second call with same CacheKey hits cache (zero new HTTP requests) and still returns [srvB, srvA].
	r2 := RankMirrors(context.Background(), srvB.Client(), candidates, nil, RankOptions{CacheKey: directKey})
	if len(r2) != 2 || r2[0] != srvB.URL {
		t.Fatalf("expected cached [srvB, srvA], got %v", r2)
	}
	if hitsA.Load() != a1 || hitsB.Load() != b1 {
		t.Fatalf("expected cache hit without new probes: hitsA %d->%d, hitsB %d->%d", a1, hitsA.Load(), b1, hitsB.Load())
	}

	// 3. Different proxy CacheKey misses cache and probes again.
	_ = RankMirrors(context.Background(), srvB.Client(), candidates, nil, RankOptions{CacheKey: proxyKey})
	if hitsB.Load() <= b1 {
		t.Fatalf("expected different ProxyConfig CacheKey to bypass prior cache entry")
	}

	// 4. ResetMirrorRankCache clears entries.
	ResetMirrorRankCache()
	bBeforeReset := hitsB.Load()
	_ = RankMirrors(context.Background(), srvB.Client(), candidates, nil, RankOptions{CacheKey: directKey})
	if hitsB.Load() <= bBeforeReset {
		t.Fatalf("expected probes after ResetMirrorRankCache")
	}
}

type mockRoundTripper func(*http.Request) (*http.Response, error)

func (f mockRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRaceFirstReachableClockSkewPriority(t *testing.T) {
	client := &http.Client{
		Transport: mockRoundTripper(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Host, "skew") {
				return nil, x509.CertificateInvalidError{Reason: x509.Expired}
			}
			return nil, context.DeadlineExceeded
		}),
	}
	_, err := RaceFirstReachable(context.Background(), client, []string{
		"https://timeout.example.test",
		"https://skew.example.test",
	}, 500*time.Millisecond)
	if err == nil || !IsClockSkewTLSError(err) {
		t.Fatalf("expected TLS clock skew error to be prioritized, got %v", err)
	}
}

func TestProbeURLRejectsCaptivePortalHTML(t *testing.T) {
	ResetMirrorRankCache()
	t.Cleanup(ResetMirrorRankCache)

	portalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html><body>Captive Portal Login</body></html>"))
	}))
	defer portalSrv.Close()

	realSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer realSrv.Close()

	if res := ProbeURL(context.Background(), portalSrv.Client(), portalSrv.URL+"/index.json"); res.Err == nil {
		t.Fatalf("expected captive portal text/html to be rejected, got %+v", res)
	}

	candidates := []string{portalSrv.URL, realSrv.URL}
	key := (ProxyConfig{Mode: ProxyModeDirect, Alive: true}).CacheKey()
	ranked := RankMirrors(context.Background(), realSrv.Client(), candidates, func(base string) string {
		return base + "/index.json"
	}, RankOptions{CacheKey: key, Timeout: time.Second, GraceWindow: 200 * time.Millisecond})
	if len(ranked) != 2 || ranked[0] != realSrv.URL {
		t.Fatalf("expected real JSON mirror to beat captive portal, got %v", ranked)
	}
}

func TestProbeURLAndProbeEndpointSendDefaultUserAgent(t *testing.T) {
	var sawProbeUA, sawEndpointUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/probe":
			sawProbeUA = r.Header.Get("User-Agent")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/endpoint":
			sawEndpointUA = r.Header.Get("User-Agent")
			_, _ = w.Write([]byte("loc=US\ncolo=SJC\n"))
		}
	}))
	defer srv.Close()

	if res := ProbeURL(context.Background(), srv.Client(), srv.URL+"/probe"); res.Err != nil {
		t.Fatalf("ProbeURL: %v", res.Err)
	}
	if sawProbeUA != DefaultUserAgent {
		t.Fatalf("ProbeURL User-Agent = %q, want %q", sawProbeUA, DefaultUserAgent)
	}

	epRes := ProbeEndpoint(context.Background(), srv.URL+"/endpoint", ProxyConfig{Mode: ProxyModeDirect}, true)
	if !epRes.Reachable || sawEndpointUA != DefaultUserAgent {
		t.Fatalf("ProbeEndpoint = (%+v, ua=%q), want reachable with UA %q", epRes, sawEndpointUA, DefaultUserAgent)
	}
}
