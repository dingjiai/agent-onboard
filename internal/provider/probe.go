package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const maxSanitizedAPIErrorRunes = 300

// ProtocolSpec describes declarative wire metadata for an upstream LLM API protocol.
type ProtocolSpec struct {
	Protocol        Protocol
	DisplayName     string
	DefaultModel    string
	VerifyPath      string
	ModelsProbePath string
}

// ProtocolMeta maps supported Protocol identifiers to their wire metadata.
var ProtocolMeta = map[Protocol]ProtocolSpec{
	ProtocolOpenAIResponses: {
		Protocol:        ProtocolOpenAIResponses,
		DisplayName:     "OpenAI Responses API（/v1/responses）",
		DefaultModel:    "gpt-4o",
		VerifyPath:      "/responses",
		ModelsProbePath: "/models",
	},
	ProtocolAnthropicMessages: {
		Protocol:        ProtocolAnthropicMessages,
		DisplayName:     "Anthropic Messages API（/v1/messages）",
		DefaultModel:    "claude-sonnet-4-5",
		VerifyPath:      "/v1/messages",
		ModelsProbePath: "/v1/messages/count_tokens",
	},
}

// JSONProbeOptions configures a bounded, proxy-aware HTTP JSON probe request.
type JSONProbeOptions struct {
	HTTPClient   *http.Client
	ProxyConfig  *netutil.ProxyConfig
	Timeout      time.Duration
	MaxBodyBytes int64
	Method       string
	Endpoint     string
	Headers      map[string]string
	Body         []byte
	Secrets      []string
}

// JSONProbeResponse holds the bounded HTTP response and parsed error-envelope metadata.
type JSONProbeResponse struct {
	StatusCode      int
	ContentType     string
	Body            []byte
	RequestID       string
	Latency         time.Duration
	ProxyConfig     netutil.ProxyConfig
	HasErrorPayload bool
	ErrorMessage    string
}

// DoJSONProbe executes a single bounded HTTP JSON request, resolving proxy settings
// when HTTPClient is nil, scrubbing Request-ID, and catching HTTP 200 error envelopes.
func DoJSONProbe(ctx context.Context, opts JSONProbeOptions) (*JSONProbeResponse, netutil.ProxyConfig, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}
	maxBytes := opts.MaxBodyBytes
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	method := opts.Method
	if method == "" {
		method = http.MethodGet
	}

	var proxyCfg netutil.ProxyConfig
	if opts.ProxyConfig != nil {
		proxyCfg = *opts.ProxyConfig
	}
	client := opts.HTTPClient
	if client == nil {
		if opts.ProxyConfig == nil {
			proxyCfg = netutil.ResolveProxy(ctx)
		}
		client = netutil.NewHTTPClient(timeout, proxyCfg)
		if tr, ok := client.Transport.(*http.Transport); ok {
			defer tr.CloseIdleConnections()
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var bodyReader io.Reader
	if len(opts.Body) > 0 {
		bodyReader = bytes.NewReader(opts.Body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, opts.Endpoint, bodyReader)
	if err != nil {
		return nil, proxyCfg, err
	}
	req.Header.Set("Accept", "application/json")
	if len(opts.Body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range opts.Headers {
		req.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return nil, proxyCfg, err
	}
	defer resp.Body.Close()

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if readErr != nil {
		return nil, proxyCfg, readErr
	}

	reqID := redact.ExtractRequestID(resp.Header, opts.Secrets...)
	hasErr, errMsg := InspectJSONErrorPayload(data, opts.Secrets...)
	return &JSONProbeResponse{
		StatusCode:      resp.StatusCode,
		ContentType:     resp.Header.Get("Content-Type"),
		Body:            data,
		RequestID:       reqID,
		Latency:         time.Since(start),
		ProxyConfig:     proxyCfg,
		HasErrorPayload: hasErr,
		ErrorMessage:    errMsg,
	}, proxyCfg, nil
}

// InspectJSONErrorPayload detects upstream JSON error envelopes (`{"error": ...}`,
// `{"type": "error"}`, Cloudflare `{"success": false, "errors": [...]}`, or domestic
// gateway `{"code": 402, "msg": ...}`) and extracts a redacted, terminal-safe error message.
func InspectJSONErrorPayload(body []byte, secrets ...string) (hasError bool, message string) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return false, ""
	}
	if rawErr, ok := obj["error"]; ok && isTruthyJSONError(rawErr) {
		hasError = true
	}
	if rawType, ok := obj["type"]; ok {
		var t string
		if json.Unmarshal(rawType, &t) == nil && strings.EqualFold(strings.TrimSpace(t), "error") {
			hasError = true
		}
	}
	if rawSuccess, ok := obj["success"]; ok {
		var okBool bool
		if json.Unmarshal(rawSuccess, &okBool) == nil && !okBool {
			hasError = true
		}
	}
	if !hasError {
		if rawCode, ok := obj["code"]; ok {
			var numCode int
			if json.Unmarshal(rawCode, &numCode) == nil && numCode != 0 && (numCode < 200 || numCode >= 300) {
				_, hasData := obj["data"]
				_, hasOutput := obj["output"]
				_, hasContent := obj["content"]
				if !hasData && !hasOutput && !hasContent {
					hasError = true
				}
			}
		}
	}
	return hasError, sanitizeAPIErrorMessage(extractErrorText(obj), secrets...)
}

func isTruthyJSONError(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", "false", `""`, "{}", "[]":
		return false
	default:
		return true
	}
}

func extractErrorText(obj map[string]json.RawMessage) string {
	if rawErr, ok := obj["error"]; ok {
		var s string
		if json.Unmarshal(rawErr, &s) == nil && strings.TrimSpace(s) != "" {
			return s
		}
		var nested struct {
			Message string `json:"message"`
			Msg     string `json:"msg"`
			Type    string `json:"type"`
			Code    any    `json:"code"`
		}
		if json.Unmarshal(rawErr, &nested) == nil {
			for _, v := range []string{nested.Message, nested.Msg, nested.Type} {
				if strings.TrimSpace(v) != "" {
					return v
				}
			}
			if nested.Code != nil {
				return fmt.Sprint(nested.Code)
			}
		}
	}
	if rawErrors, ok := obj["errors"]; ok {
		var items []struct {
			Message string `json:"message"`
			Msg     string `json:"msg"`
		}
		if json.Unmarshal(rawErrors, &items) == nil {
			for _, it := range items {
				if s := strings.TrimSpace(it.Message); s != "" {
					return s
				}
				if s := strings.TrimSpace(it.Msg); s != "" {
					return s
				}
			}
		}
	}
	for _, field := range []string{"message", "msg", "detail"} {
		if rawVal, ok := obj[field]; ok {
			var s string
			if json.Unmarshal(rawVal, &s) == nil && strings.TrimSpace(s) != "" {
				return s
			}
		}
	}
	return ""
}

func sanitizeAPIErrorMessage(raw string, secrets ...string) string {
	s := stripANSIAndControls(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	scrubbed := strings.TrimSpace(redact.ScrubText(s, secrets...))
	runes := []rune(scrubbed)
	if len(runes) > maxSanitizedAPIErrorRunes {
		return string(runes[:maxSanitizedAPIErrorRunes-3]) + "..."
	}
	return scrubbed
}

func stripANSIAndControls(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) {
			if s[i+1] == '[' {
				i += 2
				for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
					i++
				}
				if i < len(s) {
					i++
				}
				continue
			}
			i += 2
			continue
		}
		r, width := utf8.DecodeRuneInString(s[i:])
		i += width
		if unicode.IsControl(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

type sanitizedTransportErr struct {
	msg   string
	inner error
}

func (e *sanitizedTransportErr) Error() string { return e.msg }

func (e *sanitizedTransportErr) Unwrap() error {
	if errors.Is(e.inner, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(e.inner, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return nil
}

// SanitizeTransportError scrubs caller secrets and strips terminal escape sequences.
func SanitizeTransportError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	return &sanitizedTransportErr{msg: sanitizeAPIErrorMessage(err.Error(), secrets...), inner: err}
}

// FormatAPIErrorSuffix formats a scrubbed upstream error message and optional Request-ID.
func FormatAPIErrorSuffix(message, requestID string) string {
	var b strings.Builder
	if msg := strings.TrimSpace(message); msg != "" {
		b.WriteString("：")
		b.WriteString(msg)
	}
	if reqID := strings.TrimSpace(requestID); reqID != "" {
		b.WriteString(fmt.Sprintf("（Request-ID: %s）", reqID))
	}
	return b.String()
}

// BuildNetworkUserError converts a transport error into a redacted, proxy-aware UserError.
func BuildNetworkUserError(title, endpoint string, reqErr error, proxyCfg netutil.ProxyConfig, fixes []string, secrets ...string) *ui.UserError {
	fix := append([]string(nil), fixes...)
	if _, hint := netutil.ClassifyNetworkError(reqErr, proxyCfg); hint != "" {
		fix = append([]string{hint}, fix...)
	}
	safeErr := SanitizeTransportError(reqErr, secrets...)
	return &ui.UserError{
		Title: title,
		Cause: fmt.Sprintf("请求 %s 失败：%v", redact.StripURLCredentials(endpoint), safeErr),
		Fix:   fix,
		Err:   safeErr,
	}
}

// HTTPErrorOptions configures how ClassifyHTTPError maps an upstream HTTP status into a UserError.
type HTTPErrorOptions struct {
	Endpoint      string
	Model         string
	ProtocolLabel string
	LiveProbe     bool
	DefaultTitle  string
	DefaultFixes  []string
}

// APIError wraps a user-facing HTTP/JSON probe failure with structured status
// and scrubbed upstream error metadata while preserving errors.As -> *ui.UserError.
type APIError struct {
	StatusCode      int
	UpstreamMessage string
	RequestID       string
	AuthMode        string
	UserErr         *ui.UserError
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.UserErr != nil {
		return e.UserErr.Error()
	}
	if e.UpstreamMessage != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.UpstreamMessage)
	}
	return fmt.Sprintf("HTTP %d", e.StatusCode)
}

func (e *APIError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.UserErr
}

// IsQuotaLikelyError reports whether an upstream HTTP status code or scrubbed
// error message indicates zero balance, exhausted quota, or billing arrears.
func IsQuotaLikelyError(statusCode int, upstreamMsg string) bool {
	if statusCode == http.StatusPaymentRequired {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(upstreamMsg))
	if lower == "" {
		return false
	}
	for _, kw := range []string{
		"insufficient_quota", "exceeded your current quota", "out of quota",
		"quota exhausted", "remaining quota", "balance", "credit", "billing", "arrear",
		"余额", "额度", "欠费", "预扣费", "充值", "资源包", "可用金额",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	if strings.Contains(lower, "quota exceeded") {
		for _, rl := range []string{"rate limit", "rpm", "tpm", "requests per minute", "too many requests", "concurrent"} {
			if strings.Contains(lower, rl) {
				return false
			}
		}
		return true
	}
	return false
}

// ClassifyHTTPAPIError maps an upstream HTTP status code and scrubbed error payload
// into a structured APIError whose Unwrap() returns the corresponding *ui.UserError.
func ClassifyHTTPAPIError(status int, errMsg, reqID string, opts HTTPErrorOptions) *APIError {
	return &APIError{
		StatusCode:      status,
		UpstreamMessage: strings.TrimSpace(errMsg),
		RequestID:       strings.TrimSpace(reqID),
		UserErr:         ClassifyHTTPError(status, errMsg, reqID, opts),
	}
}

// ClassifyHTTPError maps an upstream HTTP status code and scrubbed error payload into a UserError.
func ClassifyHTTPError(status int, errMsg, reqID string, opts HTTPErrorOptions) *ui.UserError {
	suffix := FormatAPIErrorSuffix(errMsg, reqID)
	if IsQuotaLikelyError(status, errMsg) {
		title := "账户余额或额度不足"
		if opts.LiveProbe {
			title = "真实验活失败：账户余额或额度不足"
		}
		return &ui.UserError{
			Title: title,
			Cause: fmt.Sprintf("服务商返回 HTTP %d%s", status, suffix),
			Fix: []string{
				"请登录服务商后台检查账户余额、资源包或预扣费设置（0 元/欠费会导致接口被拒）。",
				"充值或恢复额度后重试即可。",
			},
		}
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		if opts.LiveProbe {
			return &ui.UserError{
				Title: "真实验活失败：API Key 无效或无权限",
				Cause: fmt.Sprintf("服务商返回 HTTP %d%s", status, suffix),
				Fix:   []string{"运行 agent-onboard configure 重新核对并填写 API Key。", "确认该 Key 有权调用当前模型。"},
			}
		}
		return &ui.UserError{
			Title: "API Key 验证未通过",
			Cause: fmt.Sprintf("服务商返回 HTTP %d（认证失败或无访问权限）%s。", status, suffix),
			Fix:   []string{"检查 API Key 是否复制完整、是否已过期或被禁用。", "确认该 Key 与你填写的接口地址属于同一家服务商。"},
		}
	case http.StatusPaymentRequired, http.StatusTooManyRequests:
		if opts.LiveProbe {
			return &ui.UserError{
				Title: "真实验活失败：触发频率限制或限流",
				Cause: fmt.Sprintf("服务商返回 HTTP %d%s", status, suffix),
				Fix:   []string{"请稍等几秒后重新运行 agent-onboard verify。", "如持续触发限流，请检查服务商后台并发/RPM 限制。"},
			}
		}
		return &ui.UserError{
			Title: "服务商接口触发频率限制（HTTP 429）",
			Cause: fmt.Sprintf("请求 %s 返回 HTTP %d%s。", opts.Endpoint, status, suffix),
			Fix:   []string{"请稍等几秒后重试，或检查服务商后台并发/RPM 限流策略。"},
		}
	case http.StatusNotFound:
		if opts.LiveProbe {
			return &ui.UserError{
				Title: fmt.Sprintf("真实验活失败：模型或 %s 接口不可用", opts.Endpoint),
				Cause: fmt.Sprintf("服务商返回 HTTP 404（当前模型：%s）%s", opts.Model, suffix),
				Fix:   []string{fmt.Sprintf("确认该服务商支持所需的 %s。", opts.ProtocolLabel), "可使用 agent-onboard configure --model <模型名> 切换其他可用模型。"},
			}
		}
	}

	if opts.LiveProbe {
		return &ui.UserError{
			Title: fmt.Sprintf("真实验活失败（HTTP %d）", status),
			Cause: fmt.Sprintf("上游服务返回异常状态%s", suffix),
			Fix:   []string{"稍后重新运行 agent-onboard verify，或联系你的 API 服务商确认接口状态。"},
		}
	}
	title := opts.DefaultTitle
	if title == "" {
		title = "服务商接口返回异常"
	}
	fixes := opts.DefaultFixes
	if len(fixes) == 0 {
		fixes = []string{"稍后重试，或检查服务商状态页是否正常运行。"}
	}
	return &ui.UserError{
		Title: title,
		Cause: fmt.Sprintf("请求 %s 返回 HTTP %d%s。", opts.Endpoint, status, suffix),
		Fix:   fixes,
	}
}

// InspectSSEStream inspects a buffered HTTP response to determine whether it is an SSE stream,
// whether it contains a recognized non-error generation frame (ignoring heartbeat "ping" frames),
// and whether any data frame carries an upstream error payload.
func InspectSSEStream(contentType string, body []byte) (isSSE bool, hasValidFrame bool, hasError bool, errMsg string) {
	hasCT := strings.Contains(strings.ToLower(contentType), "text/event-stream")
	hasDataLine := false
	for _, rawLine := range strings.Split(string(body), "\n") {
		line := strings.TrimSpace(rawLine)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		hasDataLine = true
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		if hasErr, msg := InspectJSONErrorPayload([]byte(payload)); hasErr {
			return true, false, true, msg
		}
		var evt struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(payload), &evt) == nil {
			switch evt.Type {
			case "error", "response.failed":
				return true, false, true, "上游 SSE 返回错误事件（" + evt.Type + "）"
			case "response.created", "response.in_progress", "response.completed",
				"response.output_text.delta", "response.output_text.done",
				"message_start", "content_block_start", "content_block_delta",
				"message_delta", "message_stop":
				hasValidFrame = true
			}
		}
	}
	return hasCT || hasDataLine, hasValidFrame, false, ""
}
