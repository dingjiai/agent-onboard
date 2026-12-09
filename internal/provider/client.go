package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// Protocol identifies the upstream API protocol family used by an AI coding agent.
type Protocol string

const (
	ProtocolOpenAIResponses   Protocol = "openai_responses"
	ProtocolAnthropicMessages Protocol = "anthropic_messages"
)

// BaseURLTransport classifies the transport security posture of a BaseURL.
type BaseURLTransport string

const (
	TransportHTTPS               BaseURLTransport = "https"
	TransportLoopbackHTTP        BaseURLTransport = "loopback_http"
	TransportPrivateHTTP         BaseURLTransport = "private_http"
	TransportPublicPlaintextHTTP BaseURLTransport = "public_plaintext_http"

	AnthropicVersion   = "2023-06-01"
	defaultHTTPTimeout = 15 * time.Second
)

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// ProbeModelsOptions configures protocol-aware free API validation probing.
type ProbeModelsOptions struct {
	Protocol       Protocol
	BaseURL        string
	APIKey         string
	RequestedModel string
	SelectModel    func(models []string) string
	FallbackModel  string
	ProxyConfig    *netutil.ProxyConfig
}

// ModelsResult captures the result of validating an API key via a zero-billing probe.
type ModelsResult struct {
	ResolvedBaseURL         string
	Models                  []string
	SelectedModel           string
	ModelsEndpointAvailable bool
}

// NormalizeKey trims whitespace and verifies the key is structurally safe.
func NormalizeKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", &ui.UserError{
			Title: "API Key 不能为空",
			Cause: "未输入有效的 API Key。",
			Fix:   []string{"请复制你的完整 API Key 后重新粘贴。"},
		}
	}
	if len(key) < 8 {
		return "", &ui.UserError{
			Title: "API Key 长度异常",
			Cause: "输入的 API Key 过短（少于 8 位），可能未复制完整。",
			Fix:   []string{"请回到服务商后台重新复制完整的 API Key。"},
		}
	}
	for _, r := range key {
		if unicode.IsControl(r) || r == '"' || unicode.IsSpace(r) {
			return "", &ui.UserError{
				Title: "API Key 包含非法字符",
				Cause: "API Key 中包含空格、换行、控制字符或双引号。",
				Fix:   []string{"请确认只粘贴了 Key 本身，不要带入引号或多余文字。"},
			}
		}
	}
	return key, nil
}

// NormalizeBaseURL trims spaces and trailing slashes, rejects embedded userinfo
// credentials, canonicalizes trailing "/V1" -> "/v1", and validates scheme/host.
func NormalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", &ui.UserError{
			Title: "接口地址（BaseURL）不能为空",
			Cause: "未输入 API 接口地址。",
			Fix:   []string{"请输入以 https:// 开头的接口地址，例如 https://api.example.com/v1。"},
		}
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}
	if hasEmbeddedCredentials(trimmed) {
		return "", embeddedCredentialsError(trimmed)
	}

	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		safeRaw := redact.ScrubText(redact.StripURLCredentials(raw))
		return "", &ui.UserError{
			Title: "接口地址格式不正确",
			Cause: fmt.Sprintf("无法识别地址 %q。", safeRaw),
			Fix:   []string{"请填写完整的 http:// 或 https:// 地址，例如 https://api.example.com/v1。"},
		}
	}
	if u.User != nil {
		return "", embeddedCredentialsError(trimmed)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(trimmed, "#") {
		return "", &ui.UserError{
			Title: "接口地址格式不正确",
			Cause: "接口地址（BaseURL）不应包含查询参数（?）或锚点（#）。",
			Fix:   []string{"请去掉地址中的 ?参数 或 #锚点，仅保留基础地址，例如 https://api.example.com/v1。"},
		}
	}
	p := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(strings.ToLower(p), "/v1") {
		p = p[:len(p)-3] + "/v1"
	}
	u.Path = p
	return u.String(), nil
}

func hasEmbeddedCredentials(withScheme string) bool {
	if redact.StripURLCredentials(withScheme) != withScheme {
		return true
	}
	_, rest, ok := strings.Cut(withScheme, "://")
	if !ok {
		return false
	}
	at := strings.LastIndexByte(rest, '@')
	if at < 0 {
		return false
	}
	return strings.Contains(rest[:at], ":") || at == 0 || rest[at-1] != '/'
}

func embeddedCredentialsError(withScheme string) error {
	safe := redact.StripURLCredentials(withScheme)
	if scheme, rest, ok := strings.Cut(safe, "://"); ok {
		if at := strings.LastIndexByte(rest, '@'); at >= 0 && rest[:at] != "***" && (at == 0 || rest[at-1] != '/') {
			safe = scheme + "://***@" + rest[at+1:]
		}
	}
	safe = redact.ScrubText(safe)
	return &ui.UserError{
		Title: "接口地址不允许包含账号密码",
		Cause: fmt.Sprintf("检测到接口地址 %q 中内嵌了认证凭据（user:pass@）。", safe),
		Fix: []string{
			"为防止凭据以明文写入配置文件，请去掉地址中的 user:pass@ 前缀，仅保留基础地址（如 https://api.example.com/v1）。",
			"API Key 请通过专属密钥输入项或环境变量单独配置。",
		},
	}
}

// ClassifyBaseURLTransport classifies rawURL's transport security posture into
// https, loopback_http, private_http (RFC1918, ULA, link-local, Tailscale CGNAT), or public_plaintext_http.
func ClassifyBaseURLTransport(rawURL string) BaseURLTransport {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return TransportPublicPlaintextHTTP
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		if strings.HasPrefix(strings.ToLower(trimmed), "https://") {
			return TransportHTTPS
		}
		return TransportPublicPlaintextHTTP
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return TransportHTTPS
	case "http":
	default:
		return TransportPublicPlaintextHTTP
	}

	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return TransportPublicPlaintextHTTP
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return TransportLoopbackHTTP
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return TransportPublicPlaintextHTTP
	}
	unmapped := addr.Unmap().WithZone("")
	if unmapped.IsLoopback() {
		return TransportLoopbackHTTP
	}
	if unmapped.IsPrivate() || unmapped.IsLinkLocalUnicast() || cgnatPrefix.Contains(unmapped) {
		return TransportPrivateHTTP
	}
	return TransportPublicPlaintextHTTP
}

// NormalizeAnthropicBaseURL normalizes BaseURL and strips any trailing "/v1".
func NormalizeAnthropicBaseURL(raw string) (string, error) {
	base, err := NormalizeBaseURL(raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(base)
	if err != nil {
		return base, nil
	}
	p := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(strings.ToLower(p), "/v1") {
		u.Path = strings.TrimRight(p[:len(p)-3], "/")
		return strings.TrimRight(u.String(), "/"), nil
	}
	return base, nil
}

// CandidateBaseURLs returns ordered candidate URLs so users omitting "/v1" still succeed.
func CandidateBaseURLs(normalizedBase string) []string {
	base := strings.TrimRight(normalizedBase, "/")
	u, err := url.Parse(base)
	if err != nil {
		return []string{base}
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "" {
		return []string{base + "/v1", base}
	}
	if strings.HasSuffix(strings.ToLower(p), "/v1") {
		return []string{base}
	}
	return []string{base, base + "/v1"}
}

// ProbeModels validates an API key via free GET /models on an OpenAI-compatible endpoint.
func ProbeModels(ctx context.Context, httpClient *http.Client, rawBaseURL, apiKey string) (*ModelsResult, error) {
	return ProbeModelsWithOptions(ctx, httpClient, ProbeModelsOptions{
		Protocol: ProtocolOpenAIResponses,
		BaseURL:  rawBaseURL,
		APIKey:   apiKey,
	})
}

// ProbeModelsWithOptions validates an API key using the protocol's zero-billing probe endpoint.
func ProbeModelsWithOptions(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions) (*ModelsResult, error) {
	proto := opts.Protocol
	if proto == "" {
		proto = ProtocolOpenAIResponses
	}
	key, err := NormalizeKey(opts.APIKey)
	if err != nil {
		return nil, err
	}
	switch proto {
	case ProtocolAnthropicMessages:
		return probeAnthropicCountTokens(ctx, httpClient, opts, key)
	case ProtocolOpenAIResponses:
		return probeOpenAIModels(ctx, httpClient, opts, key)
	default:
		return nil, fmt.Errorf("不支持的接口协议：%q", proto)
	}
}

func probeOpenAIModels(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions, key string) (*ModelsResult, error) {
	base, err := NormalizeBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	meta := ProtocolMeta[ProtocolOpenAIResponses]
	selectFn := opts.SelectModel
	if selectFn == nil {
		selectFn = firstNonEmptyModel
	}
	fallback := strings.TrimSpace(opts.FallbackModel)
	if fallback == "" {
		fallback = meta.DefaultModel
	}

	candidates := CandidateBaseURLs(base)
	var lastNotFound bool
	var lastInvalidErr error

	for _, candidate := range candidates {
		endpoint := strings.TrimRight(candidate, "/") + meta.ModelsProbePath
		probeRes, proxyCfg, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
			HTTPClient:   httpClient,
			ProxyConfig:  opts.ProxyConfig,
			Timeout:      defaultHTTPTimeout,
			MaxBodyBytes: 2 << 20,
			Method:       http.MethodGet,
			Endpoint:     endpoint,
			Headers:      map[string]string{"Authorization": "Bearer " + key},
			Secrets:      []string{key},
		})
		if reqErr != nil {
			return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
		}
		status := probeRes.StatusCode
		switch {
		case status >= 200 && status < 300:
			models, ok := parseOpenAIModelsPayload(probeRes)
			if !ok {
				suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
				lastInvalidErr = &ui.UserError{
					Title: "服务商接口返回异常",
					Cause: fmt.Sprintf("请求 %s 返回 HTTP %d，但响应内容不是有效的 OpenAI 模型列表 JSON%s。", endpoint, status, suffix),
					Fix: []string{
						"确认接口地址（BaseURL）填写正确（通常以 /v1 结尾），且未被登录页、网关错误页或代理拦截。",
						"检查 API Key 是否有效，或稍后重试。",
					},
				}
				continue
			}
			selected := selectFn(models)
			if selected == "" {
				selected = fallback
			}
			return &ModelsResult{
				ResolvedBaseURL:         candidate,
				Models:                  models,
				SelectedModel:           selected,
				ModelsEndpointAvailable: true,
			}, nil
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return nil, buildUnauthorizedError(status, probeRes.ErrorMessage, probeRes.RequestID)
		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
			lastNotFound = true
		default:
			suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
			return nil, &ui.UserError{
				Title: "服务商接口返回异常",
				Cause: fmt.Sprintf("请求 %s 返回 HTTP %d%s。", endpoint, status, suffix),
				Fix:   []string{"稍后重试，或检查服务商状态页是否正常运行。", "确认你填写的是 OpenAI 兼容接口地址（通常以 /v1 结尾）。"},
			}
		}
	}
	if lastInvalidErr != nil {
		return nil, lastInvalidErr
	}
	if lastNotFound {
		return &ModelsResult{ResolvedBaseURL: candidates[0], SelectedModel: fallback, ModelsEndpointAvailable: false}, nil
	}
	return nil, errors.New("模型列表探测未返回有效结果")
}

func parseOpenAIModelsPayload(probeRes *JSONProbeResponse) ([]string, bool) {
	if probeRes == nil || probeRes.HasErrorPayload {
		return nil, false
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(probeRes.Body, &payload); err != nil || payload.Data == nil {
		return nil, false
	}
	models := make([]string, 0, len(payload.Data))
	seen := make(map[string]struct{}, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			models = append(models, id)
		}
	}
	return models, true
}

func probeAnthropicCountTokens(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions, key string) (*ModelsResult, error) {
	base, err := NormalizeAnthropicBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	meta := ProtocolMeta[ProtocolAnthropicMessages]
	probeModel := strings.TrimSpace(opts.RequestedModel)
	if probeModel == "" {
		probeModel = strings.TrimSpace(opts.FallbackModel)
	}
	if probeModel == "" {
		probeModel = meta.DefaultModel
	}

	endpoint := strings.TrimRight(base, "/") + meta.ModelsProbePath
	bodyBytes, err := json.Marshal(map[string]any{
		"model":    probeModel,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		return nil, err
	}

	probeRes, proxyCfg, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
		HTTPClient:   httpClient,
		ProxyConfig:  opts.ProxyConfig,
		Timeout:      defaultHTTPTimeout,
		MaxBodyBytes: 64 << 10,
		Method:       http.MethodPost,
		Endpoint:     endpoint,
		Headers:      map[string]string{"x-api-key": key, "anthropic-version": AnthropicVersion},
		Body:         bodyBytes,
		Secrets:      []string{key},
	})
	if reqErr != nil {
		return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
	}

	status := probeRes.StatusCode
	suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
	switch {
	case status >= 200 && status < 300:
		var obj map[string]json.RawMessage
		if probeRes.HasErrorPayload || json.Unmarshal(probeRes.Body, &obj) != nil || !hasNonNullField(obj, "input_tokens") {
			return nil, &ui.UserError{
				Title: "服务商接口返回异常",
				Cause: fmt.Sprintf("请求 %s 返回 HTTP %d，但响应内容不符合 Anthropic count_tokens JSON 格式%s。", endpoint, status, suffix),
				Fix: []string{
					"确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址），且未被登录页或代理拦截。",
					"检查 API Key 是否有效，或稍后重试。",
				},
			}
		}
		return &ModelsResult{ResolvedBaseURL: base, SelectedModel: probeModel, ModelsEndpointAvailable: true}, nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, buildUnauthorizedError(status, probeRes.ErrorMessage, probeRes.RequestID)
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return &ModelsResult{ResolvedBaseURL: base, SelectedModel: probeModel, ModelsEndpointAvailable: false}, nil
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return nil, &ui.UserError{
			Title: "服务商拒绝了默认模型校验请求",
			Cause: fmt.Sprintf("请求 %s 返回 HTTP %d（当前校验模型：%s）%s", endpoint, status, probeModel, suffix),
			Fix: []string{
				"该服务商可能不支持当前默认模型名称，请附加 --model <模型ID> 指定接口支持的模型后重试。",
				"例如：agent-onboard configure --agent claude --model <你的模型ID>",
			},
		}
	default:
		return nil, &ui.UserError{
			Title: "服务商接口返回异常",
			Cause: fmt.Sprintf("请求 %s 返回 HTTP %d%s。", endpoint, status, suffix),
			Fix:   []string{"稍后重试，或检查服务商状态页是否正常运行。", "确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址）。"},
		}
	}
}

func buildConnectError(endpoint string, reqErr error, key string, proxyCfg netutil.ProxyConfig) error {
	fix := []string{"检查接口地址（BaseURL）是否拼写正确。", "检查本机网络是否通畅，或该服务商地址是否需要特定网络环境。"}
	if _, hint := netutil.ClassifyNetworkError(reqErr, proxyCfg); hint != "" {
		fix = append([]string{hint}, fix...)
	}
	safeErr := SanitizeTransportError(reqErr, key)
	return &ui.UserError{
		Title: "无法连接到接口地址",
		Cause: fmt.Sprintf("请求 %s 失败：%v", redact.StripURLCredentials(endpoint), safeErr),
		Fix:   fix,
		Err:   safeErr,
	}
}

func buildUnauthorizedError(status int, errMsg, reqID string) error {
	return &ui.UserError{
		Title: "API Key 验证未通过",
		Cause: fmt.Sprintf("服务商返回 HTTP %d（认证失败或无访问权限）%s。", status, FormatAPIErrorSuffix(errMsg, reqID)),
		Fix:   []string{"检查 API Key 是否复制完整、是否已过期或被禁用。", "确认该 Key 与你填写的接口地址属于同一家服务商。"},
	}
}

func hasNonNullField(obj map[string]json.RawMessage, key string) bool {
	raw, ok := obj[key]
	if !ok {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func firstNonEmptyModel(models []string) string {
	for _, raw := range models {
		if id := strings.TrimSpace(raw); id != "" {
			return id
		}
	}
	return ""
}
