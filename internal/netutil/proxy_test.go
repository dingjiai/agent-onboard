package netutil

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestResolveProxyEnvPrecedenceAndRedaction(t *testing.T) {
	winINETCalled := false
	dialCalled := false

	env := map[string]string{
		"HTTP_PROXY":  "http://alice:s3cr3t@proxy.corp.local:8080",
		"HTTPS_PROXY": "https://bob:p4ssw0rd@secure.corp.local:8443",
		"NO_PROXY":    "localhost,127.0.0.1,.corp.local",
	}
	cfg := ResolveProxyWith(
		context.Background(),
		func(k string) string { return env[k] },
		func() (WinINETSettings, error) {
			winINETCalled = true
			return WinINETSettings{Enabled: true, Server: "127.0.0.1:7890"}, nil
		},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCalled = true
			return nil, errors.New("should not dial")
		},
	)

	if winINETCalled {
		t.Fatalf("expected env proxy to take precedence without querying WinINET")
	}
	if dialCalled {
		t.Fatalf("expected env proxy not to perform TCP dial probe")
	}
	if cfg.Mode != ProxyModeEnv || cfg.Source != "env" || !cfg.Alive {
		t.Fatalf("unexpected env proxy config: %+v", cfg)
	}
	if cfg.HTTPProxy != "http://proxy.corp.local:8080" {
		t.Fatalf("HTTPProxy = %q, want credential-stripped URL", cfg.HTTPProxy)
	}
	if cfg.HTTPSProxy != "https://secure.corp.local:8443" {
		t.Fatalf("HTTPSProxy = %q, want credential-stripped URL", cfg.HTTPSProxy)
	}
	if got := cfg.ChildProxyEnv(); got != nil {
		t.Fatalf("expected ChildProxyEnv() == nil for ProxyModeEnv, got %v", got)
	}

	rawJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	jsonText := string(rawJSON)
	if strings.Contains(jsonText, "s3cr3t") || strings.Contains(jsonText, "p4ssw0rd") || strings.Contains(jsonText, "alice") || strings.Contains(jsonText, "bob") {
		t.Fatalf("serialized ProxyConfig leaked credentials: %s", jsonText)
	}
}

func TestResolveProxyLowercaseAllProxyEnv(t *testing.T) {
	// Clear real process proxy env vars so http.ProxyFromEnvironment does not pick up host state.
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}

	env := map[string]string{
		"all_proxy": "socks5://proxyuser:s3cr3tpass@127.0.0.1:1080",
		"no_proxy":  "*.corp.local,internal.example",
	}
	cfg := ResolveProxyWith(
		context.Background(),
		func(k string) string { return env[k] },
		func() (WinINETSettings, error) { return WinINETSettings{}, nil },
		nil,
	)
	if cfg.Mode != ProxyModeEnv || !cfg.Alive {
		t.Fatalf("expected ProxyModeEnv for lowercase all_proxy, got %+v", cfg)
	}
	if cfg.HTTPProxy != "socks5://127.0.0.1:1080" || cfg.HTTPSProxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("expected credential-stripped socks5 URLs, got http=%q https=%q", cfg.HTTPProxy, cfg.HTTPSProxy)
	}

	rawJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(rawJSON), "proxyuser") || strings.Contains(string(rawJSON), "s3cr3tpass") {
		t.Fatalf("serialized ProxyConfig leaked ALL_PROXY credentials: %s", string(rawJSON))
	}

	pf := cfg.ProxyFunc()
	extReq, _ := http.NewRequest(http.MethodGet, "https://api.openai.com/v1/models", nil)
	gotURL, err := pf(extReq)
	if err != nil || gotURL == nil || gotURL.String() != "socks5://proxyuser:s3cr3tpass@127.0.0.1:1080" {
		t.Fatalf("ProxyFunc(external) = %v err=%v, want socks5://proxyuser:s3cr3tpass@127.0.0.1:1080", gotURL, err)
	}
	bypassReq, _ := http.NewRequest(http.MethodGet, "https://git.corp.local/repo", nil)
	if u, err := pf(bypassReq); err != nil || u != nil {
		t.Fatalf("expected NO_PROXY wildcard host to bypass ALL_PROXY, got u=%v err=%v", u, err)
	}
	subdomainBypassReq, _ := http.NewRequest(http.MethodGet, "https://api.internal.example/v1", nil)
	if u, err := pf(subdomainBypassReq); err != nil || u != nil {
		t.Fatalf("expected NO_PROXY bare-domain subdomain to bypass ALL_PROXY, got u=%v err=%v", u, err)
	}
	loopReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/health", nil)
	if u, err := pf(loopReq); err != nil || u != nil {
		t.Fatalf("expected loopback to bypass ALL_PROXY, got u=%v err=%v", u, err)
	}
}

func TestParseWinINETProxyServerFormatsAndRedaction(t *testing.T) {
	tests := []struct {
		name      string
		server    string
		wantHTTP  string
		wantHTTPS string
	}{
		{
			name:      "unified bare host:port",
			server:    "127.0.0.1:7890",
			wantHTTP:  "http://127.0.0.1:7890",
			wantHTTPS: "http://127.0.0.1:7890",
		},
		{
			name:      "unified trailing semicolon",
			server:    "127.0.0.1:7890;",
			wantHTTP:  "http://127.0.0.1:7890",
			wantHTTPS: "http://127.0.0.1:7890",
		},
		{
			name:      "unified IPv6 host:port",
			server:    "[::1]:7890",
			wantHTTP:  "http://[::1]:7890",
			wantHTTPS: "http://[::1]:7890",
		},
		{
			name:      "unified explicit http scheme",
			server:    "  http://127.0.0.1:7890  ",
			wantHTTP:  "http://127.0.0.1:7890",
			wantHTTPS: "http://127.0.0.1:7890",
		},
		{
			name:      "per-scheme with whitespace and socks",
			server:    " http = 127.0.0.1:7890 ; https = 127.0.0.1:7891 ; socks = 127.0.0.1:7892 ;",
			wantHTTP:  "http://127.0.0.1:7890",
			wantHTTPS: "http://127.0.0.1:7891",
		},
		{
			name:      "per-scheme IPv6 with trailing semicolon",
			server:    "http=[::1]:7890;https=[::1]:7891;",
			wantHTTP:  "http://[::1]:7890",
			wantHTTPS: "http://[::1]:7891",
		},
		{
			name:      "per-scheme explicit https scheme",
			server:    "http=http://proxy.corp:8080;https=https://proxy.corp:8443",
			wantHTTP:  "http://proxy.corp:8080",
			wantHTTPS: "https://proxy.corp:8443",
		},
		{
			name:      "socks only fallback",
			server:    "socks=127.0.0.1:1080",
			wantHTTP:  "socks5://127.0.0.1:1080",
			wantHTTPS: "socks5://127.0.0.1:1080",
		},
		{
			name:      "credentials redacted from displayed fields",
			server:    "http=user1:secret1@127.0.0.1:7890;https=http://user2:secret2@127.0.0.1:7891",
			wantHTTP:  "http://127.0.0.1:7890",
			wantHTTPS: "http://127.0.0.1:7891",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ResolveProxyWith(
				context.Background(),
				func(string) string { return "" },
				func() (WinINETSettings, error) {
					return WinINETSettings{Enabled: true, Server: tc.server}, nil
				},
				func(ctx context.Context, network, addr string) (net.Conn, error) {
					c1, c2 := net.Pipe()
					_ = c2.Close()
					return c1, nil
				},
			)
			if cfg.Mode != ProxyModeWinINET || !cfg.Alive {
				t.Fatalf("expected live wininet proxy, got %+v", cfg)
			}
			if cfg.HTTPProxy != tc.wantHTTP || cfg.HTTPSProxy != tc.wantHTTPS {
				t.Fatalf("got http=%q https=%q, want http=%q https=%q", cfg.HTTPProxy, cfg.HTTPSProxy, tc.wantHTTP, tc.wantHTTPS)
			}
			b, _ := json.Marshal(cfg)
			s := string(b)
			if strings.Contains(s, "secret1") || strings.Contains(s, "secret2") || strings.Contains(s, "user1") || strings.Contains(s, "user2") {
				t.Fatalf("credentials leaked in serialized ProxyConfig: %s", s)
			}
		})
	}
}

func TestResolveProxyWinINETLiveListenerAndChildEnv(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()

	// Accept and immediately close the liveness probe connection.
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	addr := ln.Addr().String()
	dialer := &net.Dialer{Timeout: 500 * time.Millisecond}
	cfg := ResolveProxyWith(
		context.Background(),
		func(string) string { return "" },
		func() (WinINETSettings, error) {
			return WinINETSettings{
				Enabled:  true,
				Server:   addr,
				Override: "localhost;127.0.0.1;*.corp.local;10.*;<local>",
			}, nil
		},
		dialer.DialContext,
	)

	if cfg.Mode != ProxyModeWinINET || cfg.Source != "wininet" || !cfg.Alive {
		t.Fatalf("expected alive ProxyModeWinINET, got %+v", cfg)
	}
	if cfg.ProbeTarget != addr {
		t.Fatalf("ProbeTarget = %q, want %q", cfg.ProbeTarget, addr)
	}
	if cfg.Warning != "" {
		t.Fatalf("unexpected warning for alive proxy: %q", cfg.Warning)
	}

	// Verify ProxyFunc routes external requests and bypasses local/override hosts.
	pf := cfg.ProxyFunc()
	extReq, _ := http.NewRequest(http.MethodGet, "https://api.openai.com/v1/models", nil)
	gotURL, err := pf(extReq)
	if err != nil || gotURL == nil || gotURL.String() != "http://"+addr {
		t.Fatalf("external HTTPS proxy = %v err=%v, want http://%s", gotURL, err, addr)
	}
	bypassReq, _ := http.NewRequest(http.MethodGet, "https://git.corp.local/repo", nil)
	if u, err := pf(bypassReq); err != nil || u != nil {
		t.Fatalf("expected *.corp.local to bypass proxy, got u=%v err=%v", u, err)
	}
	localReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/health", nil)
	if u, err := pf(localReq); err != nil || u != nil {
		t.Fatalf("expected loopback to bypass proxy, got u=%v err=%v", u, err)
	}

	// Verify ChildProxyEnv includes HTTP_PROXY, HTTPS_PROXY, and NO_PROXY.
	childEnv := cfg.ChildProxyEnv()
	envMap := make(map[string]string, len(childEnv))
	for _, kv := range childEnv {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			envMap[k] = v
		}
	}
	if envMap["HTTP_PROXY"] != "http://"+addr {
		t.Fatalf("ChildProxyEnv HTTP_PROXY = %q, want http://%s", envMap["HTTP_PROXY"], addr)
	}
	if envMap["HTTPS_PROXY"] != "http://"+addr {
		t.Fatalf("ChildProxyEnv HTTPS_PROXY = %q, want http://%s", envMap["HTTPS_PROXY"], addr)
	}
	noProxy := envMap["NO_PROXY"]
	for _, want := range []string{"localhost", "127.0.0.1", "::1", ".corp.local", "10.*"} {
		if !strings.Contains(noProxy, want) {
			t.Fatalf("ChildProxyEnv NO_PROXY = %q, missing %q", noProxy, want)
		}
	}
	if strings.Contains(noProxy, "<local>") {
		t.Fatalf("ChildProxyEnv NO_PROXY should not include WinINET token <local>: %q", noProxy)
	}
}

func TestResolveProxyWinINETDeadPortFallsBackToDirect(t *testing.T) {
	// Allocate an ephemeral port and close it immediately so TCP dial fails deterministically.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()

	dialer := &net.Dialer{Timeout: 500 * time.Millisecond}
	cfg := ResolveProxyWith(
		context.Background(),
		func(string) string { return "" },
		func() (WinINETSettings, error) {
			return WinINETSettings{
				Enabled: true,
				Server:  deadAddr,
			}, nil
		},
		dialer.DialContext,
	)

	if cfg.Mode != ProxyModeWinINETDead {
		t.Fatalf("Mode = %q, want %q", cfg.Mode, ProxyModeWinINETDead)
	}
	if cfg.Source != "direct" || cfg.Alive {
		t.Fatalf("expected Source=direct Alive=false, got %+v", cfg)
	}
	if cfg.ProbeTarget != deadAddr {
		t.Fatalf("ProbeTarget = %q, want %q", cfg.ProbeTarget, deadAddr)
	}
	wantWarn := "检测到 Windows 系统代理（" + deadAddr + "）但端口无响应（可能代理软件已关闭），已自动回退直连。"
	if cfg.Warning != wantWarn {
		t.Fatalf("Warning = %q, want %q", cfg.Warning, wantWarn)
	}

	// Dead proxy must route directly and emit no child proxy env.
	req, _ := http.NewRequest(http.MethodGet, "https://api.openai.com/v1/models", nil)
	if u, err := cfg.ProxyFunc()(req); err != nil || u != nil {
		t.Fatalf("expected direct ProxyFunc fallback (nil, nil), got u=%v err=%v", u, err)
	}
	if env := cfg.ChildProxyEnv(); env != nil {
		t.Fatalf("expected nil ChildProxyEnv for dead WinINET proxy, got %v", env)
	}
}

func TestResolveProxyPACAndDirectModes(t *testing.T) {
	pacCfg := ResolveProxyWith(
		context.Background(),
		func(string) string { return "" },
		func() (WinINETSettings, error) {
			return WinINETSettings{
				Enabled:       false,
				AutoConfigURL: "http://user:pw@pac.corp.local/proxy.pac",
			}, nil
		},
		nil,
	)
	if pacCfg.Mode != ProxyModeDirect || pacCfg.Source != "direct" || !pacCfg.Alive {
		t.Fatalf("unexpected PAC config: %+v", pacCfg)
	}
	if pacCfg.AutoConfigURL != "http://pac.corp.local/proxy.pac" {
		t.Fatalf("AutoConfigURL = %q, want credential-stripped URL", pacCfg.AutoConfigURL)
	}
	if pacCfg.Warning == "" || strings.Contains(pacCfg.Warning, "pw") {
		t.Fatalf("expected mild credential-free PAC note, got %q", pacCfg.Warning)
	}
	if env := pacCfg.ChildProxyEnv(); env != nil {
		t.Fatalf("expected nil ChildProxyEnv for PAC direct mode, got %v", env)
	}

	directCfg := ResolveProxyWith(
		context.Background(),
		func(string) string { return "" },
		func() (WinINETSettings, error) { return WinINETSettings{}, nil },
		nil,
	)
	if directCfg.Mode != ProxyModeDirect || directCfg.Source != "direct" || !directCfg.Alive || directCfg.Warning != "" {
		t.Fatalf("unexpected direct config: %+v", directCfg)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if u, err := directCfg.ProxyFunc()(req); err != nil || u != nil {
		t.Fatalf("direct ProxyFunc returned u=%v err=%v", u, err)
	}
}

func TestShouldBypass(t *testing.T) {
	override := "*.corp.local;10.*,192.168.*;<local>;exact.internal:8080"
	cases := []struct {
		host string
		want bool
	}{
		{"localhost", true},
		{"LOCALHOST", true},
		{"localhost:8080", true},
		{"127.0.0.1", true},
		{"127.0.0.1:7890", true},
		{"::1", true},
		{"[::1]", true},
		{"[::1]:8080", true},
		{"intranet", true},
		{"intranet:8080", true},
		{"build-server", true},
		{"api.corp.local", true},
		{"api.corp.local:443", true},
		{"a.b.corp.local", true},
		{"API.CORP.LOCAL", true},
		{"notcorp.local", false},
		{"10.0.1.5", true},
		{"10.0.1.5:8080", true},
		{"192.168.100.2", true},
		{"172.16.0.1", false},
		{"exact.internal", true},
		{"exact.internal:9090", true},
		{"api.openai.com", false},
		{"api.openai.com:443", false},
		{"registry.npmmirror.com", false},
	}

	for _, tc := range cases {
		if got := ShouldBypass(tc.host, override); got != tc.want {
			t.Errorf("ShouldBypass(%q, %q) = %v, want %v", tc.host, override, got, tc.want)
		}
	}
}

func TestPerSchemeProxyFuncSelection(t *testing.T) {
	cfg := ProxyConfig{
		Mode:       ProxyModeWinINET,
		Source:     "wininet",
		HTTPProxy:  "http://127.0.0.1:7890",
		HTTPSProxy: "http://127.0.0.1:7891",
		Alive:      true,
	}
	pf := cfg.ProxyFunc()

	httpReq := &http.Request{URL: &url.URL{Scheme: "http", Host: "example.com"}}
	httpsReq := &http.Request{URL: &url.URL{Scheme: "https", Host: "example.com"}}

	gotHTTP, err := pf(httpReq)
	if err != nil || gotHTTP == nil || gotHTTP.String() != "http://127.0.0.1:7890" {
		t.Fatalf("HTTP proxy = %v err=%v, want http://127.0.0.1:7890", gotHTTP, err)
	}
	gotHTTPS, err := pf(httpsReq)
	if err != nil || gotHTTPS == nil || gotHTTPS.String() != "http://127.0.0.1:7891" {
		t.Fatalf("HTTPS proxy = %v err=%v, want http://127.0.0.1:7891", gotHTTPS, err)
	}
}

func TestNewTransportAndHTTPClientTimeouts(t *testing.T) {
	cfg := ProxyConfig{Mode: ProxyModeDirect, Source: "direct", Alive: true}
	tr := NewTransport(cfg)
	if tr.TLSHandshakeTimeout != 15*time.Second {
		t.Fatalf("TLSHandshakeTimeout = %v, want 15s", tr.TLSHandshakeTimeout)
	}
	if tr.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 30s", tr.ResponseHeaderTimeout)
	}
	if !tr.ForceAttemptHTTP2 {
		t.Fatalf("expected ForceAttemptHTTP2=true")
	}
	if tr.Proxy == nil {
		t.Fatalf("expected non-nil Proxy func")
	}

	c := NewHTTPClient(20*time.Second, cfg)
	if c.Timeout != 20*time.Second {
		t.Fatalf("Timeout = %v, want 20s", c.Timeout)
	}
	if _, ok := c.Transport.(*http.Transport); !ok {
		t.Fatalf("expected *http.Transport, got %T", c.Transport)
	}
}

type fakeTimeoutNetErr struct{}

func (fakeTimeoutNetErr) Error() string   { return "i/o timeout" }
func (fakeTimeoutNetErr) Timeout() bool   { return true }
func (fakeTimeoutNetErr) Temporary() bool { return true }

func TestClassifyNetworkError(t *testing.T) {
	direct := ProxyConfig{Mode: ProxyModeDirect, Source: "direct", Alive: true}
	deadWinINET := ProxyConfig{Mode: ProxyModeWinINETDead, Source: "direct", Alive: false, ProbeTarget: "127.0.0.1:7890"}

	if cat, hint := ClassifyNetworkError(nil, direct); cat != "" || hint != "" {
		t.Fatalf("expected empty classification for nil err, got %q %q", cat, hint)
	}

	tests := []struct {
		name         string
		err          error
		cfg          ProxyConfig
		wantCategory string
		wantContains string
	}{
		{
			name:         "DNS net.DNSError",
			err:          &net.DNSError{Err: "no such host", Name: "bad.invalid"},
			cfg:          direct,
			wantCategory: "dns",
			wantContains: "DNS",
		},
		{
			name:         "DNS string error",
			err:          errors.New("dial tcp: lookup api.bad.invalid: no such host"),
			cfg:          direct,
			wantCategory: "dns",
			wantContains: "DNS",
		},
		{
			name:         "Proxy proxyconnect error",
			err:          errors.New("proxyconnect tcp: dial tcp 127.0.0.1:7890: connectex: connection refused"),
			cfg:          ProxyConfig{Mode: ProxyModeEnv, Source: "env", Alive: true},
			wantCategory: "proxy",
			wantContains: "HTTP_PROXY",
		},
		{
			name:         "Proxy dead WinINET fallback",
			err:          errors.New("dial tcp 1.2.3.4:443: connectex: connection refused"),
			cfg:          deadWinINET,
			wantCategory: "proxy",
			wantContains: "127.0.0.1:7890",
		},
		{
			name:         "TLS expired / clock skew typed",
			err:          x509.CertificateInvalidError{Reason: x509.Expired},
			cfg:          direct,
			wantCategory: "tls",
			wantContains: "设置 → 时间和语言 → 日期和时间 → 立即同步",
		},
		{
			name:         "TLS not yet valid string",
			err:          errors.New("tls: failed to verify certificate: x509: certificate has expired or is not yet valid"),
			cfg:          direct,
			wantCategory: "tls",
			wantContains: "设置 → 时间和语言 → 日期和时间 → 立即同步",
		},
		{
			name:         "TLS unknown authority",
			err:          x509.UnknownAuthorityError{},
			cfg:          direct,
			wantCategory: "tls",
			wantContains: "TLS",
		},
		{
			name:         "Timeout context.DeadlineExceeded",
			err:          context.DeadlineExceeded,
			cfg:          direct,
			wantCategory: "timeout",
			wantContains: "超时",
		},
		{
			name:         "Timeout net.Error",
			err:          fakeTimeoutNetErr{},
			cfg:          direct,
			wantCategory: "timeout",
			wantContains: "超时",
		},
		{
			name:         "Generic network fallback",
			err:          errors.New("read tcp: connection reset by peer"),
			cfg:          direct,
			wantCategory: "network",
			wantContains: "网络连接异常",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cat, hint := ClassifyNetworkError(tc.err, tc.cfg)
			if cat != tc.wantCategory {
				t.Fatalf("category = %q, want %q (hint=%q)", cat, tc.wantCategory, hint)
			}
			if !strings.Contains(hint, tc.wantContains) {
				t.Fatalf("hint = %q, expected to contain %q", hint, tc.wantContains)
			}
		})
	}
}

func TestIsClockSkewTLSError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "typed x509 expired",
			err:  x509.CertificateInvalidError{Reason: x509.Expired},
			want: true,
		},
		{
			name: "wrapped typed x509 expired",
			err:  fmt.Errorf("Get https://registry.npmmirror.com: %w", x509.CertificateInvalidError{Reason: x509.Expired}),
			want: true,
		},
		{
			name: "other x509 invalid reason",
			err:  x509.CertificateInvalidError{Reason: x509.NotAuthorizedToSign},
			want: false,
		},
		{
			name: "not yet valid message",
			err:  errors.New("tls: failed to verify certificate: x509: certificate is NOT YET VALID"),
			want: true,
		},
		{
			name: "has expired message",
			err:  errors.New("x509: certificate HAS EXPIRED"),
			want: true,
		},
		{
			name: "unknown authority is not clock skew",
			err:  x509.UnknownAuthorityError{},
			want: false,
		},
		{
			name: "dns error is not clock skew",
			err:  &net.DNSError{Err: "no such host", Name: "example.com"},
			want: false,
		},
		{
			name: "timeout is not clock skew",
			err:  context.DeadlineExceeded,
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsClockSkewTLSError(tc.err); got != tc.want {
				t.Fatalf("IsClockSkewTLSError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestStripProxyCredentialsQueryADAndEmail(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "PAC URL query and fragment stripped",
			raw:  "http://user:pw@pac.corp.local/proxy.pac?token=sec123&api_key=ak456#frag",
			want: "http://pac.corp.local/proxy.pac",
		},
		{
			name: "HTTP proxy URL query stripped",
			raw:  "http://proxy.corp.local:8080?token=sec123&api_key=ak456",
			want: "http://proxy.corp.local:8080",
		},
		{
			name: "AD backslash userinfo with @ in password and query token",
			raw:  `http://CORP\alice:p@ss@proxy:8080/proxy.pac?token=sec`,
			want: "http://proxy:8080/proxy.pac",
		},
		{
			name: "email username with @ in path preserved",
			raw:  "http://alice@corp.com:pass@proxy:8080/u@v",
			want: "http://proxy:8080/u@v",
		},
		{
			name: "email username with @ in path and query stripped",
			raw:  "http://alice@corp.com:pass@proxy:8080/u@v?token=sec#top",
			want: "http://proxy:8080/u@v",
		},
		{
			name: "no scheme AD backslash fallback",
			raw:  `CORP\alice:secret@proxy:8080/path?api_key=k`,
			want: "proxy:8080/path",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripProxyCredentials(tc.raw); got != tc.want {
				t.Fatalf("stripProxyCredentials(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	// Verify end-to-end ResolveProxyWith redacts PAC query tokens and AD proxy creds.
	pacCfg := ResolveProxyWith(
		context.Background(),
		func(string) string { return "" },
		func() (WinINETSettings, error) {
			return WinINETSettings{
				Enabled:       false,
				AutoConfigURL: `http://CORP\alice:p@ss@proxy:8080/proxy.pac?token=pacsecret&api_key=packey`,
			}, nil
		},
		nil,
	)
	if pacCfg.AutoConfigURL != "http://proxy:8080/proxy.pac" {
		t.Fatalf("AutoConfigURL = %q, want http://proxy:8080/proxy.pac", pacCfg.AutoConfigURL)
	}
	for _, leaked := range []string{"CORP", "alice", "p@ss", "pacsecret", "packey"} {
		if strings.Contains(pacCfg.AutoConfigURL, leaked) || strings.Contains(pacCfg.Warning, leaked) {
			t.Fatalf("PAC config leaked %q: url=%q warning=%q", leaked, pacCfg.AutoConfigURL, pacCfg.Warning)
		}
	}

	envCfg := ResolveProxyWith(
		context.Background(),
		func(k string) string {
			if k == "HTTP_PROXY" {
				return "http://alice@corp.com:pass@proxy:8080/u@v?token=envsec&api_key=envkey"
			}
			return ""
		},
		func() (WinINETSettings, error) { return WinINETSettings{}, nil },
		nil,
	)
	if envCfg.HTTPProxy != "http://proxy:8080/u@v" {
		t.Fatalf("HTTPProxy = %q, want http://proxy:8080/u@v", envCfg.HTTPProxy)
	}
	for _, leaked := range []string{"alice@corp.com", "pass", "envsec", "envkey"} {
		if strings.Contains(envCfg.HTTPProxy, leaked) {
			t.Fatalf("HTTPProxy leaked %q: %q", leaked, envCfg.HTTPProxy)
		}
	}
}

func TestNewHTTPClientCheckRedirect(t *testing.T) {
	direct := ProxyConfig{Mode: ProxyModeDirect, Source: "direct", Alive: true}
	client := NewHTTPClient(5*time.Second, direct)
	if client.CheckRedirect == nil {
		t.Fatalf("expected non-nil default CheckRedirect")
	}

	// 1. Redirect cap at 10 hops.
	via10 := make([]*http.Request, 10)
	for i := range via10 {
		via10[i], _ = http.NewRequest(http.MethodGet, "https://example.com/hop", nil)
	}
	req11, _ := http.NewRequest(http.MethodGet, "https://example.com/hop11", nil)
	if err := client.CheckRedirect(req11, via10); err == nil {
		t.Fatalf("expected error after 10 redirects")
	}

	// 2. HTTPS -> HTTP downgrade refused.
	prevHTTPS, _ := http.NewRequest(http.MethodGet, "https://example.com/dl", nil)
	nextHTTP, _ := http.NewRequest(http.MethodGet, "http://example.com/dl", nil)
	if err := client.CheckRedirect(nextHTTP, []*http.Request{prevHTTPS}); err == nil {
		t.Fatalf("expected https -> http redirect downgrade to be refused")
	}

	// 3. POST -> GET downgrade refused; POST -> POST on same host allowed.
	prevPOST, _ := http.NewRequest(http.MethodPost, "https://api.example.com/v1/responses", nil)
	prevPOST.Header.Set("Authorization", "Bearer sk-test-12345678")
	downgradedGET, _ := http.NewRequest(http.MethodGet, "https://api.example.com/v1/responses", nil)
	if err := client.CheckRedirect(downgradedGET, []*http.Request{prevPOST}); err == nil {
		t.Fatalf("expected POST -> GET redirect downgrade to be refused")
	}
	preservedPOST, _ := http.NewRequest(http.MethodPost, "https://api.example.com/v2/responses", nil)
	preservedPOST.Header.Set("Authorization", "Bearer sk-test-12345678")
	if err := client.CheckRedirect(preservedPOST, []*http.Request{prevPOST}); err != nil {
		t.Fatalf("expected same-host POST -> POST redirect to be allowed, got: %v", err)
	}

	// 4. Cross-host redirect WITHOUT auth headers is allowed (GitHub/R2 download) and strips Cookie/Proxy-Authorization.
	prevPublic, _ := http.NewRequest(http.MethodGet, "https://github.com/org/repo/releases/download/v1/app.zip", nil)
	nextCDN, _ := http.NewRequest(http.MethodGet, "https://objects.githubusercontent.com/blob/app.zip", nil)
	nextCDN.Header.Set("Cookie", "sid=abc")
	nextCDN.Header.Set("Proxy-Authorization", "Basic dXNlcjpwYXNz")
	if err := client.CheckRedirect(nextCDN, []*http.Request{prevPublic}); err != nil {
		t.Fatalf("expected unauthenticated cross-host redirect to succeed, got: %v", err)
	}
	if nextCDN.Header.Get("Cookie") != "" || nextCDN.Header.Get("Proxy-Authorization") != "" {
		t.Fatalf("expected sensitive headers stripped on cross-host redirect, got %v", nextCDN.Header)
	}

	// 5. Cross-host redirect WITH Authorization or X-Api-Key is refused and headers are stripped.
	for _, hdr := range []struct{ k, v string }{
		{"Authorization", "Bearer sk-secret-12345678"},
		{"X-Api-Key", "sk-ant-secret-12345678"},
	} {
		t.Run("cross_host_"+hdr.k, func(t *testing.T) {
			initReq, _ := http.NewRequest(http.MethodGet, "https://api.origin.example/v1/models", nil)
			initReq.Header.Set(hdr.k, hdr.v)
			crossReq, _ := http.NewRequest(http.MethodGet, "https://evil.other.example/v1/models", nil)
			crossReq.Header.Set(hdr.k, hdr.v)
			if err := client.CheckRedirect(crossReq, []*http.Request{initReq}); err == nil {
				t.Fatalf("expected cross-host redirect with %s to be refused", hdr.k)
			}
			if crossReq.Header.Get(hdr.k) != "" {
				t.Fatalf("expected %s to be stripped on cross-host redirect", hdr.k)
			}
		})
	}

	// 6. Live httptest verification: cross-host x-api-key redirect fails without sending key to target.
	var targetSawKey string
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetSawKey = r.Header.Get("x-api-key")
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer originSrv.Close()

	req, _ := http.NewRequest(http.MethodPost, originSrv.URL+"/v1/messages", nil)
	req.Header.Set("x-api-key", "sk-ant-do-not-leak")
	if resp, err := client.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected cross-host authenticated redirect to fail")
	}
	if targetSawKey != "" {
		t.Fatalf("target server received leaked x-api-key: %q", targetSawKey)
	}
}

func TestResolveProxyPACWhenEnabledWithEmptyServer(t *testing.T) {
	cfg := ResolveProxyWith(
		context.Background(),
		func(string) string { return "" },
		func() (WinINETSettings, error) {
			return WinINETSettings{
				Enabled:       true,
				Server:        "",
				AutoConfigURL: "http://pac.corp.local/proxy.pac",
			}, nil
		},
		nil,
	)
	if cfg.Mode != ProxyModeDirect || cfg.AutoConfigURL != "http://pac.corp.local/proxy.pac" || cfg.Warning == "" {
		t.Fatalf("expected PAC notice when Enabled=true with empty ProxyServer, got %+v", cfg)
	}
}

func TestPerSchemeHTTPOnlyDoesNotRouteHTTPS(t *testing.T) {
	httpOnly := ProxyConfig{
		Mode:      ProxyModeWinINET,
		Source:    "wininet",
		HTTPProxy: "http://127.0.0.1:7890",
		Alive:     true,
	}
	pfHTTP := httpOnly.ProxyFunc()
	httpReq := &http.Request{URL: &url.URL{Scheme: "http", Host: "example.com"}}
	httpsReq := &http.Request{URL: &url.URL{Scheme: "https", Host: "example.com"}}

	if u, err := pfHTTP(httpReq); err != nil || u == nil || u.String() != "http://127.0.0.1:7890" {
		t.Fatalf("HTTP req proxy = %v err=%v, want http://127.0.0.1:7890", u, err)
	}
	if u, err := pfHTTP(httpsReq); err != nil || u != nil {
		t.Fatalf("HTTPS req must NOT fall back to HTTP-only proxy, got u=%v err=%v", u, err)
	}

	httpsOnly := ProxyConfig{
		Mode:       ProxyModeWinINET,
		Source:     "wininet",
		HTTPSProxy: "http://127.0.0.1:7891",
		Alive:      true,
	}
	pfHTTPS := httpsOnly.ProxyFunc()
	if u, err := pfHTTPS(httpsReq); err != nil || u == nil || u.String() != "http://127.0.0.1:7891" {
		t.Fatalf("HTTPS req proxy = %v err=%v, want http://127.0.0.1:7891", u, err)
	}
	if u, err := pfHTTPS(httpReq); err != nil || u != nil {
		t.Fatalf("HTTP req must NOT fall back to HTTPS-only proxy, got u=%v err=%v", u, err)
	}
}

func TestClassifyNetworkErrorDNSHostWithCertificateSubstring(t *testing.T) {
	direct := ProxyConfig{Mode: ProxyModeDirect, Source: "direct", Alive: true}
	err := &net.DNSError{Err: "no such host", Name: "certificate.example.invalid"}
	cat, hint := ClassifyNetworkError(err, direct)
	if cat != "dns" || !strings.Contains(hint, "DNS") {
		t.Fatalf("DNSError for hostname containing 'certificate' misclassified as cat=%q hint=%q", cat, hint)
	}

	// Timeout on a URL containing "certificate" must also classify as timeout, not tls.
	timeoutErr := fmt.Errorf("Get https://certificate.example.com/v1: %w", context.DeadlineExceeded)
	cat2, _ := ClassifyNetworkError(timeoutErr, direct)
	if cat2 != "timeout" {
		t.Fatalf("Timeout on URL containing 'certificate' misclassified as %q, want timeout", cat2)
	}
}

func TestStripProxyCredentialsSlashQueryHashAndNumericPortPasswords(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		want      string
		forbidden []string
	}{
		{
			name:      "slash_in_password_pac",
			raw:       "http://user:pa/ss@proxy:8080/pac",
			want:      "http://proxy:8080/pac",
			forbidden: []string{"user", "pa/ss", ":pa", "ss@"},
		},
		{
			name:      "question_and_hash_in_password",
			raw:       "http://user:p/a?s#s@127.0.0.1:7890",
			want:      "http://127.0.0.1:7890",
			forbidden: []string{"user", "p/a", "s#s"},
		},
		{
			name:      "numeric_port_prefix_in_password_url_parse_trap",
			raw:       "http://user:123/secret@proxy:8080",
			want:      "http://proxy:8080",
			forbidden: []string{"user", "123", "secret"},
		},
		{
			name:      "domain_slash_in_username_url_parse_trap",
			raw:       "http://DOMAIN/user:secret@proxy:8080",
			want:      "http://proxy:8080",
			forbidden: []string{"DOMAIN", "user", "secret"},
		},
		{
			name:      "clean_pac_url_with_query_email_preserved",
			raw:       "http://proxy:8080/pac?id=u@corp.com",
			want:      "http://proxy:8080/pac",
			forbidden: []string{"u@corp.com", "id="},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stripProxyCredentials(tc.raw)
			if got != tc.want {
				t.Fatalf("stripProxyCredentials(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			for _, secret := range tc.forbidden {
				if strings.Contains(got, secret) {
					t.Fatalf("stripProxyCredentials(%q) leaked %q in %q", tc.raw, secret, got)
				}
			}
		})
	}
}

func TestEnvProxyFuncDynamicGetenvSocks4RejectionAndNoProxyNetIP(t *testing.T) {
	// 1. Dynamic injected getenv (never frozen by stdlib envProxyOnce).
	currentEnv := map[string]string{
		"HTTP_PROXY":  "http://127.0.0.1:7001",
		"HTTPS_PROXY": "http://127.0.0.1:7002",
	}
	pf := EnvProxyFunc(func(k string) string { return currentEnv[k] })

	reqHTTPS, _ := http.NewRequest(http.MethodGet, "https://api.openai.com/v1/models", nil)
	u1, err := pf(reqHTTPS)
	if err != nil || u1 == nil || u1.String() != "http://127.0.0.1:7002" {
		t.Fatalf("first dynamic call = %v err=%v, want http://127.0.0.1:7002", u1, err)
	}

	// Mutate injected map without touching process env -> immediately takes effect!
	currentEnv["HTTPS_PROXY"] = "socks5://127.0.0.1:9050"
	u2, err := pf(reqHTTPS)
	if err != nil || u2 == nil || u2.String() != "socks5://127.0.0.1:9050" {
		t.Fatalf("second dynamic call = %v err=%v, want socks5://127.0.0.1:9050", u2, err)
	}

	// Verify two separate ResolveProxyWith configs use their own injected getenv.
	cfgA := ResolveProxyWith(
		context.Background(),
		func(k string) string {
			if k == "HTTPS_PROXY" {
				return "http://127.0.0.1:8001"
			}
			return ""
		},
		nil,
		nil,
	)
	cfgB := ResolveProxyWith(
		context.Background(),
		func(k string) string {
			if k == "HTTPS_PROXY" {
				return "http://127.0.0.1:8002"
			}
			return ""
		},
		nil,
		nil,
	)
	uA, errA := cfgA.ProxyFunc()(reqHTTPS)
	uB, errB := cfgB.ProxyFunc()(reqHTTPS)
	if errA != nil || uA == nil || uA.String() != "http://127.0.0.1:8001" {
		t.Fatalf("cfgA proxy = %v err=%v", uA, errA)
	}
	if errB != nil || uB == nil || uB.String() != "http://127.0.0.1:8002" {
		t.Fatalf("cfgB proxy = %v err=%v", uB, errB)
	}

	// 2. Reject unsupported socks4:// and socks4a:// clearly (never false-live direct fallback!).
	for _, scheme := range []string{"socks4", "socks4a"} {
		badProxy := scheme + "://alice:topsecret@127.0.0.1:1080"
		badCfg := ResolveProxyWith(
			context.Background(),
			func(k string) string {
				if k == "ALL_PROXY" {
					return badProxy
				}
				return ""
			},
			nil,
			nil,
		)
		if badCfg.Alive {
			t.Fatalf("expected Alive=false for unsupported %s, got %+v", scheme, badCfg)
		}
		if badCfg.Warning == "" || strings.Contains(badCfg.Warning, "topsecret") || strings.Contains(badCfg.Warning, "alice") {
			t.Fatalf("expected redacted warning for %s, got %q", scheme, badCfg.Warning)
		}
		gotU, gotErr := badCfg.ProxyFunc()(reqHTTPS)
		if gotErr == nil || gotU != nil {
			t.Fatalf("expected error from ProxyFunc for unsupported %s, got u=%v err=%v", scheme, gotU, gotErr)
		}
		if strings.Contains(gotErr.Error(), "topsecret") || strings.Contains(gotErr.Error(), "alice") {
			t.Fatalf("ProxyFunc error leaked credentials for %s: %v", scheme, gotErr)
		}
	}

	// 3. NO_PROXY :port, leading-dot .domain subdomain-only, bare domain, CIDR, and IPv6 zone IDs.
	noProxyEnv := map[string]string{
		"ALL_PROXY": "http://127.0.0.1:7890",
		"NO_PROXY":  "port.example:8080,tls.example:443,.subonly.local,bare.local,10.0.0.0/8,fd00::/8,fe80::1,[2001:db8::1]:8443",
	}
	noProxyPF := EnvProxyFunc(func(k string) string { return noProxyEnv[k] })

	cases := []struct {
		rawURL     string
		wantBypass bool
	}{
		{"http://port.example:8080/api", true},
		{"http://port.example/api", false},
		{"https://port.example/api", false},
		{"https://tls.example/api", true},
		{"http://tls.example/api", false},
		{"https://api.subonly.local/v1", true},
		{"https://subonly.local/v1", false}, // leading-dot .subonly.local is subdomain-only!
		{"https://bare.local/v1", true},
		{"https://api.bare.local/v1", true},
		{"http://10.25.30.40:9000/v1", true},
		{"http://11.0.0.1:9000/v1", false},
		{"http://[fd12:3456::9]:8000/v1", true},
		{"http://[fe80::1%25eth0]:11434/v1", true},
		{"https://[2001:0db8:0:0::1]:8443/v1", true},
		{"https://[2001:0db8:0:0::1]:443/v1", false},
	}
	for _, tc := range cases {
		req, err := http.NewRequest(http.MethodGet, tc.rawURL, nil)
		if err != nil {
			t.Fatalf("NewRequest(%q): %v", tc.rawURL, err)
		}
		got, err := noProxyPF(req)
		if err != nil {
			t.Fatalf("noProxyPF(%q) unexpected err: %v", tc.rawURL, err)
		}
		bypassed := got == nil
		if bypassed != tc.wantBypass {
			t.Errorf("noProxyPF(%q) bypassed=%v (proxy=%v), want %v", tc.rawURL, bypassed, got, tc.wantBypass)
		}
	}
}

func TestWinINETMixedHTTPAndSocksFallbackAndCIDRShouldBypass(t *testing.T) {
	// 1. WinINET "http=...;socks=..." routes HTTP via http= and HTTPS via socks= when https= is absent.
	cfg := ResolveProxyWith(
		context.Background(),
		func(string) string { return "" },
		func() (WinINETSettings, error) {
			return WinINETSettings{
				Enabled:  true,
				Server:   "http=127.0.0.1:7890;socks=127.0.0.1:1080",
				Override: "10.0.0.0/8;192.168.1.0/24;fc00::/7;<local>",
			}, nil
		},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		},
	)
	if cfg.Mode != ProxyModeWinINET || !cfg.Alive {
		t.Fatalf("expected live ProxyModeWinINET, got %+v", cfg)
	}
	if cfg.HTTPProxy != "http://127.0.0.1:7890" {
		t.Fatalf("HTTPProxy = %q, want http://127.0.0.1:7890", cfg.HTTPProxy)
	}
	if cfg.HTTPSProxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("HTTPSProxy = %q, want socks5://127.0.0.1:1080", cfg.HTTPSProxy)
	}

	pf := cfg.ProxyFunc()
	httpReq, _ := http.NewRequest(http.MethodGet, "http://example.com/file", nil)
	httpsReq, _ := http.NewRequest(http.MethodGet, "https://api.openai.com/v1/models", nil)
	if u, err := pf(httpReq); err != nil || u == nil || u.String() != "http://127.0.0.1:7890" {
		t.Fatalf("WinINET mixed HTTP = %v err=%v, want http://127.0.0.1:7890", u, err)
	}
	if u, err := pf(httpsReq); err != nil || u == nil || u.String() != "socks5://127.0.0.1:1080" {
		t.Fatalf("WinINET mixed HTTPS = %v err=%v, want socks5://127.0.0.1:1080", u, err)
	}

	// 2. ShouldBypass CIDR ranges must NOT truncate "/8" or "/7" as URL paths!
	cidrOverride := "10.0.0.0/8;192.168.1.0/24;fc00::/7;fe80::/10"
	cidrCases := []struct {
		host string
		want bool
	}{
		{"10.1.2.3", true},
		{"10.255.255.254:8080", true},
		{"11.0.0.1", false},
		{"192.168.1.55", true},
		{"192.168.2.55", false},
		{"[fd00::1234]:8080", true},
		{"[fe80::1%eth0]:11434", true},
		{"[2001:4860:4860::8888]", false},
	}
	for _, tc := range cidrCases {
		if got := ShouldBypass(tc.host, cidrOverride); got != tc.want {
			t.Errorf("ShouldBypass(%q, %q) = %v, want %v", tc.host, cidrOverride, got, tc.want)
		}
	}

	// 3. Same-origin redirect normalizing implicit default port (host vs host:443) succeeds.
	client := NewHTTPClient(5*time.Second, ProxyConfig{Mode: ProxyModeDirect, Alive: true})
	prev, _ := http.NewRequest(http.MethodPost, "https://api.example.com/v1/responses", nil)
	prev.Header.Set("Authorization", "Bearer sk-test-12345678")
	nextExplicit443, _ := http.NewRequest(http.MethodPost, "https://api.example.com:443/v2/responses", nil)
	nextExplicit443.Header.Set("Authorization", "Bearer sk-test-12345678")
	if err := client.CheckRedirect(nextExplicit443, []*http.Request{prev}); err != nil {
		t.Fatalf("expected same-origin redirect with explicit :443 to succeed, got: %v", err)
	}
}
