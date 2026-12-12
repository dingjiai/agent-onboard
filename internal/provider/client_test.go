package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func probeModelsTest(ctx context.Context, httpClient *http.Client, rawBaseURL, apiKey string) (*ModelsResult, error) {
	return ProbeModelsWithOptions(ctx, httpClient, ProbeModelsOptions{
		Protocol: ProtocolOpenAIResponses,
		BaseURL:  rawBaseURL,
		APIKey:   apiKey,
	})
}

func TestNormalizeBaseURLCandidatesAndTransportClassification(t *testing.T) {
	got, err := NormalizeBaseURL("  api.example.com/V1/ ")
	if err != nil || got != "https://api.example.com/v1" {
		t.Fatalf("NormalizeBaseURL = %q, err=%v", got, err)
	}
	if cands := CandidateBaseURLs(got); len(cands) != 2 || cands[0] != "https://api.example.com/v1" || cands[1] != "https://api.example.com" {
		t.Fatalf("unexpected CandidateBaseURLs: %v", cands)
	}
	anth, err := NormalizeAnthropicBaseURL("https://relay.example.com/V1/")
	if err != nil || anth != "https://relay.example.com" {
		t.Fatalf("NormalizeAnthropicBaseURL = %q, err=%v", anth, err)
	}

	for _, bad := range []string{
		"https://api.example.com/v1?key=1",
		"https://api.example.com/v1#frag",
		"https://user:superSecretPass@api.example.com/v1",
		"https://user:pa/ssSecret@api.example.com/v1",
	} {
		_, err := NormalizeBaseURL(bad)
		if err == nil || strings.Contains(err.Error(), "Secret") {
			t.Fatalf("expected clean redacted error for %q, got %v", bad, err)
		}
	}

	cases := []struct {
		url  string
		want BaseURLTransport
	}{
		{"https://api.openai.com/v1", TransportHTTPS},
		{"api.openai.com", TransportHTTPS},
		{"http://localhost:11434/v1", TransportLoopbackHTTP},
		{"http://127.0.0.1:8000", TransportLoopbackHTTP},
		{"http://[::1]:8000", TransportLoopbackHTTP},
		{"http://192.168.1.20:8000", TransportPrivateHTTP},
		{"http://100.100.10.5:8000", TransportPrivateHTTP},
		{"http://[fd00::1]:8000", TransportPrivateHTTP},
		{"http://8.8.8.8:8000", TransportPublicPlaintextHTTP},
		{"http://relay.example.com/v1", TransportPublicPlaintextHTTP},
	}
	for _, tc := range cases {
		if got := ClassifyBaseURLTransport(tc.url); got != tc.want {
			t.Fatalf("ClassifyBaseURLTransport(%q) = %q, want %q", tc.url, got, tc.want)
		}
	}
}

func TestProbeModelsOpenAIAndAnthropicCountTokens(t *testing.T) {
	key := "sk-provider-secret-1234567890"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+key && r.Header.Get("x-api-key") != key {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"bad key ` + key + `"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"},{"id":"gpt-4o"},{"id":"claude-sonnet-4-5"}]}`))
		case "/v1/responses", "/nomodels/responses", "/nomodels/v1/responses":
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid bearer key"}}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Missing required parameter: 'input'."}}`))
		case "/err200/v1/models":
			_, _ = w.Write([]byte(`{"error":{"message":"upstream quota exceeded"}}`))
		case "/nomodels/v1/models", "/nomodels/models":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/messages/count_tokens":
			if r.Header.Get("x-api-key") != key || r.Header.Get("anthropic-version") != AnthropicVersion {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"input_tokens":12}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := probeModelsTest(context.Background(), srv.Client(), srv.URL, key)
	if err != nil || !res.ModelsEndpointAvailable || res.ResolvedBaseURL != srv.URL+"/v1" || res.SelectedModel != "gpt-5.4-codex" {
		t.Fatalf("ProbeModels unexpected: res=%+v err=%v", res, err)
	}

	if _, err := probeModelsTest(context.Background(), srv.Client(), srv.URL, "sk-wrong-key-99999999"); err == nil || strings.Contains(err.Error(), "sk-wrong-key-99999999") {
		t.Fatalf("expected redacted 401 error, got %v", err)
	}

	if _, err := probeModelsTest(context.Background(), srv.Client(), srv.URL+"/err200", key); err == nil {
		t.Fatalf("expected HTTP 200 error envelope to fail")
	}

	fb, err := probeModelsTest(context.Background(), srv.Client(), srv.URL+"/nomodels", key)
	if err != nil || fb.ModelsEndpointAvailable {
		t.Fatalf("expected 404 /models graceful fallback when /responses works, got res=%+v err=%v", fb, err)
	}

	ares, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  srv.URL + "/v1",
		APIKey:   key,
	})
	if err != nil || !ares.ModelsEndpointAvailable || ares.ResolvedBaseURL != srv.URL || ares.AuthMode != AuthModeXAPIKey {
		t.Fatalf("Anthropic count_tokens failed: res=%+v err=%v", ares, err)
	}

	deadProxy := netutil.ProxyConfig{Mode: netutil.ProxyModeWinINETDead, ProbeTarget: "127.0.0.1:7890"}
	_, connErr := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol:    ProtocolOpenAIResponses,
		BaseURL:     "http://127.0.0.1:1",
		APIKey:      key,
		ProxyConfig: &deadProxy,
	})
	var ue *ui.UserError
	if !errors.As(connErr, &ue) || !strings.Contains(strings.Join(ue.Fix, " "), "127.0.0.1:7890") {
		t.Fatalf("expected dead WinINET proxy hint in UserError.Fix, got %+v", connErr)
	}
}

func TestWave4ClaudeBearerFallbackAndUnsupportedModelError(t *testing.T) {
	bearerToken := "zhipu-or-newapi-bearer-secret-8899"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bearer-relay/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+bearerToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"Bearer token required"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-chat"},{"id":"glm-4.7"}]}`))
		case "/bearer-relay/v1/messages/count_tokens":
			if r.Header.Get("Authorization") != "Bearer "+bearerToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Model != "glm-4.7" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"model not supported"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"input_tokens":8}`))

		case "/domestic-nomodels/v1/models":
			w.WriteHeader(http.StatusNotFound)
		case "/domestic-nomodels/v1/messages/count_tokens":
			if r.Header.Get("Authorization") != "Bearer "+bearerToken {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Model == "claude-sonnet-4-5" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":{"message":"model claude-sonnet-4-5 does not exist"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"input_tokens":6}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  srv.URL + "/bearer-relay",
		APIKey:   bearerToken,
		SelectModel: func(_ []string) string {
			return "glm-4.7"
		},
	})
	if err != nil {
		t.Fatalf("Bearer relay probe failed: %v", err)
	}
	if res.AuthMode != AuthModeBearer || res.SelectedModel != "glm-4.7" || len(res.Models) != 2 {
		t.Fatalf("unexpected Bearer relay probe result: %+v", res)
	}

	_, err = ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  srv.URL + "/domestic-nomodels",
		APIKey:   bearerToken,
	})
	var unsupported *UnsupportedModelError
	if !errors.As(err, &unsupported) {
		t.Fatalf("expected *UnsupportedModelError on 422 model rejection, got %T (%v)", err, err)
	}
	if unsupported.AuthMode != AuthModeBearer || unsupported.RejectedModel != "claude-sonnet-4-5" {
		t.Fatalf("unexpected UnsupportedModelError metadata: %+v", unsupported)
	}
}

func TestWave4CodexResponsesPreflightCatchesChatOnlyAndPublicModelsFakeKey(t *testing.T) {
	realKey := "sk-real-codex-key-123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chatonly/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/chatonly/v1/responses":
			w.WriteHeader(http.StatusNotFound)

		case "/publicmodels/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/publicmodels/v1/responses":
			if r.Header.Get("Authorization") != "Bearer "+realKey {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
				return
			}
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Model == "bad-model" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"model bad-model not found"}}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"input is required"}}`))
		case "/badgateway/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/badgateway/v1/responses":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream gateway error"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	_, err := probeModelsTest(context.Background(), srv.Client(), srv.URL+"/chatonly", realKey)
	if err == nil || !strings.Contains(err.Error(), "Responses 接口") {
		t.Fatalf("expected clear /responses 404 error on chat-only relay, got %v", err)
	}

	_, err = probeModelsTest(context.Background(), srv.Client(), srv.URL+"/publicmodels", "sk-fake-key-000000")
	if err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("expected fake key caught on /v1/responses preflight, got %v", err)
	}

	_, err = ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol:       ProtocolOpenAIResponses,
		BaseURL:        srv.URL + "/publicmodels",
		APIKey:         realKey,
		RequestedModel: "bad-model",
	})
	var unsupported *UnsupportedModelError
	if !errors.As(err, &unsupported) || unsupported.RejectedModel != "bad-model" {
		t.Fatalf("expected *UnsupportedModelError for bad-model even when /models succeeded, got %v", err)
	}

	_, err = probeModelsTest(context.Background(), srv.Client(), srv.URL+"/badgateway", realKey)
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("expected 502 Bad Gateway to fail preflight, got %v", err)
	}

	okRes, err := probeModelsTest(context.Background(), srv.Client(), srv.URL+"/publicmodels", realKey)
	if err != nil || okRes.SelectedModel != "gpt-5.4-codex" {
		t.Fatalf("expected valid key to pass zero-billing preflight, got res=%+v err=%v", okRes, err)
	}
}

func TestProbeAnthropicPublicModelsAndMessagesPreflight(t *testing.T) {
	t.Run("public /v1/models does not lock out Bearer fallback on count_tokens", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/models":
				_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
			case "/v1/messages/count_tokens":
				if r.Header.Get("Authorization") == "Bearer sk-valid-bearer" {
					_, _ = w.Write([]byte(`{"input_tokens":5}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
			Protocol: ProtocolAnthropicMessages, BaseURL: srv.URL, APIKey: "sk-valid-bearer",
		})
		if err != nil {
			t.Fatalf("expected Bearer fallback to succeed, got %v", err)
		}
		if res.AuthMode != AuthModeBearer {
			t.Fatalf("AuthMode = %q, want %q", res.AuthMode, AuthModeBearer)
		}
	})

	t.Run("count_tokens 404 falls back to zero-billing /v1/messages preflight", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/v1/messages" {
				if r.Header.Get("Authorization") != "Bearer sk-glm-valid" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":{"message":"unauthorized"}}`))
					return
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"messages: field required"}}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		// Fake key must be rejected instead of passing on count_tokens 404.
		if _, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
			Protocol: ProtocolAnthropicMessages, BaseURL: srv.URL, APIKey: "sk-fake-invalid-key",
		}); err == nil {
			t.Fatal("expected fake key to fail when count_tokens returns 404")
		}

		// Valid Bearer key must pass and lock AuthModeBearer.
		res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
			Protocol: ProtocolAnthropicMessages, BaseURL: srv.URL, APIKey: "sk-glm-valid",
		})
		if err != nil {
			t.Fatalf("expected valid Bearer key to pass /v1/messages preflight, got %v", err)
		}
		if res.AuthMode != AuthModeBearer {
			t.Fatalf("AuthMode = %q, want %q", res.AuthMode, AuthModeBearer)
		}
	})
}

func TestSanitizeRawBaseURLAllTypoClasses(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{`  "https://api.example.com/v1/"  `, "https://api.example.com/v1"},
		{`'https://api.example.com/v1'`, "https://api.example.com/v1"},
		{`“https：//api.example.com\v1\chat\completions”`, "https://api.example.com/v1"},
		{"https;//api.example.com/v1/responses", "https://api.example.com/v1"},
		{"https//api.example.com//v1//v1/models", "https://api.example.com/v1"},
		{"http;//192.168.1.5:8080/v1/v1/v1/", "http://192.168.1.5:8080/v1"},
		{"http//127.0.0.1:8080/chat/completions", "http://127.0.0.1:8080"},
		{"api.example.com/responses", "https://api.example.com"},
		{"https://relay.example.com/claude/v1/messages/count_tokens", "https://relay.example.com/claude/v1"},
		{"https://relay.example.com/claude/v1/messages", "https://relay.example.com/claude/v1"},
		{"https://relay.example.com/claude/messages", "https://relay.example.com/claude"},
		{"https://relay.example.com/openai/models", "https://relay.example.com/openai"},
	}
	for _, tc := range cases {
		got, err := NormalizeBaseURL(tc.raw)
		if err != nil {
			t.Fatalf("NormalizeBaseURL(%q) unexpected error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeBaseURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// Anthropic normalization strips trailing /v1 after endpoint-tail stripping.
	anth, err := NormalizeAnthropicBaseURL(`"https;//relay.example.com/claude/v1/messages/count_tokens"`)
	if err != nil || anth != "https://relay.example.com/claude" {
		t.Fatalf("NormalizeAnthropicBaseURL = %q, err=%v", anth, err)
	}
}

func TestOpenAIResponsesFallbackAcrossCandidatesAndURLCorrected(t *testing.T) {
	key := "sk-candidate-fallback-123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/custom/v1/models", "/custom/models":
			w.WriteHeader(http.StatusNotFound)
		case "/custom/v1/responses":
			// First candidate (/custom/v1) returns 404, forcing fallback to /custom.
			w.WriteHeader(http.StatusNotFound)
		case "/custom/responses":
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := probeModelsTest(context.Background(), srv.Client(), srv.URL+"/custom/v1", key)
	if err != nil {
		t.Fatalf("ProbeModels fallback failed: %v", err)
	}
	if res.ResolvedBaseURL != srv.URL+"/custom" || !res.URLCorrected || !res.ResponsesVerified {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
}

func TestAnthropicNonStandardCountTokens200AndAuthHintFallback(t *testing.T) {
	key := "sk-bearer-only-relay-123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			// Public unauthenticated /v1/models returns 200 for x-api-key too.
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
		case "/v1/messages/count_tokens":
			// Non-standard 200 without input_tokens must NOT short-circuit to x-api-key.
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/v1/messages":
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key"}}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"messages: field required"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol:     ProtocolAnthropicMessages,
		BaseURL:      srv.URL,
		APIKey:       key,
		AuthModeHint: AuthModeXAPIKey, // Must still fall back to Bearer.
	})
	if err != nil {
		t.Fatalf("ProbeModelsWithOptions failed: %v", err)
	}
	if res.AuthMode != AuthModeBearer {
		t.Fatalf("AuthMode = %q, want %q", res.AuthMode, AuthModeBearer)
	}
}

func TestChineseModelErrorsOn400And503TriggerUnsupportedModel(t *testing.T) {
	if !isModelNotFoundMessage("当前分组 default 下对于模型 gpt-5-codex 无可用渠道") {
		t.Fatal("expected Chinese no-channel message to match isModelNotFoundMessage")
	}
	if !isModelNotFoundMessage("模型不存在") {
		t.Fatal("expected Chinese model-not-exist message to match")
	}
	if !isModelNotFoundMessage("无权访问该模型") {
		t.Fatal("expected Chinese model-permission message to match")
	}
	if isModelNotFoundMessage("无权访问该接口") {
		t.Fatal("non-model permission error must not be misclassified as model-not-found")
	}

	key := "sk-chinese-err-123456"
	for _, status := range []int{http.StatusBadRequest, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/models":
				_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-codex"}]}`))
			case "/v1/responses":
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":{"message":"当前分组 default 下对于模型 gpt-5-codex 无可用渠道"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		_, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
			Protocol: ProtocolOpenAIResponses,
			BaseURL:  srv.URL + "/v1",
			APIKey:   key,
		})
		srv.Close()
		var unsupported *UnsupportedModelError
		if !errors.As(err, &unsupported) {
			t.Fatalf("status=%d: expected UnsupportedModelError, got %v", status, err)
		}
	}
}

func TestSanitizeRawBaseURLHostlessLocalAndTypoPrefixes(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"localhost:8080/v1", "http://localhost:8080/v1"},
		{"127.0.0.1:3000", "http://127.0.0.1:3000"},
		{"::1/v1", "http://[::1]/v1"},
		{"192.168.1.5:8000/v1", "http://192.168.1.5:8000/v1"},
		{"10.0.0.2:4000", "http://10.0.0.2:4000"},
		{"api.example.com/v1", "https://api.example.com/v1"},
		{"\ufeff\u200bttps://api。example。com／v1\r\n", "https://api.example.com/v1"},
		{"htps://relay.example.com/v1", "https://relay.example.com/v1"},
		{"htp://127.0.0.1:8080/v1", "http://127.0.0.1:8080/v1"},
	}
	for _, tc := range cases {
		if got := SanitizeRawBaseURL(tc.raw); got != tc.want {
			t.Fatalf("SanitizeRawBaseURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestInspectJSONErrorAndQuotaTighteningAndUnifiedCandidateLoop(t *testing.T) {
	// 1. Cloudflare and domestic gateway error envelopes vs benign code=0.
	hasErr, msg := InspectJSONErrorPayload([]byte(`{"success":false,"errors":[{"message":"cloudflare blocked"}]}`))
	if !hasErr || msg != "cloudflare blocked" {
		t.Fatalf("Cloudflare envelope = (%v, %q)", hasErr, msg)
	}
	hasErr, msg = InspectJSONErrorPayload([]byte(`{"code":402,"msg":"可用金额不足"}`))
	if !hasErr || msg != "可用金额不足" {
		t.Fatalf("domestic code=402 envelope = (%v, %q)", hasErr, msg)
	}
	hasErr, _ = InspectJSONErrorPayload([]byte(`{"code":0,"data":[{"id":"gpt-5"}]}`))
	if hasErr {
		t.Fatalf("benign code=0 payload must not be flagged as error")
	}

	// 2. IsQuotaLikelyError rejects bare RPM quota wording, accepts arrear/资源包/可用金额.
	if IsQuotaLikelyError(429, "RPM rate limit quota exceeded for requests per minute") {
		t.Fatalf("bare RPM rate-limit message should not be misclassified as billing quota")
	}
	for _, m := range []string{"account in arrear", "资源包已用尽", "可用金额不足"} {
		if !IsQuotaLikelyError(403, m) {
			t.Fatalf("expected IsQuotaLikelyError(403, %q) == true", m)
		}
	}

	// 3. /models 200 on root + /responses 404 continues to /v1 candidate; 402 quota passes Phase A.
	key := "sk-unified-loop-123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-codex"}]}`))
		case "/responses":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid url"}}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-codex"}]}`))
		case "/v1/responses":
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"余额不足"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolOpenAIResponses,
		BaseURL:  srv.URL,
		APIKey:   key,
	})
	if err != nil {
		t.Fatalf("expected unified loop + quota passthrough to succeed, got %v", err)
	}
	if res.ResolvedBaseURL != srv.URL+"/v1" || !res.QuotaLikely {
		t.Fatalf("unexpected ModelsResult: %+v", res)
	}
}

func TestAPIErrorUnwrapAndQuotaLikelyDetection(t *testing.T) {
	apiErr := ClassifyHTTPAPIError(http.StatusPaymentRequired, "insufficient_quota: 余额不足", "req_402", HTTPErrorOptions{
		Endpoint:      "/responses",
		Model:         "gpt-5.4-codex",
		ProtocolLabel: "OpenAI Responses API",
		LiveProbe:     true,
	})
	var ue *ui.UserError
	if !errors.As(apiErr, &ue) || ue == nil {
		t.Fatalf("expected APIError to unwrap to *ui.UserError")
	}
	if apiErr.StatusCode != http.StatusPaymentRequired || !IsQuotaLikelyError(apiErr.StatusCode, apiErr.UpstreamMessage) {
		t.Fatalf("expected 402 quota detection, got %+v", apiErr)
	}
	if !IsQuotaLikelyError(http.StatusInternalServerError, "预扣费失败：账户欠费请充值") {
		t.Fatalf("expected Chinese billing keywords to trigger QuotaLikely on 500")
	}
	if IsQuotaLikelyError(http.StatusInternalServerError, "internal upstream timeout") {
		t.Fatalf("unexpected QuotaLikely for non-billing 500 error")
	}
}

func TestSSEResponsesPreflightAndCountTokensWrappedAuthFallback(t *testing.T) {
	// 1. SanitizeRawBaseURL strips extra leading slashes after https:// and http://.
	if got := SanitizeRawBaseURL("https:///api.example.com/v1"); got != "https://api.example.com/v1" {
		t.Fatalf("SanitizeRawBaseURL https:/// = %q", got)
	}
	if got := SanitizeRawBaseURL("http:///127.0.0.1:8080/v1"); got != "http://127.0.0.1:8080/v1" {
		t.Fatalf("SanitizeRawBaseURL http:/// = %q", got)
	}

	// 2. OpenAI /responses preflight accepts HTTP 200 SSE event stream and HTTP 400 "stream must be true".
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_sse\"}}\n\ndata: [DONE]\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer sseSrv.Close()

	resSSE, err := ProbeModelsWithOptions(context.Background(), sseSrv.Client(), ProbeModelsOptions{
		Protocol: ProtocolOpenAIResponses,
		BaseURL:  sseSrv.URL + "/v1",
		APIKey:   "sk-sse-preflight-123456",
	})
	if err != nil || resSSE == nil || resSSE.SelectedModel != "gpt-5.4-codex" {
		t.Fatalf("SSE /responses preflight failed: res=%+v err=%v", resSSE, err)
	}

	// 3. Anthropic count_tokens HTTP 200 wrapped 401/Bearer error falls back to Bearer.
	ctKey := "sk-ant-ct-wrapped-401-123456"
	ctSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("Authorization") == "Bearer "+ctKey {
				_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "/v1/messages/count_tokens":
			if r.Header.Get("Authorization") == "Bearer "+ctKey {
				_, _ = w.Write([]byte(`{"input_tokens":7}`))
				return
			}
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"missing Bearer token"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ctSrv.Close()

	resCT, err := ProbeModelsWithOptions(context.Background(), ctSrv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  ctSrv.URL,
		APIKey:   ctKey,
	})
	if err != nil || resCT == nil || resCT.AuthMode != AuthModeBearer {
		t.Fatalf("expected count_tokens wrapped 401 to fall back to Bearer, got res=%+v err=%v", resCT, err)
	}
}

func TestBatch2ProbeFalsePositiveRejectionAndSSENestedError(t *testing.T) {
	// 1. OpenAI Responses HTTP 200 wrapped Chinese auth error MUST NOT pass as valid.
	key := "sk-batch2-secret-999999"
	err200Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"code":401,"msg":"无效的令牌"}`))
		}
	}))
	defer err200Srv.Close()
	if _, err := ProbeModelsWithOptions(context.Background(), err200Srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolOpenAIResponses, BaseURL: err200Srv.URL + "/v1", APIKey: key,
	}); err == nil {
		t.Fatal("expected HTTP 200 wrapped Chinese auth error to fail preflight")
	}

	// 2. Anthropic Step 3 /v1/messages MUST reject non-JSON Nginx 400 HTML.
	html400Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages/count_tokens" {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		if r.URL.Path == "/v1/messages" {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("<html><title>400 The plain HTTP request was sent to HTTPS port</title></html>"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer html400Srv.Close()
	if _, err := ProbeModelsWithOptions(context.Background(), html400Srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages, BaseURL: html400Srv.URL, APIKey: key,
	}); err == nil {
		t.Fatal("expected Nginx 400 HTML page to be rejected on /v1/messages preflight")
	}

	// 3. Bearer-only gateway returning 400 "Missing Authorization header" for x-api-key MUST fall back to Bearer.
	bearer400Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Missing Authorization header"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
		case "/v1/messages/count_tokens":
			w.WriteHeader(http.StatusNotImplemented)
		case "/v1/messages":
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Missing Authorization header"}}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"messages: field required"}}`))
		}
	}))
	defer bearer400Srv.Close()
	resBearer, err := ProbeModelsWithOptions(context.Background(), bearer400Srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages, BaseURL: bearer400Srv.URL, APIKey: key,
	})
	if err != nil || resBearer == nil || resBearer.AuthMode != AuthModeBearer {
		t.Fatalf("expected 400 Missing Authorization header to fall back to Bearer, got res=%+v err=%v", resBearer, err)
	}

	// 4. OpenAI Responses SSE response.failed with nested response.error (insufficient_quota) -> QuotaLikely=true and redacted.
	sseQuotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(`data: {"type":"response.failed","response":{"error":{"code":"insufficient_quota","message":"You exceeded your current quota for ` + key + `"}}}` + "\n\n"))
		}
	}))
	defer sseQuotaSrv.Close()
	resQuota, err := ProbeModelsWithOptions(context.Background(), sseQuotaSrv.Client(), ProbeModelsOptions{
		Protocol: ProtocolOpenAIResponses, BaseURL: sseQuotaSrv.URL + "/v1", APIKey: key,
	})
	if err != nil || resQuota == nil || !resQuota.QuotaLikely {
		t.Fatalf("expected SSE response.failed nested quota error to yield QuotaLikely=true, got res=%+v err=%v", resQuota, err)
	}
	if _, _, hasErr, msg := InspectSSEStream("text/event-stream", []byte(`data: {"type":"response.failed","response":{"error":{"message":"leaked `+key+`"}}}`+"\n\n"), key); !hasErr || strings.Contains(msg, key) {
		t.Fatalf("expected SSE error to redact secret key, got hasErr=%v msg=%q", hasErr, msg)
	}

	// 5. Tailscale CGNAT 100.64.0.0/10 is recognized as local/private host (defaults to http://).
	if got := SanitizeRawBaseURL("100.64.0.10:8080/v1"); got != "http://100.64.0.10:8080/v1" {
		t.Fatalf("expected CGNAT host to default to http://, got %q", got)
	}
}

func TestProbeGeminiModelsNormalizeAndFilter(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"https://generativelanguage.googleapis.com/v1beta", "https://generativelanguage.googleapis.com"},
		{"https://generativelanguage.googleapis.com/v1beta/models/", "https://generativelanguage.googleapis.com"},
		{"https://gw.example.com/gemini/v1", "https://gw.example.com/gemini"},
	} {
		got, err := NormalizeGeminiBaseURL(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeGeminiBaseURL(%q) = (%q, %v), want %q", tc.in, got, err, tc.want)
		}
	}

	const key = "AIzaSyGeminiProbeTestKey012345678901234"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"models":[
			{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]},
			{"name":"models/imagen-3.0-generate-002","supportedGenerationMethods":["predict"]},
			{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent","countTokens"]},
			{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]}
		]}`))
	}))
	defer srv.Close()

	res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolGeminiGenerateContent,
		BaseURL:  srv.URL + "/v1beta",
		APIKey:   key,
	})
	if err != nil {
		t.Fatalf("ProbeModelsWithOptions(gemini): %v", err)
	}
	if !res.URLCorrected || res.ResolvedBaseURL != srv.URL {
		t.Fatalf("expected URLCorrected=true and stripped base %q, got %+v", srv.URL, res)
	}
	if len(res.Models) != 2 || res.Models[0] != "gemini-2.5-flash" || res.Models[1] != "gemini-2.5-pro" {
		t.Fatalf("expected only generateContent models with stripped prefix, got %v", res.Models)
	}
}
