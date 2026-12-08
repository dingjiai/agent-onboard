package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const defaultProbeTimeout = 30 * time.Second

// ProbeResult holds the verified model response details.
type ProbeResult struct {
	ResponseID string
	ReplyText  string
	Latency    time.Duration
}

// ProbeResponses sends a minimal live request to POST <baseURL>/responses.
// This is only triggered when the user explicitly runs `agent-onboard verify`.
func ProbeResponses(ctx context.Context, httpClient *http.Client, baseURL, apiKey, model string) (*ProbeResult, error) {
	var proxyCfg netutil.ProxyConfig
	if httpClient == nil {
		proxyCfg = netutil.ResolveProxy(ctx)
		httpClient = netutil.NewHTTPClient(defaultProbeTimeout, proxyCfg)
	}
	reqCtx, cancel := context.WithTimeout(ctx, defaultProbeTimeout)
	defer cancel()

	payload := map[string]any{
		"model":             model,
		"input":             "请只回复：你好",
		"max_output_tokens": 16,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	endpoint := strings.TrimRight(baseURL, "/") + "/responses"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")

	start := time.Now()
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, buildProbeNetworkError(endpoint, err, apiKey, proxyCfg)
	}
	defer resp.Body.Close()

	data, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, classifyProbeHTTPError(resp.StatusCode, data, resp.Header.Get("X-Request-Id"), apiKey, model, "/responses", "OpenAI Responses API（/v1/responses）")
	}

	var parsed struct {
		ID         string `json:"id"`
		Object     string `json:"object"`
		OutputText string `json:"output_text"`
		Output     []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || (parsed.ID == "" && parsed.OutputText == "" && len(parsed.Output) == 0) {
		return nil, &ui.UserError{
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
	if reply == "" {
		reply = "(已收到有效响应)"
	}

	return &ProbeResult{
		ResponseID: parsed.ID,
		ReplyText:  reply,
		Latency:    time.Since(start),
	}, nil
}

// ProbeAnthropicMessages sends a minimal live request to POST <baseWithoutV1>/v1/messages
// with max_tokens=16 and "anthropic-version: 2023-06-01".
// When authScheme is explicitly "bearer" or "x-api-key" (as read from settings.json),
// ONLY that configured auth header is tested with no silent fallback so configuration
// mismatches are surfaced honestly. When authScheme is "", x-api-key is probed first
// with a fallback to bearer on 401/403.
func ProbeAnthropicMessages(ctx context.Context, httpClient *http.Client, baseURL, apiKey, model, authScheme string) (*ProbeResult, error) {
	var proxyCfg netutil.ProxyConfig
	if httpClient == nil {
		proxyCfg = netutil.ResolveProxy(ctx)
		httpClient = netutil.NewHTTPClient(defaultProbeTimeout, proxyCfg)
	}

	normalizedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if b, err := provider.NormalizeAnthropicBaseURL(normalizedBase); err == nil {
		normalizedBase = b
	}
	endpoint := strings.TrimRight(normalizedBase, "/") + "/v1/messages"

	payload := map[string]any{
		"model":      model,
		"max_tokens": 16,
		"messages": []map[string]string{
			{"role": "user", "content": "请只回复：你好"},
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	scheme := strings.ToLower(strings.TrimSpace(authScheme))
	var attempts []string
	explicitScheme := ""
	switch scheme {
	case provider.AuthSchemeXAPIKey:
		attempts = []string{provider.AuthSchemeXAPIKey}
		explicitScheme = provider.AuthSchemeXAPIKey
	case provider.AuthSchemeBearer:
		attempts = []string{provider.AuthSchemeBearer}
		explicitScheme = provider.AuthSchemeBearer
	default:
		attempts = []string{provider.AuthSchemeXAPIKey, provider.AuthSchemeBearer}
	}

	for i, curScheme := range attempts {
		reqCtx, cancel := context.WithTimeout(ctx, defaultProbeTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			cancel()
			return nil, err
		}
		if curScheme == provider.AuthSchemeXAPIKey {
			req.Header.Set("x-api-key", apiKey)
		} else {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		req.Header.Set("anthropic-version", provider.AnthropicVersion)
		req.Header.Set("Content-Type", "application/json")

		start := time.Now()
		resp, err := httpClient.Do(req)
		if err != nil {
			cancel()
			return nil, buildProbeNetworkError(endpoint, err, apiKey, proxyCfg)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
		status := resp.StatusCode
		reqID := resp.Header.Get("Request-Id")
		if reqID == "" {
			reqID = resp.Header.Get("X-Request-Id")
		}
		_ = resp.Body.Close()
		cancel()

		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			if i+1 < len(attempts) {
				continue
			}
			return nil, classifyAnthropicAuthError(status, data, reqID, apiKey, explicitScheme)
		}
		if status < 200 || status >= 300 {
			return nil, classifyProbeHTTPError(status, data, reqID, apiKey, model, "/v1/messages", "Anthropic Messages API（/v1/messages）")
		}

		var parsed struct {
			ID      string `json:"id"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			return nil, invalidAnthropicResponseError()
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
			return nil, invalidAnthropicResponseError()
		}
		if reply == "" {
			reply = "(已收到有效响应)"
		}
		return &ProbeResult{
			ResponseID: parsed.ID,
			ReplyText:  reply,
			Latency:    time.Since(start),
		}, nil
	}

	return nil, invalidAnthropicResponseError()
}

func invalidAnthropicResponseError() error {
	return &ui.UserError{
		Title: "服务商返回了无法识别的 Anthropic Messages 响应",
		Cause: "接口返回 HTTP 200，但响应体不符合 Anthropic Messages API 格式。",
		Fix: []string{
			"确认该服务商支持 Anthropic Messages API（/v1/messages），这是 Claude Code 必需的协议。",
			"检查接口地址是否填写正确（无需末尾加 /v1）。",
		},
	}
}

func buildProbeNetworkError(endpoint string, err error, apiKey string, proxyCfg netutil.ProxyConfig) error {
	fix := []string{
		"检查本机网络是否正常，或服务商接口地址是否可达。",
		"如配置了代理，请确认代理未拦截该域名。",
	}
	if _, hint := netutil.ClassifyNetworkError(err, proxyCfg); hint != "" {
		fix = append([]string{hint}, fix...)
	}
	return &ui.UserError{
		Title: "真实验活请求失败（网络连接异常）",
		Cause: ui.Redact(fmt.Sprintf("请求 %s 失败：%v", endpoint, err), apiKey),
		Fix:   fix,
		Err:   err,
	}
}

func formatProbeErrorSuffix(body []byte, reqID, apiKey string) string {
	var apiErr struct {
		Error struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &apiErr)
	msg := ui.Redact(strings.TrimSpace(apiErr.Error.Message), apiKey)
	suffix := ""
	if msg != "" {
		suffix = "：" + msg
	}
	if reqID != "" {
		suffix += fmt.Sprintf("（Request-ID: %s）", reqID)
	}
	return suffix
}

func classifyAnthropicAuthError(status int, body []byte, reqID, apiKey, explicitScheme string) error {
	suffix := formatProbeErrorSuffix(body, reqID, apiKey)
	if explicitScheme != "" {
		headerLabel := "x-api-key（ANTHROPIC_API_KEY）"
		if explicitScheme == provider.AuthSchemeBearer {
			headerLabel = "Authorization: Bearer（ANTHROPIC_AUTH_TOKEN）"
		}
		return &ui.UserError{
			Title: "真实验活失败：API Key 无效、无权限或鉴权方式不匹配",
			Cause: fmt.Sprintf("已按当前配置使用 %s 鉴权头请求 /v1/messages，但服务商返回 HTTP %d%s", headerLabel, status, suffix),
			Fix: []string{
				"请重新运行 agent-onboard configure --agent claude，自动重新识别服务商鉴权头并核对 API Key。",
				"确认该 Key 未过期、未禁用，且有权调用当前模型。",
			},
		}
	}
	return &ui.UserError{
		Title: "真实验活失败：API Key 无效或无权限",
		Cause: fmt.Sprintf("服务商返回 HTTP %d%s", status, suffix),
		Fix: []string{
			"运行 agent-onboard configure --agent claude 重新核对并填写 API Key。",
			"确认该 Key 有权调用当前模型。",
		},
	}
}

func classifyProbeHTTPError(status int, body []byte, reqID, apiKey, model, endpointLabel, protocolLabel string) error {
	suffix := formatProbeErrorSuffix(body, reqID, apiKey)

	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &ui.UserError{
			Title: "真实验活失败：API Key 无效或无权限",
			Cause: fmt.Sprintf("服务商返回 HTTP %d%s", status, suffix),
			Fix: []string{
				"运行 agent-onboard configure 重新核对并填写 API Key。",
				"确认该 Key 有权调用当前模型。",
			},
		}
	case http.StatusPaymentRequired, http.StatusTooManyRequests:
		return &ui.UserError{
			Title: "真实验活失败：账户余额不足或触发限流",
			Cause: fmt.Sprintf("服务商返回 HTTP %d%s", status, suffix),
			Fix: []string{
				"请登录服务商后台检查账户余额或额度是否充足。",
				"如为频率限制，请稍等几秒后重新运行 agent-onboard verify。",
			},
		}
	case http.StatusNotFound:
		return &ui.UserError{
			Title: fmt.Sprintf("真实验活失败：模型或 %s 接口不可用", endpointLabel),
			Cause: fmt.Sprintf("服务商返回 HTTP 404（当前模型：%s）%s", model, suffix),
			Fix: []string{
				fmt.Sprintf("确认该服务商支持所需的 %s。", protocolLabel),
				"可使用 agent-onboard configure --model <模型名> 切换其他可用模型。",
			},
		}
	default:
		return &ui.UserError{
			Title: fmt.Sprintf("真实验活失败（HTTP %d）", status),
			Cause: fmt.Sprintf("上游服务返回异常状态%s", suffix),
			Fix: []string{
				"稍后重新运行 agent-onboard verify，或联系你的 API 服务商确认接口状态。",
			},
		}
	}
}
