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

// LookupProtocolMeta returns the ProtocolSpec registered for p.
func LookupProtocolMeta(p Protocol) (ProtocolSpec, bool) {
	spec, ok := ProtocolMeta[p]
	return spec, ok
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
		Body:            data,
		RequestID:       reqID,
		Latency:         time.Since(start),
		ProxyConfig:     proxyCfg,
		HasErrorPayload: hasErr,
		ErrorMessage:    errMsg,
	}, proxyCfg, nil
}

// InspectJSONErrorPayload detects upstream JSON error envelopes (`{"error": ...}` or
// `{"type": "error"}`) and extracts a redacted, terminal-safe error message.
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
