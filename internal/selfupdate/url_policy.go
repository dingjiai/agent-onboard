package selfupdate

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// DefaultMaxRedirectHops is the default upper bound on HTTP redirect hops for
// manifest and binary artifact downloads.
const DefaultMaxRedirectHops = 10

// URLPolicyError marks a deterministic URL or redirect security-policy failure
// that must never be retried across transient HTTP retry loops.
type URLPolicyError struct {
	Reason string
}

func (e *URLPolicyError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// IsStrictLoopbackHost reports whether host is strictly localhost or a loopback
// IPv4/IPv6 literal (including IPv4-mapped IPv6 such as ::ffff:127.0.0.1).
func IsStrictLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") && len(h) > 2 {
		h = h[1 : len(h)-1]
	}
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(h)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

// IsStrictLoopbackHTTPURL reports whether rawURL is a valid http:// URL whose
// host is strictly a loopback address or localhost (with no embedded userinfo).
// Non-loopback http:// URLs NEVER return true.
func IsStrictLoopbackHTTPURL(rawURL string) bool {
	u, err := ValidateUpdateURL(rawURL, true)
	if err != nil {
		return false
	}
	return u.Scheme == "http" && IsStrictLoopbackHost(u.Hostname())
}

// ValidateUpdateURL enforces the self-update transport security policy on a
// manifest, artifact, or redirect target URL:
//   - Rejects empty scheme/host, opaque URLs, invalid ports, and embedded userinfo (u.User != nil).
//   - Requires https:// unless allowLoopbackHTTP is true AND u.Scheme is http
//     AND u.Hostname() is strictly loopback (127.0.0.0/8, ::1, or localhost).
func ValidateUpdateURL(rawURL string, allowLoopbackHTTP bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, &URLPolicyError{Reason: fmt.Sprintf("无效的更新下载地址：%q", rawURL)}
	}
	if hasControlByte(trimmed) {
		return nil, &URLPolicyError{Reason: "无效的更新下载地址：包含控制字符"}
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, &URLPolicyError{Reason: "无效的更新下载地址：URL 解析失败"}
	}
	if u.User != nil {
		// Redact embedded credentials rather than echoing rawURL verbatim.
		safeCopy := *u
		safeCopy.User = nil
		return nil, &URLPolicyError{
			Reason: fmt.Sprintf("安全红线：拒绝包含内嵌凭据的更新地址 %q", safeCopy.String()),
		}
	}
	if u.Opaque != "" || u.Scheme == "" || u.Host == "" || u.Hostname() == "" {
		return nil, &URLPolicyError{Reason: fmt.Sprintf("无效的更新下载地址：%q", trimmed)}
	}
	if port := u.Port(); port != "" {
		if !isASCIIAllDigits(port) {
			return nil, &URLPolicyError{Reason: fmt.Sprintf("无效的更新下载地址端口：%q", trimmed)}
		}
		p, pErr := strconv.Atoi(port)
		if pErr != nil || p < 1 || p > 65535 {
			return nil, &URLPolicyError{Reason: fmt.Sprintf("无效的更新下载地址端口：%q", trimmed)}
		}
	}

	scheme := strings.ToLower(u.Scheme)
	u.Scheme = scheme
	switch scheme {
	case "https":
		return u, nil
	case "http":
		if allowLoopbackHTTP && IsStrictLoopbackHost(u.Hostname()) {
			return u, nil
		}
		return nil, &URLPolicyError{
			Reason: fmt.Sprintf("安全红线：拒绝不安全的非 HTTPS 更新地址 %q", trimmed),
		}
	default:
		return nil, &URLPolicyError{
			Reason: fmt.Sprintf("安全红线：不支持的更新地址协议 %q", trimmed),
		}
	}
}

// BuildRedirectPolicy constructs an http.Client CheckRedirect callback that
// validates every redirect hop against ValidateUpdateURL, blocks https -> http
// scheme downgrades unconditionally (even to loopback), strips sensitive headers
// across host changes, and caps redirect chains at maxHops.
func BuildRedirectPolicy(allowLoopbackHTTP bool, maxHops int) func(req *http.Request, via []*http.Request) error {
	if maxHops <= 0 {
		maxHops = DefaultMaxRedirectHops
	}
	return func(req *http.Request, via []*http.Request) error {
		if req == nil || req.URL == nil {
			return &URLPolicyError{Reason: "安全红线：重定向目标为空"}
		}
		if len(via) >= maxHops {
			return &URLPolicyError{Reason: fmt.Sprintf("安全红线：更新重定向次数超过上限（%d 次）", maxHops)}
		}
		for _, prevReq := range via {
			if prevReq != nil && prevReq.URL != nil {
				if _, err := ValidateUpdateURL(prevReq.URL.String(), allowLoopbackHTTP); err != nil {
					return err
				}
			}
		}
		if len(via) > 0 {
			prev := via[len(via)-1]
			if prev != nil && prev.URL != nil {
				if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
					return &URLPolicyError{
						Reason: fmt.Sprintf("安全红线：拒绝从 %s 降级重定向到 %s", prev.URL.Scheme, req.URL.Scheme),
					}
				}
				if strings.EqualFold(prev.Method, http.MethodPost) && !strings.EqualFold(req.Method, http.MethodPost) {
					return &URLPolicyError{
						Reason: fmt.Sprintf("安全红线：拒绝从 %s 重定向变更请求方法到 %s", prev.Method, req.Method),
					}
				}
				if !strings.EqualFold(req.URL.Host, prev.URL.Host) {
					for _, h := range []string{"X-Api-Key", "Authorization", "Proxy-Authorization", "Cookie"} {
						req.Header.Del(h)
					}
					if requestHasAuthHeader(prev) || requestHasAuthHeader(via[0]) {
						return &URLPolicyError{
							Reason: fmt.Sprintf("安全红线：拒绝携带认证头跨域重定向（%s -> %s）", prev.URL.Host, req.URL.Host),
						}
					}
				}
			}
		}
		if _, err := ValidateUpdateURL(req.URL.String(), allowLoopbackHTTP); err != nil {
			return err
		}
		return nil
	}
}

// CloneHTTPClientWithPolicy returns a shallow copy of base (or a new default
// client when base is nil) wired with BuildRedirectPolicy(allowLoopbackHTTP, maxHops),
// never mutating the caller's original *http.Client.
func CloneHTTPClientWithPolicy(base *http.Client, allowLoopbackHTTP bool, maxHops int) *http.Client {
	var cloned http.Client
	if base != nil {
		cloned = *base
	}
	cloned.CheckRedirect = BuildRedirectPolicy(allowLoopbackHTTP, maxHops)
	return &cloned
}

func requestHasAuthHeader(r *http.Request) bool {
	return r != nil && (r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "")
}

func hasControlByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
