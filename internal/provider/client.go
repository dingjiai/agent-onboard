package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// Protocol identifies the upstream API protocol family used by an AI coding agent.
type Protocol string

const (
	ProtocolOpenAIResponses   Protocol = "openai_responses"
	ProtocolAnthropicMessages Protocol = "anthropic_messages"
)

const (
	// FallbackCodexModel is only used if the upstream gateway disables /models (HTTP 404).
	FallbackCodexModel = "gpt-5-codex"
	// FallbackClaudeModel is only used if an Anthropic gateway disables /v1/models (HTTP 404).
	FallbackClaudeModel = "claude-sonnet-4-5"

	AuthSchemeBearer  = "bearer"
	AuthSchemeXAPIKey = "x-api-key"
	AnthropicVersion  = "2023-06-01"

	defaultHTTPTimeout = 15 * time.Second
)

// ProbeModelsOptions configures protocol-aware free GET /models probing.
type ProbeModelsOptions struct {
	Protocol      Protocol
	BaseURL       string
	APIKey        string
	SelectModel   func(models []string) string
	FallbackModel string
}

// ModelsResult captures the result of validating an API key via free GET /models
// and automatically choosing a default model.
type ModelsResult struct {
	ResolvedBaseURL         string
	Models                  []string
	SelectedModel           string
	ModelsEndpointAvailable bool
	AuthScheme              string // "bearer" or "x-api-key"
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

// NormalizeBaseURL trims spaces and trailing slashes and validates the URL scheme/host.
func NormalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimRight(trimmed, "/")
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
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", &ui.UserError{
			Title: "接口地址格式不正确",
			Cause: fmt.Sprintf("无法识别地址 %q。", raw),
			Fix:   []string{"请填写完整的 http:// 或 https:// 地址，例如 https://api.example.com/v1。"},
		}
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// NormalizeAnthropicBaseURL normalizes a BaseURL for Anthropic / Claude Code by stripping
// any trailing "/v1" path segment (since Anthropic SDK / Claude Code appends "/v1/messages").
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

// CandidateBaseURLs builds ordered candidate base URLs so users who omit /v1 still succeed.
func CandidateBaseURLs(normalizedBase string) []string {
	base := strings.TrimRight(normalizedBase, "/")
	u, err := url.Parse(base)
	if err != nil {
		return []string{base}
	}
	path := strings.TrimRight(u.Path, "/")
	if path == "" {
		return []string{base + "/v1", base}
	}
	if strings.HasSuffix(path, "/v1") {
		return []string{base}
	}
	return []string{base, base + "/v1"}
}

// ProbeModels validates the API key using free GET /models (zero token billing)
// and automatically selects the best available Codex model.
func ProbeModels(ctx context.Context, httpClient *http.Client, rawBaseURL, apiKey string) (*ModelsResult, error) {
	return ProbeModelsWithOptions(ctx, httpClient, ProbeModelsOptions{
		Protocol:      ProtocolOpenAIResponses,
		BaseURL:       rawBaseURL,
		APIKey:        apiKey,
		SelectModel:   SelectDefaultCodexModel,
		FallbackModel: FallbackCodexModel,
	})
}

// ProbeModelsWithOptions validates an API key using free GET /models according to opts.Protocol.
// For ProtocolAnthropicMessages, trailing "/v1" is stripped from ResolvedBaseURL, GET "<base>/v1/models"
// is queried with "anthropic-version: 2023-06-01" (Bearer first, fallback to x-api-key on 401/403), and
// a zero-cost POST "<base>/v1/messages" probe with an empty "{}" JSON body determines the true
// Messages auth header (x-api-key first, then Bearer, falling back to the /v1/models scheme on 404/405/network error).
func ProbeModelsWithOptions(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions) (*ModelsResult, error) {
	proto := opts.Protocol
	if proto == "" {
		proto = ProtocolOpenAIResponses
	}
	key, err := NormalizeKey(opts.APIKey)
	if err != nil {
		return nil, err
	}
	var proxyCfg netutil.ProxyConfig
	if httpClient == nil {
		proxyCfg = netutil.ResolveProxy(ctx)
		httpClient = netutil.NewHTTPClient(defaultHTTPTimeout, proxyCfg)
	}

	switch proto {
	case ProtocolAnthropicMessages:
		return probeAnthropicModels(ctx, httpClient, proxyCfg, opts, key)
	case ProtocolOpenAIResponses:
		return probeOpenAIModels(ctx, httpClient, proxyCfg, opts, key)
	default:
		return nil, fmt.Errorf("不支持的接口协议：%q", proto)
	}
}

func probeOpenAIModels(
	ctx context.Context,
	httpClient *http.Client,
	proxyCfg netutil.ProxyConfig,
	opts ProbeModelsOptions,
	key string,
) (*ModelsResult, error) {
	base, err := NormalizeBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	selectFn := opts.SelectModel
	if selectFn == nil {
		selectFn = SelectDefaultCodexModel
	}
	fallback := strings.TrimSpace(opts.FallbackModel)
	if fallback == "" {
		fallback = FallbackCodexModel
	}

	candidates := CandidateBaseURLs(base)
	var lastNotFound bool

	for _, candidate := range candidates {
		endpoint := strings.TrimRight(candidate, "/") + "/models"
		models, status, reqErr := fetchModelsEndpoint(ctx, httpClient, endpoint, map[string]string{
			"Authorization": "Bearer " + key,
			"Accept":        "application/json",
		})
		if reqErr != nil {
			return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
		}

		switch {
		case status >= 200 && status < 300:
			selected := selectFn(models)
			if selected == "" {
				selected = fallback
			}
			return &ModelsResult{
				ResolvedBaseURL:         candidate,
				Models:                  models,
				SelectedModel:           selected,
				ModelsEndpointAvailable: true,
				AuthScheme:              AuthSchemeBearer,
			}, nil

		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return nil, buildUnauthorizedError(status)

		case status == http.StatusNotFound:
			lastNotFound = true
			continue

		default:
			return nil, &ui.UserError{
				Title: "服务商接口返回异常",
				Cause: fmt.Sprintf("请求 %s 返回 HTTP %d。", endpoint, status),
				Fix: []string{
					"稍后重试，或检查服务商状态页是否正常运行。",
					"确认你填写的是 OpenAI 兼容接口地址（通常以 /v1 结尾）。",
				},
			}
		}
	}

	if lastNotFound {
		return &ModelsResult{
			ResolvedBaseURL:         candidates[0],
			Models:                  nil,
			SelectedModel:           fallback,
			ModelsEndpointAvailable: false,
			AuthScheme:              AuthSchemeBearer,
		}, nil
	}

	return nil, errors.New("模型列表探测未返回有效结果")
}

func probeAnthropicModels(
	ctx context.Context,
	httpClient *http.Client,
	proxyCfg netutil.ProxyConfig,
	opts ProbeModelsOptions,
	key string,
) (*ModelsResult, error) {
	base, err := NormalizeAnthropicBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	fallback := strings.TrimSpace(opts.FallbackModel)
	if fallback == "" {
		fallback = FallbackClaudeModel
	}
	selectFn := opts.SelectModel
	if selectFn == nil {
		selectFn = func(models []string) string {
			if len(models) > 0 {
				return models[0]
			}
			return ""
		}
	}

	endpoint := strings.TrimRight(base, "/") + "/v1/models"
	attempts := []struct {
		scheme  string
		headers map[string]string
	}{
		{
			scheme: AuthSchemeBearer,
			headers: map[string]string{
				"Authorization":     "Bearer " + key,
				"anthropic-version": AnthropicVersion,
				"Accept":            "application/json",
			},
		},
		{
			scheme: AuthSchemeXAPIKey,
			headers: map[string]string{
				"x-api-key":         key,
				"anthropic-version": AnthropicVersion,
				"Accept":            "application/json",
			},
		},
	}

	for i, attempt := range attempts {
		models, status, reqErr := fetchModelsEndpoint(ctx, httpClient, endpoint, attempt.headers)
		if reqErr != nil {
			return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
		}

		switch {
		case status >= 200 && status < 300:
			selected := selectFn(models)
			if selected == "" {
				selected = fallback
			}
			authScheme := detectAnthropicMessagesAuthScheme(ctx, httpClient, base, key, attempt.scheme)
			return &ModelsResult{
				ResolvedBaseURL:         base,
				Models:                  models,
				SelectedModel:           selected,
				ModelsEndpointAvailable: true,
				AuthScheme:              authScheme,
			}, nil

		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			if i+1 < len(attempts) {
				// Automatic single fallback from Bearer to x-api-key.
				continue
			}
			return nil, buildUnauthorizedError(status)

		case status == http.StatusNotFound:
			authScheme := detectAnthropicMessagesAuthScheme(ctx, httpClient, base, key, attempt.scheme)
			return &ModelsResult{
				ResolvedBaseURL:         base,
				Models:                  nil,
				SelectedModel:           fallback,
				ModelsEndpointAvailable: false,
				AuthScheme:              authScheme,
			}, nil

		default:
			return nil, &ui.UserError{
				Title: "服务商接口返回异常",
				Cause: fmt.Sprintf("请求 %s 返回 HTTP %d。", endpoint, status),
				Fix: []string{
					"稍后重试，或检查服务商状态页是否正常运行。",
					"确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址）。",
				},
			}
		}
	}

	return nil, errors.New("模型列表探测未返回有效结果")
}

// detectAnthropicMessagesAuthScheme performs a zero-cost POST <base>/v1/messages probe
// with an empty "{}" JSON body (no model/messages/max_tokens, so it never triggers billed
// inference) to determine whether the gateway expects "x-api-key" or "Authorization: Bearer"
// on the Anthropic Messages endpoint itself.
//
// Some dual-protocol relay gateways accept Bearer on GET /v1/models while requiring x-api-key
// on POST /v1/messages. Testing x-api-key first and treating 400/422 (validation error after
// auth passed) or 2xx as authenticated avoids misconfiguring Claude Code with ANTHROPIC_AUTH_TOKEN.
func detectAnthropicMessagesAuthScheme(
	ctx context.Context,
	httpClient *http.Client,
	base string,
	key string,
	fallbackScheme string,
) string {
	if fallbackScheme == "" {
		fallbackScheme = AuthSchemeXAPIKey
	}
	endpoint := strings.TrimRight(base, "/") + "/v1/messages"
	attempts := []struct {
		scheme  string
		headers map[string]string
	}{
		{
			scheme: AuthSchemeXAPIKey,
			headers: map[string]string{
				"x-api-key":         key,
				"anthropic-version": AnthropicVersion,
				"Content-Type":      "application/json",
				"Accept":            "application/json",
			},
		},
		{
			scheme: AuthSchemeBearer,
			headers: map[string]string{
				"Authorization":     "Bearer " + key,
				"anthropic-version": AnthropicVersion,
				"Content-Type":      "application/json",
				"Accept":            "application/json",
			},
		},
	}

	for i, attempt := range attempts {
		status, err := probeEmptyAnthropicMessages(ctx, httpClient, endpoint, attempt.headers)
		if err != nil {
			return fallbackScheme
		}
		switch {
		case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity || (status >= 200 && status < 300):
			return attempt.scheme
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			if i+1 < len(attempts) {
				continue
			}
			return fallbackScheme
		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
			return fallbackScheme
		default:
			return fallbackScheme
		}
	}
	return fallbackScheme
}

func probeEmptyAnthropicMessages(ctx context.Context, httpClient *http.Client, endpoint string, headers map[string]string) (int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, defaultHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode, nil
}

func buildConnectError(endpoint string, reqErr error, key string, proxyCfg netutil.ProxyConfig) error {
	fix := []string{
		"检查接口地址（BaseURL）是否拼写正确。",
		"检查本机网络是否通畅，或该服务商地址是否需要特定网络环境。",
	}
	if _, hint := netutil.ClassifyNetworkError(reqErr, proxyCfg); hint != "" {
		fix = append([]string{hint}, fix...)
	}
	return &ui.UserError{
		Title: "无法连接到接口地址",
		Cause: ui.Redact(fmt.Sprintf("请求 %s 失败：%v", endpoint, reqErr), key),
		Fix:   fix,
		Err:   reqErr,
	}
}

func buildUnauthorizedError(status int) error {
	return &ui.UserError{
		Title: "API Key 验证未通过",
		Cause: fmt.Sprintf("服务商返回 HTTP %d（认证失败或无访问权限）。", status),
		Fix: []string{
			"检查 API Key 是否复制完整、是否已过期或被禁用。",
			"确认该 Key 与你填写的接口地址属于同一家服务商。",
		},
	}
}

func fetchModelsEndpoint(ctx context.Context, httpClient *http.Client, endpoint string, headers map[string]string) ([]string, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, defaultHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, nil
	}

	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, resp.StatusCode, nil
	}
	models := make([]string, 0, len(payload.Data))
	seen := make(map[string]struct{}, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, id)
	}
	return models, resp.StatusCode, nil
}

// SelectDefaultCodexModel automatically chooses the best Codex-ready model from
// the account's live model list without prompting the user.
func SelectDefaultCodexModel(models []string) string {
	if len(models) == 0 {
		return ""
	}
	type scored struct {
		id    string
		tier  int
		major int
		minor int
		mini  int
		idx   int
	}
	candidates := make([]scored, 0, len(models))
	for idx, raw := range models {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		lower := strings.ToLower(id)
		tier := modelTier(lower)
		major, minor := extractVersionNumbers(lower)
		miniPenalty := 0
		if strings.Contains(lower, "mini") || strings.Contains(lower, "nano") {
			miniPenalty = 1
		}
		candidates = append(candidates, scored{
			id:    id,
			tier:  tier,
			major: major,
			minor: minor,
			mini:  miniPenalty,
			idx:   idx,
		})
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.tier != b.tier {
			return a.tier > b.tier
		}
		if a.tier == 0 {
			return a.idx < b.idx
		}
		if a.major != b.major {
			return a.major > b.major
		}
		if a.minor != b.minor {
			return a.minor > b.minor
		}
		if a.mini != b.mini {
			return a.mini < b.mini
		}
		return a.idx < b.idx
	})
	return candidates[0].id
}

func modelTier(lower string) int {
	if strings.Contains(lower, "embedding") || strings.Contains(lower, "whisper") ||
		strings.Contains(lower, "tts") || strings.Contains(lower, "dall-e") ||
		strings.Contains(lower, "moderation") || strings.Contains(lower, "audio") ||
		strings.Contains(lower, "image") || strings.Contains(lower, "realtime") {
		return -1
	}
	switch {
	case strings.Contains(lower, "gpt-5") && strings.Contains(lower, "codex"):
		return 50
	case strings.Contains(lower, "codex"):
		return 40
	case strings.HasPrefix(lower, "gpt-5") || strings.Contains(lower, "/gpt-5"):
		return 35
	case strings.HasPrefix(lower, "o4") || strings.HasPrefix(lower, "o3"):
		return 25
	case strings.HasPrefix(lower, "gpt-4.1") || strings.HasPrefix(lower, "gpt-4o"):
		return 15
	default:
		return 0
	}
}

func extractVersionNumbers(lower string) (int, int) {
	// Look for patterns like gpt-5.4 or gpt-5-codex.
	for i := 0; i < len(lower); i++ {
		if lower[i] < '0' || lower[i] > '9' {
			continue
		}
		j := i
		for j < len(lower) && lower[j] >= '0' && lower[j] <= '9' {
			j++
		}
		major, err := strconv.Atoi(lower[i:j])
		if err != nil {
			continue
		}
		minor := 0
		if j+1 < len(lower) && lower[j] == '.' && lower[j+1] >= '0' && lower[j+1] <= '9' {
			k := j + 1
			for k < len(lower) && lower[k] >= '0' && lower[k] <= '9' {
				k++
			}
			if m, err := strconv.Atoi(lower[j+1 : k]); err == nil {
				minor = m
			}
		}
		return major, minor
	}
	return 0, 0
}
