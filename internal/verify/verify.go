package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	defaultProbeTimeout   = 30 * time.Second
	maxProbeResponseBytes = 1 << 20 // 1 MiB
)

// ProbeResult holds the verified model response details.
type ProbeResult struct {
	ResponseID string
	ReplyText  string
	Latency    time.Duration
}

// ProbeResponses sends a minimal live 16-token request to POST <baseURL>/responses.
func ProbeResponses(ctx context.Context, httpClient *http.Client, baseURL, apiKey, model string, proxy ...netutil.ProxyConfig) (*ProbeResult, error) {
	normalizedBase, err := provider.NormalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	spec := provider.ProtocolMeta[provider.ProtocolOpenAIResponses]
	endpoint := strings.TrimRight(normalizedBase, "/") + spec.VerifyPath
	headers := map[string]string{"Authorization": "Bearer " + apiKey}
	payload := map[string]any{
		"model":             model,
		"input":             "请只回复：你好",
		"max_output_tokens": 16,
	}
	return runVerifyProbe(ctx, httpClient, spec, endpoint, headers, payload, apiKey, model, proxy, parseResponsesReply)
}

// ProbeAnthropicMessagesWithAuth sends a minimal live 16-token request to POST <baseWithoutV1>/v1/messages
// honoring either x-api-key (official) or Authorization: Bearer (OneAPI / NewAPI relays).
func ProbeAnthropicMessagesWithAuth(
	ctx context.Context,
	httpClient *http.Client,
	baseURL, apiKey, model string,
	authMode config.AuthMode,
	proxy ...netutil.ProxyConfig,
) (*ProbeResult, error) {
	normalizedBase, err := provider.NormalizeAnthropicBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	spec := provider.ProtocolMeta[provider.ProtocolAnthropicMessages]
	endpoint := strings.TrimRight(normalizedBase, "/") + spec.VerifyPath
	headers := map[string]string{"anthropic-version": provider.AnthropicVersion}
	if authMode == config.AuthModeBearer {
		headers["Authorization"] = "Bearer " + apiKey
	} else {
		headers["x-api-key"] = apiKey
	}
	payload := map[string]any{
		"model":      model,
		"max_tokens": 16,
		"messages":   []map[string]string{{"role": "user", "content": "请只回复：你好"}},
	}
	return runVerifyProbe(ctx, httpClient, spec, endpoint, headers, payload, apiKey, model, proxy, parseAnthropicReply)
}

func runVerifyProbe(
	ctx context.Context,
	httpClient *http.Client,
	spec provider.ProtocolSpec,
	endpoint string,
	headers map[string]string,
	payload map[string]any,
	apiKey, model string,
	proxy []netutil.ProxyConfig,
	parseFn func([]byte) (id string, reply string, err error),
) (*ProbeResult, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var proxyPtr *netutil.ProxyConfig
	if len(proxy) > 0 {
		cfg := proxy[0]
		proxyPtr = &cfg
	}

	probeRes, proxyCfg, reqErr := provider.DoJSONProbe(ctx, provider.JSONProbeOptions{
		HTTPClient:   httpClient,
		ProxyConfig:  proxyPtr,
		Timeout:      defaultProbeTimeout,
		MaxBodyBytes: maxProbeResponseBytes,
		Method:       http.MethodPost,
		Endpoint:     endpoint,
		Headers:      headers,
		Body:         bodyBytes,
		Secrets:      []string{apiKey},
	})
	if reqErr != nil {
		return nil, provider.BuildNetworkUserError(
			"真实验活请求失败（网络连接异常）",
			endpoint,
			reqErr,
			proxyCfg,
			[]string{"检查本机网络是否正常，或服务商接口地址是否可达。", "如配置了代理，请确认代理未拦截该域名。"},
			apiKey,
		)
	}
	if probeRes.StatusCode < 200 || probeRes.StatusCode >= 300 {
		return nil, provider.ClassifyHTTPAPIError(probeRes.StatusCode, probeRes.ErrorMessage, probeRes.RequestID, provider.HTTPErrorOptions{
			Endpoint:      spec.VerifyPath,
			Model:         model,
			ProtocolLabel: spec.DisplayName,
			LiveProbe:     true,
		})
	}
	if probeRes.HasErrorPayload {
		suffix := provider.FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
		return nil, &provider.APIError{
			StatusCode:      probeRes.StatusCode,
			UpstreamMessage: strings.TrimSpace(probeRes.ErrorMessage),
			RequestID:       strings.TrimSpace(probeRes.RequestID),
			UserErr: &ui.UserError{
				Title: "真实验活失败：服务商在 HTTP 200 中返回了错误响应",
				Cause: fmt.Sprintf("服务商返回 HTTP %d，但响应体包含错误信息%s", probeRes.StatusCode, suffix),
				Fix: []string{
					"检查 API Key 是否有效、账户余额或额度是否充足，以及当前模型是否可用。",
					fmt.Sprintf("确认该服务商或中转网关真正支持 %s，而非将上游报错包装为 HTTP 200。", spec.DisplayName),
				},
			},
		}
	}

	rawID, rawReply, parseErr := parseFn(probeRes.Body)
	if parseErr != nil {
		return nil, parseErr
	}
	reply := redact.Redact(strings.TrimSpace(rawReply), apiKey)
	if reply == "" {
		reply = "(已收到有效响应)"
	}
	return &ProbeResult{
		ResponseID: redact.SanitizeRequestID(rawID, apiKey),
		ReplyText:  reply,
		Latency:    probeRes.Latency,
	}, nil
}

func parseResponsesReply(body []byte) (string, string, error) {
	var parsed struct {
		ID         string `json:"id"`
		OutputText string `json:"output_text"`
		Output     []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || (parsed.ID == "" && parsed.OutputText == "" && len(parsed.Output) == 0) {
		return "", "", &ui.UserError{
			Title: "服务商返回了无法识别的 Responses 响应",
			Cause: "接口返回 HTTP 200，但响应体不符合 OpenAI Responses API 格式。",
			Fix: []string{
				"确认该服务商支持 OpenAI Responses API（/v1/responses），这是 Codex 必需的协议。",
				"检查接口地址是否填写正确（如是否需要以 /v1 结尾）。",
			},
		}
	}
	reply := strings.TrimSpace(parsed.OutputText)
	if reply == "" {
		var parts []string
		for _, item := range parsed.Output {
			for _, c := range item.Content {
				if t := strings.TrimSpace(c.Text); t != "" {
					parts = append(parts, t)
				}
			}
		}
		reply = strings.Join(parts, " ")
	}
	return parsed.ID, reply, nil
}

func parseAnthropicReply(body []byte) (string, string, error) {
	var parsed struct {
		ID      string `json:"id"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	badErr := &ui.UserError{
		Title: "服务商返回了无法识别的 Anthropic Messages 响应",
		Cause: "接口返回 HTTP 200，但响应体不符合 Anthropic Messages API 格式。",
		Fix: []string{
			"确认该服务商支持 Anthropic Messages API（/v1/messages），这是 Claude Code 必需的协议。",
			"检查接口地址是否填写正确（无需末尾加 /v1）。",
		},
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", "", badErr
	}
	var parts []string
	for _, item := range parsed.Content {
		if item.Type == "" || item.Type == "text" {
			if t := strings.TrimSpace(item.Text); t != "" {
				parts = append(parts, t)
			}
		}
	}
	reply := strings.Join(parts, " ")
	if parsed.ID == "" && reply == "" {
		return "", "", badErr
	}
	return parsed.ID, reply, nil
}
