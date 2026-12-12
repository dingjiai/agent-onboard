package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// Protocol identifies the upstream API protocol family used by an AI coding agent.
type Protocol string

const (
	ProtocolOpenAIResponses       Protocol = "openai_responses"
	ProtocolAnthropicMessages     Protocol = "anthropic_messages"
	ProtocolGeminiGenerateContent Protocol = "gemini_generate_content"

	AuthModeXAPIKey = "x_api_key"
	AuthModeBearer  = "bearer"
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

// ProbeModelsOptions configures protocol-aware zero-billing API validation probing.
type ProbeModelsOptions struct {
	Protocol       Protocol
	BaseURL        string
	APIKey         string
	RequestedModel string
	AuthModeHint   string // Optional locked auth mode ("x_api_key" or "bearer") for model re-probes
	SelectModel    func(models []string) string
	FallbackModel  string
	ProxyConfig    *netutil.ProxyConfig
}

// ModelsResult captures the result of validating an API key, auth mode, and model selection.
type ModelsResult struct {
	ResolvedBaseURL         string
	URLCorrected            bool
	AuthMode                string
	Models                  []string
	SelectedModel           string
	ModelsEndpointAvailable bool
	ResponsesVerified       bool
	QuotaLikely             bool
}

// UnsupportedModelError indicates that the endpoint and API key authenticated cleanly,
// but the default or requested model name was rejected by the upstream service.
// Interactive callers can prompt for a custom model ID in-place without re-asking BaseURL/Key.
type UnsupportedModelError struct {
	Protocol        Protocol
	ResolvedBaseURL string
	AuthMode        string
	RejectedModel   string
	Models          []string
	StatusCode      int
	Endpoint        string
	Suffix          string
}

func (e *UnsupportedModelError) userErr() *ui.UserError {
	agentFlag := ""
	switch e.Protocol {
	case ProtocolAnthropicMessages:
		agentFlag = " --agent claude"
	case ProtocolGeminiGenerateContent:
		agentFlag = " --agent antigravity"
	}
	return &ui.UserError{
		Title: i18n.T("服务商不支持当前模型名称", "Provider does not support the selected model"),
		Cause: i18n.Tf(
			"请求 %s 返回 HTTP %d（当前校验模型：%s）%s",
			"Request to %s returned HTTP %d (tested model: %s)%s",
			e.Endpoint, e.StatusCode, e.RejectedModel, e.Suffix,
		),
		Fix: []string{
			i18n.T(
				"该服务商可能不支持当前默认模型名称，请附加 --model <模型ID> 指定接口支持的模型后重试。",
				"This provider may not support the default model name. Retry with --model <model-id> to specify a supported model.",
			),
			i18n.Tf(
				"例如：agent-onboard configure%s --model deepseek-chat（或 glm-4.7 / kimi-k2）",
				"Example: agent-onboard configure%s --model deepseek-chat (or glm-4.7 / kimi-k2)",
				agentFlag,
			),
		},
	}
}

func (e *UnsupportedModelError) Error() string { return e.userErr().Error() }
func (e *UnsupportedModelError) Unwrap() error { return e.userErr() }

// NormalizeKey trims whitespace and verifies the key is structurally safe.
func NormalizeKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", &ui.UserError{
			Title: i18n.T("API Key 不能为空", "API key cannot be empty"),
			Cause: i18n.T("未输入有效的 API Key。", "No valid API key was provided."),
			Fix:   []string{i18n.T("请复制你的完整 API Key 后重新粘贴。", "Copy your full API key and paste it again.")},
		}
	}
	if len(key) < 8 {
		return "", &ui.UserError{
			Title: i18n.T("API Key 长度异常", "Invalid API key length"),
			Cause: i18n.T("输入的 API Key 过短（少于 8 位），可能未复制完整。", "The API key is too short (fewer than 8 characters) and may be incomplete."),
			Fix:   []string{i18n.T("请回到服务商后台重新复制完整的 API Key。", "Copy the complete API key again from your provider dashboard.")},
		}
	}
	for _, r := range key {
		if unicode.IsControl(r) || r == '"' || unicode.IsSpace(r) {
			return "", &ui.UserError{
				Title: i18n.T("API Key 包含非法字符", "API key contains invalid characters"),
				Cause: i18n.T("API Key 中包含空格、换行、控制字符或双引号。", "The API key contains spaces, newlines, control characters, or double quotes."),
				Fix:   []string{i18n.T("请确认只粘贴了 Key 本身，不要带入引号或多余文字。", "Make sure you paste only the key itself without quotes or extra text.")},
			}
		}
	}
	return key, nil
}

var knownEndpointSuffixes = []struct {
	suffix      string
	replacement string
}{
	{"/v1/messages/count_tokens", "/v1"},
	{"/v1/chat/completions", "/v1"},
	{"/v1/responses", "/v1"},
	{"/v1/messages", "/v1"},
	{"/v1/models", "/v1"},
	{"/chat/completions", ""},
	{"/responses", ""},
	{"/messages", ""},
	{"/models", ""},
}

// SanitizeRawBaseURL repairs common copy/paste typos in a user-provided BaseURL:
// trims surrounding whitespace and quotes, replaces backslashes and fullwidth colons,
// fixes malformed http/https scheme prefixes, defaults missing scheme to https://,
// collapses duplicate slashes and "/v1/v1", and strips accidentally pasted endpoint
// suffixes (such as /v1/chat/completions, /v1/responses, /v1/messages, /v1/models).
// Embedded credentials, query strings, and fragments are preserved so NormalizeBaseURL
// can still reject them explicitly.
func SanitizeRawBaseURL(raw string) string {
	s := strings.NewReplacer(
		"\ufeff", "",
		"\u200b", "",
		"\u200c", "",
		"\u200d", "",
		"\r", "",
		"\n", "",
		"\t", "",
	).Replace(raw)
	s = strings.TrimSpace(s)
	for len(s) >= 2 {
		trimmed := trimSurroundingQuotes(s)
		if trimmed == s {
			break
		}
		s = strings.TrimSpace(trimmed)
	}
	if s == "" {
		return ""
	}

	s = strings.ReplaceAll(s, `\`, "/")
	s = strings.ReplaceAll(s, "：", ":")
	s = strings.ReplaceAll(s, "；", ";")
	s = strings.ReplaceAll(s, "。", ".")
	s = strings.ReplaceAll(s, "／", "/")

	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "https://"):
		s = "https://" + strings.TrimLeft(s[len("https://"):], "/")
	case strings.HasPrefix(lower, "http://"):
		s = "http://" + strings.TrimLeft(s[len("http://"):], "/")
	case strings.HasPrefix(lower, "ttps://"):
		s = "https://" + s[len("ttps://"):]
	case strings.HasPrefix(lower, "htps://"):
		s = "https://" + s[len("htps://"):]
	case strings.HasPrefix(lower, "htp://"):
		s = "http://" + s[len("htp://"):]
	case strings.HasPrefix(lower, "https;//"):
		s = "https://" + s[len("https;//"):]
	case strings.HasPrefix(lower, "http;//"):
		s = "http://" + s[len("http;//"):]
	case strings.HasPrefix(lower, "https//"):
		s = "https://" + s[len("https//"):]
	case strings.HasPrefix(lower, "http//"):
		s = "http://" + s[len("http//"):]
	case strings.HasPrefix(lower, "https:/"):
		s = "https://" + strings.TrimLeft(s[len("https:/"):], "/")
	case strings.HasPrefix(lower, "http:/"):
		s = "http://" + strings.TrimLeft(s[len("http:/"):], "/")
	case !strings.Contains(s, "://"):
		trimmed := strings.TrimLeft(s, "/")
		s = defaultSchemeForHostlessURL(trimmed)
	}

	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return s
	}
	if hasEmbeddedCredentials(s) {
		return s
	}

	// Preserve query/fragment untouched so NormalizeBaseURL rejects them explicitly.
	suffixIdx := strings.IndexAny(rest, "?#")
	mainPart := rest
	tailPart := ""
	if suffixIdx >= 0 {
		mainPart = rest[:suffixIdx]
		tailPart = rest[suffixIdx:]
	}

	slashIdx := strings.IndexByte(mainPart, '/')
	if slashIdx < 0 {
		return scheme + "://" + mainPart + tailPart
	}
	authority := mainPart[:slashIdx]
	pathPart := mainPart[slashIdx:]

	for strings.Contains(pathPart, "//") {
		pathPart = strings.ReplaceAll(pathPart, "//", "/")
	}
	pathPart = strings.TrimRight(pathPart, "/")

	for {
		lp := strings.ToLower(pathPart)
		idx := strings.Index(lp, "/v1/v1")
		if idx < 0 {
			break
		}
		after := idx + len("/v1/v1")
		if after == len(pathPart) || pathPart[after] == '/' {
			pathPart = pathPart[:idx] + "/v1" + pathPart[after:]
			continue
		}
		break
	}

	lp := strings.ToLower(pathPart)
	for _, ep := range knownEndpointSuffixes {
		if strings.HasSuffix(lp, ep.suffix) {
			pathPart = pathPart[:len(pathPart)-len(ep.suffix)] + ep.replacement
			break
		}
	}
	pathPart = strings.TrimRight(pathPart, "/")
	if strings.HasSuffix(strings.ToLower(pathPart), "/v1") {
		pathPart = pathPart[:len(pathPart)-3] + "/v1"
	}

	return scheme + "://" + authority + pathPart + tailPart
}

func defaultSchemeForHostlessURL(rest string) string {
	if rest == "" {
		return ""
	}
	if rest == "::1" || strings.HasPrefix(rest, "::1/") || strings.HasPrefix(rest, "::1?") || strings.HasPrefix(rest, "::1#") {
		return "http://[::1]" + rest[len("::1"):]
	}
	authority := rest
	if idx := strings.IndexAny(authority, "/?#"); idx >= 0 {
		authority = authority[:idx]
	}
	host := authority
	if strings.HasPrefix(host, "[") {
		if end := strings.IndexByte(host, ']'); end > 0 {
			host = host[1:end]
		}
	} else if h, _, err := net.SplitHostPort(authority); err == nil {
		host = h
	}
	if isLocalOrPrivateHost(host) {
		return "http://" + rest
	}
	return "https://" + rest
}

func isLocalOrPrivateHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(h)
	if err != nil {
		return false
	}
	unmapped := addr.Unmap().WithZone("")
	return unmapped.IsLoopback() || unmapped.IsPrivate() || unmapped.IsLinkLocalUnicast() || cgnatPrefix.Contains(unmapped)
}

func trimSurroundingQuotes(s string) string {
	pairs := [][2]string{
		{`"`, `"`},
		{`'`, `'`},
		{"`", "`"},
		{"“", "”"},
		{"‘", "’"},
	}
	for _, p := range pairs {
		if strings.HasPrefix(s, p[0]) && strings.HasSuffix(s, p[1]) && len(s) >= len(p[0])+len(p[1]) {
			return s[len(p[0]) : len(s)-len(p[1])]
		}
	}
	return s
}

func isBaseURLCorrected(rawInput, resolved string) bool {
	rawTrim := strings.TrimRight(strings.TrimSpace(rawInput), "/")
	resTrim := strings.TrimRight(strings.TrimSpace(resolved), "/")
	return rawTrim != "" && resTrim != "" && rawTrim != resTrim
}

// NormalizeBaseURL sanitizes common typos, trims spaces and trailing slashes,
// rejects embedded userinfo credentials, canonicalizes trailing "/V1" -> "/v1",
// and validates scheme/host.
func NormalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(SanitizeRawBaseURL(raw), "/")
	if trimmed == "" {
		return "", &ui.UserError{
			Title: i18n.T("接口地址（BaseURL）不能为空", "Base URL cannot be empty"),
			Cause: i18n.T("未输入 API 接口地址。", "No API base URL was provided."),
			Fix:   []string{i18n.T("请输入以 https:// 开头的接口地址，例如 https://api.example.com/v1。", "Enter a base URL starting with https://, for example https://api.example.com/v1.")},
		}
	}
	if hasEmbeddedCredentials(trimmed) {
		return "", embeddedCredentialsError(trimmed)
	}

	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		safeRaw := redact.ScrubText(redact.StripURLCredentials(raw))
		return "", &ui.UserError{
			Title: i18n.T("接口地址格式不正确", "Invalid base URL format"),
			Cause: i18n.Tf("无法识别地址 %q。", "Unable to parse URL %q.", safeRaw),
			Fix:   []string{i18n.T("请填写完整的 http:// 或 https:// 地址，例如 https://api.example.com/v1。", "Enter a complete http:// or https:// URL, for example https://api.example.com/v1.")},
		}
	}
	if u.User != nil {
		return "", embeddedCredentialsError(trimmed)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(trimmed, "#") {
		return "", &ui.UserError{
			Title: i18n.T("接口地址格式不正确", "Invalid base URL format"),
			Cause: i18n.T("接口地址（BaseURL）不应包含查询参数（?）或锚点（#）。", "Base URL must not contain query parameters (?) or fragments (#)."),
			Fix:   []string{i18n.T("请去掉地址中的 ?参数 或 #锚点，仅保留基础地址，例如 https://api.example.com/v1。", "Remove any ?query or #fragment and keep only the base URL, e.g. https://api.example.com/v1.")},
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
		Title: i18n.T("接口地址不允许包含账号密码", "Base URL must not contain embedded credentials"),
		Cause: i18n.Tf("检测到接口地址 %q 中内嵌了认证凭据（user:pass@）。", "Detected embedded credentials (user:pass@) in base URL %q.", safe),
		Fix: []string{
			i18n.T(
				"为防止凭据以明文写入配置文件，请去掉地址中的 user:pass@ 前缀，仅保留基础地址（如 https://api.example.com/v1）。",
				"To avoid writing credentials in plaintext to config files, remove the user:pass@ prefix and keep only the base URL (e.g. https://api.example.com/v1).",
			),
			i18n.T(
				"API Key 请通过专属密钥输入项或环境变量单独配置。",
				"Configure your API key separately via the API key prompt or environment variable.",
			),
		},
	}
}

// ClassifyBaseURLTransport classifies rawURL's transport security posture.
func ClassifyBaseURLTransport(rawURL string) BaseURLTransport {
	trimmed := SanitizeRawBaseURL(rawURL)
	if trimmed == "" {
		return TransportPublicPlaintextHTTP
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

// NormalizeGeminiBaseURL normalizes BaseURL and strips trailing "/v1beta/models", "/v1beta", or "/v1".
func NormalizeGeminiBaseURL(raw string) (string, error) {
	base, err := NormalizeBaseURL(raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(base)
	if err != nil {
		return base, nil
	}
	p := strings.TrimRight(u.Path, "/")
	low := strings.ToLower(p)
	for _, suffix := range []string{"/v1beta/models", "/v1beta", "/v1"} {
		if strings.HasSuffix(low, suffix) {
			u.Path = strings.TrimRight(p[:len(p)-len(suffix)], "/")
			return strings.TrimRight(u.String(), "/"), nil
		}
	}
	return base, nil
}

// CandidateBaseURLs returns ordered candidate URLs for OpenAI-compatible endpoints:
//   - Bare domain (no path): tries "<base>/v1" first (standard OpenAI/NewAPI), then "<base>".
//   - Path ending with "/v1": tries "<base>" first, then falls back to stripping "/v1".
//   - Custom subpath: tries "<base>" first, then falls back to appending "/v1".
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
		u2 := *u
		u2.Path = strings.TrimRight(p[:len(p)-3], "/")
		withoutV1 := strings.TrimRight(u2.String(), "/")
		if withoutV1 != "" && withoutV1 != base {
			return []string{base, withoutV1}
		}
		return []string{base}
	}
	return []string{base, base + "/v1"}
}

// ProbeModelsWithOptions validates an API key using zero-billing protocol probes:
//   - ProtocolOpenAIResponses: GET <base>/models + zero-token POST <base>/responses preflight
//   - ProtocolAnthropicMessages: adaptive x-api-key -> Bearer dual-auth across GET <base>/v1/models
//     and POST <base>/v1/messages/count_tokens.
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
		return probeAnthropicDualAuth(ctx, httpClient, opts, key)
	case ProtocolGeminiGenerateContent:
		return probeGeminiModels(ctx, httpClient, opts, key)
	case ProtocolOpenAIResponses:
		return probeOpenAIModelsAndResponses(ctx, httpClient, opts, key)
	default:
		return nil, fmt.Errorf(i18n.T("不支持的接口协议：%q", "unsupported API protocol: %q"), proto)
	}
}

func probeGeminiModels(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions, key string) (*ModelsResult, error) {
	base, err := NormalizeGeminiBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	meta := ProtocolMeta[ProtocolGeminiGenerateContent]
	selectFn := opts.SelectModel
	if selectFn == nil {
		selectFn = firstNonEmptyModel
	}
	fallback := strings.TrimSpace(opts.FallbackModel)
	if fallback == "" {
		fallback = meta.DefaultModel
	}

	endpoint := strings.TrimRight(base, "/") + meta.ModelsProbePath
	probeRes, proxyCfg, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
		HTTPClient:  httpClient,
		ProxyConfig: opts.ProxyConfig,
		Timeout:     defaultHTTPTimeout,
		Method:      http.MethodGet,
		Endpoint:    endpoint,
		Headers: map[string]string{
			"x-goog-api-key": key,
		},
		Secrets: []string{key},
	})
	if reqErr != nil {
		return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
	}
	if probeRes.StatusCode != http.StatusOK {
		if probeRes.StatusCode == http.StatusUnauthorized || probeRes.StatusCode == http.StatusForbidden {
			return nil, buildUnauthorizedError(probeRes.StatusCode, probeRes.ErrorMessage, probeRes.RequestID)
		}
		return nil, ClassifyHTTPError(probeRes.StatusCode, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{
			Endpoint: endpoint,
			DefaultFixes: []string{
				i18n.T("请确认地址为 Gemini 原生接口根路径（如 https://generativelanguage.googleapis.com，无需加 /v1beta）。", "Confirm the URL is a Gemini API root (e.g. https://generativelanguage.googleapis.com without /v1beta)."),
			},
		})
	}
	models, parseErr := parseGeminiModels(probeRes.Body)
	if parseErr != nil {
		return nil, &ui.UserError{
			Title: i18n.T("服务商返回了无法识别的 Gemini 模型列表", "Provider returned an unrecognized Gemini models list"),
			Cause: fmt.Sprintf("%s (%s)", endpoint, parseErr.Error()),
			Fix:   []string{i18n.T("请确认地址为 Gemini 原生接口根路径（如 https://generativelanguage.googleapis.com，无需加 /v1beta）。", "Confirm the URL is a Gemini API root (e.g. https://generativelanguage.googleapis.com without /v1beta).")},
		}
	}

	selected := strings.TrimSpace(opts.RequestedModel)
	if selected == "" {
		selected = selectFn(models)
	}
	if selected == "" {
		selected = fallback
	}
	return &ModelsResult{
		ResolvedBaseURL:         base,
		URLCorrected:            strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/") != base,
		AuthMode:                AuthModeXAPIKey,
		Models:                  models,
		SelectedModel:           selected,
		ModelsEndpointAvailable: true,
	}, nil
}

func parseGeminiModels(body []byte) ([]string, error) {
	var payload struct {
		Models []struct {
			Name                       string   `json:"name"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, errors.New("invalid gemini models payload")
	}
	var out []string
	seen := map[string]struct{}{}
	for _, m := range payload.Models {
		if len(m.SupportedGenerationMethods) > 0 {
			supportsGen := false
			for _, method := range m.SupportedGenerationMethods {
				if strings.EqualFold(strings.TrimSpace(method), "generateContent") {
					supportsGen = true
					break
				}
			}
			if !supportsGen {
				continue
			}
		}
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.Name), "models/"))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out, nil
}

func probeOpenAIModelsAndResponses(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions, key string) (*ModelsResult, error) {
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
	var (
		lastNotFound    bool
		lastBadSchema   error
		hadExplicitJSON bool
		firstRespErr    error
	)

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
		var (
			models      []string
			modelsAvail bool
			quotaLikely bool
		)

		switch {
		case status >= 200 && status < 300:
			parsed, ok := parseModelsListPayload(probeRes)
			if !ok {
				suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
				lastBadSchema = &ui.UserError{
					Title: i18n.T("服务商接口返回异常", "Unexpected response from provider API"),
					Cause: i18n.Tf(
						"请求 %s 返回 HTTP %d，但响应内容不是有效的 OpenAI 模型列表 JSON%s。",
						"Request to %s returned HTTP %d, but the response body is not a valid OpenAI models list JSON%s.",
						endpoint, status, suffix,
					),
					Fix: []string{
						i18n.T(
							"确认接口地址（BaseURL）填写正确（通常以 /v1 结尾），且未被登录页、网关错误页或代理拦截。",
							"Verify the base URL is correct (usually ending with /v1) and not intercepted by a login page, gateway error page, or proxy.",
						),
						i18n.T("检查 API Key 是否有效，或稍后重试。", "Check that your API key is valid, or try again later."),
					},
				}
				if probeRes.HasErrorPayload {
					hadExplicitJSON = true
					continue
				}
			} else {
				models = parsed
				modelsAvail = true
			}

		case (status == http.StatusPaymentRequired || status == http.StatusForbidden || status == http.StatusInternalServerError) && IsQuotaLikelyError(status, probeRes.ErrorMessage):
			quotaLikely = true

		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			return nil, buildUnauthorizedError(status, probeRes.ErrorMessage, probeRes.RequestID)

		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
			lastNotFound = true

		default:
			return nil, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{
				Endpoint: endpoint,
				DefaultFixes: []string{
					i18n.T("稍后重试，或检查服务商状态页是否正常运行。", "Try again later or check your provider's status page."),
					i18n.T("确认你填写的是 OpenAI 兼容接口地址（通常以 /v1 结尾）。", "Confirm you entered an OpenAI-compatible base URL (usually ending with /v1)."),
				},
			})
		}

		selected := strings.TrimSpace(opts.RequestedModel)
		if selected == "" && len(models) > 0 {
			selected = selectFn(models)
		}
		if selected == "" {
			selected = fallback
		}

		respVerified, routeMissing, respQuota, respErr := preflightOpenAIResponses(ctx, httpClient, opts.ProxyConfig, candidate, key, selected, models)
		if respErr == nil {
			return &ModelsResult{
				ResolvedBaseURL:         candidate,
				URLCorrected:            isBaseURLCorrected(opts.BaseURL, candidate),
				AuthMode:                AuthModeBearer,
				Models:                  models,
				SelectedModel:           selected,
				ModelsEndpointAvailable: modelsAvail,
				ResponsesVerified:       respVerified,
				QuotaLikely:             quotaLikely || respQuota,
			}, nil
		}
		if firstRespErr == nil {
			firstRespErr = respErr
		}
		if routeMissing {
			continue
		}
		return nil, respErr
	}

	if hadExplicitJSON && lastBadSchema != nil {
		return nil, lastBadSchema
	}
	if lastBadSchema != nil && !lastNotFound {
		return nil, lastBadSchema
	}
	if firstRespErr != nil {
		return nil, firstRespErr
	}
	return nil, errors.New(i18n.T("模型列表探测未返回有效结果", "models probe returned no valid result"))
}

func preflightOpenAIResponses(
	ctx context.Context,
	httpClient *http.Client,
	proxyOverride *netutil.ProxyConfig,
	resolvedBase, key, selectedModel string,
	models []string,
) (verified bool, routeMissing bool, quotaLikely bool, err error) {
	endpoint := strings.TrimRight(resolvedBase, "/") + ProtocolMeta[ProtocolOpenAIResponses].VerifyPath
	bodyBytes, _ := json.Marshal(map[string]any{"model": selectedModel})

	probeRes, proxyCfg, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
		HTTPClient:   httpClient,
		ProxyConfig:  proxyOverride,
		Timeout:      defaultHTTPTimeout,
		MaxBodyBytes: 64 << 10,
		Method:       http.MethodPost,
		Endpoint:     endpoint,
		Headers:      map[string]string{"Authorization": "Bearer " + key},
		Body:         bodyBytes,
		Secrets:      []string{key},
	})
	if reqErr != nil {
		return false, false, false, buildConnectError(endpoint, reqErr, key, proxyCfg)
	}

	status := probeRes.StatusCode
	suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
	lowerMsg := strings.ToLower(probeRes.ErrorMessage)

	switch {
	case (status == http.StatusPaymentRequired || status == http.StatusForbidden || status == http.StatusInternalServerError) && IsQuotaLikelyError(status, probeRes.ErrorMessage):
		return true, false, true, nil

	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return false, false, false, buildUnauthorizedError(status, probeRes.ErrorMessage, probeRes.RequestID)

	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		if isModelNotFoundMessage(lowerMsg) {
			return false, false, false, newUnsupportedModelError(ProtocolOpenAIResponses, resolvedBase, AuthModeBearer, selectedModel, models, status, endpoint, suffix)
		}
		return false, true, false, buildResponsesUnsupportedError(endpoint, status, suffix)

	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		if isModelNotFoundMessage(lowerMsg) {
			return false, false, false, newUnsupportedModelError(ProtocolOpenAIResponses, resolvedBase, AuthModeBearer, selectedModel, models, status, endpoint, suffix)
		}
		if IsAuthFailureMessage(lowerMsg) {
			return false, false, false, buildUnauthorizedError(http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID)
		}
		if strings.Contains(lowerMsg, "stream must be true") || strings.Contains(lowerMsg, "stream is required") || strings.Contains(lowerMsg, "only stream") {
			return true, false, false, nil
		}
		if trimmed := bytes.TrimSpace(probeRes.Body); len(trimmed) > 0 {
			var obj map[string]json.RawMessage
			if json.Unmarshal(trimmed, &obj) != nil || obj == nil {
				return false, true, false, buildResponsesUnsupportedError(endpoint, status, suffix)
			}
		}
		if strings.Contains(lowerMsg, "invalid url") || strings.Contains(lowerMsg, "not found") || strings.Contains(lowerMsg, "unsupported path") || strings.Contains(lowerMsg, "not implemented") {
			return false, true, false, buildResponsesUnsupportedError(endpoint, status, suffix)
		}
		// Missing "input" schema rejection proves /responses exists and auth passed with 0 tokens billed!
		return true, false, false, nil

	case status >= 200 && status < 300:
		if probeRes.HasErrorPayload {
			if IsQuotaLikelyError(status, probeRes.ErrorMessage) {
				return true, false, true, nil
			}
			if isModelNotFoundMessage(lowerMsg) {
				return false, false, false, newUnsupportedModelError(ProtocolOpenAIResponses, resolvedBase, AuthModeBearer, selectedModel, models, status, endpoint, suffix)
			}
			if IsAuthFailureMessage(lowerMsg) {
				return false, false, false, buildUnauthorizedError(http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID)
			}
			if strings.Contains(lowerMsg, "invalid url") || strings.Contains(lowerMsg, "not implemented") || strings.Contains(lowerMsg, "unsupported path") {
				return false, true, false, buildResponsesUnsupportedError(endpoint, status, suffix)
			}
			if strings.Contains(lowerMsg, "input") {
				return true, false, false, nil
			}
			return false, false, false, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{
				Endpoint:     endpoint,
				DefaultTitle: i18n.T("服务商 Responses 接口返回错误响应", "Provider Responses API returned an error payload"),
				DefaultFixes: []string{
					i18n.T("检查 API Key 是否有效、账户余额是否充足，以及当前接口是否正常支持 OpenAI Responses API。", "Verify your API key, account balance, and that this provider supports the OpenAI Responses API."),
				},
			})
		}
		if trimmed := bytes.TrimSpace(probeRes.Body); len(trimmed) > 0 {
			var obj map[string]json.RawMessage
			if json.Unmarshal(trimmed, &obj) != nil || obj == nil {
				if isSSE, hasValidSSE, hasSSEErr, sseErrMsg := InspectSSEStream(probeRes.ContentType, probeRes.Body, key); isSSE {
					if hasSSEErr {
						lowerSSE := strings.ToLower(sseErrMsg)
						if IsQuotaLikelyError(status, sseErrMsg) {
							return true, false, true, nil
						}
						if isModelNotFoundMessage(lowerSSE) {
							return false, false, false, newUnsupportedModelError(ProtocolOpenAIResponses, resolvedBase, AuthModeBearer, selectedModel, models, status, endpoint, FormatAPIErrorSuffix(sseErrMsg, probeRes.RequestID))
						}
						if IsAuthFailureMessage(lowerSSE) {
							return false, false, false, buildUnauthorizedError(http.StatusUnauthorized, sseErrMsg, probeRes.RequestID)
						}
						return false, true, false, buildResponsesUnsupportedError(endpoint, status, FormatAPIErrorSuffix(sseErrMsg, probeRes.RequestID))
					}
					if hasValidSSE {
						return true, false, false, nil
					}
				}
				return false, true, false, buildResponsesUnsupportedError(endpoint, status, suffix)
			}
		}
		return true, false, false, nil

	case status == http.StatusTooManyRequests:
		// 429 confirms route exists and auth was not 401/403/404.
		return true, false, false, nil

	case status == http.StatusServiceUnavailable:
		if isModelNotFoundMessage(lowerMsg) {
			return false, false, false, newUnsupportedModelError(ProtocolOpenAIResponses, resolvedBase, AuthModeBearer, selectedModel, models, status, endpoint, suffix)
		}
		return false, false, false, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{
			Endpoint:     endpoint,
			DefaultTitle: i18n.T("服务商 Responses 接口返回异常", "Unexpected response from provider Responses API"),
			DefaultFixes: []string{
				i18n.T("稍后重试，或检查服务商状态页是否正常运行。", "Try again later or check your provider's status page."),
				i18n.T("确认该服务商已正常开启 OpenAI Responses API（/v1/responses）。", "Confirm the provider has enabled the OpenAI Responses API (/v1/responses)."),
			},
		})

	default:
		return false, false, false, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{
			Endpoint:     endpoint,
			DefaultTitle: i18n.T("服务商 Responses 接口返回异常", "Unexpected response from provider Responses API"),
			DefaultFixes: []string{
				i18n.T("稍后重试，或检查服务商状态页是否正常运行。", "Try again later or check your provider's status page."),
				i18n.T("确认该服务商已正常开启 OpenAI Responses API（/v1/responses）。", "Confirm the provider has enabled the OpenAI Responses API (/v1/responses)."),
			},
		})
	}
}

func buildResponsesUnsupportedError(endpoint string, status int, suffix string) error {
	return &ui.UserError{
		Title: i18n.T("该服务商未开放 Codex CLI 必需的 Responses 接口", "Provider does not expose the Responses API required by Codex CLI"),
		Cause: i18n.Tf(
			"预检 %s 返回 HTTP %d%s（该中转接口可能仅支持旧版 /v1/chat/completions，未开放 /v1/responses）。",
			"Preflight to %s returned HTTP %d%s (this relay may only support legacy /v1/chat/completions and not /v1/responses).",
			endpoint, status, suffix,
		),
		Fix: []string{
			i18n.T(
				"请联系服务商确认或升级中转网关（如最新版 NewAPI）以开启 OpenAI Responses API（/v1/responses）。",
				"Ask your provider to enable the OpenAI Responses API (/v1/responses) or upgrade their gateway (e.g. latest NewAPI).",
			),
			i18n.T(
				"也可更换支持 Responses 协议的服务商，或改用 Claude Code 助手（agent-onboard --agent claude）。",
				"Alternatively, switch to a provider that supports the Responses API, or use Claude Code (agent-onboard --agent claude).",
			),
		},
	}
}

// IsAuthFailureMessage detects authentication/authorization error wording in
// lowercase upstream error messages (including HTTP 200 wrapped errors and 400/422 relays).
func IsAuthFailureMessage(lowerMsg string) bool {
	if lowerMsg == "" {
		return false
	}
	for _, pat := range []string{
		"unauthorized", "forbidden", "invalid api key", "incorrect api key",
		"invalid token", "missing authorization", "authorization header",
		"bearer", "x-api-key", "access denied", "authentication",
		"令牌", "密钥", "鉴权", "认证", "无权限",
	} {
		if strings.Contains(lowerMsg, pat) {
			return true
		}
	}
	return false
}

func isModelNotFoundMessage(lowerMsg string) bool {
	if lowerMsg == "" {
		return false
	}
	if strings.Contains(lowerMsg, "无可用渠道") || strings.Contains(lowerMsg, "模型不存在") || strings.Contains(lowerMsg, "no available channel") {
		return true
	}
	hasModelContext := strings.Contains(lowerMsg, "model") || strings.Contains(lowerMsg, "模型") || strings.Contains(lowerMsg, "channel")
	if !hasModelContext {
		return false
	}
	for _, pat := range []string{"not found", "does not exist", "not support", "unsupported", "invalid model", "unknown model", "不支持", "无权"} {
		if strings.Contains(lowerMsg, pat) {
			return true
		}
	}
	return false
}

func parseModelsListPayload(probeRes *JSONProbeResponse) ([]string, bool) {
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

func probeAnthropicDualAuth(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions, key string) (*ModelsResult, error) {
	base, err := NormalizeAnthropicBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	meta := ProtocolMeta[ProtocolAnthropicMessages]
	fallback := strings.TrimSpace(opts.FallbackModel)
	if fallback == "" {
		fallback = meta.DefaultModel
	}

	authOrder := []string{AuthModeXAPIKey, AuthModeBearer}
	if opts.AuthModeHint == AuthModeBearer {
		authOrder = []string{AuthModeBearer, AuthModeXAPIKey}
	} else if opts.AuthModeHint == AuthModeXAPIKey {
		authOrder = []string{AuthModeXAPIKey, AuthModeBearer}
	}

	makeHeaders := func(mode string) map[string]string {
		h := map[string]string{"anthropic-version": AnthropicVersion}
		if mode == AuthModeBearer {
			h["Authorization"] = "Bearer " + key
		} else {
			h["x-api-key"] = key
		}
		return h
	}

	// Step 1: Attempt GET <base>/v1/models with adaptive x-api-key -> Bearer fallback
	// so OneAPI/NewAPI & official Anthropic endpoints expose real available models.
	var (
		discoveredModels  []string
		preferredAuthMode string
		modelsListOK      bool
	)
	modelsEndpoint := strings.TrimRight(base, "/") + "/v1/models"
	for _, mode := range authOrder {
		res, _, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
			HTTPClient:   httpClient,
			ProxyConfig:  opts.ProxyConfig,
			Timeout:      defaultHTTPTimeout,
			MaxBodyBytes: 2 << 20,
			Method:       http.MethodGet,
			Endpoint:     modelsEndpoint,
			Headers:      makeHeaders(mode),
			Secrets:      []string{key},
		})
		if reqErr != nil {
			break
		}
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			if parsed, ok := parseModelsListPayload(res); ok && len(parsed) > 0 {
				discoveredModels = parsed
				preferredAuthMode = mode
				modelsListOK = true
				break
			}
			if res.HasErrorPayload {
				continue
			}
			break
		}
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			continue
		}
		if (res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity) && IsAuthFailureMessage(strings.ToLower(res.ErrorMessage)) {
			continue
		}
		break
	}

	probeModel := strings.TrimSpace(opts.RequestedModel)
	if probeModel == "" && len(discoveredModels) > 0 && opts.SelectModel != nil {
		probeModel = strings.TrimSpace(opts.SelectModel(discoveredModels))
	}
	if probeModel == "" {
		probeModel = fallback
	}

	// Order auth modes putting preferredAuthMode first WITHOUT dropping fallback,
	// because public unauthenticated /v1/models relays may still require Bearer on /v1/messages.
	ctAuthOrder := make([]string, 0, len(authOrder))
	if preferredAuthMode != "" {
		ctAuthOrder = append(ctAuthOrder, preferredAuthMode)
	}
	for _, m := range authOrder {
		if m != preferredAuthMode {
			ctAuthOrder = append(ctAuthOrder, m)
		}
	}

	// Step 2: Verify via POST <base>/v1/messages/count_tokens with dual-auth fallback.
	ctEndpoint := strings.TrimRight(base, "/") + meta.ModelsProbePath
	bodyBytes, err := json.Marshal(map[string]any{
		"model":    probeModel,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if err != nil {
		return nil, err
	}

	var lastUnauthStatus int
	var lastUnauthMsg, lastUnauthReqID string
	countTokensUnsupported := false

	for _, mode := range ctAuthOrder {
		probeRes, proxyCfg, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
			HTTPClient:   httpClient,
			ProxyConfig:  opts.ProxyConfig,
			Timeout:      defaultHTTPTimeout,
			MaxBodyBytes: 64 << 10,
			Method:       http.MethodPost,
			Endpoint:     ctEndpoint,
			Headers:      makeHeaders(mode),
			Body:         bodyBytes,
			Secrets:      []string{key},
		})
		if reqErr != nil {
			return nil, buildConnectError(ctEndpoint, reqErr, key, proxyCfg)
		}

		status := probeRes.StatusCode
		suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
		switch {
		case status >= 200 && status < 300:
			var obj map[string]json.RawMessage
			if probeRes.HasErrorPayload || json.Unmarshal(probeRes.Body, &obj) != nil || !hasNonNullField(obj, "input_tokens") {
				if !probeRes.HasErrorPayload {
					// Relay returned 2xx without count_tokens schema (e.g. empty 200); fall through to /v1/messages preflight.
					countTokensUnsupported = true
					break
				}
				lowerErr := strings.ToLower(probeRes.ErrorMessage)
				if isModelNotFoundMessage(lowerErr) {
					return nil, newUnsupportedModelError(ProtocolAnthropicMessages, base, mode, probeModel, discoveredModels, status, ctEndpoint, suffix)
				}
				if IsAuthFailureMessage(lowerErr) || strings.Contains(lowerErr, "401") || strings.Contains(lowerErr, "403") {
					lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID
					continue
				}
				if IsQuotaLikelyError(status, probeRes.ErrorMessage) {
					return &ModelsResult{
						ResolvedBaseURL:         base,
						URLCorrected:            isBaseURLCorrected(opts.BaseURL, base),
						AuthMode:                mode,
						Models:                  discoveredModels,
						SelectedModel:           probeModel,
						ModelsEndpointAvailable: modelsListOK,
						QuotaLikely:             true,
					}, nil
				}
				countTokensUnsupported = true
				continue
			}
			return &ModelsResult{
				ResolvedBaseURL:         base,
				URLCorrected:            isBaseURLCorrected(opts.BaseURL, base),
				AuthMode:                mode,
				Models:                  discoveredModels,
				SelectedModel:           probeModel,
				ModelsEndpointAvailable: true,
			}, nil

		case (status == http.StatusPaymentRequired || status == http.StatusForbidden || status == http.StatusInternalServerError) && IsQuotaLikelyError(status, probeRes.ErrorMessage):
			return &ModelsResult{
				ResolvedBaseURL:         base,
				URLCorrected:            isBaseURLCorrected(opts.BaseURL, base),
				AuthMode:                mode,
				Models:                  discoveredModels,
				SelectedModel:           probeModel,
				ModelsEndpointAvailable: modelsListOK,
				QuotaLikely:             true,
			}, nil

		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = status, probeRes.ErrorMessage, probeRes.RequestID
			continue

		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented:
			if isModelNotFoundMessage(strings.ToLower(probeRes.ErrorMessage)) {
				return nil, newUnsupportedModelError(ProtocolAnthropicMessages, base, mode, probeModel, discoveredModels, status, ctEndpoint, suffix)
			}
			countTokensUnsupported = true

		case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
			lowerMsg := strings.ToLower(probeRes.ErrorMessage)
			if isModelNotFoundMessage(lowerMsg) {
				return nil, newUnsupportedModelError(ProtocolAnthropicMessages, base, mode, probeModel, discoveredModels, status, ctEndpoint, suffix)
			}
			if IsAuthFailureMessage(lowerMsg) {
				lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID
				continue
			}
			countTokensUnsupported = true

		case status == http.StatusServiceUnavailable:
			if isModelNotFoundMessage(strings.ToLower(probeRes.ErrorMessage)) {
				return nil, newUnsupportedModelError(ProtocolAnthropicMessages, base, mode, probeModel, discoveredModels, status, ctEndpoint, suffix)
			}
			return nil, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{
				Endpoint: ctEndpoint,
				DefaultFixes: []string{
					i18n.T("稍后重试，或检查服务商状态页是否正常运行。", "Try again later or check your provider's status page."),
					i18n.T("确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址）。", "Confirm you entered an Anthropic Messages-compatible base URL (such as https://api.anthropic.com or your relay root URL)."),
				},
			})

		default:
			return nil, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{
				Endpoint: ctEndpoint,
				DefaultFixes: []string{
					i18n.T("稍后重试，或检查服务商状态页是否正常运行。", "Try again later or check your provider's status page."),
					i18n.T("确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址）。", "Confirm you entered an Anthropic Messages-compatible base URL (such as https://api.anthropic.com or your relay root URL)."),
				},
			})
		}
		if countTokensUnsupported {
			break
		}
	}

	// Step 3: When /v1/messages/count_tokens is not implemented (404/405, e.g. Zhipu GLM /
	// DeepSeek / MiniMax), run a zero-billing preflight on POST /v1/messages omitting the
	// required "messages" field to verify both API key validity and x-api-key vs Bearer auth.
	if countTokensUnsupported {
		msgEndpoint := strings.TrimRight(base, "/") + meta.VerifyPath
		preflightBody, _ := json.Marshal(map[string]any{"model": probeModel, "max_tokens": 1})
		for _, mode := range ctAuthOrder {
			probeRes, proxyCfg, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
				HTTPClient:   httpClient,
				ProxyConfig:  opts.ProxyConfig,
				Timeout:      defaultHTTPTimeout,
				MaxBodyBytes: 64 << 10,
				Method:       http.MethodPost,
				Endpoint:     msgEndpoint,
				Headers:      makeHeaders(mode),
				Body:         preflightBody,
				Secrets:      []string{key},
			})
			if reqErr != nil {
				return nil, buildConnectError(msgEndpoint, reqErr, key, proxyCfg)
			}
			status := probeRes.StatusCode
			suffix := FormatAPIErrorSuffix(probeRes.ErrorMessage, probeRes.RequestID)
			lowerMsg := strings.ToLower(probeRes.ErrorMessage)
			switch {
			case (status == http.StatusPaymentRequired || status == http.StatusForbidden || status == http.StatusInternalServerError) && IsQuotaLikelyError(status, probeRes.ErrorMessage):
				return &ModelsResult{
					ResolvedBaseURL: base, URLCorrected: isBaseURLCorrected(opts.BaseURL, base),
					AuthMode: mode, Models: discoveredModels,
					SelectedModel: probeModel, ModelsEndpointAvailable: modelsListOK,
					QuotaLikely: true,
				}, nil
			case status == http.StatusUnauthorized || status == http.StatusForbidden:
				lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = status, probeRes.ErrorMessage, probeRes.RequestID
				continue
			case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
				if isModelNotFoundMessage(lowerMsg) {
					return nil, newUnsupportedModelError(ProtocolAnthropicMessages, base, mode, probeModel, discoveredModels, status, msgEndpoint, suffix)
				}
				if IsAuthFailureMessage(lowerMsg) {
					lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID
					continue
				}
				trimmed := bytes.TrimSpace(probeRes.Body)
				var obj map[string]json.RawMessage
				if len(trimmed) == 0 || json.Unmarshal(trimmed, &obj) != nil || obj == nil {
					return nil, &ui.UserError{
						Title: i18n.T("服务商接口返回异常", "Unexpected response from provider API"),
						Cause: i18n.Tf(
							"预检 %s 返回 HTTP %d，但响应内容不是有效的 JSON%s。",
							"Preflight to %s returned HTTP %d, but the response body is not valid JSON%s.",
							msgEndpoint, status, suffix,
						),
						Fix: []string{i18n.T(
							"确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址），且未被登录页或代理拦截。",
							"Confirm you entered an Anthropic Messages-compatible base URL (e.g. https://api.anthropic.com or your relay root URL) and that it is not intercepted by a login page or proxy.",
						)},
					}
				}
				if strings.Contains(lowerMsg, "invalid url") || strings.Contains(lowerMsg, "not found") || strings.Contains(lowerMsg, "unsupported path") || strings.Contains(lowerMsg, "not implemented") {
					return nil, &ui.UserError{
						Title: i18n.T("该服务商未开放 Anthropic Messages 接口", "Provider does not expose the Anthropic Messages API"),
						Cause: i18n.Tf("预检 %s 返回 HTTP %d%s。", "Preflight to %s returned HTTP %d%s.", msgEndpoint, status, suffix),
						Fix: []string{i18n.T(
							"确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址）。",
							"Confirm you entered an Anthropic Messages-compatible base URL (such as https://api.anthropic.com or your relay root URL).",
						)},
					}
				}
				return &ModelsResult{
					ResolvedBaseURL: base, URLCorrected: isBaseURLCorrected(opts.BaseURL, base),
					AuthMode: mode, Models: discoveredModels,
					SelectedModel: probeModel, ModelsEndpointAvailable: modelsListOK,
				}, nil
			case status == http.StatusTooManyRequests || (status >= 200 && status < 300):
				if probeRes.HasErrorPayload {
					if IsQuotaLikelyError(status, probeRes.ErrorMessage) {
						return &ModelsResult{
							ResolvedBaseURL: base, URLCorrected: isBaseURLCorrected(opts.BaseURL, base),
							AuthMode: mode, Models: discoveredModels,
							SelectedModel: probeModel, ModelsEndpointAvailable: modelsListOK,
							QuotaLikely: true,
						}, nil
					}
					if isModelNotFoundMessage(lowerMsg) {
						return nil, newUnsupportedModelError(ProtocolAnthropicMessages, base, mode, probeModel, discoveredModels, status, msgEndpoint, suffix)
					}
					if IsAuthFailureMessage(lowerMsg) {
						lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID
						continue
					}
					if !strings.Contains(lowerMsg, "messages") {
						return nil, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{
							Endpoint: msgEndpoint,
							DefaultFixes: []string{
								i18n.T("检查 API Key 是否有效、账户余额是否充足，以及接口是否支持 Anthropic Messages 协议。", "Verify your API key, account balance, and Anthropic Messages compatibility."),
							},
						})
					}
				}
				if status >= 200 && status < 300 {
					if trimmed := bytes.TrimSpace(probeRes.Body); len(trimmed) > 0 {
						var obj map[string]json.RawMessage
						if json.Unmarshal(trimmed, &obj) != nil || obj == nil {
							return nil, &ui.UserError{
								Title: i18n.T("服务商接口返回异常", "Unexpected response from provider API"),
								Cause: i18n.Tf(
									"预检 %s 返回 HTTP %d，但响应内容不是有效的 JSON%s。",
									"Preflight to %s returned HTTP %d, but the response body is not valid JSON%s.",
									msgEndpoint, status, suffix,
								),
								Fix: []string{i18n.T(
									"确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址），且未被登录页或代理拦截。",
									"Confirm you entered an Anthropic Messages-compatible base URL (e.g. https://api.anthropic.com or your relay root URL) and that it is not intercepted by a login page or proxy.",
								)},
							}
						}
					}
				}
				return &ModelsResult{
					ResolvedBaseURL: base, URLCorrected: isBaseURLCorrected(opts.BaseURL, base),
					AuthMode: mode, Models: discoveredModels,
					SelectedModel: probeModel, ModelsEndpointAvailable: modelsListOK,
				}, nil
			case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
				if isModelNotFoundMessage(lowerMsg) {
					return nil, newUnsupportedModelError(ProtocolAnthropicMessages, base, mode, probeModel, discoveredModels, status, msgEndpoint, suffix)
				}
				return nil, &ui.UserError{
					Title: i18n.T("该服务商未开放 Anthropic Messages 接口", "Provider does not expose the Anthropic Messages API"),
					Cause: i18n.Tf("预检 %s 返回 HTTP %d%s。", "Preflight to %s returned HTTP %d%s.", msgEndpoint, status, suffix),
					Fix: []string{i18n.T(
						"确认你填写的是 Anthropic Messages 兼容接口地址（如 https://api.anthropic.com 或中转根地址）。",
						"Confirm you entered an Anthropic Messages-compatible base URL (such as https://api.anthropic.com or your relay root URL).",
					)},
				}
			case status == http.StatusServiceUnavailable:
				if isModelNotFoundMessage(lowerMsg) {
					return nil, newUnsupportedModelError(ProtocolAnthropicMessages, base, mode, probeModel, discoveredModels, status, msgEndpoint, suffix)
				}
				return nil, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{Endpoint: msgEndpoint})
			default:
				return nil, ClassifyHTTPError(status, probeRes.ErrorMessage, probeRes.RequestID, HTTPErrorOptions{Endpoint: msgEndpoint})
			}
		}
	}

	if lastUnauthStatus != 0 {
		return nil, buildUnauthorizedError(lastUnauthStatus, lastUnauthMsg, lastUnauthReqID)
	}
	return nil, errors.New(i18n.T("Anthropic 接口校验未返回有效结果", "Anthropic API probe returned no valid result"))
}

func newUnsupportedModelError(proto Protocol, base, authMode, model string, models []string, status int, endpoint, suffix string) *UnsupportedModelError {
	return &UnsupportedModelError{
		Protocol:        proto,
		ResolvedBaseURL: base,
		AuthMode:        authMode,
		RejectedModel:   model,
		Models:          models,
		StatusCode:      status,
		Endpoint:        endpoint,
		Suffix:          suffix,
	}
}

func buildConnectError(endpoint string, reqErr error, key string, proxyCfg netutil.ProxyConfig) error {
	return BuildNetworkUserError(
		i18n.T("无法连接到接口地址", "Unable to connect to API endpoint"),
		endpoint,
		reqErr,
		proxyCfg,
		[]string{
			i18n.T("检查接口地址（BaseURL）是否拼写正确。", "Check that the base URL is spelled correctly."),
			i18n.T("检查本机网络是否通畅，或该服务商地址是否需要特定网络环境。", "Check your network connection or whether this provider requires a specific network/proxy."),
		},
		key,
	)
}

func buildUnauthorizedError(status int, errMsg, reqID string) error {
	return ClassifyHTTPError(status, errMsg, reqID, HTTPErrorOptions{})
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
