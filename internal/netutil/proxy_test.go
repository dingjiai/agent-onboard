package netutil

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestProxySettingsSignature(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://user:proxySecret@127.0.0.1:7890")
	before := ProxySettingsSignature()
	if len(before) != 64 || strings.Contains(before, "proxySecret") || before != ProxySettingsSignature() {
		t.Fatal("proxy signature must be stable and opaque")
	}
	t.Setenv("HTTPS_PROXY", "http://user:proxySecret@127.0.0.1:7891")
	if before == ProxySettingsSignature() {
		t.Fatal("changed proxy settings did not invalidate the signature")
	}
}

func TestResolveProxyPrecedenceWinINETAndRedaction(t *testing.T) {
	secret := "proxyPassSecret99"
	env := map[string]string{
		"HTTPS_PROXY": "http://corpuser:" + secret + "@proxy.corp.local:8443",
		"NO_PROXY":    "localhost,127.0.0.1,.internal.local,10.0.0.0/8",
	}
	cfg := ResolveProxyWith(
		context.Background(),
		func(k string) string { return env[k] },
		func() (WinINETSettings, error) {
			return WinINETSettings{Enabled: true, Server: "127.0.0.1:7890"}, nil
		},
		nil,
	)
	if cfg.Mode != ProxyModeEnv || !cfg.Alive {
		t.Fatalf("expected alive ProxyModeEnv, got %+v", cfg)
	}
	rawJSON, _ := json.Marshal(cfg)
	if strings.Contains(string(rawJSON), secret) {
		t.Fatalf("ProxyConfig leaked secret in JSON: %s", string(rawJSON))
	}
	if cfg.ChildProxyEnv() != nil {
		t.Fatalf("ChildProxyEnv must be nil for env proxy mode")
	}

	reqHTTPS, _ := http.NewRequest(http.MethodGet, "https://registry.npmmirror.com/pkg", nil)
	pu, err := cfg.ProxyFunc()(reqHTTPS)
	if err != nil || pu == nil || pu.User == nil {
		t.Fatalf("expected runtime proxy URL to retain auth in memory, got %v (err=%v)", pu, err)
	}
	reqBypass, _ := http.NewRequest(http.MethodGet, "https://api.internal.local/v1", nil)
	if bp, err := cfg.ProxyFunc()(reqBypass); err != nil || bp != nil {
		t.Fatalf("expected NO_PROXY bypass for .internal.local, got %v, %v", bp, err)
	}

	badCfg := ResolveProxyWith(
		context.Background(),
		func(k string) string {
			if k == "ALL_PROXY" {
				return "socks4://user:" + secret + "@127.0.0.1:1080"
			}
			return ""
		},
		nil,
		nil,
	)
	if badCfg.Alive || strings.Contains(badCfg.Warning, secret) {
		t.Fatalf("expected dead unsupported proxy without leaked secret, got %+v", badCfg)
	}
}

func TestResolveProxyWinINETLiveAndDeadFallback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	aliveCfg := ResolveProxyWith(
		context.Background(),
		nil,
		func() (WinINETSettings, error) {
			return WinINETSettings{
				Enabled:  true,
				Server:   ln.Addr().String(),
				Override: "*.corp.local;<local>",
			}, nil
		},
		nil,
	)
	if aliveCfg.Mode != ProxyModeWinINET || !aliveCfg.Alive {
		t.Fatalf("expected alive WinINET proxy, got %+v", aliveCfg)
	}
	childEnv := strings.Join(aliveCfg.ChildProxyEnv(), "\n")
	if !strings.Contains(childEnv, "HTTP_PROXY=http://"+ln.Addr().String()) || !strings.Contains(childEnv, ".corp.local") || strings.Contains(childEnv, "<local>") {
		t.Fatalf("unexpected ChildProxyEnv: %s", childEnv)
	}

	httpOnly, httpsNone := parseWinINETProxyServer("http=127.0.0.1:7890")
	if httpOnly != "http://127.0.0.1:7890" || httpsNone != "" {
		t.Fatalf("unexpected http-only parse: http=%q https=%q", httpOnly, httpsNone)
	}
	httpMix, httpsSocks := parseWinINETProxyServer("http=127.0.0.1:7890;socks=127.0.0.1:1080")
	if httpMix != "http://127.0.0.1:7890" || httpsSocks != "socks5://127.0.0.1:1080" {
		t.Fatalf("expected socks5 fallback for https, got http=%q https=%q", httpMix, httpsSocks)
	}

	deadCfg := ResolveProxyWith(
		context.Background(),
		nil,
		func() (WinINETSettings, error) {
			return WinINETSettings{Enabled: true, Server: "127.0.0.1:65530"}, nil
		},
		func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("connection refused")
		},
	)
	if deadCfg.Mode != ProxyModeWinINETDead || deadCfg.Alive || deadCfg.ChildProxyEnv() != nil {
		t.Fatalf("expected ProxyModeWinINETDead fallback, got %+v", deadCfg)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://registry.npmmirror.com", nil)
	if u, err := deadCfg.ProxyFunc()(req); err != nil || u != nil {
		t.Fatalf("dead WinINET proxy must route direct, got %v, %v", u, err)
	}
}

func TestShouldBypassUnifiedRules(t *testing.T) {
	rules := "*.corp.local;10.0.0.0/8,.example.com,api.port.local:8443,<local>"
	cases := []struct {
		target string
		want   bool
	}{
		{"localhost", true},
		{"127.0.0.1:8080", true},
		{"[::1]:443", true},
		{"intranet", true},
		{"a.b.corp.local", true},
		{"10.24.1.9:443", true},
		{"example.com", true},
		{"sub.example.com", true},
		{"api.port.local:8443", true},
		{"api.port.local:443", false},
		{"registry.npmmirror.com:443", false},
	}
	for _, tc := range cases {
		if got := ShouldBypass(tc.target, rules); got != tc.want {
			t.Fatalf("ShouldBypass(%q) = %v, want %v", tc.target, got, tc.want)
		}
	}
}

func TestClassifyNetworkErrorAndRedirectPolicy(t *testing.T) {
	deadCfg := ProxyConfig{Mode: ProxyModeWinINETDead, ProbeTarget: "127.0.0.1:7890"}
	if cat, _ := ClassifyNetworkError(&net.DNSError{Err: "no such host", Name: "certificate.invalid"}, deadCfg); cat != "dns" {
		t.Fatalf("expected dns category, got %q", cat)
	}
	expiredErr := x509.CertificateInvalidError{Reason: x509.Expired}
	if cat, hint := ClassifyNetworkError(expiredErr, ProxyConfig{}); cat != "tls" || !IsClockSkewTLSError(expiredErr) || !strings.Contains(hint, "立即同步") {
		t.Fatalf("expected clock-skew tls hint, got cat=%q hint=%q", cat, hint)
	}
	if cat, _ := ClassifyNetworkError(errors.New("dial tcp: connection refused"), deadCfg); cat != "proxy" {
		t.Fatalf("expected dead-proxy fallback error to surface proxy category, got %q", cat)
	}
	if cat, _ := ClassifyNetworkError(context.DeadlineExceeded, ProxyConfig{}); cat != "timeout" {
		t.Fatalf("expected timeout category, got %q", cat)
	}

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer origin.Close()

	client := NewHTTPClient(0, ProxyConfig{Mode: ProxyModeDirect})
	reqAuth, _ := http.NewRequest(http.MethodGet, origin.URL, nil)
	reqAuth.Header.Set("Authorization", "Bearer sk-secret-12345678")
	if _, err := client.Do(reqAuth); err == nil || !strings.Contains(err.Error(), "refusing cross-host redirect") {
		t.Fatalf("expected cross-host credential redirect refusal, got %v", err)
	}

	reqGoog, _ := http.NewRequest(http.MethodGet, origin.URL, nil)
	reqGoog.Header.Set("X-Goog-Api-Key", "AIzaSySecretKey0123456789012345")
	if _, err := client.Do(reqGoog); err == nil || !strings.Contains(err.Error(), "refusing cross-host redirect") {
		t.Fatalf("expected cross-host X-Goog-Api-Key redirect refusal, got %v", err)
	}

	uHTTPS, _ := url.Parse("https://a.example.com/file")
	uHTTP, _ := url.Parse("http://a.example.com/file")
	err := defaultCheckRedirect(&http.Request{Method: http.MethodGet, URL: uHTTP}, []*http.Request{{Method: http.MethodGet, URL: uHTTPS}})
	var rpe *RedirectPolicyError
	if err == nil || !errors.As(err, &rpe) || !strings.Contains(err.Error(), "refusing redirect downgrade") {
		t.Fatalf("expected typed RedirectPolicyError for HTTPS->HTTP downgrade, got %v", err)
	}

	guarded := WrapRedirectGuard(nil, "https://cdn.example.com/pkg.zip", nil)
	pubReq, _ := http.NewRequest(http.MethodGet, "https://cdn.example.com/pkg.zip", nil)
	loopReq, _ := http.NewRequest(http.MethodGet, "https://127.0.0.1:8080/pkg.zip", nil)
	if err := guarded.CheckRedirect(loopReq, []*http.Request{pubReq}); !errors.As(err, &rpe) {
		t.Fatalf("expected RedirectPolicyError for public->loopback redirect, got %v", err)
	}

	crossReq, _ := http.NewRequest(http.MethodGet, "https://mirror.example.org/pkg.zip", nil)
	crossReq.Header.Set("Authorization", "Bearer secret")
	crossReq.Header.Set("X-Goog-Api-Key", "AIzaSecret")
	if err := guarded.CheckRedirect(crossReq, []*http.Request{pubReq}); err != nil {
		t.Fatalf("unexpected error on allowed cross-host HTTPS redirect: %v", err)
	}
	if crossReq.Header.Get("Authorization") != "" || crossReq.Header.Get("X-Goog-Api-Key") != "" {
		t.Fatalf("expected sensitive headers stripped across hosts, got %v", crossReq.Header)
	}

	// Second hop on same hostB after hostA -> hostB/1 must still strip headers re-copied from via[0].
	hop2Req, _ := http.NewRequest(http.MethodGet, "https://mirror.example.org/pkg-final.zip", nil)
	hop2Req.Header.Set("Authorization", "Bearer secret")
	hop2Req.Header.Set("X-Goog-Api-Key", "AIzaSecret")
	if err := guarded.CheckRedirect(hop2Req, []*http.Request{pubReq, crossReq}); err != nil {
		t.Fatalf("unexpected error on 2nd hop cross-host HTTPS redirect: %v", err)
	}
	if hop2Req.Header.Get("Authorization") != "" || hop2Req.Header.Get("X-Goog-Api-Key") != "" {
		t.Fatalf("expected sensitive headers stripped on 2nd hop relative to via[0], got %v", hop2Req.Header)
	}
}
