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
	"sort"
	"strconv"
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

// BaseURLTransport classifies the transport security posture of a BaseURL (`RT-NEW-2`).
type BaseURLTransport string

const (
	TransportHTTPS               BaseURLTransport = "https"
	TransportLoopbackHTTP        BaseURLTransport = "loopback_http"
	TransportPrivateHTTP         BaseURLTransport = "private_http"
	TransportPublicPlaintextHTTP BaseURLTransport = "public_plaintext_http"
)

var (
	cgnatPrefix     = netip.MustParsePrefix("100.64.0.0/10")
	ulaPrefix       = netip.MustParsePrefix("fc00::/7")
	linkLocalV6Pref = netip.MustParsePrefix("fe80::/10")
	linkLocalV4Pref = netip.MustParsePrefix("169.254.0.0/16")
)

const (
	// FallbackCodexModel is only used if the upstream gateway disables /models (HTTP 404).
	FallbackCodexModel = "gpt-5-codex"
	// FallbackClaudeModel is only used if an Anthropic gateway disables /v1/models (HTTP 404).
	FallbackClaudeModel = "claude-sonnet-4-5"

	AnthropicVersion = "2023-06-01"

	defaultHTTPTimeout = 15 * time.Second
)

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

// ModelsResult captures the result of validating an API key via free GET /models
// and automatically choosing a default model.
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

// NormalizeBaseURL trims spaces and trailing slashes, rejects embedded URL userinfo
// credentials (`NS-P1-8`), canonicalizes trailing `/V1` -> `/v1` case-insensitively,
// and validates the URL scheme/host.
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

	// Check grammar-based credential boundaries BEFORE url.Parse so passwords containing
	// '/', '?', '#', or '\' (e.g. "https://user:pa/ss@api.example.com") are caught and
	// redacted cleanly rather than leaking or mis-parsing as host:port (`NS-P1-8`).
	if redact.StripURLCredentials(trimmed) != trimmed {
		return "", buildEmbeddedCredentialsBaseURLError(raw)
	}

	u, err := url.Parse(escapeIPv6ZoneForURLParse(trimmed))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		safeRaw := redact.ScrubText(redact.StripURLCredentials(raw))
		return "", &ui.UserError{
			Title: "接口地址格式不正确",
			Cause: fmt.Sprintf("无法识别地址 %q。", safeRaw),
			Fix:   []string{"请填写完整的 http:// 或 https:// 地址，例如 https://api.example.com/v1。"},
		}
	}
	if u.User != nil || hasUnscopedAtInPath(u.Path) {
		return "", buildEmbeddedCredentialsBaseURLError(raw)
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

func hasUnscopedAtInPath(p string) bool {
	for i := 0; i < len(p); i++ {
		if p[i] == '@' && (i == 0 || p[i-1] != '/') {
			return true
		}
	}
	return false
}

func redactRawBaseURLForError(raw string) string {
	s := strings.TrimSpace(raw)
	stripped := redact.StripURLCredentials(s)
	if idx := strings.Index(stripped, "://"); idx > 0 {
		rest := stripped[idx+3:]
		if at := strings.LastIndexByte(rest, '@'); at >= 0 && rest[:at] != "***" {
			if at == 0 || rest[at-1] != '/' {
				stripped = stripped[:idx+3] + "***@" + rest[at+1:]
			}
		}
	} else if at := strings.LastIndexByte(stripped, '@'); at >= 0 && stripped[:at] != "***" {
		if at == 0 || stripped[at-1] != '/' {
			stripped = "***@" + stripped[at+1:]
		}
	}
	return redact.ScrubText(stripped)
}

func buildEmbeddedCredentialsBaseURLError(raw string) error {
	safeRaw := redactRawBaseURLForError(raw)
	return &ui.UserError{
		Title: "接口地址不允许包含账号密码",
		Cause: fmt.Sprintf("检测到接口地址 %q 中内嵌了认证凭据（user:pass@）。", safeRaw),
		Fix: []string{
			"为防止凭据以明文写入配置文件，请去掉地址中的 user:pass@ 前缀，仅保留基础地址（如 https://api.example.com/v1）。",
			"API Key 请通过专属密钥输入项或环境变量单独配置。",
		},
	}
}

// ClassifyBaseURLTransport classifies rawURL's transport security posture for Wave-3
// `RT-NEW-2` policy enforcement:
//   - TransportHTTPS: https:// (or scheme-less input which NormalizeBaseURL defaults to https://)
//   - TransportLoopbackHTTP: http:// targeting localhost, *.localhost, 127.0.0.0/8, or ::1
//   - TransportPrivateHTTP: http:// targeting RFC1918 (10/8, 172.16/12, 192.168/16),
//     RFC6598 CGNAT/Tailscale (100.64.0.0/10), IPv6 ULA (fc00::/7), or link-local (fe80::/10, 169.254/16)
//   - TransportPublicPlaintextHTTP: http:// targeting any non-loopback, non-private host/IP
func ClassifyBaseURLTransport(rawURL string) BaseURLTransport {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return TransportPublicPlaintextHTTP
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}
	u, err := url.Parse(escapeIPv6ZoneForURLParse(trimmed))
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

	ipCandidate := host
	if strings.Contains(ipCandidate, ":") && strings.Contains(ipCandidate, "%25") {
		ipCandidate = strings.Replace(ipCandidate, "%25", "%", 1)
	}
	addr, addrErr := netip.ParseAddr(ipCandidate)
	if addrErr != nil {
		return TransportPublicPlaintextHTTP
	}
	unmapped := addr.Unmap().WithZone("")
	if unmapped.IsLoopback() {
		return TransportLoopbackHTTP
	}
	if unmapped.IsPrivate() ||
		cgnatPrefix.Contains(unmapped) ||
		ulaPrefix.Contains(unmapped) ||
		linkLocalV6Pref.Contains(unmapped) ||
		linkLocalV4Pref.Contains(unmapped) ||
		unmapped.IsLinkLocalUnicast() {
		return TransportPrivateHTTP
	}
	return TransportPublicPlaintextHTTP
}

// escapeIPv6ZoneForURLParse escapes raw '%' zone separators inside IPv6 host brackets
// (`http://[fe80::1%eth0]:11434` -> `http://[fe80::1%25eth0]:11434`) so net/url.Parse succeeds.
func escapeIPv6ZoneForURLParse(s string) string {
	openIdx := strings.IndexByte(s, '[')
	if openIdx < 0 {
		return s
	}
	closeRel := strings.IndexByte(s[openIdx:], ']')
	if closeRel <= 0 {
		return s
	}
	closeIdx := openIdx + closeRel
	inside := s[openIdx+1 : closeIdx]
	pct := strings.IndexByte(inside, '%')
	if pct < 0 || strings.HasPrefix(inside[pct+1:], "25") {
		return s
	}
	return s[:openIdx+1] + inside[:pct] + "%25" + inside[pct+1:] + s[closeIdx:]
}

// NormalizeAnthropicBaseURL normalizes a BaseURL for Anthropic / Claude Code by stripping
// any trailing "/v1" ("/V1") path segment case-insensitively.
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
// Matches trailing "/v1" case-insensitively (`NS-P1-8`) so "/V1" never produces "/V1/v1".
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
	if strings.HasSuffix(strings.ToLower(path), "/v1") {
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

// ProbeModelsWithOptions validates an API key using a single free protocol-native endpoint
// (zero retries, zero auth-header guessing, zero host special-casing):
//   - ProtocolOpenAIResponses: GET <base>/models with "Authorization: Bearer <key>"
//   - ProtocolAnthropicMessages: strips trailing "/v1" from ResolvedBaseURL and sends
//     POST <base>/v1/messages/count_tokens with "x-api-key: <key>" and "anthropic-version: 2023-06-01".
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

func probeOpenAIModels(
	ctx context.Context,
	httpClient *http.Client,
	opts ProbeModelsOptions,
	key string,
) (*ModelsResult, error) {
	base, err := NormalizeBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	meta := ProtocolMeta[ProtocolOpenAIResponses]
	selectFn := opts.SelectModel
	if selectFn == nil {
		selectFn = SelectDefaultCodexModel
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
			Headers: map[string]string{
				"Authorization": "Bearer " + key,
			},
			Secrets: []string{key},
		})
		if reqErr != nil {
			return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
		}

		status := probeRes.StatusCode
		switch {
		case status >= 200 && status < 300:
			models, validPayload := parseOpenAIModelsPayload(probeRes)
			if !validPayload {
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
			continue

		default:
			suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
			return nil, &ui.UserError{
				Title: "服务商接口返回异常",
				Cause: fmt.Sprintf("请求 %s 返回 HTTP %d%s。", endpoint, status, suffix),
				Fix: []string{
					"稍后重试，或检查服务商状态页是否正常运行。",
					"确认你填写的是 OpenAI 兼容接口地址（通常以 /v1 结尾）。",
				},
			}
		}
	}

	if lastInvalidErr != nil {
		return nil, lastInvalidErr
	}
	if lastNotFound {
		return &ModelsResult{
			ResolvedBaseURL:         candidates[0],
			Models:                  nil,
			SelectedModel:           fallback,
			ModelsEndpointAvailable: false,
		}, nil
	}

	return nil, errors.New("模型列表探测未返回有效结果")
}

func parseOpenAIModelsPayload(probeRes *JSONProbeResponse) ([]string, bool) {
	if probeRes == nil || probeRes.HasErrorPayload {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(probeRes.Body, &obj); err != nil || obj == nil {
		return nil, false
	}
	dataRaw, ok := obj["data"]
	if !ok {
		return nil, false
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(dataRaw, &rawItems); err != nil || rawItems == nil {
		return nil, false
	}

	models := make([]string, 0, len(rawItems))
	seen := make(map[string]struct{}, len(rawItems))
	for _, rawItem := range rawItems {
		var item struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rawItem, &item); err != nil {
			continue
		}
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
	return models, true
}

func probeAnthropicCountTokens(
	ctx context.Context,
	httpClient *http.Client,
	opts ProbeModelsOptions,
	key string,
) (*ModelsResult, error) {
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
	payload := map[string]any{
		"model": probeModel,
		"messages": []map[string]string{
			{"role": "user", "content": "hi"},
		},
	}
	bodyBytes, err := json.Marshal(payload)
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
		Headers: map[string]string{
			"x-api-key":         key,
			"anthropic-version": AnthropicVersion,
		},
		Body:    bodyBytes,
		Secrets: []string{key},
	})
	if reqErr != nil {
		return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
	}

	status := probeRes.StatusCode
	suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)

	switch {
	case status >= 200 && status < 300:
		var obj map[string]json.RawMessage
		if probeRes.HasErrorPayload || json.Unmarshal(probeRes.Body, &obj) != nil || obj == nil || !hasNonNullJSONField(obj, "input_tokens") {
			return nil, &ui.UserError{
				Title: "服务商接口返回异常",
				Cause: fmt.Sprintf("请求 %s 返回 HTTP %d，但响应内容不符合 Anthropic count_tokens JSON 格式%s。", endpoint, status, suffix),
				Fix: []string{
					"确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址），且未被登录页或代理拦截。",
					"检查 API Key 是否有效，或稍后重试。",
				},
			}
		}
		return &ModelsResult{
			ResolvedBaseURL:         base,
			SelectedModel:           probeModel,
			ModelsEndpointAvailable: true,
		}, nil

	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, buildUnauthorizedError(status, probeRes.ErrorMessage, probeRes.RequestID)

	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return &ModelsResult{
			ResolvedBaseURL:         base,
			SelectedModel:           probeModel,
			ModelsEndpointAvailable: false,
		}, nil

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
			Fix: []string{
				"稍后重试，或检查服务商状态页是否正常运行。",
				"确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址）。",
			},
		}
	}
}

func buildConnectError(endpoint string, reqErr error, key string, proxyCfg netutil.ProxyConfig) error {
	fix := []string{
		"检查接口地址（BaseURL）是否拼写正确。",
		"检查本机网络是否通畅，或该服务商地址是否需要特定网络环境。",
	}
	if _, hint := netutil.ClassifyNetworkError(reqErr, proxyCfg); hint != "" {
		fix = append([]string{hint}, fix...)
	}
	safeEndpoint := redact.StripURLCredentials(endpoint)
	safeErr := SanitizeTransportError(reqErr, key)
	return &ui.UserError{
		Title: "无法连接到接口地址",
		Cause: fmt.Sprintf("请求 %s 失败：%v", safeEndpoint, safeErr),
		Fix:   fix,
		Err:   safeErr,
	}
}

func buildUnauthorizedError(status int, errMsg, reqID string) error {
	suffix := FormatAPIErrorSuffix(errMsg, reqID)
	return &ui.UserError{
		Title: "API Key 验证未通过",
		Cause: fmt.Sprintf("服务商返回 HTTP %d（认证失败或无访问权限）%s。", status, suffix),
		Fix: []string{
			"检查 API Key 是否复制完整、是否已过期或被禁用。",
			"确认该 Key 与你填写的接口地址属于同一家服务商。",
		},
	}
}

func hasNonNullJSONField(obj map[string]json.RawMessage, key string) bool {
	raw, ok := obj[key]
	if !ok {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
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
	// Strip optional provider/org namespace prefix ("org-100/gpt-5-codex" -> "gpt-5-codex")
	// so numeric org IDs never skew model version comparison (`NS-P2-7`).
	if idx := strings.LastIndexByte(lower, '/'); idx >= 0 {
		lower = lower[idx+1:]
	}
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
