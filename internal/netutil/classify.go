package netutil

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

// ClassifyNetworkError categorizes a transport error into "dns", "proxy", "tls",
// "timeout", or "network" alongside an actionable Chinese troubleshooting hint.
func ClassifyNetworkError(err error, cfg ProxyConfig) (category string, hint string) {
	if err == nil {
		return "", ""
	}
	if errors.Is(err, context.Canceled) {
		return "network", i18n.T("网络请求已取消。", "Network request was canceled.")
	}
	msg := strings.ToLower(err.Error())

	if isExplicitProxyError(msg) {
		if cfg.Mode == ProxyModeEnv {
			return "proxy", i18n.T(
				"代理连接失败：请检查环境变量 HTTP_PROXY / HTTPS_PROXY / ALL_PROXY 配置是否正确（仅支持 http/https/socks5/socks5h），并确认代理服务已启动。",
				"Proxy connection failed: check HTTP_PROXY / HTTPS_PROXY / ALL_PROXY (supports http/https/socks5/socks5h) and verify the proxy service is running.",
			)
		}
		return "proxy", i18n.T(
			"代理连接失败：请确认代理软件已正常运行、代理端口配置正确，或临时关闭代理后重试。",
			"Proxy connection failed: verify your proxy client is running with the right port, or temporarily disable it and retry.",
		)
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) ||
		strings.Contains(msg, "no such host") ||
		strings.Contains(msg, "server misbehaving") ||
		strings.Contains(msg, "nodename nor servname") {
		return "dns", i18n.T(
			"DNS 域名解析失败：请检查目标域名拼写是否正确，并确认本机网络或 DNS 设置正常。",
			"DNS resolution failed: check the target hostname and verify your network/DNS settings.",
		)
	}

	if isUnambiguousTLSError(err, msg) {
		if isClockSkewTLSError(err, msg) {
			return "tls", i18n.T(
				"TLS 证书校验失败（证书尚未生效或已过期）：请检查电脑系统日期与时间是否准确，可在 Windows「设置 → 时间和语言 → 日期和时间 → 立即同步」校准后重试，并确认未处于异常 HTTPS 劫持环境。",
				"TLS certificate check failed (not yet valid or expired): sync your system clock in Windows Settings -> Time & language -> Date & time -> Sync now, and verify no unexpected HTTPS interception is active.",
			)
		}
		return "tls", i18n.T(
			"TLS 证书校验失败：请检查电脑系统时间是否准确，并确认未处于拦截 HTTPS 的企业代理或不受信任的根证书环境。",
			"TLS certificate check failed: check your system clock and ensure no corporate MITM proxy or untrusted root CA is intercepting HTTPS.",
		)
	}

	if cfg.Mode == ProxyModeWinINETDead {
		if cfg.ProbeTarget != "" {
			return "proxy", i18n.Tf(
				"代理连接异常：检测到 Windows 系统代理（%s）端口无响应，回退直连后仍无法访问，请启动代理软件或在系统设置中关闭失效代理后重试。",
				"Proxy error: Windows system proxy (%s) is unreachable and direct fallback also failed. Start your proxy client or disable the stale proxy in Windows Settings.",
				redact.ScrubText(cfg.ProbeTarget),
			)
		}
		return "proxy", i18n.T(
			"代理连接异常：检测到 Windows 系统代理端口无响应，回退直连后仍无法访问，请启动代理软件或关闭失效系统代理后重试。",
			"Proxy error: Windows system proxy is unreachable and direct fallback also failed. Start your proxy client or disable the stale system proxy.",
		)
	}

	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout()) ||
		strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "timed out") ||
		strings.Contains(msg, "context deadline exceeded") {
		return "timeout", i18n.T(
			"网络连接超时：请检查本机网络稳定性、防火墙放行规则，或确认目标服务当前是否可达。",
			"Network timeout: check your connection, firewall rules, or whether the target service is reachable.",
		)
	}

	if strings.Contains(msg, "certificate") {
		return "tls", i18n.T(
			"TLS 证书校验失败：请检查电脑系统时间是否准确，并确认未处于拦截 HTTPS 的企业代理或不受信任的根证书环境。",
			"TLS certificate check failed: check your system clock and ensure no corporate MITM proxy or untrusted root CA is intercepting HTTPS.",
		)
	}
	return "network", i18n.T(
		"网络连接异常：请检查本机网络连接、防火墙设置，或确认目标服务地址是否可正常访问。",
		"Network error: check your internet connection, firewall settings, or target endpoint reachability.",
	)
}

func isExplicitProxyError(lowerMsg string) bool {
	for _, tok := range []string{
		"proxyconnect", "error connecting to proxy", "socks connect",
		"proxy authentication required", "不支持的代理协议", "无效的代理地址",
		"unsupported proxy protocol", "invalid proxy address",
	} {
		if strings.Contains(lowerMsg, tok) {
			return true
		}
	}
	return false
}

func isUnambiguousTLSError(err error, lowerMsg string) bool {
	var (
		unknownAuth   x509.UnknownAuthorityError
		certInvalid   x509.CertificateInvalidError
		hostErr       x509.HostnameError
		sysRootsErr   x509.SystemRootsError
		recordHdrErr  tls.RecordHeaderError
		certVerifyErr *tls.CertificateVerificationError
	)
	if errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || errors.As(err, &hostErr) ||
		errors.As(err, &sysRootsErr) || errors.As(err, &recordHdrErr) || errors.As(err, &certVerifyErr) {
		return true
	}
	if strings.Contains(lowerMsg, "tls handshake timeout") {
		return false
	}
	return strings.Contains(lowerMsg, "x509:") || strings.Contains(lowerMsg, "tls:") ||
		strings.Contains(lowerMsg, "not yet valid") || strings.Contains(lowerMsg, "has expired") ||
		strings.Contains(lowerMsg, "unknown authority")
}

// IsClockSkewTLSError reports whether err indicates an expired or not-yet-valid TLS certificate.
func IsClockSkewTLSError(err error) bool {
	if err == nil {
		return false
	}
	return isClockSkewTLSError(err, strings.ToLower(err.Error()))
}

func isClockSkewTLSError(err error, lowerMsg string) bool {
	var certInvalid x509.CertificateInvalidError
	if errors.As(err, &certInvalid) && certInvalid.Reason == x509.Expired {
		return true
	}
	return strings.Contains(lowerMsg, "not yet valid") || strings.Contains(lowerMsg, "has expired")
}
