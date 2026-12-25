package netprobe

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// DirectConfigureOptions supplies explicit connection values from trusted local
// interactive surfaces (such as the loopback GUI) without CLI secret flags.
type DirectConfigureOptions struct {
	Agent             string            `json:"agent"`
	BaseURL           string            `json:"base_url"`
	APIKey            string            `json:"api_key"`
	Model             string            `json:"model"`
	OpusModel         string            `json:"opus_model,omitempty"`
	SonnetModel       string            `json:"sonnet_model,omitempty"`
	HaikuModel        string            `json:"haiku_model,omitempty"`
	AuthMode          string            `json:"auth_mode,omitempty"`
	AllowInsecureHTTP bool              `json:"allow_insecure_http,omitempty"`
	Presets           map[string]bool   `json:"presets,omitempty"`
	PresetValues      map[string]string `json:"preset_values,omitempty"`
	PresetExplicit    bool              `json:"preset_explicit,omitempty"`
}

// TestConfigResult summarizes a two-phase pure in-memory connectivity & live chat probe.
type TestConfigResult struct {
	AgentID        string   `json:"agent_id"`
	GatewayOK      bool     `json:"gateway_ok"`
	ChatOK         bool     `json:"chat_ok"`
	BaseURL        string   `json:"base_url"`
	URLCorrected   bool     `json:"url_corrected,omitempty"`
	AuthMode       string   `json:"auth_mode,omitempty"`
	Models         []string `json:"models,omitempty"`
	ModelCount     int      `json:"model_count"`
	TestedModel    string   `json:"tested_model"`
	ReplyText      string   `json:"reply_text,omitempty"`
	LatencyMs      int64    `json:"latency_ms"`
	ChatStatusCode int      `json:"chat_status_code,omitempty"`
	QuotaLikely    bool     `json:"quota_likely,omitempty"`
	ChatError      string   `json:"chat_error,omitempty"`
}

// Runner performs strictly read-only, in-memory active network probes (never writes config or state).
type Runner struct {
	UI             *ui.Printer
	Registry       *agent.Registry
	AppHome        string
	AgentHomes     map[string]string
	AgentHomeRoot  string
	TargetOS       string
	HTTPClient     *http.Client
	ProxyOverride  *netutil.ProxyConfig
	EmitProxyOnce  func(netutil.ProxyConfig)
	LookupEnvFn    func(name string) string
	ConfigWriterFn func(home string) config.Writer
	NetworkProbeFn func(ctx context.Context, targetURL string, proxyCfg netutil.ProxyConfig, checkGeo bool) netutil.EndpointProbeResult
}

const maxDiagnosticModels = 60

func (r *Runner) registry() *agent.Registry {
	if r.Registry != nil {
		return r.Registry
	}
	return agent.NewRegistry()
}

func (r *Runner) targetOS() string {
	if strings.TrimSpace(r.TargetOS) != "" {
		return strings.TrimSpace(r.TargetOS)
	}
	return runtime.GOOS
}

func (r *Runner) resolveProxy(ctx context.Context) netutil.ProxyConfig {
	return netutil.ResolveOrOverride(ctx, r.ProxyOverride)
}

func (r *Runner) probeDeps(a agent.Adapter, httpClient *http.Client, proxyCfg *netutil.ProxyConfig) agent.RuntimeDeps {
	deps := agent.RuntimeDeps{
		AppHome:     r.AppHome,
		TargetOS:    r.targetOS(),
		HTTPClient:  httpClient,
		ProxyConfig: proxyCfg,
		LookupEnv:   r.LookupEnvFn,
	}
	agent.AttachConfigOverrides(&deps, r.registry(), a, r.AgentHomes, r.AgentHomeRoot, r.ConfigWriterFn)
	return deps
}

func (r *Runner) loadReusableProfile(adapter agent.Adapter, w config.Writer) (*config.CurrentConfig, bool) {
	if live := config.ReadLiveProfile(w); live != nil {
		return live, false
	}
	if adapter != nil {
		if prof, err := profile.Load(r.AppHome, agent.AuthScope(adapter)); err == nil && prof != nil {
			return &config.CurrentConfig{
				BaseURL:  prof.BaseURL,
				APIKey:   prof.APIKey,
				Model:    prof.Model,
				AuthMode: prof.AuthMode,
			}, prof.AllowInsecureHTTP
		}
	}
	return nil, false
}

func normalizeBaseURLForProtocol(protocol provider.Protocol, raw string) (string, error) {
	switch protocol {
	case provider.ProtocolAnthropicMessages:
		return provider.NormalizeAnthropicBaseURL(raw)
	case provider.ProtocolGeminiGenerateContent:
		return provider.NormalizeGeminiBaseURL(raw)
	default:
		return provider.NormalizeBaseURL(raw)
	}
}

type resolvedDirectCreds struct {
	RawBase, NormBase, APIKey, Model, AuthMode string
	ProxyCfg                                   netutil.ProxyConfig
}

func (r *Runner) resolveDirectCreds(ctx context.Context, adapter agent.Adapter, rawBase, rawKey, requestedModel, authHint string, allowInsecure bool) (*resolvedDirectCreds, error) {
	meta := adapter.Meta()
	rawBase, rawKey = strings.TrimSpace(rawBase), strings.TrimSpace(rawKey)
	requestedModel, authHint = strings.TrimSpace(requestedModel), strings.TrimSpace(authHint)

	if rawKey == "" {
		deps := r.probeDeps(adapter, nil, nil)
		w, wErr := adapter.Config(deps)
		if wErr != nil {
			if rawBase == "" {
				return nil, wErr
			}
		} else if w != nil {
			cur, savedAllowInsecure := r.loadReusableProfile(adapter, w)
			if cur == nil {
				if rawBase == "" {
					if _, rErr := w.ReadCurrent(); rErr != nil {
						return nil, rErr
					}
				}
			} else if strings.TrimSpace(cur.APIKey) != "" {
				savedBase := strings.TrimSpace(cur.BaseURL)
				if rawBase == "" {
					rawBase, rawKey = savedBase, strings.TrimSpace(cur.APIKey)
				} else {
					curNorm, curErr := normalizeBaseURLForProtocol(meta.Protocol, savedBase)
					newNorm, newErr := normalizeBaseURLForProtocol(meta.Protocol, rawBase)
					if newErr != nil {
						return nil, newErr
					}
					if curErr != nil || curNorm == "" || !config.SameOrigin(newNorm, curNorm) {
						return nil, &ui.UserError{
							Title: i18n.T("更换接口地址时请重新输入对应的 API Key", "Re-enter API Key when changing Base URL"),
							Cause: i18n.T("出于安全保护，修改 Base URL 指向新地址时不会自动复用原有 API Key。", "For security, the saved API Key is not reused automatically when switching to a different Base URL."),
							Fix:   []string{i18n.T("请填写新接口地址对应的 API Key 后再检测。", "Enter the API Key for the new Base URL before testing.")},
						}
					}
					rawKey = strings.TrimSpace(cur.APIKey)
				}
				if requestedModel == "" && strings.TrimSpace(cur.Model) != "" {
					requestedModel = strings.TrimSpace(cur.Model)
				}
				if authHint == "" && cur.AuthMode != "" {
					authHint = string(cur.AuthMode)
				}
				if savedAllowInsecure {
					allowInsecure = true
				}
			}
		}
	}

	if rawKey != "" && r.UI != nil {
		r.UI.RegisterSecret(rawKey)
	}
	normBase, bErr := normalizeBaseURLForProtocol(meta.Protocol, rawBase)
	if bErr != nil {
		return nil, bErr
	}
	switch provider.ClassifyBaseURLTransport(normBase) {
	case provider.TransportPrivateHTTP:
		if r.UI != nil {
			r.UI.Info(i18n.Tf("[提示] 当前接口地址（%s）使用局域网/内网明文 HTTP（未加密），请确认处于可信内网环境。", "[Note] Endpoint %s uses unencrypted LAN/private HTTP; make sure you trust this network.", normBase))
		}
	case provider.TransportPublicPlaintextHTTP:
		if !allowInsecure {
			return nil, &ui.UserError{
				Code: "insecure_http_required", Title: i18n.T("安全红线：已拒绝通过公网明文 HTTP 传输 API Key", "Security Block: Refused plaintext HTTP over public network"),
				Cause: i18n.Tf("接口地址 %q 使用未加密的公网 http:// 协议，直接请求会导致 API Key 在公网明文暴露。", "Endpoint %q uses unencrypted public http://, which would expose your API Key in plaintext.", normBase),
				Fix: []string{
					i18n.T("请将接口地址改为 https:// 加密地址（推荐）。", "Switch the Base URL to https:// (recommended)."),
					i18n.T("若确需在受控测试环境检测公网明文 HTTP 接口，请在命令行运行 agent-onboard verify --allow-insecure-http。", "If plaintext HTTP is strictly required in a controlled test environment, run agent-onboard verify --allow-insecure-http from the CLI."),
				},
			}
		}
	}
	apiKey, kErr := provider.NormalizeKey(rawKey)
	if kErr != nil {
		return nil, kErr
	}
	if r.UI != nil {
		r.UI.RegisterSecret(apiKey)
	}
	proxyCfg := r.resolveProxy(ctx)
	if r.EmitProxyOnce != nil {
		r.EmitProxyOnce(proxyCfg)
	}
	return &resolvedDirectCreds{RawBase: rawBase, NormBase: normBase, APIKey: apiKey, Model: requestedModel, AuthMode: authHint, ProxyCfg: proxyCfg}, nil
}

// TestConfigDirect performs a unified two-phase pure in-memory connectivity & live chat probe
// without writing any local configuration files or backups.
func (r *Runner) TestConfigDirect(ctx context.Context, adapter agent.Adapter, req DirectConfigureOptions) (*TestConfigResult, error) {
	meta := adapter.Meta()

	if r.UI != nil {
		r.UI.Info(i18n.T("正在执行纯内存连通性检测（不修改本地配置文件）...", "Running in-memory connectivity test (no local config files modified)..."))
	}
	creds, err := r.resolveDirectCreds(ctx, adapter, req.BaseURL, req.APIKey, req.Model, req.AuthMode, req.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	rawBase, apiKey, requestedModel, authHint, proxyCfg := creds.RawBase, creds.APIKey, creds.Model, creds.AuthMode, creds.ProxyCfg
	client := r.HTTPClient
	if client == nil {
		client = netutil.NewHTTPClient(0, proxyCfg)
		defer client.CloseIdleConnections()
	}
	fallbackModel, _ := adapter.SelectModel(nil)

	stageACtx, cancelA := context.WithTimeout(ctx, 15*time.Second)
	defer cancelA()
	probeRes, pErr := provider.ProbeModelsWithOptions(stageACtx, client, provider.ProbeModelsOptions{
		Protocol: meta.Protocol, BaseURL: rawBase, APIKey: apiKey, RequestedModel: requestedModel, AuthModeHint: authHint,
		SelectModel: func(models []string) string {
			if picked, isFallback := adapter.SelectModel(models); !isFallback {
				return picked
			}
			return ""
		},
		FallbackModel: fallbackModel, ProxyConfig: &proxyCfg,
	})
	if pErr != nil {
		return nil, pErr
	}
	selectedModel := requestedModel
	if selectedModel == "" {
		selectedModel = probeRes.SelectedModel
	}
	tempCfg := &config.CurrentConfig{BaseURL: probeRes.ResolvedBaseURL, APIKey: apiKey, Model: selectedModel, AuthMode: config.AuthMode(probeRes.AuthMode)}
	urlCorrected := probeRes.URLCorrected

	rankedModels, modelCount := rankAndCapModels(adapter, probeRes.Models, maxDiagnosticModels)
	if r.UI != nil {
		if modelCount > 0 {
			r.UI.OK(i18n.Tf("网关与鉴权通过（%s），发现 %d 个可用模型", "Gateway & auth passed (%s), found %d available models", tempCfg.BaseURL, modelCount))
		} else {
			r.UI.Info(i18n.Tf("接口未开放模型列表（%s），将直接通过对话探测验证鉴权...", "Model listing unavailable (%s); verifying auth via live chat probe...", tempCfg.BaseURL))
		}
	}
	stageBCtx, cancelB := context.WithTimeout(ctx, 30*time.Second)
	defer cancelB()
	verifyDeps := r.probeDeps(adapter, client, proxyCfg.Ptr())

	if r.UI != nil {
		r.UI.Info(i18n.Tf("即将对 %s（模型：%s）发送一次极小额真实对话检测（不修改本地配置）...", "Sending a minimal live chat probe to %s (model: %s, no local config modified)...", tempCfg.BaseURL, tempCfg.Model))
	}
	stageBStart := time.Now()
	res, err := adapter.Verify(stageBCtx, verifyDeps, tempCfg)
	if err != nil && meta.Protocol == provider.ProtocolOpenAIResponses && len(rankedModels) == 0 {
		var firstAPIErr *provider.APIError
		if errors.As(err, &firstAPIErr) && firstAPIErr != nil && (firstAPIErr.StatusCode == http.StatusNotFound || firstAPIErr.StatusCode == http.StatusMethodNotAllowed) {
			tried := strings.TrimRight(tempCfg.BaseURL, "/")
			rawTrim := strings.TrimRight(strings.TrimSpace(rawBase), "/")
			for _, cand := range provider.CandidateBaseURLs(creds.NormBase) {
				candTrim := strings.TrimRight(strings.TrimSpace(cand), "/")
				if candTrim == "" || candTrim == tried {
					continue
				}
				candCfg := *tempCfg
				candCfg.BaseURL = cand
				candRes, candErr := adapter.Verify(stageBCtx, verifyDeps, &candCfg)
				if candErr == nil {
					tempCfg.BaseURL = cand
					urlCorrected = rawTrim != "" && rawTrim != candTrim
					res, err = candRes, nil
					break
				}
				var candAPIErr *provider.APIError
				if !errors.As(candErr, &candAPIErr) || candAPIErr == nil || (candAPIErr.StatusCode != http.StatusNotFound && candAPIErr.StatusCode != http.StatusMethodNotAllowed) {
					tempCfg.BaseURL = cand
					urlCorrected = rawTrim != "" && rawTrim != candTrim
					res, err = nil, candErr
					break
				}
			}
		}
	}
	if err != nil {
		latencyMs := time.Since(stageBStart).Milliseconds()
		var apiErr *provider.APIError
		if errors.As(err, &apiErr) && apiErr != nil && apiErr.AuthMode != "" {
			tempCfg.AuthMode = config.AuthMode(apiErr.AuthMode)
		}
		statusCode, chatErrMsg, quotaLikely := classifyStageBError(err, r.secretList())
		authStatusEligible := statusCode == http.StatusOK || statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity
		authFailed := statusCode == http.StatusUnauthorized ||
			(statusCode == http.StatusForbidden && !quotaLikely) ||
			(!quotaLikely && authStatusEligible && provider.IsAuthFailureMessage(strings.ToLower(chatErrMsg)))
		gatewayOK := len(probeRes.Models) > 0 || quotaLikely
		if authFailed || !gatewayOK {
			return nil, err
		}
		if r.UI != nil {
			if statusCode > 0 {
				r.UI.Warn(i18n.Tf("接口与密钥连通正常，但大模型对话返回 HTTP %d：%s", "Endpoint & API key OK, but live chat returned HTTP %d: %s", statusCode, chatErrMsg))
			} else {
				r.UI.Warn(i18n.Tf("接口与密钥连通正常，但大模型对话检测失败：%s", "Endpoint & API key OK, but live chat probe failed: %s", chatErrMsg))
			}
		}
		return &TestConfigResult{
			AgentID: meta.ID, GatewayOK: true, ChatOK: false, BaseURL: tempCfg.BaseURL,
			URLCorrected: urlCorrected, AuthMode: string(tempCfg.AuthMode),
			Models: rankedModels, ModelCount: modelCount, TestedModel: tempCfg.Model,
			LatencyMs: latencyMs, ChatStatusCode: statusCode, QuotaLikely: quotaLikely, ChatError: chatErrMsg,
		}, nil
	}
	if res != nil && res.AuthMode != "" {
		tempCfg.AuthMode = res.AuthMode
	}
	if r.UI != nil {
		r.UI.OK(i18n.Tf("纯内存连通性检测通过！（耗时 %dms）", "In-memory connectivity test passed! (%dms)", res.Latency.Milliseconds()))
		r.UI.Printf(i18n.T("  模型回复：%s\n", "  Model reply: %s\n"), res.ReplyText)
	}
	return &TestConfigResult{
		AgentID: meta.ID, GatewayOK: true, ChatOK: true, BaseURL: tempCfg.BaseURL,
		URLCorrected: urlCorrected, AuthMode: string(tempCfg.AuthMode),
		Models: rankedModels, ModelCount: modelCount, TestedModel: tempCfg.Model,
		ReplyText: res.ReplyText, LatencyMs: res.Latency.Milliseconds(),
	}, nil
}

func (r *Runner) secretList() []string {
	if r == nil || r.UI == nil {
		return nil
	}
	return r.UI.Secrets()
}

func rankAndCapModels(adapter agent.Adapter, raw []string, limit int) ([]string, int) {
	if len(raw) == 0 {
		return nil, 0
	}
	dedup, seen := make([]string, 0, len(raw)), make(map[string]struct{}, len(raw))
	for _, m := range raw {
		id := strings.TrimSpace(m)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if agent.IsNonCodingModel(strings.ToLower(id)) {
			continue
		}
		dedup = append(dedup, id)
	}
	if len(dedup) == 0 {
		return nil, 0
	}
	ordered := dedup
	if ranker, ok := adapter.(agent.ModelRanker); ok && ranker != nil {
		if r := ranker.RankModels(dedup); len(r) > 0 {
			ordered = r
		}
	}
	total := len(ordered)
	if limit > 0 && len(ordered) > limit {
		ordered = ordered[:limit]
	}
	return ordered, total
}

func classifyStageBError(err error, secrets []string) (statusCode int, summary string, quotaLikely bool) {
	var apiErr *provider.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		statusCode = apiErr.StatusCode
		upstream := strings.TrimSpace(apiErr.UpstreamMessage)
		quotaLikely = provider.IsQuotaLikelyError(statusCode, upstream)
		switch {
		case upstream != "":
			summary = upstream
		case apiErr.UserErr != nil && strings.TrimSpace(apiErr.UserErr.Cause) != "":
			summary = strings.TrimSpace(apiErr.UserErr.Cause)
		case apiErr.UserErr != nil && strings.TrimSpace(apiErr.UserErr.Title) != "":
			summary = strings.TrimSpace(apiErr.UserErr.Title)
		default:
			summary = err.Error()
		}
		return statusCode, redact.ScrubLogText(summary, secrets...), quotaLikely
	}
	var ue *ui.UserError
	if errors.As(err, &ue) && ue != nil {
		msg := strings.TrimSpace(ue.Cause)
		if msg == "" {
			msg = strings.TrimSpace(ue.Title)
		}
		scrubbed := redact.ScrubLogText(msg, secrets...)
		return 0, scrubbed, provider.IsQuotaLikelyError(0, scrubbed)
	}
	scrubbed := redact.ScrubLogText(strings.TrimSpace(err.Error()), secrets...)
	return 0, scrubbed, provider.IsQuotaLikelyError(0, scrubbed)
}
