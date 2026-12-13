package netutil

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChildProxyEnvBlocksWinINETSocks5(t *testing.T) {
	// WinINET pure socks5 proxy must not leak socks5:// into ChildProxyEnv (npm rejects socks5 HTTP_PROXY).
	winSocks := ProxyConfig{
		Mode: ProxyModeWinINET, Alive: true,
		HTTPProxy: "socks5://127.0.0.1:10808", HTTPSProxy: "socks5://127.0.0.1:10808",
		rawHTTPProxy: "socks5://127.0.0.1:10808", rawHTTPSProxy: "socks5://127.0.0.1:10808",
	}
	if got := winSocks.ChildProxyEnv(); len(got) != 0 {
		t.Fatalf("WinINET socks5 proxy must not emit HTTP_PROXY/HTTPS_PROXY in ChildProxyEnv, got %v", got)
	}
}

func TestProbeEndpointTraceGeoBlockAndAuthDecoupling(t *testing.T) {
	direct := ProxyConfig{Mode: ProxyModeDirect, Source: "direct", Alive: true}

	// CN / HK / MO geo-blocked when checkGeoBlock=true, NOT geo-blocked when checkGeoBlock=false
	for _, loc := range []string{"CN", "HK", "MO"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "fl=123\nip=1.2.3.4\ncolo=hkg\nloc=%s\n", strings.ToLower(loc))
		}))
		resBlocked := ProbeEndpoint(context.Background(), srv.URL, direct, true)
		if !resBlocked.Reachable || resBlocked.StatusCode != 200 || resBlocked.ExitLoc != loc || resBlocked.ExitColo != "HKG" || !resBlocked.GeoBlocked {
			t.Fatalf("expected GeoBlocked=true for %s, got %+v", loc, resBlocked)
		}
		resCustom := ProbeEndpoint(context.Background(), srv.URL, direct, false)
		if !resCustom.Reachable || resCustom.GeoBlocked || resCustom.ExitLoc != loc {
			t.Fatalf("expected GeoBlocked=false for custom relay %s, got %+v", loc, resCustom)
		}
		srv.Close()
	}

	// Non-blocked region (US)
	usSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "ip=8.8.8.8\ncolo=SJC\nloc=US\n")
	}))
	defer usSrv.Close()
	if res := ProbeEndpoint(context.Background(), usSrv.URL, direct, true); !res.Reachable || res.GeoBlocked || res.ExitLoc != "US" {
		t.Fatalf("expected US reachable and not geo-blocked, got %+v", res)
	}

	// Non-geo endpoint (checkGeoBlock=false): 204/200 are Reachable=true, while 403 -> blocked and 401/404 -> http_error.
	for _, code := range []int{http.StatusNoContent, http.StatusOK} {
		okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
		}))
		res := ProbeEndpoint(context.Background(), okSrv.URL, direct, false)
		okSrv.Close()
		if !res.Reachable || res.StatusCode != code || res.GeoBlocked {
			t.Fatalf("non-geo HTTP %d: expected Reachable=true, got %+v", code, res)
		}
	}
	for _, tc := range []struct {
		name    string
		code    int
		wantCat string
	}{
		{"403 WAF", http.StatusForbidden, "blocked"},
		{"401 Unauthorized", http.StatusUnauthorized, "http_error"},
		{"404 Not Found", http.StatusNotFound, "http_error"},
	} {
		errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
		}))
		res := ProbeEndpoint(context.Background(), errSrv.URL, direct, false)
		errSrv.Close()
		if res.Reachable || res.StatusCode != tc.code || res.ErrorCategory != tc.wantCat || res.ErrorDetail == "" {
			t.Fatalf("non-geo %s: expected Reachable=false category=%q, got %+v", tc.name, tc.wantCat, res)
		}
	}

	// Official /cdn-cgi/trace endpoint (checkGeoBlock=true) MUST reject 403, 407, 502, and hijacked 200 HTML.
	for _, tc := range []struct {
		name    string
		code    int
		body    string
		wantCat string
	}{
		{"403 WAF", http.StatusForbidden, "Forbidden", "blocked"},
		{"407 Proxy Auth", http.StatusProxyAuthRequired, "Auth required", "proxy_auth"},
		{"502 Bad Gateway", http.StatusBadGateway, "Bad Gateway", "proxy_upstream"},
		{"200 Hijacked HTML", http.StatusOK, "<html><body>WiFi Login</body></html>", "hijacked"},
	} {
		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.code)
			_, _ = fmt.Fprint(w, tc.body)
		}))
		res := ProbeEndpoint(context.Background(), badSrv.URL, direct, true)
		badSrv.Close()
		if res.Reachable || res.ErrorCategory != tc.wantCat || res.ErrorDetail == "" {
			t.Fatalf("%s: expected Reachable=false category=%q, got %+v", tc.name, tc.wantCat, res)
		}
	}
	// Custom API endpoint (checkGeoBlock=false) MUST reject 407 and 502 as Reachable=false.
	for _, code := range []int{http.StatusProxyAuthRequired, http.StatusBadGateway} {
		badAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
		}))
		res := ProbeEndpoint(context.Background(), badAPI.URL, direct, false)
		badAPI.Close()
		if res.Reachable || res.ErrorDetail == "" {
			t.Fatalf("custom API HTTP %d: expected Reachable=false, got %+v", code, res)
		}
	}
}
