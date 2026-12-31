package verify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestProbeResponsesAndAnthropicMessages(t *testing.T) {
	secret := "sk-verify-live-secret-123456789"
	bearerSecret := "zhipu-bearer-verify-secret-98765"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			if r.Header.Get("Authorization") != "Bearer "+secret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"resp_123","output_text":"你好"}`))
		case "/quota/v1/responses":
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient quota for ` + secret + `"}}`))
		case "/err200/v1/responses":
			w.Header().Set("X-Request-Id", "req-"+secret)
			_, _ = w.Write([]byte(`{"error":{"message":"fake 200 error"}}`))
		case "/v1/messages":
			if r.Header.Get("x-api-key") != secret || r.Header.Get("anthropic-version") != provider.AnthropicVersion {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"msg_456","content":[{"type":"text","text":"你好"}]}`))
		case "/bearer/v1/messages":
			if r.Header.Get("Authorization") != "Bearer "+bearerSecret || r.Header.Get("x-api-key") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"msg_bearer_789","content":[{"type":"text","text":"你好"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/v1", secret, "gpt-5.4-codex")
	if err != nil || res.ResponseID != "resp_123" || res.ReplyText != "你好" {
		t.Fatalf("ProbeResponses failed: res=%+v err=%v", res, err)
	}

	if _, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/quota/v1", secret, "gpt-5.4-codex"); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected scrubbed 402 error, got %v", err)
	}

	if _, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/err200/v1", secret, "gpt-5.4-codex"); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected HTTP 200 error envelope rejection without secret leak, got %v", err)
	}

	ares, err := ProbeAnthropicMessagesWithAuth(context.Background(), srv.Client(), srv.URL+"/v1", secret, "claude-sonnet-4-5", config.AuthModeXAPIKey)
	if err != nil || ares.ResponseID != "msg_456" || ares.ReplyText != "你好" {
		t.Fatalf("ProbeAnthropicMessagesWithAuth (x-api-key) failed: res=%+v err=%v", ares, err)
	}

	bres, err := ProbeAnthropicMessagesWithAuth(context.Background(), srv.Client(), srv.URL+"/bearer", bearerSecret, "glm-4.7", config.AuthModeBearer)
	if err != nil || bres.ResponseID != "msg_bearer_789" || bres.ReplyText != "你好" {
		t.Fatalf("ProbeAnthropicMessagesWithAuth (Bearer) failed: res=%+v err=%v", bres, err)
	}

	deadProxy := netutil.ProxyConfig{Mode: netutil.ProxyModeWinINETDead, ProbeTarget: "127.0.0.1:7890"}
	_, connErr := ProbeResponses(context.Background(), srv.Client(), "http://127.0.0.1:1/v1", secret, "gpt-4o", deadProxy)
	var ue *ui.UserError
	if !errors.As(connErr, &ue) || !strings.Contains(strings.Join(ue.Fix, " "), "127.0.0.1:7890") {
		t.Fatalf("expected dead WinINET proxy hint in UserError.Fix, got %+v", connErr)
	}
}

func TestProbeProtocolStrictnessAndAnthropicAuthFallback(t *testing.T) {
	secret := "sk-strict-probe-secret-123456"
	var gotMaxOutputTokens float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chat-compat/v1/responses":
			_, _ = w.Write([]byte(`{"id":"chatcmpl-123","object":"chat.completion","choices":[{"message":{"content":"hi"}}]}`))
		case "/bare-id/v1/responses":
			_, _ = w.Write([]byte(`{"id":"opaque-200-envelope","status":"ok"}`))
		case "/check-tokens/v1/responses":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if v, ok := body["max_output_tokens"].(float64); ok {
				gotMaxOutputTokens = v
			}
			_, _ = w.Write([]byte(`{"id":"resp_ok","object":"response","output":[{"content":[{"text":"你好"}]}]}`))
		case "/bare-id/v1/messages":
			_, _ = w.Write([]byte(`{"id":"opaque-200-envelope"}`))
		case "/bearer-fallback/v1/messages":
			if r.Header.Get("Authorization") == "Bearer "+secret {
				_, _ = w.Write([]byte(`{"id":"msg_ok","type":"message","content":[{"type":"text","text":"你好"}]}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Chat Completions mapped onto /v1/responses must be rejected explicitly.
	if _, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/chat-compat/v1", secret, "gpt-5-codex"); err == nil || !strings.Contains(err.Error(), "Chat Completions") {
		t.Fatalf("expected Chat Completions protocol mismatch error, got %v", err)
	}

	// 2. Bare {"id":...} without output/output_text/object="response" must be rejected.
	if _, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/bare-id/v1", secret, "gpt-5-codex"); err == nil {
		t.Fatalf("expected bare-id Responses envelope to be rejected")
	}

	// 3. ProbeResponses must send max_output_tokens >= 64 for reasoning models.
	res, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/check-tokens/v1", secret, "gpt-5-codex")
	if err != nil || res.ReplyText != "你好" {
		t.Fatalf("ProbeResponses valid object failed: res=%+v err=%v", res, err)
	}
	if gotMaxOutputTokens < 64 {
		t.Fatalf("max_output_tokens = %v, want >= 64", gotMaxOutputTokens)
	}

	// 4. Bare {"id":...} without content or type="message" must be rejected for Anthropic.
	if _, err := ProbeAnthropicMessagesWithAuth(context.Background(), srv.Client(), srv.URL+"/bare-id", secret, "claude-sonnet-4-5", config.AuthModeXAPIKey); err == nil {
		t.Fatalf("expected bare-id Anthropic envelope to be rejected")
	}

	// 5. Phase B x-api-key 401 automatically falls back to Bearer and records AuthModeBearer.
	fbRes, err := ProbeAnthropicMessagesWithAuth(context.Background(), srv.Client(), srv.URL+"/bearer-fallback", secret, "glm-4.7", config.AuthModeXAPIKey)
	if err != nil {
		t.Fatalf("expected Bearer fallback to succeed, got %v", err)
	}
	if fbRes.AuthMode != config.AuthModeBearer || fbRes.ReplyText != "你好" {
		t.Fatalf("unexpected fallback ProbeResult: %+v", fbRes)
	}

	// 6. SSE forced stream and "stream must be true" automatic retry.
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] != true {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"stream must be true"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"你\"}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"好\"}\n\ndata: [DONE]\n\n"))
	}))
	defer sseSrv.Close()

	sseRes, err := ProbeResponses(context.Background(), sseSrv.Client(), sseSrv.URL+"/v1", secret, "gpt-5-codex")
	if err != nil || sseRes.ReplyText != "你好" {
		t.Fatalf("SSE stream retry failed: res=%+v err=%v", sseRes, err)
	}

	// 7. SSE error frames and ping-only streams are rejected.
	if _, _, sseErr, _, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte("data: {\"type\":\"ping\"}\n\n")); ok || sseErr != "" {
		t.Fatalf("expected ping-only SSE to be rejected, got ok=%v err=%q", ok, sseErr)
	}
	if _, _, sseErr, _, ok := parseSSEReply(provider.ProtocolAnthropicMessages, []byte("data: {\"type\":\"error\",\"error\":{\"message\":\"rate limit\"}}\n\n")); ok || sseErr == "" {
		t.Fatalf("expected SSE error frame to be rejected, got ok=%v err=%q", ok, sseErr)
	}
	if _, _, sseErr, _, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte("data: {\"type\":\"response.failed\"}\n\n")); ok || sseErr == "" {
		t.Fatalf("expected SSE response.failed to be rejected, got ok=%v err=%q", ok, sseErr)
	}

	// 8. x-api-key 401 -> Bearer 402 preserves Bearer AuthMode and 402 quota error.
	quotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+secret {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"insufficient_quota"}}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key"}}`))
	}))
	defer quotaSrv.Close()

	_, qErr := ProbeAnthropicMessagesWithAuth(context.Background(), quotaSrv.Client(), quotaSrv.URL, secret, "claude-sonnet-4-5", config.AuthModeXAPIKey)
	var qAPIErr *provider.APIError
	if !errors.As(qErr, &qAPIErr) || qAPIErr.StatusCode != http.StatusPaymentRequired || qAPIErr.AuthMode != string(config.AuthModeBearer) {
		t.Fatalf("expected Bearer 402 error preserved, got %+v (err=%v)", qAPIErr, qErr)
	}

	// 9. Reverse Bearer -> x-api-key fallback on HTTP 200 wrapped auth error + SSE secret redaction.
	revSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("x-api-key") == secret {
			_, _ = w.Write([]byte(`{"id":"msg_rev","content":[{"type":"text","text":"你好"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":401,"msg":"无效的令牌，请使用 x-api-key"}`))
	}))
	defer revSrv.Close()
	revRes, revErr := ProbeAnthropicMessagesWithAuth(context.Background(), revSrv.Client(), revSrv.URL, secret, "claude-sonnet-4-5", config.AuthModeBearer)
	if revErr != nil || revRes == nil || revRes.AuthMode != config.AuthModeXAPIKey {
		t.Fatalf("expected Bearer -> x-api-key fallback on 200 wrapped auth error, got res=%+v err=%v", revRes, revErr)
	}
	if _, _, sseErr, _, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte(`data: {"type":"response.failed","response":{"error":{"code":"insufficient_quota","message":"quota for `+secret+`"}}}`+"\n\n"), secret); ok || !strings.Contains(sseErr, "quota") || strings.Contains(sseErr, secret) {
		t.Fatalf("expected nested response.failed details with secret redacted, got ok=%v err=%q", ok, sseErr)
	}
}

func TestProbeGeminiGenerateContentAndQuotaExhausted(t *testing.T) {
	const key = "AIzaSyGeminiVerifyKey012345678901234567"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != key {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1beta/models/gemini-2.5-pro:generateContent" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"responseId":"resp_1","candidates":[{"content":{"parts":[{"text":"OK"}]}}]}`))
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"RESOURCE_EXHAUSTED quota exceeded"}}`))
	}))
	defer srv.Close()

	res, err := ProbeGeminiGenerateContentWithAuth(context.Background(), srv.Client(), srv.URL+"/v1beta", key, "gemini-2.5-pro", config.AuthModeXAPIKey)
	if err != nil || res == nil || res.ReplyText != "OK" {
		t.Fatalf("ProbeGeminiGenerateContentWithAuth ok = (%+v, %v), want OK", res, err)
	}
	_, errQuota := ProbeGeminiGenerateContentWithAuth(context.Background(), srv.Client(), srv.URL, key, "gemini-2.5-flash", config.AuthModeXAPIKey)
	var apiErr *provider.APIError
	if !errors.As(errQuota, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 APIError, got %v", errQuota)
	}
}

func TestProbeReasoningBudgetsThoughtFilterAndTruncatedEmptyRejection(t *testing.T) {
	const secret = "sk-reasoning-probe-secret-123456"
	var gotOpenAIBudget, gotAnthropicBudget, gotGeminiBudget float64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/ok/v1/responses":
			gotOpenAIBudget, _ = body["max_output_tokens"].(float64)
			_, _ = w.Write([]byte(`{"id":"resp_ok","object":"response","status":"completed","output":[{"content":[{"text":"你好"}]}]}`))
		case "/ok/v1/messages":
			gotAnthropicBudget, _ = body["max_tokens"].(float64)
			_, _ = w.Write([]byte(`{"id":"msg_ok","type":"message","stop_reason":"end_turn","content":[{"type":"thinking","text":"internal"},{"type":"text","text":"你好"}]}`))
		case "/ok/v1beta/models/gemini-2.5-pro:generateContent":
			if genCfg, ok := body["generationConfig"].(map[string]any); ok {
				gotGeminiBudget, _ = genCfg["maxOutputTokens"].(float64)
			}
			_, _ = w.Write([]byte(`{"responseId":"gem_ok","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"internal chain of thought","thought":true},{"text":"OK"}]}}]}`))
		case "/trunc/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_trunc","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"reasoning","summary":[]}]}`))
		case "/trunc/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_trunc","type":"message","stop_reason":"max_tokens","content":[{"type":"thinking","text":"still thinking..."}]}`))
		case "/trunc/v1beta/models/gemini-2.5-pro:generateContent":
			_, _ = w.Write([]byte(`{"responseId":"gem_trunc","candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[{"text":"thinking only...","thought":true}]}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. All three protocols must send a 256-token output budget, and Gemini must filter thought:true parts.
	if res, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/ok/v1", secret, "o3"); err != nil || res.ReplyText != "你好" {
		t.Fatalf("ProbeResponses ok failed: res=%+v err=%v", res, err)
	}
	if res, err := ProbeAnthropicMessagesWithAuth(context.Background(), srv.Client(), srv.URL+"/ok", secret, "claude-opus-4-6", config.AuthModeXAPIKey); err != nil || res.ReplyText != "你好" {
		t.Fatalf("ProbeAnthropic ok failed: res=%+v err=%v", res, err)
	}
	if res, err := ProbeGeminiGenerateContentWithAuth(context.Background(), srv.Client(), srv.URL+"/ok", secret, "gemini-2.5-pro", config.AuthModeXAPIKey); err != nil || res.ReplyText != "OK" {
		t.Fatalf("ProbeGemini ok (thought filtered) failed: res=%+v err=%v", res, err)
	}
	if gotOpenAIBudget != 256 || gotAnthropicBudget != 256 || gotGeminiBudget != 256 {
		t.Fatalf("unexpected probe output budgets: openai=%v anthropic=%v gemini=%v (want all 256)", gotOpenAIBudget, gotAnthropicBudget, gotGeminiBudget)
	}

	// 2. Truncated empty replies across all three protocols must return explicit UserError (never "(valid response received)").
	for _, tc := range []struct {
		name string
		call func() (*ProbeResult, error)
		want string
	}{
		{"openai_incomplete_max_output_tokens", func() (*ProbeResult, error) {
			return ProbeResponses(context.Background(), srv.Client(), srv.URL+"/trunc/v1", secret, "o3")
		}, "max_output_tokens"},
		{"anthropic_stop_reason_max_tokens", func() (*ProbeResult, error) {
			return ProbeAnthropicMessagesWithAuth(context.Background(), srv.Client(), srv.URL+"/trunc", secret, "claude-opus-4-6", config.AuthModeXAPIKey)
		}, "max_tokens"},
		{"gemini_finish_reason_max_tokens_thought_only", func() (*ProbeResult, error) {
			return ProbeGeminiGenerateContentWithAuth(context.Background(), srv.Client(), srv.URL+"/trunc", secret, "gemini-2.5-pro", config.AuthModeXAPIKey)
		}, "MAX_TOKENS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.call()
			if err == nil {
				t.Fatalf("expected truncation error, got nil (res=%+v)", res)
			}
			var ue *ui.UserError
			if !errors.As(err, &ue) || !strings.Contains(ue.Cause, tc.want) {
				t.Fatalf("expected UserError mentioning %q, got %v", tc.want, err)
			}
		})
	}
}

func TestParseSSEReplyFiltersThinkingAndDetectsTruncation(t *testing.T) {
	// OpenAI SSE: reasoning deltas + response.incomplete must NOT leak reasoning text and must return truncReason.
	openaiTruncSSE := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_t1"}}`,
		`data: {"type":"response.reasoning_summary_text.delta","delta":"internal thought"}`,
		`data: {"type":"response.function_call_arguments.delta","delta":"{\"x\":1}"}`,
		`data: {"type":"response.incomplete","response":{"id":"resp_t1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`,
		"",
	}, "\n")
	if _, reply, sseErr, truncReason, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte(openaiTruncSSE)); !ok || sseErr != "" || reply != "" || truncReason != "max_output_tokens" {
		t.Fatalf("OpenAI reasoning-only incomplete SSE: got reply=%q sseErr=%q trunc=%q ok=%v", reply, sseErr, truncReason, ok)
	}

	// Anthropic SSE: thinking_delta + message_delta max_tokens must NOT leak thinking text and must return max_tokens.
	anthTruncSSE := strings.Join([]string{
		`data: {"type":"message_start","message":{"id":"msg_t1"}}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","text":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","text":"secret chain"}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`,
		"",
	}, "\n")
	if _, reply, sseErr, truncReason, ok := parseSSEReply(provider.ProtocolAnthropicMessages, []byte(anthTruncSSE)); !ok || sseErr != "" || reply != "" || truncReason != "max_tokens" {
		t.Fatalf("Anthropic thinking-only max_tokens SSE: got reply=%q sseErr=%q trunc=%q ok=%v", reply, sseErr, truncReason, ok)
	}

	// End-to-end ProbeResponses with SSE reasoning-only truncation returns explicit UserError.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(openaiTruncSSE))
	}))
	defer srv.Close()
	if res, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/v1", "sk-test", "o3"); err == nil {
		t.Fatalf("expected truncated empty SSE to fail, got res=%+v", res)
	}
}

func TestProbeGeminiGenerateContentWithAuthFallback(t *testing.T) {
	const key = "sk-gemini-dual-auth-test-key"
	bearerOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bearer required"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"responseId":"g1","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"OK"}]}}]}`))
	}))
	defer bearerOnly.Close()

	res, err := ProbeGeminiGenerateContentWithAuth(context.Background(), bearerOnly.Client(), bearerOnly.URL, key, "gemini-2.5-pro", config.AuthModeXAPIKey)
	if err != nil || res.AuthMode != config.AuthModeBearer || res.ReplyText != "OK" {
		t.Fatalf("x-goog-api-key->Bearer probe = (%+v, %v)", res, err)
	}

	xGoogOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != key || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"x-goog-api-key required"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"responseId":"g2","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"OK"}]}}]}`))
	}))
	defer xGoogOnly.Close()

	res2, err := ProbeGeminiGenerateContentWithAuth(context.Background(), xGoogOnly.Client(), xGoogOnly.URL, key, "gemini-2.5-pro", config.AuthModeBearer)
	if err != nil || res2.AuthMode != config.AuthModeXAPIKey || res2.ReplyText != "OK" {
		t.Fatalf("Bearer->x-goog-api-key probe = (%+v, %v)", res2, err)
	}
}

func TestProbeReplyTextStripsANSIAndScrubsSecrets(t *testing.T) {
	const envKey = "custom-codex-reply-env-secret-9988"
	const gskTok = "gsk_EchoedRelayToken123456"
	const splitKey = "sk-split-secret-123456"
	t.Setenv("CODEX_API_KEY", envKey)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := json.Marshal(map[string]any{
			"id":          "resp_ansi",
			"object":      "response",
			"output_text": "\x1b[32m你好\x1b[0m\x1b]52;c;YWJj\x07\nline2\r " + envKey + " " + gskTok + " sk-\x1b[0msplit-secret-123456",
		})
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	res, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/v1", splitKey, "gpt-5.4-codex")
	if err != nil {
		t.Fatalf("ProbeResponses: %v", err)
	}
	for _, leaked := range []string{"\x1b[", "\x1b]", "YWJj", "\r", envKey, gskTok, splitKey} {
		if strings.Contains(res.ReplyText, leaked) {
			t.Fatalf("ReplyText leaked %q: %q", leaked, res.ReplyText)
		}
	}
	if !strings.Contains(res.ReplyText, "你好\nline2") {
		t.Fatalf("ReplyText damaged legitimate multiline UTF-8 reply: %q", res.ReplyText)
	}
}

func TestParseSSEReplyAndProbeGeminiSSEStream(t *testing.T) {
	gemSSE := "data: {\"responseId\":\"gem-sse-1\",\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"internal reasoning\",\"thought\":true}]}}]}\n\n" +
		"data: {\"responseId\":\"gem-sse-1\",\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"你好\"},{\"text\":\"世界\"}]},\"finishReason\":\"STOP\"}]}\n\n"
	id, reply, sseErr, truncReason, ok := parseSSEReply(provider.ProtocolGeminiGenerateContent, []byte(gemSSE))
	if !ok || sseErr != "" || truncReason != "" || id != "gem-sse-1" || reply != "你好世界" {
		t.Fatalf("parseSSEReply(Gemini SSE) = (id=%q reply=%q err=%q trunc=%q ok=%v), want (gem-sse-1, 你好世界, \"\", \"\", true)", id, reply, sseErr, truncReason, ok)
	}

	gemTruncSSE := "data: {\"responseId\":\"gem-sse-2\",\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"thinking only\",\"thought\":true}]},\"finishReason\":\"MAX_TOKENS\"}]}\n\n"
	id2, reply2, sseErr2, truncReason2, ok2 := parseSSEReply(provider.ProtocolGeminiGenerateContent, []byte(gemTruncSSE))
	if !ok2 || sseErr2 != "" || id2 != "gem-sse-2" || reply2 != "" || truncReason2 != "MAX_TOKENS" {
		t.Fatalf("parseSSEReply(Gemini MAX_TOKENS SSE) = (id=%q reply=%q err=%q trunc=%q ok=%v)", id2, reply2, sseErr2, truncReason2, ok2)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(gemSSE))
	}))
	defer srv.Close()
	res, err := ProbeGeminiGenerateContentWithAuth(context.Background(), srv.Client(), srv.URL, "sk-gem-sse", "gemini-2.5-pro", config.AuthModeXAPIKey)
	if err != nil || res.ReplyText != "你好世界" {
		t.Fatalf("ProbeGeminiGenerateContentWithAuth(SSE) = (%+v, %v), want ReplyText=你好世界", res, err)
	}
}

func TestParseSSEReplyProtocolEdgeCasesAndErrorTypeRedaction(t *testing.T) {
	// 1. Anthropic empty delta.type: accepted for text block, ignored for thinking block.
	anthEmptyDeltaType := strings.Join([]string{
		`data: {"type":"message_start","message":{"id":"msg_e1"}}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","text":"leaked"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"text":"hidden"}}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":"你"}}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"text":"好"}}`,
		"",
	}, "\n")
	if id, reply, sseErr, _, ok := parseSSEReply(provider.ProtocolAnthropicMessages, []byte(anthEmptyDeltaType)); !ok || sseErr != "" || id != "msg_e1" || reply != "你好" {
		t.Fatalf("Anthropic empty delta.type = (id=%q reply=%q err=%q ok=%v), want (msg_e1, 你好, \"\", true)", id, reply, sseErr, ok)
	}
	if _, reply, sseErr, _, ok := parseSSEReply(provider.ProtocolAnthropicMessages, []byte("data: {\"delta\":{\"text\":\"bare\"}}\n\n")); !ok || sseErr != "" || reply != "bare" {
		t.Fatalf("Anthropic bare delta = (reply=%q err=%q ok=%v), want (bare, \"\", true)", reply, sseErr, ok)
	}

	// 2. OpenAI output_text.done, top-level output_text, bare string delta, and completed-as-incomplete.
	if _, reply, sseErr, _, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte("data: {\"type\":\"response.output_text.done\",\"text\":\"done-only\"}\n\n")); !ok || sseErr != "" || reply != "done-only" {
		t.Fatalf("OpenAI output_text.done = (reply=%q err=%q ok=%v)", reply, sseErr, ok)
	}
	if _, reply, sseErr, _, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte("data: {\"output_text\":\"top-level\"}\n\n")); !ok || sseErr != "" || reply != "top-level" {
		t.Fatalf("OpenAI top-level output_text = (reply=%q err=%q ok=%v)", reply, sseErr, ok)
	}
	if _, reply, sseErr, _, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte("data: {\"delta\":\"raw-delta\"}\n\n")); !ok || sseErr != "" || reply != "raw-delta" {
		t.Fatalf("OpenAI bare delta = (reply=%q err=%q ok=%v)", reply, sseErr, ok)
	}
	oaCompletedIncomplete := `data: {"type":"response.completed","response":{"id":"resp_ci","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}` + "\n\n"
	if id, reply, sseErr, trunc, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte(oaCompletedIncomplete)); !ok || sseErr != "" || id != "resp_ci" || reply != "" || trunc != "max_output_tokens" {
		t.Fatalf("OpenAI completed incomplete = (id=%q reply=%q err=%q trunc=%q ok=%v)", id, reply, sseErr, trunc, ok)
	}

	// 3. Cross-protocol SSE frame rejected.
	if _, _, sseErr, _, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte("data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_x\"}}\n\n")); ok || sseErr != "" {
		t.Fatalf("expected cross-protocol Anthropic frame rejected under OpenAI, got ok=%v err=%q", ok, sseErr)
	}

	// 4. Empty-message SSE error event scrubs secrets and strips ANSI from evt.Type.
	const secret = "sk-sse-type-secret-998877"
	errFrame := `data: {"error":{"code":""},"type":"\u001b[31mfatal-` + secret + `"}` + "\n\n"
	if _, _, sseErr, _, ok := parseSSEReply(provider.ProtocolOpenAIResponses, []byte(errFrame), secret); ok || sseErr == "" || strings.Contains(sseErr, secret) || strings.Contains(sseErr, "\x1b[") {
		t.Fatalf("expected redacted/ANSI-stripped SSEError, got ok=%v err=%q", ok, sseErr)
	}
}
