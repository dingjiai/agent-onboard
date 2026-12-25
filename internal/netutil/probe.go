package netutil

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

type EndpointProbeResult struct {
	URL           string `json:"url"`
	Reachable     bool   `json:"reachable"`
	StatusCode    int    `json:"status_code,omitempty"`
	LatencyMs     int64  `json:"latency_ms,omitempty"`
	ErrorCategory string `json:"error_category,omitempty"`
	ErrorDetail   string `json:"error_detail,omitempty"`
	ExitLoc       string `json:"exit_loc,omitempty"`
	ExitColo      string `json:"exit_colo,omitempty"`
	GeoBlocked    bool   `json:"geo_blocked,omitempty"`
}

func ProbeEndpoint(ctx context.Context, targetURL string, cfg ProxyConfig, checkGeoBlock bool) EndpointProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	rawURL := strings.TrimSpace(targetURL)
	res := EndpointProbeResult{URL: redact.StripURLCredentials(rawURL)}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err == nil {
		req.Header.Set("User-Agent", DefaultUserAgent)
		client := NewHTTPClient(6*time.Second, cfg)
		defer client.CloseIdleConnections()
		start := time.Now()
		var resp *http.Response
		resp, err = client.Do(req)
		res.LatencyMs = time.Since(start).Milliseconds()
		if err == nil {
			defer resp.Body.Close()
			res.StatusCode = resp.StatusCode
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
			var loc, colo string
			var hasMeta bool
			for _, line := range strings.Split(string(body), "\n") {
				if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
					switch v = strings.TrimSpace(v); k {
					case "loc":
						loc = strings.ToUpper(v)
					case "colo":
						colo, hasMeta = strings.ToUpper(v), hasMeta || v != ""
					case "ip":
						hasMeta = hasMeta || v != ""
					}
				}
			}
			if loc != "" && hasMeta {
				res.ExitLoc, res.ExitColo, res.GeoBlocked = loc, colo, checkGeoBlock && (loc == "CN" || loc == "HK" || loc == "MO")
			}
			if checkGeoBlock {
				if resp.StatusCode == http.StatusOK && loc != "" && hasMeta {
					res.Reachable = true
					return res
				}
				res.Reachable = false
				switch {
				case resp.StatusCode == http.StatusProxyAuthRequired:
					res.ErrorCategory = "proxy_auth"
					res.ErrorDetail = i18n.T("代理服务器需要账号密码认证（HTTP 407）。", "Proxy server requires authentication (HTTP 407).")
				case resp.StatusCode == http.StatusForbidden:
					res.ErrorCategory = "blocked"
					res.ErrorDetail = i18n.T("访问被防火墙或 WAF 拒绝（HTTP 403）。", "Access was rejected by firewall or WAF (HTTP 403).")
				case resp.StatusCode >= 500:
					res.ErrorCategory = "proxy_upstream"
					res.ErrorDetail = i18n.Tf("代理节点或上游网关返回异常（HTTP %d）。", "Proxy node or upstream gateway returned an error (HTTP %d).", resp.StatusCode)
				case resp.StatusCode == http.StatusOK:
					res.ErrorCategory = "hijacked"
					res.ErrorDetail = i18n.T("响应内容不符合预期，可能被非官方页面、登录门户或代理劫持。", "Response did not match expected trace metadata; it may be hijacked by a captive portal or proxy.")
				default:
					res.ErrorCategory = "http_error"
					res.ErrorDetail = i18n.Tf("端点返回非预期状态码（HTTP %d）。", "Endpoint returned unexpected status code (HTTP %d).", resp.StatusCode)
				}
				return res
			}
			switch {
			case resp.StatusCode == http.StatusProxyAuthRequired:
				res.Reachable = false
				res.ErrorCategory = "proxy_auth"
				res.ErrorDetail = i18n.T("代理服务器需要账号密码认证（HTTP 407）。", "Proxy server requires authentication (HTTP 407).")
			case resp.StatusCode == http.StatusForbidden:
				res.Reachable = false
				res.ErrorCategory = "blocked"
				res.ErrorDetail = i18n.T("访问被防火墙或 WAF 拒绝（HTTP 403）。", "Access was rejected by firewall or WAF (HTTP 403).")
			case resp.StatusCode >= 500:
				res.Reachable = false
				res.ErrorCategory = "upstream"
				res.ErrorDetail = i18n.Tf("代理节点或目标服务返回服务端异常（HTTP %d）。", "Proxy node or target service returned server error (HTTP %d).", resp.StatusCode)
			case resp.StatusCode >= 200 && resp.StatusCode < 300:
				res.Reachable = true
			default:
				res.Reachable = false
				res.ErrorCategory = "http_error"
				res.ErrorDetail = i18n.Tf("端点返回非预期状态码（HTTP %d）。", "Endpoint returned unexpected status code (HTTP %d).", resp.StatusCode)
			}
			return res
		}
	}
	cat, hint := ClassifyNetworkError(err, cfg)
	res.ErrorCategory, res.ErrorDetail = cat, redact.ScrubText(firstNonEmpty(hint, err.Error()))
	return res
}
