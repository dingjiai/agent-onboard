package netutil

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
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
		return ProxyConfig{
			Mode:        ProxyModeEnv,
			Source:      "env",
			HTTPProxy:   stripProxyCredentials(dispHTTP),
			HTTPSProxy:  stripProxyCredentials(dispHTTPS),
			Bypass:      firstNonEmptyEnv(getenv, "NO_PROXY", "no_proxy"),
			Alive:       true,
			rawAllProxy: normalizeProxyURL(envAll, "http"),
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
						ProbeTarget:   hostPort,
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
					ProbeTarget:   hostPort,
					Warning:       fmt.Sprintf("检测到 Windows 系统代理（%s）但端口无响应（可能代理软件已关闭），已自动回退直连。", hostPort),
				}
			}
		}

		if safePAC != "" {
			return ProxyConfig{
				Mode:          ProxyModeDirect,
				Source:        "direct",
				AutoConfigURL: safePAC,
				Alive:         true,
				Warning:       fmt.Sprintf("检测到 Windows 自动代理配置（PAC：%s），当前将优先使用直连；如网络受限，可设置 HTTP_PROXY/HTTPS_PROXY 环境变量。", safePAC),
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

// ProxyFunc returns an http.Transport Proxy function matching c.
func (c ProxyConfig) ProxyFunc() func(*http.Request) (*url.URL, error) {
	switch c.Mode {
	case ProxyModeEnv:
		allURL := parseURLOrNil(c.rawAllProxy)
		if allURL == nil {
			return http.ProxyFromEnvironment
		}
		bypass := c.Bypass
		return func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil {
				return nil, nil
			}
			u, err := http.ProxyFromEnvironment(req)
			if err != nil || u != nil {
				return u, err
			}
			if shouldBypassEnvNoProxy(req.URL.Hostname(), bypass) {
				return nil, nil
			}
			return allURL, nil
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
	if !strings.EqualFold(req.URL.Host, prev.URL.Host) {
		for _, h := range []string{"X-Api-Key", "Authorization", "Proxy-Authorization", "Cookie"} {
			req.Header.Del(h)
		}
		if hasAuthHeader(prev) || hasAuthHeader(via[0]) {
			return fmt.Errorf("refusing cross-host redirect with credentials from %s to %s", prev.URL.Host, req.URL.Host)
		}
	}
	return nil
}

func hasAuthHeader(r *http.Request) bool {
	return r != nil && (r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "")
}

// ShouldBypass reports whether host matches the WinINET ProxyOverride rules or
// is a loopback address (localhost, 127.0.0.1, ::1).
func ShouldBypass(host, override string) bool {
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	if isLoopbackHost(h) {
		return true
	}
	for _, token := range splitBypassList(override) {
		p := strings.ToLower(strings.TrimSpace(token))
		if p == "" {
			continue
		}
		if p == "<local>" {
			if !strings.Contains(h, ".") && !strings.Contains(h, ":") {
				return true
			}
			continue
		}
		p = stripBypassSchemeAndPort(p)
		if p == "" {
			continue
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
		if httpProxy == "" && httpsProxy == "" && socksProxy != "" {
			return socksProxy, socksProxy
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

func stripProxyCredentials(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	hasScheme := strings.Contains(s, "://")
	parseTarget := s
	if !hasScheme {
		parseTarget = "http://" + s
	}
	if u, err := url.Parse(parseTarget); err == nil && u.Host != "" {
		u.User = nil
		u.ForceQuery = false
		u.RawQuery = ""
		u.Fragment = ""
		out := u.String()
		if !hasScheme {
			out = strings.TrimPrefix(out, "http://")
		}
		return out
	}
	if qf := strings.IndexAny(s, "?#"); qf >= 0 {
		s = s[:qf]
	}
	prefix := ""
	rest := s
	if idx := strings.Index(s, "://"); idx >= 0 {
		prefix = s[:idx+3]
		rest = s[idx+3:]
	}
	authority := rest
	pathPart := ""
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		authority = rest[:slash]
		pathPart = rest[slash:]
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = authority[at+1:]
	}
	return prefix + authority + pathPart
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
	if splitHost, _, err := net.SplitHostPort(h); err == nil {
		h = splitHost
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
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// shouldBypassEnvNoProxy applies standard NO_PROXY semantics (in addition to
// ShouldBypass rules): bare domains match subdomains (e.g. "corp.local" matches
// "api.corp.local") and CIDR blocks match contained IPs.
func shouldBypassEnvNoProxy(host, noProxy string) bool {
	if ShouldBypass(host, noProxy) {
		return true
	}
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	ip := net.ParseIP(h)
	for _, token := range splitBypassList(noProxy) {
		p := strings.ToLower(strings.TrimSpace(token))
		if p == "" || p == "<local>" {
			continue
		}
		if ip != nil && strings.Contains(p, "/") {
			if _, cidr, err := net.ParseCIDR(p); err == nil && cidr.Contains(ip) {
				return true
			}
			continue
		}
		p = stripBypassSchemeAndPort(p)
		if p == "" || strings.ContainsAny(p, "*?") || net.ParseIP(p) != nil {
			continue
		}
		domain := strings.TrimPrefix(p, ".")
		if domain != "" && (h == domain || strings.HasSuffix(h, "."+domain)) {
			return true
		}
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
