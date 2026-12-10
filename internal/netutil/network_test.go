package netutil

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestNewExplicitProxyConfigAndEffectiveProxyEnv(t *testing.T) {
	for _, bad := range []string{
		"", "invalid-url", "localhost", "http://:7890", "http://127.0.0.1:0", "http://127.0.0.1:99999",
		"http://127.0.0.1:7890/foo", "http://127.0.0.1:7890?a=1", "http://127.0.0.1:7890#frag",
		"ftp://127.0.0.1:21", "http://127.0.0.1:7890\" & calc", "http://127.0.0.1:7890\ncalc",
	} {
		if _, err := NewExplicitProxyConfig(bad, ""); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
	// Explicit scheme with enterprise default port (443/80) must still be accepted.
	if corpCfg, err := NewExplicitProxyConfig("https://proxy.corp.example.com/", ""); err != nil || corpCfg.HTTPSProxy != "https://proxy.corp.example.com" {
		t.Fatalf("expected enterprise scheme-only proxy URL to succeed, got cfg=%+v err=%v", corpCfg, err)
	}
	if _, err := NewExplicitProxyConfig("http://127.0.0.1:7890", "localhost\ncalc"); err == nil {
		t.Fatal("expected error for control char in bypass")
	}
	for _, socks := range []string{"socks5://127.0.0.1:10808", "socks5h://u:secret@127.0.0.1:10808"} {
		_, err := NewExplicitProxyConfig(socks, "")
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError for %s, got %v", socks, err)
		}
	}

	httpCfg, err := NewExplicitProxyConfig("http://user:p%40ss@127.0.0.1:7897", "internal.local")
	if err != nil {
		t.Fatalf("NewExplicitProxyConfig HTTP failed: %v", err)
	}
	if httpCfg.Mode != ProxyModeExplicit || !httpCfg.Alive || httpCfg.Bypass != "internal.local" {
		t.Fatalf("unexpected explicit HTTP config: %+v", httpCfg)
	}
	if strings.Contains(httpCfg.HTTPProxy, "p%40ss") || strings.Contains(httpCfg.HTTPSProxy, "user") {
		t.Fatalf("exported proxy fields leaked credentials: %+v", httpCfg)
	}
	env := httpCfg.EffectiveProxyEnv()
	if !slices.Contains(env, "HTTP_PROXY=http://user:p%40ss@127.0.0.1:7897") ||
		!slices.Contains(env, "HTTPS_PROXY=http://user:p%40ss@127.0.0.1:7897") ||
		!slices.Contains(env, "NODE_USE_ENV_PROXY=1") {
		t.Fatalf("unexpected EffectiveProxyEnv for HTTP: %v", env)
	}
	childEnv := httpCfg.ChildProxyEnv()
	if !slices.Contains(childEnv, "HTTP_PROXY=http://user:p%40ss@127.0.0.1:7897") ||
		!slices.Contains(childEnv, "HTTPS_PROXY=http://user:p%40ss@127.0.0.1:7897") {
		t.Fatalf("ChildProxyEnv must support ProxyModeExplicit HTTP proxy, got %v", childEnv)
	}
	// CacheKey must differentiate credentials on the same proxy host:port.
	httpCfg2, err := NewExplicitProxyConfig("http://user:otherpass@127.0.0.1:7897", "internal.local")
	if err != nil {
		t.Fatalf("NewExplicitProxyConfig HTTP #2 failed: %v", err)
	}
	if httpCfg.CacheKey() == httpCfg2.CacheKey() {
		t.Fatalf("CacheKey collided across different proxy credentials: %q", httpCfg.CacheKey())
	}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
	if pu, err := httpCfg.ProxyFunc()(req); err != nil || pu == nil || pu.Scheme != "http" {
		t.Fatalf("ProxyFunc failed for explicit http: u=%v err=%v", pu, err)
	}
	bypassReq, _ := http.NewRequest(http.MethodGet, "https://internal.local/", nil)
	if bu, err := httpCfg.ProxyFunc()(bypassReq); err != nil || bu != nil {
		t.Fatalf("expected bypass for internal.local, got u=%v err=%v", bu, err)
	}

	// ProxyModeEnv inheriting external ALL_PROXY=socks5:// must NOT emit NODE_USE_ENV_PROXY=1
	// and must NOT copy socks5:// into HTTP_PROXY/HTTPS_PROXY.
	envSocks := ResolveProxyWith(context.Background(), func(k string) string {
		if k == "ALL_PROXY" {
			return "socks5://127.0.0.1:10808"
		}
		return ""
	}, nil, nil)
	sEnv := envSocks.EffectiveProxyEnv()
	if slices.Contains(sEnv, "NODE_USE_ENV_PROXY=1") {
		t.Fatalf("socks5 ProxyModeEnv must not emit NODE_USE_ENV_PROXY=1: %v", sEnv)
	}
	for _, kv := range sEnv {
		if strings.HasPrefix(kv, "HTTP_PROXY=") || strings.HasPrefix(kv, "HTTPS_PROXY=") {
			t.Fatalf("socks5 ALL_PROXY must not leak into HTTP_PROXY/HTTPS_PROXY: %v", sEnv)
		}
	}
	if !slices.Contains(sEnv, "ALL_PROXY=socks5://127.0.0.1:10808") {
		t.Fatalf("expected ALL_PROXY=socks5://127.0.0.1:10808, got %v", sEnv)
	}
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

func startMockTCPServer(t *testing.T, handler func(net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen 127.0.0.1:0 failed: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				handler(conn)
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestSniffLocalProxies(t *testing.T) {
	// 1. Mixed HTTP+SOCKS5 port: MUST be detected as http:// (HTTP-first) when responding to CONNECT with 502
	mixedPort := startMockTCPServer(t, func(c net.Conn) {
		buf := make([]byte, 256)
		n, _ := c.Read(buf)
		if n > 0 && buf[0] == 0x05 {
			_, _ = c.Write([]byte{0x05, 0x00})
			return
		}
		if n > 0 && strings.HasPrefix(string(buf[:n]), "CONNECT ") {
			_, _ = c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
			return
		}
		_, _ = c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
	})

	// 2. Pure SOCKS5 port with username/password auth (method 0x02)
	socksPort := startMockTCPServer(t, func(c net.Conn) {
		buf := make([]byte, 16)
		n, _ := c.Read(buf)
		if n >= 4 && buf[0] == 0x05 && buf[1] == 0x02 && slices.Contains(buf[2:n], 0x02) {
			_, _ = c.Write([]byte{0x05, 0x02})
		}
	})

	// 3. HTTP/1.0 proxy requiring auth (407)
	authProxyPort := startMockTCPServer(t, func(c net.Conn) {
		buf := make([]byte, 256)
		n, _ := c.Read(buf)
		if n > 0 && strings.HasPrefix(string(buf[:n]), "CONNECT ") {
			_, _ = c.Write([]byte("HTTP/1.0 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"p\"\r\n\r\n"))
		}
	})

	// 4. Plain local HTTP web server (returns 404/405/200 to CONNECT) MUST NOT be misclassified as proxy
	plainWebPort := startMockTCPServer(t, func(c net.Conn) {
		buf := make([]byte, 256)
		_, _ = c.Read(buf)
		_, _ = c.Write([]byte("HTTP/1.1 405 Method Not Allowed\r\nContent-Type: text/html\r\n\r\n<h1>405</h1>"))
	})

	// 5. Garbage / non-proxy port
	garbagePort := startMockTCPServer(t, func(c net.Conn) {
		buf := make([]byte, 16)
		_, _ = c.Read(buf)
		_, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.0\r\n"))
	})

	// 6. Closed port
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen temp failed: %v", err)
	}
	closedPort := closedLn.Addr().(*net.TCPAddr).Port
	_ = closedLn.Close()

	start := time.Now()
	got := SniffLocalProxies(context.Background(), "127.0.0.1", []int{socksPort, closedPort, plainWebPort, mixedPort, authProxyPort, garbagePort, mixedPort})
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("SniffLocalProxies took too long: %v", elapsed)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 proxy candidates (excluding plainWebPort), got %+v", got)
	}
	if got[0].Port != socksPort || got[0].Protocol != "socks5" || got[0].URL != fmt.Sprintf("socks5://127.0.0.1:%d", socksPort) {
		t.Fatalf("unexpected candidate[0]: %+v", got[0])
	}
	if got[1].Port != mixedPort || got[1].Protocol != "http" || got[1].URL != fmt.Sprintf("http://127.0.0.1:%d", mixedPort) {
		t.Fatalf("expected Mixed port to be identified as http://, got %+v", got[1])
	}
	if got[2].Port != authProxyPort || got[2].Protocol != "http" {
		t.Fatalf("expected HTTP/1.0 407 proxy to be identified as http://, got %+v", got[2])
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

	// HTTP 401 on custom API endpoint (checkGeoBlock=false) still counts as Reachable=true (decoupled from auth)
	unauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"error":"unauthorized"}`)
	}))
	defer unauthSrv.Close()
	if res := ProbeEndpoint(context.Background(), unauthSrv.URL, direct, false); !res.Reachable || res.StatusCode != 401 || res.GeoBlocked {
		t.Fatalf("expected HTTP 401 on custom API endpoint to be Reachable=true, got %+v", res)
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
