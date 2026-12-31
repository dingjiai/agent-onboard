package netutil

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

type ProxyMode string

const (
	ProxyModeDirect      ProxyMode = "direct"
	ProxyModeEnv         ProxyMode = "env"
	ProxyModeWinINET     ProxyMode = "wininet"
	ProxyModeWinINETDead ProxyMode = "wininet_dead"

	proxyProbeTimeout = 500 * time.Millisecond
)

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

type WinINETSettings struct {
	Enabled       bool
	Server        string
	Override      string
	AutoConfigURL string
}

func ProxySettingsSignature() string {
	hash := sha256.New()
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"} {
		value := firstNonEmpty(os.Getenv(name), os.Getenv(strings.ToLower(name)))
		fmt.Fprintf(hash, "%q", value)
	}
	if settings, err := readWinINETSettings(); err == nil {
		fmt.Fprintf(hash, "%t%q%q%q", settings.Enabled, settings.Server, settings.Override, settings.AutoConfigURL)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func ResolveProxy(ctx context.Context) ProxyConfig {
	dialer := &net.Dialer{Timeout: proxyProbeTimeout}
	return ResolveProxyWith(ctx, os.Getenv, readWinINETSettings, dialer.DialContext)
}

// ResolveOrOverride returns *override when non-nil, otherwise resolves host proxy settings.
func ResolveOrOverride(ctx context.Context, override *ProxyConfig) ProxyConfig {
	if override != nil {
		return *override
	}
	return ResolveProxy(ctx)
}

// ClientOrDefault returns custom when non-nil, otherwise constructs a proxy-aware HTTP client.
func ClientOrDefault(custom *http.Client, timeout time.Duration, cfg ProxyConfig) *http.Client {
	if custom != nil {
		return custom
	}
	return NewHTTPClient(timeout, cfg)
}

// Ptr returns a pointer copy of c when any proxy field is populated, or nil otherwise.
func (c ProxyConfig) Ptr() *ProxyConfig {
	if c.Mode != "" || c.HTTPProxy != "" || c.HTTPSProxy != "" {
		cp := c
		return &cp
	}
	return nil
}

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
		dialFn = (&net.Dialer{Timeout: proxyProbeTimeout}).DialContext
	}

	envHTTP := firstNonEmpty(getenv("HTTP_PROXY"), getenv("http_proxy"))
	envHTTPS := firstNonEmpty(getenv("HTTPS_PROXY"), getenv("https_proxy"))
	envAll := firstNonEmpty(getenv("ALL_PROXY"), getenv("all_proxy"))
	if envHTTP != "" || envHTTPS != "" || envAll != "" {
		alive, warning := true, ""
		for _, cand := range []string{envHTTP, envHTTPS, envAll} {
			if cand != "" {
				if _, err := parseProxyURL(cand); err != nil {
					alive = false
					warning = redact.ScrubText(i18n.Tf("环境变量代理配置无效或协议不受支持（%v）。", "Invalid or unsupported environment proxy configuration (%v).", err))
					break
				}
			}
		}
		return ProxyConfig{
			Mode: ProxyModeEnv, Source: "env",
			HTTPProxy:  redact.StripURLCredentials(firstNonEmpty(envHTTP, envAll)),
			HTTPSProxy: redact.StripURLCredentials(firstNonEmpty(envHTTPS, envAll)),
			Bypass:     firstNonEmpty(getenv("NO_PROXY"), getenv("no_proxy")),
			Alive:      alive, Warning: warning,
			rawHTTPProxy: envHTTP, rawHTTPSProxy: envHTTPS, rawAllProxy: envAll,
		}
	}

	if settings, err := readWinINET(); err == nil {
		rawHTTP, rawHTTPS := parseWinINETProxyServer(settings.Server)
		safeHTTP, safeHTTPS := redact.StripURLCredentials(rawHTTP), redact.StripURLCredentials(rawHTTPS)
		safePAC := redact.StripURLCredentials(strings.TrimSpace(settings.AutoConfigURL))
		bypass := strings.TrimSpace(settings.Override)

		if settings.Enabled && (rawHTTP != "" || rawHTTPS != "") {
			if hostPort := extractProxyHostPort(firstNonEmpty(rawHTTPS, rawHTTP)); hostPort != "" {
				safeHP := redact.ScrubText(hostPort)
				probeCtx, cancel := context.WithTimeout(ctx, proxyProbeTimeout)
				conn, dialErr := dialFn(probeCtx, "tcp", hostPort)
				cancel()
				if dialErr == nil {
					if conn != nil {
						_ = conn.Close()
					}
					return ProxyConfig{
						Mode: ProxyModeWinINET, Source: "wininet",
						HTTPProxy: safeHTTP, HTTPSProxy: safeHTTPS, Bypass: bypass, AutoConfigURL: safePAC,
						Alive: true, ProbeTarget: safeHP, rawHTTPProxy: rawHTTP, rawHTTPSProxy: rawHTTPS,
					}
				}
				return ProxyConfig{
					Mode: ProxyModeWinINETDead, Source: "direct",
					HTTPProxy: safeHTTP, HTTPSProxy: safeHTTPS, Bypass: bypass, AutoConfigURL: safePAC,
					Alive: false, ProbeTarget: safeHP,
					Warning: redact.ScrubText(i18n.Tf("检测到 Windows 系统代理（%s）但端口无响应（可能代理软件已关闭），已自动回退直连。", "Detected Windows system proxy (%s) but port is unreachable (proxy client may be stopped); fell back to direct connection.", safeHP)),
				}
			}
		}
		if safePAC != "" {
			return ProxyConfig{
				Mode: ProxyModeDirect, Source: "direct", AutoConfigURL: safePAC, Alive: true,
				Warning: redact.ScrubText(i18n.Tf("检测到 Windows 自动代理配置（PAC：%s），当前将优先使用系统默认网络；如网络受限，可设置 HTTP_PROXY/HTTPS_PROXY 环境变量。", "Detected Windows PAC auto-proxy (%s); using system network by default. Set HTTP_PROXY/HTTPS_PROXY if needed.", safePAC)),
			}
		}
	}
	return ProxyConfig{Mode: ProxyModeDirect, Source: "direct", Alive: true}
}

func (c ProxyConfig) ProxyFunc() func(*http.Request) (*url.URL, error) {
	direct := func(*http.Request) (*url.URL, error) { return nil, nil }
	switch c.Mode {
	case ProxyModeEnv:
		rawHTTP, rawHTTPS, rawAll := c.rawHTTPProxy, c.rawHTTPSProxy, c.rawAllProxy
		if rawHTTP == "" && rawHTTPS == "" && rawAll == "" {
			rawHTTP, rawHTTPS = c.HTTPProxy, c.HTTPSProxy
		}
		return func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil || ShouldBypass(urlHostWithPort(req.URL), c.Bypass) {
				return nil, nil
			}
			sel := firstNonEmpty(rawHTTP, rawAll)
			if strings.EqualFold(req.URL.Scheme, "https") || strings.EqualFold(req.URL.Scheme, "wss") {
				sel = firstNonEmpty(rawHTTPS, rawAll)
			}
			return parseProxyURL(sel)
		}
	case ProxyModeWinINET:
		if !c.Alive {
			return direct
		}
		httpURL, _ := parseProxyURL(firstNonEmpty(c.rawHTTPProxy, c.HTTPProxy))
		httpsURL, _ := parseProxyURL(firstNonEmpty(c.rawHTTPSProxy, c.HTTPSProxy))
		if httpURL == nil && httpsURL == nil {
			return direct
		}
		return func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil || ShouldBypass(urlHostWithPort(req.URL), c.Bypass) {
				return nil, nil
			}
			if strings.EqualFold(req.URL.Scheme, "https") || strings.EqualFold(req.URL.Scheme, "wss") {
				return httpsURL, nil
			}
			return httpURL, nil
		}
	default:
		return direct
	}
}

func isHTTPProxyScheme(raw string) bool {
	l := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

func (c ProxyConfig) CacheKey() string {
	credHash := ""
	if c.rawHTTPProxy != "" || c.rawHTTPSProxy != "" || c.rawAllProxy != "" {
		sum := sha256.Sum256([]byte(c.rawHTTPProxy + "\x00" + c.rawHTTPSProxy + "\x00" + c.rawAllProxy))
		credHash = hex.EncodeToString(sum[:8])
	}
	return fmt.Sprintf("%s|%s|%s|%s|%t|%s",
		strings.TrimSpace(string(c.Mode)),
		strings.TrimSpace(c.HTTPProxy),
		strings.TrimSpace(c.HTTPSProxy),
		strings.TrimSpace(c.Bypass),
		c.Alive,
		credHash,
	)
}

func (c ProxyConfig) ChildProxyEnv() []string {
	if c.Mode != ProxyModeWinINET || !c.Alive {
		return nil
	}
	httpVal, httpsVal := firstNonEmpty(c.rawHTTPProxy, c.HTTPProxy), firstNonEmpty(c.rawHTTPSProxy, c.HTTPSProxy)
	if !isHTTPProxyScheme(httpVal) {
		httpVal = ""
	}
	if !isHTTPProxyScheme(httpsVal) {
		httpsVal = ""
	}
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
	return append(env, "NO_PROXY="+buildChildNoProxy(c.Bypass))
}

func NewTransport(cfg ProxyConfig) *http.Transport {
	return &http.Transport{
		Proxy:                 cfg.ProxyFunc(),
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

func NewHTTPClient(timeout time.Duration, cfg ProxyConfig) *http.Client {
	return &http.Client{Transport: NewTransport(cfg), Timeout: timeout, CheckRedirect: defaultCheckRedirect}
}

// RedirectPolicyError marks a rejected HTTP redirect (non-retryable).
type RedirectPolicyError struct{ Err error }

func (e *RedirectPolicyError) Error() string { return e.Err.Error() }
func (e *RedirectPolicyError) Unwrap() error { return e.Err }

func IsLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") && len(h) > 2 {
		h = h[1 : len(h)-1]
	}
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.Unmap().IsLoopback()
}

func IsLoopbackURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && IsLoopbackHost(u.Hostname())
}

// StripCrossHostAuthHeaders strips auth headers if req differs in host:port
// from any earlier request in via (including via[0] on multi-hop redirects).
func StripCrossHostAuthHeaders(req *http.Request, via ...*http.Request) {
	reqHost := urlHostWithPort(req.URL)
	for _, prev := range via {
		if prev != nil && !strings.EqualFold(reqHost, urlHostWithPort(prev.URL)) {
			for _, h := range []string{"X-Api-Key", "X-Goog-Api-Key", "Authorization", "Proxy-Authorization", "Cookie"} {
				req.Header.Del(h)
			}
			return
		}
	}
}

func WrapRedirectGuard(base *http.Client, initialURL string, validateHop func(*http.Request) error) *http.Client {
	var c http.Client
	if base != nil {
		c = *base
	}
	startLoopback := IsLoopbackURL(initialURL)
	prevRedirect := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return &RedirectPolicyError{Err: errors.New("stopped after 10 redirects")}
		}
		if validateHop != nil {
			if err := validateHop(req); err != nil {
				return &RedirectPolicyError{Err: err}
			}
		}
		targetLoopback := IsLoopbackHost(req.URL.Hostname())
		if !startLoopback && targetLoopback {
			return &RedirectPolicyError{Err: errors.New(i18n.T("拒绝公网地址重定向到本机回环地址", "refusing redirect from public URL to loopback host"))}
		}
		if startLoopback && !targetLoopback {
			return &RedirectPolicyError{Err: errors.New(i18n.T("拒绝本机回环地址重定向到外部域名", "refusing redirect from loopback URL to external host"))}
		}
		if len(via) > 0 {
			prev := via[len(via)-1]
			if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
				return &RedirectPolicyError{Err: fmt.Errorf("refusing redirect downgrade from %s to %s", prev.URL.Scheme, req.URL.Scheme)}
			}
			StripCrossHostAuthHeaders(req, via...)
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}
	return &c
}

func defaultCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return &RedirectPolicyError{Err: errors.New("stopped after 10 redirects")}
	}
	if len(via) == 0 {
		return nil
	}
	prev := via[len(via)-1]
	if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
		return &RedirectPolicyError{Err: fmt.Errorf("refusing redirect downgrade from %s to %s", prev.URL.Scheme, req.URL.Scheme)}
	}
	if strings.EqualFold(prev.Method, http.MethodPost) && !strings.EqualFold(req.Method, http.MethodPost) {
		return &RedirectPolicyError{Err: fmt.Errorf("refusing redirect method downgrade from %s to %s", prev.Method, req.Method)}
	}
	StripCrossHostAuthHeaders(req, via...)
	if !strings.EqualFold(urlHostWithPort(req.URL), urlHostWithPort(prev.URL)) {
		hasAuth := func(r *http.Request) bool {
			return r != nil && (r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("X-Goog-Api-Key") != "")
		}
		if hasAuth(prev) || hasAuth(via[0]) {
			return &RedirectPolicyError{Err: fmt.Errorf("refusing cross-host redirect with credentials from %s to %s", redact.ScrubText(prev.URL.Host), redact.ScrubText(req.URL.Host))}
		}
	}
	return nil
}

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
			if !isIP && !strings.ContainsAny(host, ".:") {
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
			if dom := strings.TrimPrefix(ruleHost, "."); dom != "" && (host == dom || strings.HasSuffix(host, ruleHost)) {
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
	hasScheme := false
	if idx := strings.Index(s, "://"); idx > 0 {
		hasScheme = true
		if strings.EqualFold(strings.TrimSpace(s[:idx]), "socks") {
			s = "socks5://" + s[idx+3:]
		}
	} else {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Hostname() == "" || strings.ContainsAny(u.Hostname(), " \t\r\n") {
		return nil, fmt.Errorf(i18n.T("无效的代理地址：%s", "invalid proxy address: %s"), safeDisp)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(s, "#") || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf(i18n.T("无效的代理地址（不应包含路径或查询参数）：%s", "invalid proxy address (must not contain path or query): %s"), safeDisp)
	}
	if u.Path == "/" {
		u.Path = ""
	}
	portStr := u.Port()
	if portStr != "" {
		p, pErr := strconv.Atoi(portStr)
		if pErr != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf(i18n.T("代理端口号无效（有效范围 1-65535）：%s", "invalid proxy port (must be 1-65535): %s"), safeDisp)
		}
	} else if !hasScheme {
		return nil, fmt.Errorf(i18n.T("无效的代理地址（缺少协议头或端口号，例如 http://127.0.0.1:7897）：%s", "invalid proxy address (missing scheme or port, e.g. http://127.0.0.1:7897): %s"), safeDisp)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	default:
		return nil, fmt.Errorf(i18n.T("不支持的代理协议 %q（仅支持 http、https、socks5、socks5h）：%s", "unsupported proxy protocol %q (supported: http, https, socks5, socks5h): %s"), u.Scheme, safeDisp)
	}
}

func parseWinINETProxyServer(server string) (httpProxy, httpsProxy string) {
	raw := strings.TrimSpace(server)
	if raw == "" {
		return "", ""
	}
	if eq := strings.IndexByte(raw, '='); eq >= 0 && !strings.Contains(raw[:eq], "://") && !strings.Contains(raw[:eq], "/") {
		var socks string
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
				rv := strings.TrimSpace(v)
				if !strings.Contains(rv, "://") {
					rv = "socks5://" + rv
				}
				if u, err := parseProxyURL(rv); err == nil && u != nil {
					socks = u.String()
				}
			}
		}
		return firstNonEmpty(httpProxy, socks), firstNonEmpty(httpsProxy, socks)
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
	seen := map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}
	for _, tok := range strings.FieldsFunc(override, func(r rune) bool { return r == ';' || r == ',' }) {
		item := strings.TrimSpace(tok)
		if item == "" || strings.EqualFold(item, "<local>") {
			continue
		}
		if idx := strings.Index(item, "://"); idx >= 0 {
			item = item[idx+3:]
		}
		item = strings.TrimSuffix(strings.TrimSpace(item), "/")
		if strings.HasPrefix(item, "*.") {
			item = "." + item[2:]
		}
		if key := strings.ToLower(item); item != "" && !seen[key] {
			seen[key] = true
			entries = append(entries, item)
		}
	}
	return strings.Join(entries, ",")
}

func splitHostOptionalPort(raw string) (string, string) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "[") || strings.Count(s, ":") == 1 {
		if h, p, err := net.SplitHostPort(s); err == nil {
			return strings.TrimSuffix(h, "."), p
		}
	}
	return strings.TrimSuffix(strings.Trim(s, "[]"), "."), ""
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
		switch strings.ToLower(u.Scheme) {
		case "https", "wss":
			port = "443"
		case "http", "ws":
			port = "80"
		}
	}
	if port == "" {
		return u.Hostname()
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
