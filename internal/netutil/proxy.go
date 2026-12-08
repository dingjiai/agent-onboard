package netutil

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/redact"
)

// ProxyMode describes how outbound HTTP requests are routed.
type ProxyMode string

const (
	ProxyModeDirect      ProxyMode = "direct"
	ProxyModeEnv         ProxyMode = "env"
	ProxyModeWinINET     ProxyMode = "wininet"
	ProxyModeWinINETDead ProxyMode = "wininet_dead"

	proxyProbeTimeout = 500 * time.Millisecond
)

// ProxyConfig describes the effective proxy configuration discovered for this
// process. All exported URL fields and warnings have raw userinfo credentials
// stripped so ProxyConfig is always safe to serialize or print.
type ProxyConfig struct {
	Mode          ProxyMode `json:"mode"`
	Source        string    `json:"source"`
	HTTPProxy     string    `json:"http_proxy,omitempty"`
	HTTPSProxy    string    `json:"https_proxy,omitempty"`
	Bypass        string    `json:"bypass,omitempty"`
	AutoConfigURL string    `json:"auto_config_url,omitempty"`
	Alive         bool      `json:"alive"`
	ProbeTarget   string    `json:"probe_target,omitempty"`
	Warning       string    `json:"warning,omitempty"`

	// Unexported raw URLs retain proxy credentials strictly in memory for
	// runtime transport and child-process wiring without ever serializing them.
	rawHTTPProxy  string
	rawHTTPSProxy string
	rawAllProxy   string
}

// WinINETSettings holds the read-only Windows Internet Settings proxy values.
type WinINETSettings struct {
	Enabled       bool
	Server        string
	Override      string
	AutoConfigURL string
}

// ResolveProxy inspects environment variables and Windows WinINET system proxy
// settings (with a fast liveness probe) to determine the effective ProxyConfig.
func ResolveProxy(ctx context.Context) ProxyConfig {
	dialer := &net.Dialer{Timeout: proxyProbeTimeout}
	return ResolveProxyWith(ctx, os.Getenv, readWinINETSettings, dialer.DialContext)
}

// ResolveProxyWith is the dependency-injected version of ResolveProxy for
// deterministic unit testing without touching host environment, registry, or network.
func ResolveProxyWith(
	ctx context.Context,
	getenv func(string) string,
	readWinINET func() (WinINETSettings, error),
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) ProxyConfig {
	if ctx == nil {
		ctx = context.Background()
	}
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if readWinINET == nil {
		readWinINET = func() (WinINETSettings, error) { return WinINETSettings{}, nil }
	}
	if dialFn == nil {
		dialer := &net.Dialer{Timeout: proxyProbeTimeout}
		dialFn = dialer.DialContext
	}

	// Step 1: Honor explicit proxy environment variables above system settings.
	envHTTP := firstNonEmptyEnv(getenv, "HTTP_PROXY", "http_proxy")
	envHTTPS := firstNonEmptyEnv(getenv, "HTTPS_PROXY", "https_proxy")
	envAll := firstNonEmptyEnv(getenv, "ALL_PROXY", "all_proxy")
	if envHTTP != "" || envHTTPS != "" || envAll != "" {
		dispHTTP := envHTTP
		if dispHTTP == "" {
			dispHTTP = envAll
		}
		dispHTTPS := envHTTPS
		if dispHTTPS == "" {
			dispHTTPS = envAll
		}

		alive := true
		warning := ""
		for _, candidate := range []string{envHTTP, envHTTPS, envAll} {
			if candidate == "" {
				continue
			}
			if _, parseErr := parseEnvProxyURL(candidate); parseErr != nil {
				alive = false
				warning = redact.ScrubText(fmt.Sprintf("环境变量代理配置无效或协议不受支持（%v）。", parseErr))
				break
			}
		}

		return ProxyConfig{
			Mode:          ProxyModeEnv,
			Source:        "env",
			HTTPProxy:     stripProxyCredentials(dispHTTP),
			HTTPSProxy:    stripProxyCredentials(dispHTTPS),
			Bypass:        firstNonEmptyEnv(getenv, "NO_PROXY", "no_proxy"),
			Alive:         alive,
			Warning:       warning,
			rawHTTPProxy:  envHTTP,
			rawHTTPSProxy: envHTTPS,
			rawAllProxy:   envAll,
		}
	}

	// Step 2: Inspect Windows WinINET system proxy settings.
	settings, err := readWinINET()
	if err == nil {
		rawHTTP, rawHTTPS := parseWinINETProxyServer(settings.Server)
		safeHTTP := stripProxyCredentials(rawHTTP)
		safeHTTPS := stripProxyCredentials(rawHTTPS)
		safePAC := stripProxyCredentials(strings.TrimSpace(settings.AutoConfigURL))
		bypass := strings.TrimSpace(settings.Override)

		if settings.Enabled && (rawHTTP != "" || rawHTTPS != "") {
			probeSource := rawHTTPS
			if probeSource == "" {
				probeSource = rawHTTP
			}
			hostPort := extractProxyHostPort(probeSource)
			if hostPort != "" {
				safeHostPort := redact.ScrubText(hostPort)
				probeCtx, cancel := context.WithTimeout(ctx, proxyProbeTimeout)
				conn, dialErr := dialFn(probeCtx, "tcp", hostPort)
				cancel()
				if dialErr == nil {
					if conn != nil {
						_ = conn.Close()
					}
					return ProxyConfig{
						Mode:          ProxyModeWinINET,
						Source:        "wininet",
						HTTPProxy:     safeHTTP,
						HTTPSProxy:    safeHTTPS,
						Bypass:        bypass,
						AutoConfigURL: safePAC,
						Alive:         true,
						ProbeTarget:   safeHostPort,
						rawHTTPProxy:  rawHTTP,
						rawHTTPSProxy: rawHTTPS,
					}
				}
				return ProxyConfig{
					Mode:          ProxyModeWinINETDead,
					Source:        "direct",
					HTTPProxy:     safeHTTP,
					HTTPSProxy:    safeHTTPS,
					Bypass:        bypass,
					AutoConfigURL: safePAC,
					Alive:         false,
					ProbeTarget:   safeHostPort,
					Warning:       redact.ScrubText(fmt.Sprintf("检测到 Windows 系统代理（%s）但端口无响应（可能代理软件已关闭），已自动回退直连。", safeHostPort)),
				}
			}
		}

		if safePAC != "" {
			return ProxyConfig{
				Mode:          ProxyModeDirect,
				Source:        "direct",
				AutoConfigURL: safePAC,
				Alive:         true,
				Warning:       redact.ScrubText(fmt.Sprintf("检测到 Windows 自动代理配置（PAC：%s），当前将优先使用直连；如网络受限，可设置 HTTP_PROXY/HTTPS_PROXY 环境变量。", safePAC)),
			}
		}
	}

	// Step 3: Default to direct connection.
	return ProxyConfig{
		Mode:   ProxyModeDirect,
		Source: "direct",
		Alive:  true,
	}
}

// EnvProxyFunc returns a zero-dependency http.Transport Proxy function backed directly
// by the injected getenv callback (never frozen by stdlib http.ProxyFromEnvironment's
// process-wide sync.Once cache, `NS-P1-4`). It rejects unsupported proxy schemes such
// as socks4:// / socks4a:// with a clear redacted error and evaluates NO_PROXY with
// full :port, leading-dot .domain subdomain, bare-domain, CIDR, and IPv6 zone-ID support.
func EnvProxyFunc(getenv func(string) string) func(*http.Request) (*url.URL, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	return func(req *http.Request) (*url.URL, error) {
		if req == nil || req.URL == nil {
			return nil, nil
		}
		envHTTP := firstNonEmptyEnv(getenv, "HTTP_PROXY", "http_proxy")
		envHTTPS := firstNonEmptyEnv(getenv, "HTTPS_PROXY", "https_proxy")
		envAll := firstNonEmptyEnv(getenv, "ALL_PROXY", "all_proxy")
		noProxy := firstNonEmptyEnv(getenv, "NO_PROXY", "no_proxy")
		return evalEnvProxy(req.URL, envHTTP, envHTTPS, envAll, noProxy)
	}
}

func evalEnvProxy(target *url.URL, rawHTTP, rawHTTPS, rawAll, noProxy string) (*url.URL, error) {
	if target == nil {
		return nil, nil
	}
	if matchEnvNoProxy(target, noProxy) {
		return nil, nil
	}
	var selected string
	if strings.EqualFold(target.Scheme, "https") || strings.EqualFold(target.Scheme, "wss") {
		selected = firstNonEmpty(rawHTTPS, rawAll)
	} else {
		selected = firstNonEmpty(rawHTTP, rawAll)
	}
	if selected == "" {
		return nil, nil
	}
	return parseEnvProxyURL(selected)
}

func parseEnvProxyURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	safeDisp := stripProxyCredentials(s)
	if idx := strings.Index(s, "://"); idx > 0 {
		scheme := strings.ToLower(strings.TrimSpace(s[:idx]))
		if scheme == "socks" {
			s = "socks5://" + s[idx+3:]
			scheme = "socks5"
		}
		switch scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return nil, fmt.Errorf("不支持的代理协议 %q（仅支持 http、https、socks5、socks5h）：%s", scheme, safeDisp)
		}
	} else {
		s = "http://" + s
	}

	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的代理地址：%s", safeDisp)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	default:
		return nil, fmt.Errorf("不支持的代理协议 %q（仅支持 http、https、socks5、socks5h）：%s", u.Scheme, safeDisp)
	}
}

func matchEnvNoProxy(target *url.URL, noProxy string) bool {
	if target == nil {
		return false
	}
	rawHost := strings.TrimSpace(target.Hostname())
	if rawHost == "" {
		return false
	}
	reqAddr, isReqIP := parseNormalizedNetIP(rawHost)
	cleanHost := strings.TrimSuffix(strings.ToLower(rawHost), ".")
	if cleanHost == "localhost" || strings.HasSuffix(cleanHost, ".localhost") || (isReqIP && reqAddr.IsLoopback()) {
		return true
	}

	noProxy = strings.TrimSpace(noProxy)
	if noProxy == "" {
		return false
	}
	reqPort := target.Port()
	if reqPort == "" {
		reqPort = defaultPortForScheme(target.Scheme)
	}

	for _, rawToken := range strings.Split(noProxy, ",") {
		token := strings.TrimSpace(rawToken)
		if token == "" {
			continue
		}
		if token == "*" {
			return true
		}
		if strings.Contains(token, "/") && !strings.Contains(token, "://") {
			if pfx, err := netip.ParsePrefix(token); err == nil {
				if isReqIP && pfx.Masked().Contains(reqAddr) {
					return true
				}
			}
			continue
		}

		ruleHost, rulePort := splitNoProxyHostPort(token)
		if ruleHost == "" {
			continue
		}
		if rulePort != "" && rulePort != reqPort {
			continue
		}

		if ruleAddr, ok := parseNormalizedNetIP(ruleHost); ok {
			if isReqIP && ruleAddr == reqAddr {
				return true
			}
			continue
		}
		if isReqIP {
			continue
		}

		rh := strings.TrimSuffix(strings.ToLower(ruleHost), ".")
		switch {
		case strings.HasPrefix(rh, "*."):
			suffix := rh[1:] // ".domain.com"
			if len(suffix) > 1 && strings.HasSuffix(cleanHost, suffix) {
				return true
			}
		case strings.HasPrefix(rh, "."):
			// Leading dot (.domain.com) matches subdomains strictly (api.domain.com, NOT domain.com).
			if len(rh) > 1 && strings.HasSuffix(cleanHost, rh) {
				return true
			}
		default:
			if rh != "" && (cleanHost == rh || strings.HasSuffix(cleanHost, "."+rh)) {
				return true
			}
		}
	}
	return false
}

func splitNoProxyHostPort(token string) (host, port string) {
	s := strings.TrimSpace(token)
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "[") {
		if h, p, err := net.SplitHostPort(s); err == nil {
			return h, p
		}
		if strings.HasSuffix(s, "]") {
			return s[1 : len(s)-1], ""
		}
		return s, ""
	}
	if strings.Count(s, ":") == 1 {
		if h, p, err := net.SplitHostPort(s); err == nil && p != "" && isDigitsOnly(p) {
			return h, p
		}
	}
	return s, ""
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func defaultPortForScheme(scheme string) string {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "https", "wss":
		return "443"
	case "http", "ws":
		return "80"
	default:
		return ""
	}
}

func parseNormalizedNetIP(host string) (netip.Addr, bool) {
	s := strings.TrimSpace(host)
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return netip.Addr{}, false
	}
	if strings.Contains(s, ":") && strings.Contains(strings.ToLower(s), "%25") {
		if idx := strings.Index(strings.ToLower(s), "%25"); idx >= 0 {
			s = s[:idx] + "%" + s[idx+3:]
		}
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

// ProxyFunc returns an http.Transport Proxy function matching c.
func (c ProxyConfig) ProxyFunc() func(*http.Request) (*url.URL, error) {
	switch c.Mode {
	case ProxyModeEnv:
		rawHTTP := c.rawHTTPProxy
		rawHTTPS := c.rawHTTPSProxy
		rawAll := c.rawAllProxy
		if rawHTTP == "" && rawHTTPS == "" && rawAll == "" {
			rawHTTP = c.HTTPProxy
			rawHTTPS = c.HTTPSProxy
		}
		bypass := c.Bypass
		return func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil {
				return nil, nil
			}
			return evalEnvProxy(req.URL, rawHTTP, rawHTTPS, rawAll, bypass)
		}
	case ProxyModeWinINET:
		if !c.Alive {
			return directProxyFunc
		}
		httpURL := parseURLOrNil(firstNonEmpty(c.rawHTTPProxy, c.HTTPProxy))
		httpsURL := parseURLOrNil(firstNonEmpty(c.rawHTTPSProxy, c.HTTPSProxy))
		if httpURL == nil && httpsURL == nil {
			return directProxyFunc
		}
		bypass := c.Bypass
		return func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil {
				return nil, nil
			}
			if ShouldBypass(req.URL.Hostname(), bypass) {
				return nil, nil
			}
			if strings.EqualFold(req.URL.Scheme, "https") {
				return httpsURL, nil
			}
			return httpURL, nil
		}
	default:
		// ProxyModeDirect, ProxyModeWinINETDead, or zero-value: explicitly direct.
		return directProxyFunc
	}
}

func directProxyFunc(*http.Request) (*url.URL, error) {
	return nil, nil
}

// ChildProxyEnv returns proxy environment variables for child processes (e.g. npm)
// ONLY when an alive Windows WinINET proxy is active. For env, direct, or dead
// WinINET proxies it returns nil so child processes inherit the normal environment.
func (c ProxyConfig) ChildProxyEnv() []string {
	if c.Mode != ProxyModeWinINET || !c.Alive {
		return nil
	}
	httpVal := firstNonEmpty(c.rawHTTPProxy, c.HTTPProxy)
	httpsVal := firstNonEmpty(c.rawHTTPSProxy, c.HTTPSProxy)
	if httpVal == "" && httpsVal == "" {
		return nil
	}
	var env []string
	if httpVal != "" {
		env = append(env, "HTTP_PROXY="+httpVal)
	}
	if httpsVal != "" {
		env = append(env, "HTTPS_PROXY="+httpsVal)
	}
	env = append(env, "NO_PROXY="+buildNoProxy(c.Bypass))
	return env
}

// NewTransport constructs an http.Transport configured with cfg and resilient
// dial, TLS handshake, and response header timeouts.
func NewTransport(cfg ProxyConfig) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		Proxy:                 cfg.ProxyFunc(),
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// NewHTTPClient constructs an http.Client using NewTransport(cfg), timeout,
// and a hardened default redirect policy.
func NewHTTPClient(timeout time.Duration, cfg ProxyConfig) *http.Client {
	return &http.Client{
		Transport:     NewTransport(cfg),
		Timeout:       timeout,
		CheckRedirect: defaultCheckRedirect,
	}
}

func defaultCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	if len(via) == 0 {
		return nil
	}
	prev := via[len(via)-1]
	if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
		return fmt.Errorf("refusing redirect downgrade from %s to %s", prev.URL.Scheme, req.URL.Scheme)
	}
	if strings.EqualFold(prev.Method, http.MethodPost) && !strings.EqualFold(req.Method, http.MethodPost) {
		return fmt.Errorf("refusing redirect method downgrade from %s to %s", prev.Method, req.Method)
	}
	if canonicalURLAuthority(req.URL) != canonicalURLAuthority(prev.URL) {
		for _, h := range []string{"X-Api-Key", "Authorization", "Proxy-Authorization", "Cookie"} {
			req.Header.Del(h)
		}
		if hasAuthHeader(prev) || hasAuthHeader(via[0]) {
			return fmt.Errorf(
				"refusing cross-host redirect with credentials from %s to %s",
				redact.ScrubText(prev.URL.Host),
				redact.ScrubText(req.URL.Host),
			)
		}
	}
	return nil
}

func canonicalURLAuthority(u *url.URL) string {
	if u == nil {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	port := u.Port()
	if port == "" {
		port = defaultPortForScheme(u.Scheme)
	}
	if port == "" {
		return host
	}
	return net.JoinHostPort(host, port)
}

func hasAuthHeader(r *http.Request) bool {
	return r != nil && (r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "")
}

// ShouldBypass reports whether host matches the WinINET ProxyOverride rules
// (including CIDR ranges, `<local>`, and wildcards) or is a loopback address.
func ShouldBypass(host, override string) bool {
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	if isLoopbackHost(h) {
		return true
	}
	hostAddr, isHostIP := parseNormalizedNetIP(h)

	for _, token := range splitBypassList(override) {
		p := strings.ToLower(strings.TrimSpace(token))
		if p == "" {
			continue
		}
		if p == "*" {
			return true
		}
		if p == "<local>" {
			if !strings.Contains(h, ".") && !strings.Contains(h, ":") {
				return true
			}
			continue
		}
		// Check CIDR prefixes BEFORE stripBypassSchemeAndPort truncates `/` (`NS-P1-5`).
		if !strings.Contains(p, "://") && strings.Contains(p, "/") {
			if pfx, err := netip.ParsePrefix(p); err == nil {
				if isHostIP && pfx.Masked().Contains(hostAddr) {
					return true
				}
				continue
			}
		}

		p = stripBypassSchemeAndPort(p)
		if p == "" {
			continue
		}
		if isHostIP && !strings.ContainsAny(p, "*?") {
			if ruleAddr, ok := parseNormalizedNetIP(p); ok {
				if ruleAddr == hostAddr {
					return true
				}
				continue
			}
		}
		if strings.HasPrefix(p, ".") {
			domain := strings.TrimPrefix(p, ".")
			if h == domain || strings.HasSuffix(h, p) {
				return true
			}
			continue
		}
		if wildcardMatch(p, h) {
			return true
		}
	}
	return false
}

// parseWinINETProxyServer parses both unified ("127.0.0.1:7890",
// "http://127.0.0.1:7890") and per-scheme ("http=127.0.0.1:7890;https=127.0.0.1:7891;socks=...")
// WinINET ProxyServer strings into normalized HTTP and HTTPS proxy URLs.
// When `socks=` is present alongside `http=` without an explicit `https=` entry,
// `socks=` is used for HTTPS traffic rather than silently falling back to direct (`NS-P1-5`).
func parseWinINETProxyServer(server string) (httpProxy, httpsProxy string) {
	raw := strings.TrimSpace(server)
	if raw == "" {
		return "", ""
	}

	if isPerSchemeProxyServer(raw) {
		var socksProxy string
		for _, part := range strings.Split(raw, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			schemeKey, val, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(schemeKey))
			val = strings.TrimSpace(val)
			if val == "" {
				continue
			}
			switch key {
			case "http":
				if u := normalizeProxyURL(val, "http"); u != "" {
					httpProxy = u
				}
			case "https":
				// In WinINET, https=host:port denotes an HTTP CONNECT proxy for HTTPS traffic
				// unless the value explicitly specifies https:// or socks5://.
				if u := normalizeProxyURL(val, "http"); u != "" {
					httpsProxy = u
				}
			case "socks", "socks5", "socks5h":
				if u := normalizeProxyURL(val, "socks5"); u != "" {
					socksProxy = u
				}
			}
		}
		if httpProxy == "" && socksProxy != "" {
			httpProxy = socksProxy
		}
		if httpsProxy == "" && socksProxy != "" {
			httpsProxy = socksProxy
		}
		return httpProxy, httpsProxy
	}

	unifiedRaw := strings.Trim(raw, "; \t\r\n")
	unified := normalizeProxyURL(unifiedRaw, "http")
	if unified == "" {
		return "", ""
	}
	return unified, unified
}

func isPerSchemeProxyServer(raw string) bool {
	eq := strings.IndexByte(raw, '=')
	if eq < 0 {
		return false
	}
	prefix := raw[:eq]
	return !strings.Contains(prefix, "://") && !strings.Contains(prefix, "/")
}

func normalizeProxyURL(raw, defaultScheme string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = defaultScheme + "://" + s
	} else if strings.HasPrefix(strings.ToLower(s), "socks://") {
		s = "socks5://" + s[len("socks://"):]
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
		u.Scheme = scheme
	default:
		return ""
	}
	return u.String()
}

// stripProxyCredentials delegates directly to internal/redact's grammar-based
// proxy endpoint credential stripper (`NS-P0-3`, `B-NEW-3`).
func stripProxyCredentials(raw string) string {
	return redact.StripProxyEndpointCredentials(raw)
}

func extractProxyHostPort(rawProxyURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawProxyURL))
	if err != nil || u.Host == "" {
		return ""
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

func parseURLOrNil(raw string) *url.URL {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil
	}
	return u
}

func firstNonEmptyEnv(getenv func(string) string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func normalizeHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return ""
	}
	if strings.HasPrefix(h, "[") {
		if splitHost, _, err := net.SplitHostPort(h); err == nil {
			h = splitHost
		} else {
			h = strings.TrimPrefix(h, "[")
			h = strings.TrimSuffix(h, "]")
		}
	} else if strings.Count(h, ":") == 1 {
		if splitHost, _, err := net.SplitHostPort(h); err == nil {
			h = splitHost
		}
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.TrimSuffix(h, ".")
	return h
}

func isLoopbackHost(h string) bool {
	if h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if addr, ok := parseNormalizedNetIP(h); ok && addr.IsLoopback() {
		return true
	}
	return false
}

func splitBypassList(override string) []string {
	return strings.FieldsFunc(override, func(r rune) bool {
		return r == ';' || r == ','
	})
}

func stripBypassSchemeAndPort(p string) string {
	if idx := strings.Index(p, "://"); idx >= 0 {
		p = p[idx+3:]
	}
	if slash := strings.IndexByte(p, '/'); slash >= 0 {
		p = p[:slash]
	}
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "[") {
		if end := strings.IndexByte(p, ']'); end > 0 {
			return strings.TrimSuffix(p[1:end], ".")
		}
	}
	if strings.Count(p, ":") == 1 {
		if host, _, ok := strings.Cut(p, ":"); ok {
			p = host
		}
	}
	return strings.TrimSuffix(p, ".")
}

func buildNoProxy(override string) string {
	entries := []string{"localhost", "127.0.0.1", "::1"}
	seen := map[string]struct{}{
		"localhost": {},
		"127.0.0.1": {},
		"::1":       {},
	}
	for _, token := range splitBypassList(override) {
		item := strings.TrimSpace(token)
		if item == "" || strings.EqualFold(item, "<local>") {
			continue
		}
		if idx := strings.Index(item, "://"); idx >= 0 {
			item = item[idx+3:]
		}
		item = strings.TrimSuffix(strings.TrimSpace(item), "/")
		if item == "" {
			continue
		}
		if strings.HasPrefix(item, "*.") {
			item = "." + item[2:]
		}
		key := strings.ToLower(item)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		entries = append(entries, item)
	}
	return strings.Join(entries, ",")
}

// wildcardMatch performs glob matching where '*' matches any sequence of
// characters (including '.') and '?' matches any single character.
func wildcardMatch(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == s[si]):
			pi++
			si++
		case pi < len(pattern) && pattern[pi] == '*':
			starIdx = pi
			matchIdx = si
			pi++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		default:
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}
