package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

const maxSanitizedAPIErrorRunes = 300

var reProbeANSIEscape = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-_])`)

// ProtocolSpec describes declarative wire metadata for an upstream LLM API protocol.
type ProtocolSpec struct {
	Protocol        Protocol
	DisplayName     string
	DefaultModel    string
	VerifyPath      string
	ModelsProbePath string
}

// ProtocolMeta maps supported Protocol identifiers to their wire metadata so
// provider and verify share a single declarative source of truth.
var ProtocolMeta = map[Protocol]ProtocolSpec{
	ProtocolOpenAIResponses: {
		Protocol:        ProtocolOpenAIResponses,
		DisplayName:     "OpenAI Responses API（/v1/responses）",
		DefaultModel:    FallbackCodexModel,
		VerifyPath:      "/responses",
		ModelsProbePath: "/models",
	},
	ProtocolAnthropicMessages: {
		Protocol:        ProtocolAnthropicMessages,
		DisplayName:     "Anthropic Messages API（/v1/messages）",
		DefaultModel:    FallbackClaudeModel,
		VerifyPath:      "/v1/messages",
		ModelsProbePath: "/v1/messages/count_tokens",
	},
}

// LookupProtocolMeta returns the ProtocolSpec registered for p.
func LookupProtocolMeta(p Protocol) (ProtocolSpec, bool) {
	spec, ok := ProtocolMeta[p]
	return spec, ok
}

// JSONProbeOptions configures a bounded, proxy-aware HTTP JSON probe request
// shared between free provider discovery and live agent verification.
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

// JSONProbeResponse holds the bounded HTTP response, sanitized Request-ID,
// and parsed JSON error-envelope status from DoJSONProbe.
type JSONProbeResponse struct {
	StatusCode      int
	Body            []byte
	RequestID       string
	Latency         time.Duration
	ProxyConfig     netutil.ProxyConfig
	HasErrorPayload bool
	ErrorMessage    string
}

// DoJSONProbe executes a single bounded HTTP JSON request, automatically resolving
// proxy settings when HTTPClient is nil, sanitizing upstream Request-Id / X-Request-Id
// headers, and detecting HTTP 200 error-envelope payloads (`NS-P1-7`).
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

// InspectJSONErrorPayload inspects a JSON response body for upstream error payloads
// (`{"error": ...}` with non-null/non-empty error or `{"type": "error"}`) and extracts
// a secret-scrubbed, terminal-safe diagnostic message (`NS-P1-7`).
func InspectJSONErrorPayload(body []byte, secrets ...string) (hasError bool, message string) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return false, ""
	}

	if rawErr, ok := obj["error"]; ok && isTruthyJSONErrorValue(rawErr) {
		hasError = true
	}
	if rawType, ok := obj["type"]; ok {
		var typeStr string
		if json.Unmarshal(rawType, &typeStr) == nil && strings.EqualFold(strings.TrimSpace(typeStr), "error") {
			hasError = true
		}
	}

	msg := extractRawErrorMessageFromMap(obj)
	return hasError, sanitizeAPIErrorMessage(msg, secrets...)
}

func isTruthyJSONErrorValue(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch string(trimmed) {
	case "null", "false", `""`, "{}", "[]":
		return false
	default:
		return true
	}
}

func extractRawErrorMessageFromMap(obj map[string]json.RawMessage) string {
	if rawErr, ok := obj["error"]; ok {
		var errStr string
		if json.Unmarshal(rawErr, &errStr) == nil && strings.TrimSpace(errStr) != "" {
			return errStr
		}
		var errObj struct {
			Message string `json:"message"`
			Msg     string `json:"msg"`
			Type    string `json:"type"`
			Code    any    `json:"code"`
		}
		if json.Unmarshal(rawErr, &errObj) == nil {
			if strings.TrimSpace(errObj.Message) != "" {
				return errObj.Message
			}
			if strings.TrimSpace(errObj.Msg) != "" {
				return errObj.Msg
			}
			if strings.TrimSpace(errObj.Type) != "" {
				return errObj.Type
			}
			if errObj.Code != nil {
				return fmt.Sprint(errObj.Code)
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
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	noANSI := reProbeANSIEscape.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(noANSI))
	for _, r := range noANSI {
		if unicode.IsControl(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	collapsed := strings.Join(strings.Fields(b.String()), " ")
	if collapsed == "" {
		return ""
	}
	scrubbed := strings.TrimSpace(redact.ScrubText(collapsed, secrets...))
	runes := []rune(scrubbed)
	if len(runes) > maxSanitizedAPIErrorRunes {
		return string(runes[:maxSanitizedAPIErrorRunes-3]) + "..."
	}
	return scrubbed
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

// SanitizeTransportError scrubs caller secrets and strips ANSI / terminal control
// sequences from a transport or body-read error before attaching it to ui.UserError.Err.
func SanitizeTransportError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	return &sanitizedTransportErr{
		msg:   sanitizeAPIErrorMessage(err.Error(), secrets...),
		inner: err,
	}
}

// FormatAPIErrorSuffix formats a scrubbed upstream error message and optional
// sanitized Request-ID into a concise Chinese diagnostic suffix.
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
