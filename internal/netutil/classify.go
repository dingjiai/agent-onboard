package netutil

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
)

// ClassifyNetworkError categorizes a network/transport error into one of:
// "dns", "proxy", "tls", "timeout", or "network", returning an actionable
// Chinese troubleshooting hint alongside the category.
func ClassifyNetworkError(err error, cfg ProxyConfig) (category string, hint string) {
	if err == nil {
		return "", ""
	}

	msg := strings.ToLower(err.Error())

	// 1. Explicit proxy connection failure.
	if isExplicitProxyError(msg) {
		if cfg.Mode == ProxyModeEnv {
			return "proxy", "代理连接失败：请检查环境变量 HTTP_PROXY / HTTPS_PROXY / ALL_PROXY 配置是否正确，并确认代理服务已启动。"
		}
		return "proxy", "代理连接失败：请确认代理软件已正常运行、代理端口配置正确，或临时关闭代理后重试。"
	}

	// 2. DNS resolution errors (checked before TLS so hostnames containing "certificate" don't misclassify).
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) ||
		strings.Contains(msg, "no such host") ||
		strings.Contains(msg, "server misbehaving") ||
		strings.Contains(msg, "nodename nor servname") {
		return "dns", "DNS 域名解析失败：请检查目标域名拼写是否正确，并确认本机网络或 DNS 设置正常。"
	}

	// 3. TLS / x509 certificate or system clock skew errors.
	if isTLSError(err, msg) {
		if isClockSkewTLSError(err, msg) {
			return "tls", "TLS 证书校验失败（证书尚未生效或已过期）：请检查电脑系统日期与时间是否准确，可在 Windows「设置 → 时间和语言 → 日期和时间 → 立即同步」校准后重试，并确认未处于异常 HTTPS 劫持环境。"
		}
		return "tls", "TLS 证书校验失败：请检查电脑系统时间是否准确，并确认未处于拦截 HTTPS 的企业代理或不受信任的根证书环境。"
	}

	// 4. Dead Windows system proxy fallback caused downstream failure.
	if cfg.Mode == ProxyModeWinINETDead {
		if cfg.ProbeTarget != "" {
			return "proxy", fmt.Sprintf("代理连接异常：检测到 Windows 系统代理（%s）端口无响应，回退直连后仍无法访问，请启动代理软件或在系统设置中关闭失效代理后重试。", cfg.ProbeTarget)
		}
		return "proxy", "代理连接异常：检测到 Windows 系统代理端口无响应，回退直连后仍无法访问，请启动代理软件或关闭失效系统代理后重试。"
	}

	// 5. Timeout errors.
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout()) ||
		strings.Contains(msg, "i/o timeout") ||
		strings.Contains(msg, "client.timeout") ||
		strings.Contains(msg, "context deadline exceeded") ||
		strings.Contains(msg, "timed out") {
		return "timeout", "网络连接超时：请检查本机网络稳定性、防火墙放行规则，或确认目标服务当前是否可达。"
	}

	// 6. Generic network fallback.
	return "network", "网络连接异常：请检查本机网络连接、防火墙设置，或确认目标服务地址是否可正常访问。"
}

func isExplicitProxyError(lowerMsg string) bool {
	return strings.Contains(lowerMsg, "proxyconnect") ||
		strings.Contains(lowerMsg, "error connecting to proxy") ||
		strings.Contains(lowerMsg, "socks connect") ||
		strings.Contains(lowerMsg, "proxy authentication required")
}

func isTLSError(err error, lowerMsg string) bool {
	var (
		unknownAuth  x509.UnknownAuthorityError
		certInvalid  x509.CertificateInvalidError
		hostErr      x509.HostnameError
		sysRootsErr  x509.SystemRootsError
		recordHdrErr tls.RecordHeaderError
	)
	if errors.As(err, &unknownAuth) ||
		errors.As(err, &certInvalid) ||
		errors.As(err, &hostErr) ||
		errors.As(err, &sysRootsErr) ||
		errors.As(err, &recordHdrErr) {
		return true
	}
	return strings.Contains(lowerMsg, "x509:") ||
		strings.Contains(lowerMsg, "certificate") ||
		strings.Contains(lowerMsg, "tls:") ||
		strings.Contains(lowerMsg, "not yet valid") ||
		strings.Contains(lowerMsg, "has expired") ||
		strings.Contains(lowerMsg, "unknown authority")
}

// IsClockSkewTLSError reports whether err indicates a TLS certificate date/validity
// error (expired or not yet valid), which is commonly caused by a skewed local system clock.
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
