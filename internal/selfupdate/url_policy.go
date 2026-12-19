package selfupdate

import (
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const DefaultMaxRedirectHops = 10

type URLPolicyError struct {
	Reason string
}

func (e *URLPolicyError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

func IsStrictLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") && len(h) > 2 {
		h = h[1 : len(h)-1]
	}
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.Unmap().IsLoopback()
}

func IsStrictLoopbackHTTPURL(rawURL string) bool {
	u, err := ValidateUpdateURL(rawURL, true)
	return err == nil && u.Scheme == "http" && IsStrictLoopbackHost(u.Hostname())
}

func ValidateUpdateURL(rawURL string, allowLoopbackHTTP bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, &URLPolicyError{Reason: i18n.Tf("无效的更新下载地址：%q", "invalid update download URL: %q", rawURL)}
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return nil, &URLPolicyError{Reason: i18n.T("无效的更新下载地址：包含控制字符", "invalid update download URL: contains control characters")}
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, &URLPolicyError{Reason: i18n.T("无效的更新下载地址：URL 解析失败", "invalid update download URL: failed to parse URL")}
	}
	if u.User != nil {
		safeCopy := *u
		safeCopy.User = nil
		return nil, &URLPolicyError{Reason: i18n.Tf("安全红线：拒绝包含内嵌凭据的更新地址 %q", "security policy: refusing update URL with embedded credentials %q", safeCopy.String())}
	}
	if u.Opaque != "" || u.Scheme == "" || u.Host == "" || u.Hostname() == "" {
		return nil, &URLPolicyError{Reason: i18n.Tf("无效的更新下载地址：%q", "invalid update download URL: %q", trimmed)}
	}
	if port := u.Port(); port != "" {
		p, pErr := strconv.Atoi(port)
		if !isASCIIAllDigits(port) || pErr != nil || p < 1 || p > 65535 {
			return nil, &URLPolicyError{Reason: i18n.Tf("无效的更新下载地址端口：%q", "invalid update download URL port: %q", trimmed)}
		}
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch u.Scheme {
	case "https":
		return u, nil
	case "http":
		if allowLoopbackHTTP && IsStrictLoopbackHost(u.Hostname()) {
			return u, nil
		}
		return nil, &URLPolicyError{Reason: i18n.Tf("安全红线：拒绝不安全的非 HTTPS 更新地址 %q", "security policy: refusing insecure non-HTTPS update URL %q", trimmed)}
	default:
		return nil, &URLPolicyError{Reason: i18n.Tf("安全红线：不支持的更新地址协议 %q", "security policy: unsupported update URL scheme %q", trimmed)}
	}
}

func BuildRedirectPolicy(allowLoopbackHTTP bool, maxHops int) func(req *http.Request, via []*http.Request) error {
	if maxHops <= 0 {
		maxHops = DefaultMaxRedirectHops
	}
	return func(req *http.Request, via []*http.Request) error {
		if req == nil || req.URL == nil {
			return &URLPolicyError{Reason: i18n.T("安全红线：重定向目标为空", "security policy: redirect target is empty")}
		}
		if len(via) >= maxHops {
			return &URLPolicyError{Reason: i18n.Tf("安全红线：更新重定向次数超过上限（%d 次）", "security policy: update redirect count exceeded limit (%d)", maxHops)}
		}
		startLoopback := false
		startLoopbackHTTP := false
		if len(via) > 0 && via[0] != nil && via[0].URL != nil {
			startLoopback = IsStrictLoopbackHost(via[0].URL.Hostname())
			startLoopbackHTTP = allowLoopbackHTTP && startLoopback && strings.EqualFold(via[0].URL.Scheme, "http")
		}
		for _, prevReq := range via {
			if prevReq != nil && prevReq.URL != nil {
				if _, err := ValidateUpdateURL(prevReq.URL.String(), startLoopbackHTTP); err != nil {
					return err
				}
			}
		}
		if len(via) > 0 {
			targetLoopback := IsStrictLoopbackHost(req.URL.Hostname())
			if !startLoopback && targetLoopback {
				return &URLPolicyError{Reason: i18n.T("安全红线：拒绝公网更新地址重定向到本机回环地址", "security policy: refusing redirect from public update URL to loopback host")}
			}
			if startLoopback && !targetLoopback {
				return &URLPolicyError{Reason: i18n.T("安全红线：拒绝本机回环更新地址重定向到外部域名", "security policy: refusing redirect from loopback update URL to external host")}
			}
			prev := via[len(via)-1]
			if prev != nil && prev.URL != nil {
				if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
					return &URLPolicyError{Reason: i18n.Tf("安全红线：拒绝从 %s 降级重定向到 %s", "security policy: refusing downgrade redirect from %s to %s", prev.URL.Scheme, req.URL.Scheme)}
				}
				if !strings.EqualFold(req.URL.Host, prev.URL.Host) {
					for _, h := range []string{"X-Api-Key", "Authorization", "Proxy-Authorization", "Cookie"} {
						req.Header.Del(h)
					}
				}
			}
		}
		_, err := ValidateUpdateURL(req.URL.String(), startLoopbackHTTP)
		return err
	}
}

func CloneHTTPClientWithPolicy(base *http.Client, allowLoopbackHTTP bool, maxHops int) *http.Client {
	var cloned http.Client
	if base != nil {
		cloned = *base
	}
	cloned.CheckRedirect = BuildRedirectPolicy(allowLoopbackHTTP, maxHops)
	return &cloned
}
