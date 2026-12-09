package netutil

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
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

// ProxyConfig describes the effective proxy configuration discovered for this process.
// Exported URL fields always have userinfo credentials stripped for safe display/JSON output.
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

	rawHTTPProxy  string
	rawHTTPSProxy string
	rawAllProxy   string
}

// WinINETSettings holds read-only Windows Internet Settings proxy values.
type WinINETSettings struct {
	Enabled       bool
	Server        string
	Override      string
	AutoConfigURL string
}

// ResolveProxy inspects environment variables and Windows WinINET system proxy
// settings (with a fast 500ms TCP liveness probe) to determine the effective ProxyConfig.
func ResolveProxy(ctx context.Context) ProxyConfig {
	dialer := &net.Dialer{Timeout: proxyProbeTimeout}
	return ResolveProxyWith(ctx, os.Getenv, readWinINETSettings, dialer.DialContext)
}

// ResolveProxyWith is the dependency-injected version of ResolveProxy for unit testing.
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

	// 1. Explicit proxy environment variables take precedence over system settings.
	envHTTP := firstNonEmptyEnv(getenv, "HTTP_PROXY", "http_proxy")
	envHTTPS := firstNonEmptyEnv(getenv, "HTTPS_PROXY", "https_proxy")
	envAll := firstNonEmptyEnv(getenv, "ALL_PROXY", "all_proxy")
	if envHTTP != "" || envHTTPS != "" || envAll != "" {
		dispHTTP := firstNonEmpty(envHTTP, envAll)
		dispHTTPS := firstNonEmpty(envHTTPS, envAll)
		alive, warning := true, ""
		for _, cand := range []string{envHTTP, envHTTPS, envAll} {
			if cand == "" {
				continue
			}
			if _, err := parseProxyURL(cand); err != nil {
				alive = false
				warning = redact.ScrubText(fmt.Sprintf("环境变量代理配置无效或协议不受支持（%v）。", err))
				break
			}
		}
		return ProxyConfig{
			Mode:          ProxyModeEnv,
			Source:        "env",
			HTTPProxy:     redact.StripURLCredentials(dispHTTP),
			HTTPSProxy:    redact.StripURLCredentials(dispHTTPS),
			Bypass:        firstNonEmptyEnv(getenv, "NO_PROXY", "no_proxy"),
			Alive:         alive,
			Warning:       warning,
			rawHTTPProxy:  envHTTP,
			rawHTTPSProxy: envHTTPS,
			rawAllProxy:   envAll,
		}
	}

	// 2. Windows WinINET system proxy settings with 500ms dead-proxy direct fallback.
	if settings, err := readWinINET(); err == nil {
		rawHTTP, rawHTTPS := parseWinINETProxyServer(settings.Server)
		safeHTTP := redact.StripURLCredentials(rawHTTP)
		safeHTTPS := redact.StripURLCredentials(rawHTTPS)
		safePAC := redact.StripURLCredentials(strings.TrimSpace(settings.AutoConfigURL))
		bypass := strings.TrimSpace(settings.Override)

		if settings.Enabled && (rawHTTP != "" || rawHTTPS != "") {
			if hostPort := extractProxyHostPort(firstNonEmpty(rawHTTPS, rawHTTP)); hostPort != "" {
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

	return ProxyConfig{Mode: ProxyModeDirect, Source: "direct", Alive: true}
}

// ProxyFunc returns an http.Transport Proxy function matching c.
func (c ProxyConfig) ProxyFunc() func(*http.Request) (*url.URL, error) {
	switch c.Mode {
	case ProxyModeEnv:
		rawHTTP, rawHTTPS, rawAll := c.rawHTTPProxy, c.rawHTTPSProxy, c.rawAllProxy
		if rawHTTP == "" && rawHTTPS == "" && rawAll == "" {
			rawHTTP, rawHTTPS = c.HTTPProxy, c.HTTPSProxy
		}
		bypass := c.Bypass
		return func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil || ShouldBypass(urlHostWithPort(req.URL), bypass) {
				return nil, nil
			}
			var sel string
			if isSecureScheme(req.URL.Scheme) {
				sel = firstNonEmpty(rawHTTPS, rawAll)
			} else {
				sel = firstNonEmpty(rawHTTP, rawAll)
			}
			if sel == "" {
				return nil, nil
			}
			return parseProxyURL(sel)
		}
	case ProxyModeWinINET:
		if !c.Alive {
			return directProxyFunc
		}
		httpURL, _ := parseProxyURL(firstNonEmpty(c.rawHTTPProxy, c.HTTPProxy))
		httpsURL, _ := parseProxyURL(firstNonEmpty(c.rawHTTPSProxy, c.HTTPSProxy))
		if httpURL == nil && httpsURL == nil {
			return directProxyFunc
		}
		bypass := c.Bypass
		return func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil || ShouldBypass(urlHostWithPort(req.URL), bypass) {
				return nil, nil
			}
			if isSecureScheme(req.URL.Scheme) {
				return httpsURL, nil
			}
			return httpURL, nil
		}
	default:
		return directProxyFunc
	}
}

func directProxyFunc(*http.Request) (*url.URL, error) { return nil, nil }

// ChildProxyEnv returns HTTP_PROXY/HTTPS_PROXY/NO_PROXY for child processes (e.g. npm)
// ONLY when an alive Windows WinINET proxy is active.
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
	env = append(env, "NO_PROXY="+buildChildNoProxy(c.Bypass))
	return env
}

// NewTransport constructs an http.Transport configured with cfg and resilient timeouts.
func NewTransport(cfg ProxyConfig) *http.Transport {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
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

// NewHTTPClient constructs an http.Client using NewTransport(cfg), timeout, and safe redirects.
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
	if canonicalAuthority(req.URL) != canonicalAuthority(prev.URL) {
		for _, h := range []string{"X-Api-Key", "Authorization", "Proxy-Authorization", "Cookie"} {
			req.Header.Del(h)
		}
		if hasAuthHeader(prev) || hasAuthHeader(via[0]) {
			return fmt.Errorf("refusing cross-host redirect with credentials from %s to %s",
				redact.ScrubText(prev.URL.Host), redact.ScrubText(req.URL.Host))
		}
	}
	return nil
}

func hasAuthHeader(r *http.Request) bool {
	return r != nil && (r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "")
}

// ShouldBypass evaluates unified NO_PROXY (comma-separated) and WinINET ProxyOverride
// (semicolon-separated) bypass rules, supporting loopback, '*', '<local>', CIDR ranges,
// optional ':port' scoping, domain suffixes, and '*'/'?' wildcards.
func ShouldBypass(hostOrHostPort, bypassList string) bool {
	host, port := splitHostOptionalPort(hostOrHostPort)
	if host == "" {
		return false
	}
	hostIP, isIP := parsePlainIP(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || (isIP && hostIP.IsLoopback()) {
		return true
	}
	for _, rawTok := range strings.FieldsFunc(bypassList, func(r rune) bool { return r == ';' || r == ',' }) {
		tok := strings.ToLower(strings.TrimSpace(rawTok))
		if tok == "" {
			continue
		}
		if tok == "*" {
			return true
		}
		if tok == "<local>" {
			if !isIP && !strings.Contains(host, ".") && !strings.Contains(host, ":") {
				return true
			}
			continue
		}
		if !strings.Contains(tok, "://") && strings.Contains(tok, "/") {
			if pfx, err := netip.ParsePrefix(tok); err == nil {
				if isIP && pfx.Masked().Contains(hostIP) {
					return true
				}
				continue
			}
		}
		if idx := strings.Index(tok, "://"); idx >= 0 {
			tok = tok[idx+3:]
		}
		if slash := strings.IndexByte(tok, '/'); slash >= 0 {
			tok = tok[:slash]
		}
		ruleHost, rulePort := splitHostOptionalPort(tok)
		if ruleHost == "" || (rulePort != "" && rulePort != port) {
			continue
		}
		if isIP && !strings.ContainsAny(ruleHost, "*?") {
			if ruleIP, ok := parsePlainIP(ruleHost); ok && ruleIP == hostIP {
				return true
			}
			continue
		}
		if strings.HasPrefix(ruleHost, ".") {
			dom := strings.TrimPrefix(ruleHost, ".")
			if dom != "" && (host == dom || strings.HasSuffix(host, ruleHost)) {
				return true
			}
			continue
		}
		if strings.ContainsAny(ruleHost, "*?") {
			if ok, _ := path.Match(ruleHost, host); ok {
				return true
			}
			continue
		}
		if host == ruleHost || (!isIP && strings.HasSuffix(host, "."+ruleHost)) {
			return true
		}
	}
	return false
}

func parseProxyURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	safeDisp := redact.StripURLCredentials(s)
	if idx := strings.Index(s, "://"); idx > 0 {
		scheme := strings.ToLower(strings.TrimSpace(s[:idx]))
		if scheme == "socks" {
			s = "socks5://" + s[idx+3:]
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

func parseWinINETProxyServer(server string) (httpProxy, httpsProxy string) {
	raw := strings.TrimSpace(server)
	if raw == "" {
		return "", ""
	}
	if eq := strings.IndexByte(raw, '='); eq >= 0 && !strings.Contains(raw[:eq], "://") && !strings.Contains(raw[:eq], "/") {
		var socksProxy string
		for _, part := range strings.Split(raw, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok || strings.TrimSpace(v) == "" {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "http":
				if u, err := parseProxyURL(v); err == nil && u != nil {
					httpProxy = u.String()
				}
			case "https":
				if u, err := parseProxyURL(v); err == nil && u != nil {
					httpsProxy = u.String()
				}
			case "socks", "socks5", "socks5h":
				rawV := strings.TrimSpace(v)
				if !strings.Contains(rawV, "://") {
					rawV = "socks5://" + rawV
				}
				if u, err := parseProxyURL(rawV); err == nil && u != nil {
					socksProxy = u.String()
				}
			}
		}
		if httpProxy == "" {
			httpProxy = socksProxy
		}
		if httpsProxy == "" {
			httpsProxy = socksProxy
		}
		return httpProxy, httpsProxy
	}
	if u, err := parseProxyURL(strings.Trim(raw, "; \t\r\n")); err == nil && u != nil {
		return u.String(), u.String()
	}
	return "", ""
}

func extractProxyHostPort(rawProxyURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawProxyURL))
	if err != nil || u.Hostname() == "" {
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
	return net.JoinHostPort(u.Hostname(), port)
}

func buildChildNoProxy(override string) string {
	entries := []string{"localhost", "127.0.0.1", "::1"}
	seen := map[string]struct{}{"localhost": {}, "127.0.0.1": {}, "::1": {}}
	for _, tok := range strings.FieldsFunc(override, func(r rune) bool { return r == ';' || r == ',' }) {
		item := strings.TrimSpace(tok)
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
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			entries = append(entries, item)
		}
	}
	return strings.Join(entries, ",")
}

func splitHostOptionalPort(raw string) (host, port string) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "[") {
		if h, p, err := net.SplitHostPort(s); err == nil {
			return strings.TrimSuffix(h, "."), p
		}
		return strings.TrimSuffix(strings.Trim(s, "[]"), "."), ""
	}
	if strings.Count(s, ":") == 1 {
		if h, p, err := net.SplitHostPort(s); err == nil {
			return strings.TrimSuffix(h, "."), p
		}
	}
	return strings.TrimSuffix(s, "."), ""
}

func parsePlainIP(host string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

func urlHostWithPort(u *url.URL) string {
	if u == nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = defaultPort(u.Scheme)
	}
	if port == "" {
		return u.Hostname()
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func canonicalAuthority(u *url.URL) string {
	host, port := splitHostOptionalPort(urlHostWithPort(u))
	if port == "" {
		return host
	}
	return net.JoinHostPort(host, port)
}

func isSecureScheme(scheme string) bool {
	return strings.EqualFold(scheme, "https") || strings.EqualFold(scheme, "wss")
}

func defaultPort(scheme string) string {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "https", "wss":
		return "443"
	case "http", "ws":
		return "80"
	default:
		return ""
	}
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
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
