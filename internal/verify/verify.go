package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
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
	AuthMode   config.AuthMode
}

// ProbeResponses sends a minimal live request to POST <baseURL>/responses.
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
		"input":             i18n.T("请只回复：你好", "Please reply only: Hello"),
		"max_output_tokens": 256,
	}
	return runVerifyProbe(ctx, httpClient, spec, endpoint, headers, payload, apiKey, model, proxy, parseResponsesReply)
}

func isAuthRetryableError(probeErr error) bool {
	var apiErr *provider.APIError
	if !errors.As(probeErr, &apiErr) || apiErr == nil {
		return false
	}
	if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden {
		return true
	}
	if apiErr.StatusCode == http.StatusOK || apiErr.StatusCode == http.StatusBadRequest || apiErr.StatusCode == http.StatusUnprocessableEntity {
		return provider.IsAuthFailureMessage(strings.ToLower(apiErr.UpstreamMessage))
	}
	return false
}

func runDualAuthVerifyProbe(
	ctx context.Context,
	httpClient *http.Client,
	spec provider.ProtocolSpec,
	endpoint string,
	authMode config.AuthMode,
	makeHeaders func(config.AuthMode) map[string]string,
	payload map[string]any,
	apiKey, model string,
	proxy []netutil.ProxyConfig,
	parseFn func([]byte) (id string, reply string, err error),
) (*ProbeResult, error) {
	effectiveMode := authMode
	if effectiveMode != config.AuthModeBearer {
		effectiveMode = config.AuthModeXAPIKey
	}
	res, err := runVerifyProbe(ctx, httpClient, spec, endpoint, makeHeaders(effectiveMode), payload, apiKey, model, proxy, parseFn)
	if err == nil {
		res.AuthMode = effectiveMode
		return res, nil
	}
	if isAuthRetryableError(err) {
		altMode := config.AuthModeBearer
		if effectiveMode == config.AuthModeBearer {
			altMode = config.AuthModeXAPIKey
		}
		retryRes, retryErr := runVerifyProbe(ctx, httpClient, spec, endpoint, makeHeaders(altMode), payload, apiKey, model, proxy, parseFn)
		if retryErr == nil {
			retryRes.AuthMode = altMode
			return retryRes, nil
		}
		var retryAPIErr *provider.APIError
		if errors.As(retryErr, &retryAPIErr) && (retryAPIErr.StatusCode == http.StatusPaymentRequired || retryAPIErr.StatusCode == http.StatusTooManyRequests || provider.IsQuotaLikelyError(retryAPIErr.StatusCode, retryErr.Error())) {
			retryAPIErr.AuthMode = string(altMode)
			return nil, retryErr
		}
		if provider.IsQuotaLikelyError(0, retryErr.Error()) {
			return nil, retryErr
		}
	}
	return nil, err
}

// ProbeAnthropicMessagesWithAuth sends a minimal live request to POST <baseWithoutV1>/v1/messages
// honoring either x-api-key (official) or Authorization: Bearer (OneAPI / NewAPI relays).
// When authMode fails with HTTP 401/403, it retries once with the alternate auth header
// and records the winning AuthMode on ProbeResult.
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
	payload := map[string]any{
		"model":      model,
		"max_tokens": 256,
		"messages":   []map[string]string{{"role": "user", "content": i18n.T("请只回复：你好", "Please reply only: Hello")}},
	}
	makeHeaders := func(mode config.AuthMode) map[string]string {
		headers := map[string]string{"anthropic-version": provider.AnthropicVersion}
		if mode == config.AuthModeBearer {
			headers["Authorization"] = "Bearer " + apiKey
		} else {
			headers["x-api-key"] = apiKey
		}
		return headers
	}
	return runDualAuthVerifyProbe(ctx, httpClient, spec, endpoint, authMode, makeHeaders, payload, apiKey, model, proxy, parseAnthropicReply)
}

// ProbeGeminiGenerateContent sends a minimal live request to POST <base>/v1beta/models/<model>:generateContent.
func ProbeGeminiGenerateContent(ctx context.Context, httpClient *http.Client, baseURL, apiKey, model string, proxy ...netutil.ProxyConfig) (*ProbeResult, error) {
	return ProbeGeminiGenerateContentWithAuth(ctx, httpClient, baseURL, apiKey, model, config.AuthModeXAPIKey, proxy...)
}

// ProbeGeminiGenerateContentWithAuth sends a minimal live Gemini generateContent request
// honoring either x-goog-api-key (official/native default) or Authorization: Bearer (third-party relays),
// retrying once with the alternate header on 401/403 and recording the winning AuthMode.
func ProbeGeminiGenerateContentWithAuth(
	ctx context.Context,
	httpClient *http.Client,
	baseURL, apiKey, model string,
	authMode config.AuthMode,
	proxy ...netutil.ProxyConfig,
) (*ProbeResult, error) {
	normalizedBase, err := provider.NormalizeGeminiBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	spec := provider.ProtocolMeta[provider.ProtocolGeminiGenerateContent]
	endpoint := strings.TrimRight(normalizedBase, "/") + "/v1beta/models/" + url.PathEscape(strings.TrimSpace(model)) + ":generateContent"
	payload := map[string]any{
		"contents": []map[string]any{
			{"role": "user", "parts": []map[string]any{{"text": "Reply with OK"}}},
		},
		"generationConfig": map[string]any{
			"maxOutputTokens": 256,
		},
	}
	makeHeaders := func(mode config.AuthMode) map[string]string {
		if mode == config.AuthModeBearer {
			return map[string]string{"Authorization": "Bearer " + apiKey}
		}
		return map[string]string{"x-goog-api-key": apiKey}
	}
	return runDualAuthVerifyProbe(ctx, httpClient, spec, endpoint, authMode, makeHeaders, payload, apiKey, model, proxy, parseGeminiReply)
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
			i18n.T("真实验活请求失败（网络连接异常）", "Live verification request failed (network error)"),
			endpoint,
			reqErr,
			proxyCfg,
			[]string{
				i18n.T("检查本机网络是否正常，或服务商接口地址是否可达。", "Check your network connection and verify the provider endpoint is reachable."),
				i18n.T("如配置了代理，请确认代理未拦截该域名。", "If a proxy is configured, ensure it is not blocking this domain."),
			},
			apiKey,
		)
	}
	if probeRes.StatusCode == http.StatusBadRequest {
		lowerErr := strings.ToLower(probeRes.ErrorMessage)
		if _, alreadyStream := payload["stream"]; !alreadyStream && (strings.Contains(lowerErr, "stream must be true") || strings.Contains(lowerErr, "stream is required") || strings.Contains(lowerErr, "only stream")) {
			streamPayload := make(map[string]any, len(payload)+1)
			for k, v := range payload {
				streamPayload[k] = v
			}
			streamPayload["stream"] = true
			return runVerifyProbe(ctx, httpClient, spec, endpoint, headers, streamPayload, apiKey, model, proxy, parseFn)
		}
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
				Title: i18n.T("真实验活失败：服务商在 HTTP 200 中返回了错误响应", "Live verification failed: provider returned an error payload with HTTP 200"),
				Cause: i18n.Tf("服务商返回 HTTP %d，但响应体包含错误信息%s", "Provider returned HTTP %d, but the response body contains an error%s", probeRes.StatusCode, suffix),
				Fix: []string{
					i18n.T("检查 API Key 是否有效、账户余额或额度是否充足，以及当前模型是否可用。", "Check that your API key is valid, your account has sufficient balance/quota, and the selected model is available."),
					i18n.Tf("确认该服务商或中转网关真正支持 %s，而非将上游报错包装为 HTTP 200。", "Confirm this provider or relay genuinely supports %s rather than wrapping upstream errors in HTTP 200.", spec.DisplayName),
				},
			},
		}
	}

	rawID, rawReply, parseErr := parseFn(probeRes.Body)
	if parseErr != nil && isSSEResponse(probeRes.ContentType, probeRes.Body) {
		sseID, sseReply, sseErr, truncReason, ok := parseSSEReply(probeRes.Body, apiKey)
		if sseErr != "" {
			suffix := provider.FormatAPIErrorSuffix(sseErr, probeRes.RequestID)
			return nil, &provider.APIError{
				StatusCode:      probeRes.StatusCode,
				UpstreamMessage: strings.TrimSpace(sseErr),
				RequestID:       strings.TrimSpace(probeRes.RequestID),
				UserErr: &ui.UserError{
					Title: i18n.T("真实验活失败：服务商在 HTTP 200 中返回了错误响应", "Live verification failed: provider returned an error payload with HTTP 200"),
					Cause: i18n.Tf("服务商返回 HTTP %d，但流式事件包含错误信息%s", "Provider returned HTTP %d, but the stream event contains an error%s", probeRes.StatusCode, suffix),
					Fix: []string{
						i18n.T("检查 API Key 是否有效、账户余额或额度是否充足，以及当前模型是否可用。", "Check that your API key is valid, your account has sufficient balance/quota, and the selected model is available."),
						i18n.Tf("确认该服务商或中转网关真正支持 %s，而非将上游报错包装为 HTTP 200。", "Confirm this provider or relay genuinely supports %s rather than wrapping upstream errors in HTTP 200.", spec.DisplayName),
					},
				},
			}
		}
		if ok {
			if strings.TrimSpace(sseReply) == "" && truncReason != "" {
				return nil, truncatedEmptyReplyError(spec.DisplayName, truncReason)
			}
			rawID, rawReply, parseErr = sseID, sseReply, nil
		}
	}
	if parseErr != nil {
		return nil, parseErr
	}
	reply := strings.TrimSpace(strings.ReplaceAll(redact.ScrubLogText(redact.StripANSI(rawReply), apiKey), "\r", ""))
	if reply == "" {
		reply = i18n.T("(已收到有效响应)", "(valid response received)")
	}
	return &ProbeResult{
		ResponseID: redact.SanitizeRequestID(rawID, apiKey),
		ReplyText:  reply,
		Latency:    probeRes.Latency,
	}, nil
}

func truncatedEmptyReplyError(protocolLabel, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "max_tokens"
	}
	return &ui.UserError{
		Title: i18n.T("真实验活失败：模型思考/输出预算耗尽且未返回正文", "Live verification failed: model exhausted output budget without returning reply text"),
		Cause: i18n.Tf("%s 返回 HTTP 200，但模型在输出正文前因 %s 被截断（常见于推理/思考模型消耗完所有输出 token）。", "%s returned HTTP 200, but generation was truncated (%s) before producing reply text (common when reasoning/thinking tokens exhaust the output budget).", protocolLabel, reason),
		Fix: []string{
			i18n.T("确认该模型或中转网关未将输出/思考预算限制过低，或切换非强制深度思考模型后重试。", "Ensure the model or relay does not cap output/thinking tokens too aggressively, or retry with a standard model."),
		},
	}
}

func parseResponsesReply(body []byte) (string, string, error) {
	var parsed struct {
		ID                string `json:"id"`
		Object            string `json:"object"`
		Status            string `json:"status"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		OutputText string          `json:"output_text"`
		Choices    json.RawMessage `json:"choices"`
		Output     []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	badErr := &ui.UserError{
		Title: i18n.T("服务商返回了无法识别的 Responses 响应", "Provider returned an unrecognized Responses API payload"),
		Cause: i18n.T("接口返回 HTTP 200，但响应体不符合 OpenAI Responses API 格式。", "The endpoint returned HTTP 200, but the response body does not match the OpenAI Responses API schema."),
		Fix: []string{
			i18n.T("确认该服务商支持 OpenAI Responses API（/v1/responses），这是 Codex 必需的协议。", "Confirm this provider supports the OpenAI Responses API (/v1/responses), which is required by Codex."),
			i18n.T("检查接口地址是否填写正确（如是否需要以 /v1 结尾）。", "Check that the base URL is correct (e.g. whether it should end with /v1)."),
		},
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", "", badErr
	}
	if trimmedChoices := bytes.TrimSpace(parsed.Choices); len(trimmedChoices) > 0 && !bytes.Equal(trimmedChoices, []byte("null")) {
		return "", "", &ui.UserError{
			Title: i18n.T("服务商协议不兼容：返回了旧版 Chat Completions 格式", "Incompatible provider protocol: returned legacy Chat Completions format"),
			Cause: i18n.T("请求 /v1/responses 返回了含 choices 字段的旧版 Chat Completions 响应，而非 OpenAI Responses API 格式。", "Request to /v1/responses returned a legacy Chat Completions payload with a choices field instead of the OpenAI Responses API format."),
			Fix: []string{
				i18n.T("确认该服务商或中转网关真正支持 OpenAI Responses API（/v1/responses），而非将路径转发到了 /v1/chat/completions。", "Confirm this provider or relay genuinely supports the OpenAI Responses API (/v1/responses) rather than forwarding to /v1/chat/completions."),
				i18n.T("请联系服务商升级中转网关，或更换支持 Responses 协议的服务商。", "Ask your provider to upgrade their gateway, or switch to a provider that supports the Responses API."),
			},
		}
	}
	hasValidShape := parsed.Object == "response" || strings.TrimSpace(parsed.OutputText) != "" || len(parsed.Output) > 0
	if !hasValidShape {
		return "", "", badErr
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
	if reply == "" && strings.EqualFold(strings.TrimSpace(parsed.Status), "incomplete") {
		reason := "incomplete"
		if parsed.IncompleteDetails != nil && strings.TrimSpace(parsed.IncompleteDetails.Reason) != "" {
			reason = parsed.IncompleteDetails.Reason
		}
		return "", "", truncatedEmptyReplyError(provider.ProtocolMeta[provider.ProtocolOpenAIResponses].DisplayName, reason)
	}
	return parsed.ID, reply, nil
}

func parseAnthropicReply(body []byte) (string, string, error) {
	var parsed struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	badErr := &ui.UserError{
		Title: i18n.T("服务商返回了无法识别的 Anthropic Messages 响应", "Provider returned an unrecognized Anthropic Messages API payload"),
		Cause: i18n.T("接口返回 HTTP 200，但响应体不符合 Anthropic Messages API 格式。", "The endpoint returned HTTP 200, but the response body does not match the Anthropic Messages API schema."),
		Fix: []string{
			i18n.T("确认该服务商支持 Anthropic Messages API（/v1/messages），这是 Claude Code 必需的协议。", "Confirm this provider supports the Anthropic Messages API (/v1/messages), which is required by Claude Code."),
			i18n.T("检查接口地址是否填写正确（无需末尾加 /v1）。", "Check that the base URL is correct (do not append /v1)."),
		},
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", "", badErr
	}
	if len(parsed.Content) == 0 && parsed.Type != "message" {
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
	if reply == "" && strings.EqualFold(strings.TrimSpace(parsed.StopReason), "max_tokens") {
		return "", "", truncatedEmptyReplyError(provider.ProtocolMeta[provider.ProtocolAnthropicMessages].DisplayName, parsed.StopReason)
	}
	return parsed.ID, reply, nil
}

func parseGeminiReply(body []byte) (string, string, error) {
	badErr := &ui.UserError{
		Title: i18n.T("服务商返回了无法识别的 Gemini 响应", "Provider returned an unrecognized Gemini API payload"),
		Cause: i18n.T("响应体不是有效的 generateContent JSON 结构。", "Response body is not a valid generateContent JSON payload."),
		Fix:   []string{i18n.T("确认该服务商支持 Google Gemini 原生接口（/v1beta/models/{model}:generateContent）。", "Confirm this provider supports the native Google Gemini API (/v1beta/models/{model}:generateContent).")},
	}
	var parsed struct {
		ResponseID string `json:"responseId"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Candidates) == 0 {
		return "", "", badErr
	}
	cand := parsed.Candidates[0]
	var parts []string
	for _, p := range cand.Content.Parts {
		if p.Thought {
			continue
		}
		if t := strings.TrimSpace(p.Text); t != "" {
			parts = append(parts, t)
		}
	}
	reply := strings.Join(parts, " ")
	if reply == "" && strings.EqualFold(strings.TrimSpace(cand.FinishReason), "MAX_TOKENS") {
		return "", "", truncatedEmptyReplyError(provider.ProtocolMeta[provider.ProtocolGeminiGenerateContent].DisplayName, cand.FinishReason)
	}
	return parsed.ResponseID, reply, nil
}

func isSSEResponse(contentType string, body []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		return true
	}
	trimmed := bytes.TrimSpace(body)
	return bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:"))
}

func parseSSEReply(body []byte, secrets ...string) (string, string, string, string, bool) {
	var (
		id          string
		parts       []string
		doneText    string
		truncReason string
		matched     bool
		blockTypes  = map[int]string{}
	)
	for _, rawLine := range strings.Split(string(body), "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		if hasErr, msg := provider.InspectJSONErrorPayload([]byte(payload), secrets...); hasErr {
			if msg == "" {
				var evt struct {
					Type string `json:"type"`
				}
				if json.Unmarshal([]byte(payload), &evt) == nil && evt.Type != "" {
					msg = i18n.Tf("上游 SSE 返回错误事件（%s）", "Upstream SSE returned an error event (%s)", evt.Type)
				}
			}
			return "", "", msg, "", false
		}
		var evt struct {
			ID         string          `json:"id"`
			ResponseID string          `json:"responseId"`
			Type       string          `json:"type"`
			Index      int             `json:"index"`
			Text       string          `json:"text"`
			OutputText string          `json:"output_text"`
			Delta      json.RawMessage `json:"delta"`
			Response   *struct {
				ID                string `json:"id"`
				Status            string `json:"status"`
				IncompleteDetails *struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
			} `json:"response"`
			Message *struct {
				ID string `json:"id"`
			} `json:"message"`
			ContentBlock *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content_block"`
			Candidates []struct {
				FinishReason string `json:"finishReason"`
				Content      struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal([]byte(payload), &evt) != nil {
			continue
		}
		if evt.Type == "error" || evt.Type == "response.failed" {
			return "", "", i18n.Tf("上游 SSE 返回错误事件（%s）", "Upstream SSE returned an error event (%s)", evt.Type), "", false
		}
		if id == "" {
			switch {
			case evt.ID != "":
				id = evt.ID
			case evt.ResponseID != "":
				id = evt.ResponseID
			case evt.Response != nil && evt.Response.ID != "":
				id = evt.Response.ID
			case evt.Message != nil && evt.Message.ID != "":
				id = evt.Message.ID
			}
		}
		if len(evt.Candidates) > 0 {
			matched = true
			for _, cand := range evt.Candidates {
				if strings.EqualFold(strings.TrimSpace(cand.FinishReason), "MAX_TOKENS") {
					truncReason = strings.TrimSpace(cand.FinishReason)
				}
				for _, p := range cand.Content.Parts {
					if p.Thought {
						continue
					}
					if p.Text != "" {
						parts = append(parts, p.Text)
					}
				}
			}
		}
		switch evt.Type {
		case "response.created", "response.in_progress", "response.completed", "response.incomplete",
			"response.output_text.delta", "response.output_text.done",
			"message_start", "content_block_start", "content_block_delta",
			"message_delta", "message_stop":
			matched = true
		}
		if evt.Type == "response.incomplete" || (evt.Response != nil && strings.EqualFold(strings.TrimSpace(evt.Response.Status), "incomplete")) {
			matched = true
			if evt.Response != nil && evt.Response.IncompleteDetails != nil && strings.TrimSpace(evt.Response.IncompleteDetails.Reason) != "" {
				truncReason = strings.TrimSpace(evt.Response.IncompleteDetails.Reason)
			} else if truncReason == "" {
				truncReason = "incomplete"
			}
		}
		if evt.Type == "response.output_text.done" {
			if t := strings.TrimSpace(evt.Text); t != "" {
				doneText = t
			}
		}
		if t := strings.TrimSpace(evt.OutputText); t != "" {
			parts = append(parts, t)
			matched = true
		}
		if evt.ContentBlock != nil {
			cbType := strings.TrimSpace(evt.ContentBlock.Type)
			if evt.Type == "content_block_start" && cbType != "" {
				blockTypes[evt.Index] = cbType
			}
			if cbType == "" || cbType == "text" {
				if t := strings.TrimSpace(evt.ContentBlock.Text); t != "" {
					parts = append(parts, t)
					matched = true
				}
			}
		}
		if len(evt.Delta) > 0 {
			var s string
			if json.Unmarshal(evt.Delta, &s) == nil {
				if s != "" && (evt.Type == "" || evt.Type == "response.output_text.delta") {
					parts = append(parts, s)
					matched = true
				}
			} else {
				var d struct {
					Type       string `json:"type"`
					Text       string `json:"text"`
					StopReason string `json:"stop_reason"`
				}
				if json.Unmarshal(evt.Delta, &d) == nil {
					if evt.Type == "message_delta" && strings.EqualFold(strings.TrimSpace(d.StopReason), "max_tokens") {
						truncReason = strings.TrimSpace(d.StopReason)
					}
					dType := strings.TrimSpace(d.Type)
					blockType := blockTypes[evt.Index]
					isTextDelta := dType == "text_delta" || (dType == "" && (blockType == "" || blockType == "text"))
					if d.Text != "" && (evt.Type == "" || evt.Type == "content_block_delta") && isTextDelta {
						parts = append(parts, d.Text)
						matched = true
					}
				}
			}
		}
	}
	if !matched {
		return "", "", "", "", false
	}
	reply := strings.TrimSpace(strings.Join(parts, ""))
	if reply == "" {
		reply = doneText
	}
	return id, reply, "", truncReason, true
}
