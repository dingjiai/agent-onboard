package provider

import (
	"context"
	"errors"
	"fmt"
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

	for proto, want := range map[Protocol]string{
		ProtocolOpenAIResponses:       "gpt-6.2-sol",
		ProtocolAnthropicMessages:     "claude-sonnet-5-5",
		ProtocolGeminiGenerateContent: "gemini-4-hydrogen",
	} {
		if got := ProtocolMeta[proto].DefaultModel; got != want {
			t.Fatalf("ProtocolMeta[%s].DefaultModel = %q, want %q", proto, got, want)
		}
	}

	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:generateContent", "https://generativelanguage.googleapis.com"},
		{"https://relay.example.com/gemini/v1beta/models/gemini-3-flash:streamGenerateContent/", "https://relay.example.com/gemini"},
		{"https://relay.example.com/v1beta/v1beta", "https://relay.example.com"},
		{"https://relay.example.com/proxy/v1beta/v1beta/models/", "https://relay.example.com/proxy"},
		{"https://relay.example.com/api/v1", "https://relay.example.com/api"},
	} {
		gem, err := NormalizeGeminiBaseURL(tc.raw)
		if err != nil || gem != tc.want {
			t.Fatalf("NormalizeGeminiBaseURL(%q) = (%q, %v), want %q", tc.raw, gem, err, tc.want)
		}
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

func TestProbeModelsOpenAIAndAnthropicStageA(t *testing.T) {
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
		case "/auth200/v1/models", "/auth200/models":
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
		case "/nomodels/v1/models", "/nomodels/models":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := probeModelsTest(context.Background(), srv.Client(), srv.URL, key)
	if err != nil || len(res.Models) != 3 || res.ResolvedBaseURL != srv.URL+"/v1" || res.SelectedModel != "gpt-5.4-codex" {
		t.Fatalf("ProbeModels unexpected: res=%+v err=%v", res, err)
	}

	if _, err := probeModelsTest(context.Background(), srv.Client(), srv.URL, "sk-wrong-key-99999999"); err == nil || strings.Contains(err.Error(), "sk-wrong-key-99999999") {
		t.Fatalf("expected redacted 401 error, got %v", err)
	}

	if _, err := probeModelsTest(context.Background(), srv.Client(), srv.URL+"/auth200", key); err == nil {
		t.Fatalf("expected HTTP 200 wrapped auth error to fail")
	}

	fb, err := probeModelsTest(context.Background(), srv.Client(), srv.URL+"/nomodels", key)
	if err != nil || fb.Models != nil || fb.ResolvedBaseURL != srv.URL+"/nomodels" {
		t.Fatalf("expected 404 /models graceful fallback to Stage B, got res=%+v err=%v", fb, err)
	}

	ares, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  srv.URL + "/v1",
		APIKey:   key,
	})
	if err != nil || len(ares.Models) != 3 || ares.ResolvedBaseURL != srv.URL || ares.AuthMode != AuthModeXAPIKey {
		t.Fatalf("Anthropic GET /v1/models failed: res=%+v err=%v", ares, err)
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

func TestClaudeBearerFallbackAndStageADegradation(t *testing.T) {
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
		case "/domestic-nomodels/v1/models":
			w.WriteHeader(http.StatusNotFound)
		case "/both-unauth/v1/models":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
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

	degraded, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  srv.URL + "/domestic-nomodels",
		APIKey:   bearerToken,
	})
	if err != nil || degraded.Models != nil || degraded.SelectedModel != ProtocolMeta[ProtocolAnthropicMessages].DefaultModel {
		t.Fatalf("expected 404 /v1/models to degrade cleanly to Stage B, got res=%+v err=%v", degraded, err)
	}

	if _, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  srv.URL + "/both-unauth",
		APIKey:   bearerToken,
	}); err == nil {
		t.Fatalf("expected fast-fail when both x-api-key and Bearer fail with 401")
	}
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

func TestOpenAIModelsFallbackAcrossCandidatesAndURLCorrected(t *testing.T) {
	key := "sk-candidate-fallback-123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/custom/v1/models":
			// First candidate (/custom/v1) returns 404, forcing fallback to /custom.
			w.WriteHeader(http.StatusNotFound)
		case "/custom/models":
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res, err := probeModelsTest(context.Background(), srv.Client(), srv.URL+"/custom/v1", key)
	if err != nil {
		t.Fatalf("ProbeModels fallback failed: %v", err)
	}
	if res.ResolvedBaseURL != srv.URL+"/custom" || !res.URLCorrected || len(res.Models) != 1 || res.SelectedModel != "gpt-5.4-codex" {
		t.Fatalf("unexpected fallback result: %+v", res)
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

	// 3. 403 with quota wording does not fast-fail as unauthorized; degrades cleanly to Stage B.
	key := "sk-unified-loop-123456"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusForbidden)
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
		t.Fatalf("expected 403 quota on /models to degrade cleanly to Stage B, got %v", err)
	}
	if res.ResolvedBaseURL != srv.URL+"/v1" || res.Models != nil {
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
	// P1-18a: Anthropic 400 "Your credit balance is too low" must match, while 502/503/504/529 and "load balancer" must NOT.
	if !IsQuotaLikelyError(http.StatusBadRequest, "Your credit balance is too low to access the Anthropic API.") {
		t.Fatalf("expected Anthropic 400 credit balance message to match IsQuotaLikelyError")
	}
	for _, st := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 529} {
		if IsQuotaLikelyError(st, "upstream load balancer timeout") {
			t.Fatalf("expected status %d load balancer error NOT to match IsQuotaLikelyError", st)
		}
		if IsQuotaLikelyError(st, "insufficient_quota") {
			t.Fatalf("expected status %d to be excluded from IsQuotaLikelyError", st)
		}
	}
	if IsQuotaLikelyError(http.StatusInternalServerError, "upstream load balancer timeout") {
		t.Fatalf("expected 'load balancer' not to match IsQuotaLikelyError on 500")
	}

	// HTTP 529 and 502/503/504 explicit classification retaining "HTTP %d".
	for _, live := range []bool{false, true} {
		ue529 := ClassifyHTTPError(529, "overloaded_error", "req_529", HTTPErrorOptions{Endpoint: "/v1/messages", LiveProbe: live})
		if !strings.Contains(ue529.Error(), "HTTP 529") {
			t.Fatalf("ClassifyHTTPError(529, live=%v) missing HTTP 529: %s", live, ue529.Error())
		}
		for _, st := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
			ueGW := ClassifyHTTPError(st, "bad gateway", "req_gw", HTTPErrorOptions{Endpoint: "/v1/responses", LiveProbe: live})
			wantCode := fmt.Sprintf("HTTP %d", st)
			if !strings.Contains(ueGW.Error(), wantCode) {
				t.Fatalf("ClassifyHTTPError(%d, live=%v) missing %s: %s", st, live, wantCode, ueGW.Error())
			}
		}
	}
}

func TestSanitizeLeadingSlashesAndAnthropicWrappedAuthFallback(t *testing.T) {
	// 1. SanitizeRawBaseURL strips extra leading slashes after https:// and http://.
	if got := SanitizeRawBaseURL("https:///api.example.com/v1"); got != "https://api.example.com/v1" {
		t.Fatalf("SanitizeRawBaseURL https:/// = %q", got)
	}
	if got := SanitizeRawBaseURL("http:///127.0.0.1:8080/v1"); got != "http://127.0.0.1:8080/v1" {
		t.Fatalf("SanitizeRawBaseURL http:/// = %q", got)
	}

	// 2. Anthropic GET /v1/models HTTP 200 wrapped 401/Bearer error flips to Bearer.
	ctKey := "sk-ant-models-wrapped-401-123456"
	ctSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			if r.Header.Get("Authorization") == "Bearer "+ctKey {
				_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"missing Bearer token"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ctSrv.Close()

	resCT, err := ProbeModelsWithOptions(context.Background(), ctSrv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  ctSrv.URL,
		APIKey:   ctKey,
	})
	if err != nil || resCT == nil || resCT.AuthMode != AuthModeBearer || len(resCT.Models) != 1 {
		t.Fatalf("expected /v1/models wrapped 401 to fall back to Bearer, got res=%+v err=%v", resCT, err)
	}
}

func TestStageAFastFailAndAuthFlipAndCGNAT(t *testing.T) {
	// 1. OpenAI GET /v1/models HTTP 200 wrapped Chinese auth error MUST fast-fail.
	key := "sk-batch2-secret-999999"
	err200Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":401,"msg":"无效的令牌"}`))
	}))
	defer err200Srv.Close()
	if _, err := ProbeModelsWithOptions(context.Background(), err200Srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolOpenAIResponses, BaseURL: err200Srv.URL + "/v1", APIKey: key,
	}); err == nil {
		t.Fatal("expected HTTP 200 wrapped Chinese auth error to fast-fail")
	}

	// 2. Bearer-only Anthropic gateway returning 400 "Missing Authorization header" for x-api-key MUST flip to Bearer.
	bearer400Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Missing Authorization header"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer bearer400Srv.Close()
	resBearer, err := ProbeModelsWithOptions(context.Background(), bearer400Srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages, BaseURL: bearer400Srv.URL, APIKey: key,
	})
	if err != nil || resBearer == nil || resBearer.AuthMode != AuthModeBearer {
		t.Fatalf("expected 400 Missing Authorization header to fall back to Bearer, got res=%+v err=%v", resBearer, err)
	}

	// 3. Tailscale CGNAT 100.64.0.0/10 is recognized as local/private host (defaults to http://).
	if got := SanitizeRawBaseURL("100.64.0.10:8080/v1"); got != "http://100.64.0.10:8080/v1" {
		t.Fatalf("expected CGNAT host to default to http://, got %q", got)
	}
}

func TestProbeGeminiModelsNormalizeAndFilter(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://generativelanguage.googleapis.com/v1beta/models", "https://generativelanguage.googleapis.com"},
		{"https://generativelanguage.googleapis.com/v1beta", "https://generativelanguage.googleapis.com"},
		{"https://gw.example.com/api/v1", "https://gw.example.com/api"},
	} {
		got, err := NormalizeGeminiBaseURL(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("NormalizeGeminiBaseURL(%q) = (%q, %v), want %q", tc.in, got, err, tc.want)
		}
	}

	const key = "AIzaSyGeminiProbeTestKey012345678901234"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != key {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[
			{"name":"models/embedding-001","supportedGenerationMethods":["embedContent"]},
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
	if res.ResolvedBaseURL != srv.URL || !res.URLCorrected {
		t.Fatalf("unexpected resolved URL: %+v", res)
	}
	if len(res.Models) != 2 || res.Models[0] != "gemini-2.5-flash" || res.Models[1] != "gemini-2.5-pro" {
		t.Fatalf("unexpected filtered models: %v", res.Models)
	}

	// 404 on /v1beta/models degrades cleanly to Stage B with Models: nil.
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv404.Close()
	res404, err := ProbeModelsWithOptions(context.Background(), srv404.Client(), ProbeModelsOptions{
		Protocol: ProtocolGeminiGenerateContent,
		BaseURL:  srv404.URL,
		APIKey:   key,
	})
	if err != nil || res404 == nil || res404.Models != nil {
		t.Fatalf("expected Gemini 404 to degrade cleanly to Stage B, got res=%+v err=%v", res404, err)
	}

	// 200 SPA HTML degrades cleanly to Stage B; 200 wrapped auth error and 400 invalid key fail fast.
	for _, tc := range []struct {
		name    string
		status  int
		ctype   string
		body    string
		wantErr bool
	}{
		{"200_spa_html_degrades", http.StatusOK, "text/html", "<!DOCTYPE html><html><body>SPA</body></html>", false},
		{"200_wrapped_auth_fails", http.StatusOK, "application/json", `{"error":{"message":"invalid api key"}}`, true},
		{"400_google_invalid_key_fails", http.StatusBadRequest, "application/json", `{"error":{"message":"API key not valid. Please pass a valid API key."}}`, true},
		{"429_degrades_to_stage_b", http.StatusTooManyRequests, "application/json", `{"error":{"message":"rate limited"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.ctype)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer s.Close()
			got, gErr := ProbeModelsWithOptions(context.Background(), s.Client(), ProbeModelsOptions{
				Protocol: ProtocolGeminiGenerateContent,
				BaseURL:  s.URL,
				APIKey:   key,
			})
			if tc.wantErr {
				if gErr == nil {
					t.Fatalf("expected error, got res=%+v", got)
				}
				return
			}
			if gErr != nil || got == nil || got.Models != nil {
				t.Fatalf("expected graceful Stage B degrade (Models:nil), got res=%+v err=%v", got, gErr)
			}
		})
	}

	t.Run("dual_auth_x_goog_api_key_to_bearer_and_reverse", func(t *testing.T) {
		bearerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid bearer token"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]}]}`))
		}))
		defer bearerSrv.Close()

		got, err := ProbeModelsWithOptions(context.Background(), bearerSrv.Client(), ProbeModelsOptions{
			Protocol: ProtocolGeminiGenerateContent,
			BaseURL:  bearerSrv.URL + "/v1",
			APIKey:   key,
		})
		if err != nil || got.AuthMode != AuthModeBearer || got.ResolvedBaseURL != bearerSrv.URL || !got.URLCorrected || len(got.Models) != 1 {
			t.Fatalf("x-goog-api-key->Bearer fallback = (%+v, %v)", got, err)
		}

		googSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("x-goog-api-key") != key || r.Header.Get("Authorization") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"expected x-goog-api-key"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent"]}]}`))
		}))
		defer googSrv.Close()

		got2, err := ProbeModelsWithOptions(context.Background(), googSrv.Client(), ProbeModelsOptions{
			Protocol:     ProtocolGeminiGenerateContent,
			BaseURL:      googSrv.URL,
			APIKey:       key,
			AuthModeHint: AuthModeBearer,
		})
		if err != nil || got2.AuthMode != AuthModeXAPIKey || len(got2.Models) != 1 {
			t.Fatalf("Bearer->x-goog-api-key fallback = (%+v, %v)", got2, err)
		}
	})
}

func TestSanitizeAPIErrorMessageStripsOSCAndCSI(t *testing.T) {
	raw := "bad \x1b]0;evil-title\x07\x1b]8;;https://evil.example\x1b\\link\x1b]8;;\x1b\\ \x1b[31mred\x1b[0m\nnext\tline"
	got := sanitizeAPIErrorMessage(raw)
	if got != "bad link red next line" {
		t.Fatalf("sanitizeAPIErrorMessage = %q, want %q", got, "bad link red next line")
	}
	hasErr, msg := InspectJSONErrorPayload([]byte(`{"error":{"message":"err \u001b]52;c;ZXZpbA==\u0007\u001b[1mboom\u001b[0m"}}`))
	if !hasErr || msg != "err boom" {
		t.Fatalf("InspectJSONErrorPayload = (%v, %q), want (true, %q)", hasErr, msg, "err boom")
	}
}

func TestSanitizeRawBaseURLUnicodeCaseFoldingNoPanic(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   "https://relay.example.com/ȺȺȺİİ/V1/V1/chat/completions",
			want: "https://relay.example.com/ȺȺȺİİ/v1",
		},
		{
			in:   "https://relay.example.com/ȺȺ/V1/",
			want: "https://relay.example.com/ȺȺ/v1",
		},
	}
	for _, tc := range cases {
		if got := SanitizeRawBaseURL(tc.in); got != tc.want {
			t.Fatalf("SanitizeRawBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	gotGemini, err := NormalizeGeminiBaseURL("https://relay.example.com/ȺȺȺİİ/v1beta/models/gemini-2.5-pro:generateContent")
	if err != nil {
		t.Fatalf("NormalizeGeminiBaseURL unicode path failed: %v", err)
	}
	if !strings.HasPrefix(gotGemini, "https://relay.example.com/") || strings.Contains(strings.ToLower(gotGemini), "/models/") || strings.Contains(strings.ToLower(gotGemini), "/v1beta") {
		t.Fatalf("NormalizeGeminiBaseURL unicode path = %q, expected /v1beta/models/... stripped cleanly", gotGemini)
	}
}

func TestProbeAnthropicModelsPreservesBearerAfterXAPIKey401AndBearer404(t *testing.T) {
	const key = "sk-anthropic-bearer-only-relay"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+key {
			// Relay accepts Bearer, but does not implement /v1/models.
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"not found"}}`))
			return
		}
		// Rejects x-api-key with 401.
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key"}}`))
	}))
	defer srv.Close()

	got, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  srv.URL,
		APIKey:   key,
	})
	if err != nil {
		t.Fatalf("ProbeModelsWithOptions unexpected error: %v", err)
	}
	if got.AuthMode != AuthModeBearer {
		t.Fatalf("AuthMode = %q, want %q when x-api-key returned 401 and Bearer returned 404", got.AuthMode, AuthModeBearer)
	}
	if !IsAuthFailureMessage("missing x-goog-api-key header") {
		t.Fatal("IsAuthFailureMessage must recognize x-goog-api-key")
	}
}

func TestProbeModelsDoesNotMisclassifyQuotaErrorWithTokenWordingAs401(t *testing.T) {
	const quotaPayload = `{"error":{"message":"该令牌额度已用尽"}}`
	for _, proto := range []Protocol{ProtocolOpenAIResponses, ProtocolAnthropicMessages, ProtocolGeminiGenerateContent} {
		for _, status := range []int{http.StatusOK, http.StatusBadRequest, http.StatusUnprocessableEntity} {
			t.Run(fmt.Sprintf("%s_%d", proto, status), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = w.Write([]byte(quotaPayload))
				}))
				defer srv.Close()

				res, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
					Protocol: proto,
					BaseURL:  srv.URL,
					APIKey:   "sk-quota-token-wording-test",
				})
				if err != nil {
					t.Fatalf("Stage A must degrade quota error (not return 401 auth failure) for %s status=%d, got err=%v", proto, status, err)
				}
				if res == nil {
					t.Fatalf("expected degraded ModelsResult for %s status=%d", proto, status)
				}
			})
		}
	}
}
