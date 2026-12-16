package netprobe

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const officialLoginProbeTimeout = 3500 * time.Millisecond

// DefaultProbeURLs maps auth scopes to their official trace endpoints for pre-login connectivity checks.
var DefaultProbeURLs = map[string]string{
	catalog.AuthScopeCodex:          "https://chatgpt.com/cdn-cgi/trace",
	catalog.AuthScopeClaudeCLI:      "https://claude.ai/cdn-cgi/trace",
	catalog.AuthScopeAntigravityCLI: "https://accounts.google.com/generate_204",
}

// CheckOfficialLoginGate performs a bounded 3.5s connectivity and geo-block precheck
// before official OAuth login without touching any local configuration files.
func (r *Runner) CheckOfficialLoginGate(ctx context.Context, authScope string) error {
	probeCtx, cancel := context.WithTimeout(ctx, officialLoginProbeTimeout)
	defer cancel()
	traceURL := DefaultProbeURLs[authScope]
	if traceURL == "" {
		traceURL = DefaultProbeURLs[catalog.AuthScopeCodex]
	}
	probeFn := netutil.ProbeEndpoint
	if r.NetworkProbeFn != nil {
		probeFn = r.NetworkProbeFn
	}
	checkGeo := authScope != catalog.AuthScopeAntigravityCLI
	pr := probeFn(probeCtx, traceURL, r.resolveProxy(probeCtx), checkGeo)
	if !pr.Reachable {
		if !pr.GeoBlocked && (pr.ErrorCategory == "hijacked" || pr.ErrorCategory == "http_error") {
			if r.UI != nil {
				msg := i18n.T("官方登录端点已连通，但未返回标准地区检测信息（跳过地区预检，继续登录）。", "Official login endpoint is reachable, but trace metadata was unavailable (skipping geo precheck and continuing login).")
				if !checkGeo {
					msg = i18n.T("官方登录端点已连通，但返回非标准响应（跳过预检，继续登录）。", "Official login endpoint responded with non-standard status (skipping precheck and continuing login).")
				}
				if detail := strings.TrimSpace(pr.ErrorDetail); detail != "" {
					msg += " (" + detail + ")"
				}
				r.UI.Warn(msg)
			}
			return nil
		}
		if !pr.GeoBlocked {
			cause := i18n.T("3.5 秒内无法连通官方登录端点，当前网络可能未开启 VPN / 系统代理或节点不可用。", "Could not reach the official login endpoint within 3.5s; your VPN or system proxy may be off or unreachable.")
			if detail := strings.TrimSpace(pr.ErrorDetail); detail != "" {
				cause += " (" + detail + ")"
			}
			return &ui.UserError{
				Code:  "official_login_network_blocked",
				Title: i18n.T("未连通官方登录网络，已中止登录（本地配置未做任何修改）", "Official login endpoint unreachable; login aborted (local config untouched)"),
				Cause: cause,
				Fix: []string{
					i18n.T("请先开启 VPN 或系统代理（推荐 US / JP / SG 节点）后重试。", "Enable your VPN or system proxy (US / JP / SG exit recommended) and try again."),
					i18n.T("如改用第三方中转 API Key，可直接切换到「API Key 接入」配置。", "If you use a third-party API Key relay instead, switch to the API Key tab."),
				},
			}
		}
	}
	if pr.GeoBlocked {
		return &ui.UserError{
			Code:  "official_login_geo_blocked",
			Title: i18n.Tf("当前代理出口地区（%s）不支持官方登录，已中止（本地配置未改动）", "Current exit region (%s) is geo-blocked for official login; aborted (local config untouched)", pr.ExitLoc),
			Cause: i18n.Tf("检测到当前出口地区为 %s，继续登录将触发 403 unsupported_country_region_territory。", "Detected exit region %s, which triggers 403 unsupported_country_region_territory on official login.", pr.ExitLoc),
			Fix: []string{
				i18n.T("请将 VPN / 代理节点切换至 US / JP / SG 等支持地区后重试。", "Switch your VPN/proxy node to a supported region such as US, JP, or SG and try again."),
			},
		}
	}
	return nil
}

// OfficialProxySummary describes the active proxy channel in a redacted, UI-safe form.
type OfficialProxySummary struct {
	Mode    string `json:"mode"`
	Label   string `json:"label"`
	Address string `json:"address,omitempty"`
}

// OfficialScopeStatus summarizes reachability and geo status for one official auth scope.
type OfficialScopeStatus struct {
	Status        string `json:"status"`
	Reachable     bool   `json:"reachable"`
	StatusCode    int    `json:"status_code,omitempty"`
	LatencyMs     int64  `json:"latency_ms,omitempty"`
	ExitLoc       string `json:"exit_loc,omitempty"`
	GeoBlocked    bool   `json:"geo_blocked,omitempty"`
	ErrorCategory string `json:"error_category,omitempty"`
	ErrorDetail   string `json:"error_detail,omitempty"`
}

// OfficialNetworkStatus aggregates concurrent read-only official endpoint probe results.
type OfficialNetworkStatus struct {
	CheckedAt string                         `json:"checked_at"`
	Proxy     OfficialProxySummary           `json:"proxy"`
	Scopes    map[string]OfficialScopeStatus `json:"scopes"`
}

var officialNetworkScopes = []string{
	catalog.AuthScopeCodex,
	catalog.AuthScopeClaudeCLI,
	catalog.AuthScopeAntigravityCLI,
}

// CheckOfficialNetwork concurrently probes all official auth scopes in memory without
// writing local config or emitting UI log output.
func (r *Runner) CheckOfficialNetwork(ctx context.Context) OfficialNetworkStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, officialLoginProbeTimeout)
	defer cancel()

	proxyCfg := r.resolveProxy(probeCtx)
	probeFn := netutil.ProbeEndpoint
	if r.NetworkProbeFn != nil {
		probeFn = r.NetworkProbeFn
	}

	results := make([]OfficialScopeStatus, len(officialNetworkScopes))
	var wg sync.WaitGroup
	for i, scope := range officialNetworkScopes {
		wg.Add(1)
		go func(idx int, sc string) {
			defer wg.Done()
			traceURL := DefaultProbeURLs[sc]
			if traceURL == "" {
				traceURL = DefaultProbeURLs[catalog.AuthScopeCodex]
			}
			checkGeo := sc != catalog.AuthScopeAntigravityCLI
			pr := probeFn(probeCtx, traceURL, proxyCfg, checkGeo)
			results[idx] = classifyOfficialScopeStatus(pr)
		}(i, scope)
	}
	wg.Wait()

	scopes := make(map[string]OfficialScopeStatus, len(officialNetworkScopes))
	for i, scope := range officialNetworkScopes {
		scopes[scope] = results[i]
	}
	return OfficialNetworkStatus{
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
		Proxy:     summarizeOfficialProxy(proxyCfg),
		Scopes:    scopes,
	}
}

func classifyOfficialScopeStatus(pr netutil.EndpointProbeResult) OfficialScopeStatus {
	st := OfficialScopeStatus{
		Reachable:     pr.Reachable,
		StatusCode:    pr.StatusCode,
		LatencyMs:     pr.LatencyMs,
		ExitLoc:       strings.TrimSpace(pr.ExitLoc),
		GeoBlocked:    pr.GeoBlocked,
		ErrorCategory: strings.TrimSpace(pr.ErrorCategory),
		ErrorDetail:   strings.TrimSpace(redact.ScrubText(pr.ErrorDetail)),
	}
	switch {
	case pr.GeoBlocked:
		st.Status = "warn"
		st.ErrorCategory = "geo_blocked"
	case pr.Reachable:
		st.Status = "ok"
	case st.ErrorCategory == "hijacked" || st.ErrorCategory == "http_error":
		st.Status = "warn"
	default:
		st.Status = "err"
	}
	return st
}

func summarizeOfficialProxy(cfg netutil.ProxyConfig) OfficialProxySummary {
	rawAddr := cfg.HTTPSProxy
	if rawAddr == "" {
		rawAddr = cfg.HTTPProxy
	}
	if rawAddr == "" {
		rawAddr = cfg.ProbeTarget
	}
	safeAddr := redact.ScrubText(redact.StripURLCredentials(rawAddr))
	safePAC := redact.ScrubText(redact.StripURLCredentials(cfg.AutoConfigURL))
	safeProbe := redact.ScrubText(redact.StripURLCredentials(cfg.ProbeTarget))
	mode := strings.TrimSpace(string(cfg.Mode))
	if mode == "" {
		mode = string(netutil.ProxyModeDirect)
	}

	switch cfg.Mode {
	case netutil.ProxyModeEnv:
		if safeAddr != "" {
			return OfficialProxySummary{
				Mode:    mode,
				Label:   i18n.Tf("已使用环境变量代理（%s）", "Using environment proxy (%s)", safeAddr),
				Address: safeAddr,
			}
		}
		return OfficialProxySummary{
			Mode:  mode,
			Label: i18n.T("已使用环境变量代理", "Using environment proxy"),
		}
	case netutil.ProxyModeWinINET:
		if safeAddr != "" {
			return OfficialProxySummary{
				Mode:    mode,
				Label:   i18n.Tf("Windows 系统代理（%s）", "Windows system proxy (%s)", safeAddr),
				Address: safeAddr,
			}
		}
		return OfficialProxySummary{
			Mode:  mode,
			Label: i18n.T("Windows 系统代理", "Windows system proxy"),
		}
	case netutil.ProxyModeWinINETDead:
		if safeProbe != "" {
			return OfficialProxySummary{
				Mode:    mode,
				Label:   i18n.Tf("Windows 系统代理（%s）无响应，已自动回退", "Windows system proxy (%s) unreachable; fell back automatically", safeProbe),
				Address: safeProbe,
			}
		}
		return OfficialProxySummary{
			Mode:  mode,
			Label: i18n.T("Windows 系统代理无响应，已自动回退", "Windows system proxy unreachable; fell back automatically"),
		}
	default:
		if safePAC != "" {
			return OfficialProxySummary{
				Mode:    mode,
				Label:   i18n.Tf("未启用系统代理（检测到 PAC：%s；使用系统默认网络 或 TUN）", "No system proxy (PAC detected: %s; using system network or TUN)", safePAC),
				Address: safePAC,
			}
		}
		return OfficialProxySummary{
			Mode:  mode,
			Label: i18n.T("未启用系统代理（使用系统默认网络 或 TUN）", "No system proxy (using system network or TUN)"),
		}
	}
}
