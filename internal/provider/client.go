package provider

import (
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

// ModelsResult captures the result of best-effort Stage A model discovery.
type ModelsResult struct {
	ResolvedBaseURL string
	URLCorrected    bool
	AuthMode        string
	Models          []string
	SelectedModel   string
}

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
		lp := asciiLower(pathPart)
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

	lp := asciiLower(pathPart)
	for _, ep := range knownEndpointSuffixes {
		if strings.HasSuffix(lp, ep.suffix) {
			pathPart = pathPart[:len(pathPart)-len(ep.suffix)] + ep.replacement
			break
		}
	}
	pathPart = strings.TrimRight(pathPart, "/")
	if strings.HasSuffix(asciiLower(pathPart), "/v1") {
		pathPart = pathPart[:len(pathPart)-3] + "/v1"
	}

	return scheme + "://" + authority + pathPart + tailPart
}

// asciiLower lowercases only ASCII A-Z so byte indices stay aligned with s.
func asciiLower(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			if b.Len() == 0 {
				b.Grow(len(s))
				b.WriteString(s[:i])
			}
			b.WriteByte(c + ('a' - 'A'))
		} else if b.Len() > 0 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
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

// NormalizeGeminiBaseURL normalizes BaseURL and strips pasted Gemini action endpoints
// (":generateContent" / ":streamGenerateContent") as well as repeated trailing
// "/v1beta/models", "/v1beta", or trailing "/v1".
func NormalizeGeminiBaseURL(raw string) (string, error) {
	base, err := NormalizeBaseURL(raw)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(base)
	if err != nil {
		return base, nil
	}
	origPath := strings.TrimRight(u.Path, "/")
	p := origPath
	low := asciiLower(p)
	if strings.HasSuffix(low, ":generatecontent") || strings.HasSuffix(low, ":streamgeneratecontent") {
		if idx := strings.LastIndex(low, "/models/"); idx >= 0 {
			p = strings.TrimRight(p[:idx], "/")
		} else if idx := strings.LastIndex(p, "/"); idx >= 0 {
			p = strings.TrimRight(p[:idx], "/")
		}
		low = asciiLower(p)
	}
	for {
		trimmed := false
		for _, suffix := range []string{"/v1beta/models", "/v1beta"} {
			if strings.HasSuffix(low, suffix) {
				p = strings.TrimRight(p[:len(p)-len(suffix)], "/")
				low = asciiLower(p)
				trimmed = true
				break
			}
		}
		if !trimmed {
			break
		}
	}
	if strings.HasSuffix(low, "/v1") {
		p = strings.TrimRight(p[:len(p)-3], "/")
	}
	if p != origPath {
		u.Path = p
		return strings.TrimRight(u.String(), "/"), nil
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

// ProbeModelsWithOptions performs best-effort Stage A model discovery via GET /models:
//   - ProtocolOpenAIResponses: GET <candidate>/models (Bearer) across CandidateBaseURLs
//   - ProtocolAnthropicMessages: GET <base>/v1/models with adaptive x-api-key <-> Bearer fallback
//   - ProtocolGeminiGenerateContent: GET <base>/v1beta/models (x-goog-api-key)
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
		return probeAnthropicModels(ctx, httpClient, opts, key)
	case ProtocolGeminiGenerateContent:
		return probeGeminiModels(ctx, httpClient, opts, key)
	case ProtocolOpenAIResponses:
		return probeOpenAIModels(ctx, httpClient, opts, key)
	default:
		return nil, fmt.Errorf(i18n.T("不支持的接口协议：%q", "unsupported API protocol: %q"), proto)
	}
}

func selectProbeModel(opts ProbeModelsOptions, models []string, defaultModel string) string {
	selected := strings.TrimSpace(opts.RequestedModel)
	if selected == "" && len(models) > 0 {
		if opts.SelectModel != nil {
			selected = strings.TrimSpace(opts.SelectModel(models))
		} else {
			selected = firstNonEmptyModel(models)
		}
	}
	if selected == "" {
		selected = strings.TrimSpace(opts.FallbackModel)
		if selected == "" {
			selected = defaultModel
		}
	}
	return selected
}

func probeGeminiModels(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions, key string) (*ModelsResult, error) {
	base, err := NormalizeGeminiBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	meta := ProtocolMeta[ProtocolGeminiGenerateContent]
	endpoint := strings.TrimRight(base, "/") + meta.ModelsProbePath

	authOrder := []string{AuthModeXAPIKey, AuthModeBearer}
	if opts.AuthModeHint == AuthModeBearer {
		authOrder = []string{AuthModeBearer, AuthModeXAPIKey}
	}
	makeHeaders := func(mode string) map[string]string {
		if mode == AuthModeBearer {
			return map[string]string{"Authorization": "Bearer " + key}
		}
		return map[string]string{"x-goog-api-key": key}
	}

	var (
		authFailures     int
		lastUnauthStatus int
		lastUnauthMsg    string
		lastUnauthReqID  string
		degradeMode      = authOrder[0]
	)
	for _, mode := range authOrder {
		probeRes, proxyCfg, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
			HTTPClient: httpClient, ProxyConfig: opts.ProxyConfig, Timeout: defaultHTTPTimeout,
			Method: http.MethodGet, Endpoint: endpoint, Headers: makeHeaders(mode),
			MaxBodyBytes: 2 << 20, Secrets: []string{key},
		})
		if reqErr != nil {
			return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
		}
		status := probeRes.StatusCode
		switch {
		case status >= 200 && status < 300:
			if !probeRes.HasErrorPayload {
				if models, parseErr := parseGeminiModels(probeRes.Body); parseErr == nil {
					return &ModelsResult{
						ResolvedBaseURL: base,
						URLCorrected:    isBaseURLCorrected(opts.BaseURL, base),
						AuthMode:        mode,
						Models:          models,
						SelectedModel:   selectProbeModel(opts, models, meta.DefaultModel),
					}, nil
				}
			}
			if probeRes.HasErrorPayload && !IsQuotaLikelyError(status, probeRes.ErrorMessage) && IsAuthFailureMessage(strings.ToLower(probeRes.ErrorMessage)) {
				authFailures++
				lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID
				continue
			}
			// 200 SPA HTML or non-auth payload: degrade cleanly to Stage B (:generateContent).
			degradeMode = mode
		case status == http.StatusUnauthorized || (status == http.StatusForbidden && !IsQuotaLikelyError(status, probeRes.ErrorMessage)):
			authFailures++
			lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = status, probeRes.ErrorMessage, probeRes.RequestID
			continue
		case (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) && !IsQuotaLikelyError(status, probeRes.ErrorMessage) && IsAuthFailureMessage(strings.ToLower(probeRes.ErrorMessage)):
			authFailures++
			lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID
			continue
		default:
			// 404/405/501/402/403-quota/429/5xx: degrade cleanly to Stage B (:generateContent).
			degradeMode = mode
		}
		break
	}
	if authFailures == len(authOrder) {
		return nil, buildUnauthorizedError(lastUnauthStatus, lastUnauthMsg, lastUnauthReqID)
	}
	return &ModelsResult{
		ResolvedBaseURL: base,
		URLCorrected:    isBaseURLCorrected(opts.BaseURL, base),
		AuthMode:        degradeMode,
		Models:          nil,
		SelectedModel:   selectProbeModel(opts, nil, meta.DefaultModel),
	}, nil
}

func parseGeminiModels(body []byte) ([]string, error) {
	var payload struct {
		Models []struct {
			Name                       string   `json:"name"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Models == nil {
		return nil, errors.New("invalid gemini models payload")
	}
	var out []string
	seen := map[string]struct{}{}
	for _, m := range payload.Models {
		if len(m.SupportedGenerationMethods) > 0 && !slicesContainsFold(m.SupportedGenerationMethods, "generateContent") {
			continue
		}
		if id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.Name), "models/")); id != "" {
			if _, dup := seen[id]; !dup {
				seen[id] = struct{}{}
				out = append(out, id)
			}
		}
	}
	return out, nil
}

func slicesContainsFold(list []string, target string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), target) {
			return true
		}
	}
	return false
}

func probeOpenAIModels(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions, key string) (*ModelsResult, error) {
	base, err := NormalizeBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	meta := ProtocolMeta[ProtocolOpenAIResponses]
	candidates := CandidateBaseURLs(base)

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
			if parsed, ok := parseModelsListPayload(probeRes); ok {
				return &ModelsResult{
					ResolvedBaseURL: candidate,
					URLCorrected:    isBaseURLCorrected(opts.BaseURL, candidate),
					AuthMode:        AuthModeBearer,
					Models:          parsed,
					SelectedModel:   selectProbeModel(opts, parsed, meta.DefaultModel),
				}, nil
			}
			if probeRes.HasErrorPayload && !IsQuotaLikelyError(status, probeRes.ErrorMessage) && IsAuthFailureMessage(strings.ToLower(probeRes.ErrorMessage)) {
				return nil, buildUnauthorizedError(http.StatusUnauthorized, probeRes.ErrorMessage, probeRes.RequestID)
			}
			continue

		case status == http.StatusUnauthorized || (status == http.StatusForbidden && !IsQuotaLikelyError(status, probeRes.ErrorMessage)):
			return nil, buildUnauthorizedError(status, probeRes.ErrorMessage, probeRes.RequestID)

		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented:
			continue

		default:
			break
		}
		break
	}

	resolved := candidates[0]
	return &ModelsResult{
		ResolvedBaseURL: resolved,
		URLCorrected:    isBaseURLCorrected(opts.BaseURL, resolved),
		AuthMode:        AuthModeBearer,
		Models:          nil,
		SelectedModel:   selectProbeModel(opts, nil, meta.DefaultModel),
	}, nil
}

// IsAuthFailureMessage detects authentication/authorization error wording in
// lowercase upstream error messages (including HTTP 200 wrapped errors and 400/422 relays).
func IsAuthFailureMessage(lowerMsg string) bool {
	if lowerMsg == "" {
		return false
	}
	for _, pat := range []string{
		"unauthorized", "forbidden", "invalid api key", "incorrect api key",
		"api key not valid", "api_key_invalid",
		"invalid token", "missing authorization", "authorization header",
		"bearer", "x-api-key", "x-goog-api-key", "access denied", "authentication",
		"令牌", "密钥", "鉴权", "认证", "无权限",
	} {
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

func probeAnthropicModels(ctx context.Context, httpClient *http.Client, opts ProbeModelsOptions, key string) (*ModelsResult, error) {
	base, err := NormalizeAnthropicBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}
	meta := ProtocolMeta[ProtocolAnthropicMessages]
	endpoint := strings.TrimRight(base, "/") + meta.ModelsProbePath

	authOrder := []string{AuthModeXAPIKey, AuthModeBearer}
	if opts.AuthModeHint == AuthModeBearer {
		authOrder = []string{AuthModeBearer, AuthModeXAPIKey}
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

	var (
		authFailures     int
		lastUnauthStatus int
		lastUnauthMsg    string
		lastUnauthReqID  string
		degradeMode      = authOrder[0]
	)
	for _, mode := range authOrder {
		degradeMode = mode
		res, proxyCfg, reqErr := DoJSONProbe(ctx, JSONProbeOptions{
			HTTPClient:   httpClient,
			ProxyConfig:  opts.ProxyConfig,
			Timeout:      defaultHTTPTimeout,
			MaxBodyBytes: 2 << 20,
			Method:       http.MethodGet,
			Endpoint:     endpoint,
			Headers:      makeHeaders(mode),
			Secrets:      []string{key},
		})
		if reqErr != nil {
			return nil, buildConnectError(endpoint, reqErr, key, proxyCfg)
		}

		status := res.StatusCode
		switch {
		case status >= 200 && status < 300:
			if parsed, ok := parseModelsListPayload(res); ok {
				return &ModelsResult{
					ResolvedBaseURL: base,
					URLCorrected:    isBaseURLCorrected(opts.BaseURL, base),
					AuthMode:        mode,
					Models:          parsed,
					SelectedModel:   selectProbeModel(opts, parsed, meta.DefaultModel),
				}, nil
			}
			if res.HasErrorPayload && !IsQuotaLikelyError(status, res.ErrorMessage) && IsAuthFailureMessage(strings.ToLower(res.ErrorMessage)) {
				authFailures++
				lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = http.StatusUnauthorized, res.ErrorMessage, res.RequestID
				continue
			}
			break

		case status == http.StatusUnauthorized || (status == http.StatusForbidden && !IsQuotaLikelyError(status, res.ErrorMessage)):
			authFailures++
			lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = status, res.ErrorMessage, res.RequestID
			continue

		case (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) && !IsQuotaLikelyError(status, res.ErrorMessage) && IsAuthFailureMessage(strings.ToLower(res.ErrorMessage)):
			authFailures++
			lastUnauthStatus, lastUnauthMsg, lastUnauthReqID = http.StatusUnauthorized, res.ErrorMessage, res.RequestID
			continue

		default:
			break
		}
		break
	}

	if authFailures == len(authOrder) {
		return nil, buildUnauthorizedError(lastUnauthStatus, lastUnauthMsg, lastUnauthReqID)
	}
	return &ModelsResult{
		ResolvedBaseURL: base,
		URLCorrected:    isBaseURLCorrected(opts.BaseURL, base),
		AuthMode:        degradeMode,
		Models:          nil,
		SelectedModel:   selectProbeModel(opts, nil, meta.DefaultModel),
	}, nil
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

func firstNonEmptyModel(models []string) string {
	for _, raw := range models {
		if id := strings.TrimSpace(raw); id != "" {
			return id
		}
	}
	return ""
}
