package verify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestProbeResponsesSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-live-secret-1234567890" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_001","object":"response","output":[{"content":[{"text":"你好"}]}]}`))
	}))
	defer srv.Close()

	res, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/v1", "sk-live-secret-1234567890", "gpt-5.4-codex")
	if err != nil {
		t.Fatalf("ProbeResponses: %v", err)
	}
	if res.ResponseID != "resp_001" || res.ReplyText != "你好" {
		t.Fatalf("unexpected probe result: %+v", res)
	}
}

func TestProbeResponsesQuotaErrorRedactsKey(t *testing.T) {
	secret := "sk-quota-secret-1234567890"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", "req_xyz")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_quota","message":"quota exceeded for ` + secret + `"}}`))
	}))
	defer srv.Close()

	_, err := ProbeResponses(context.Background(), srv.Client(), srv.URL+"/v1", secret, "gpt-5-codex")
	if err == nil {
		t.Fatalf("expected error on 429")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}
	if !strings.Contains(err.Error(), "余额不足") {
		t.Fatalf("expected Chinese quota diagnosis, got: %v", err)
	}
}

type verifyRoundTripFunc func(*http.Request) (*http.Response, error)

func (f verifyRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestProbeResponsesEnrichesTransportErrorHints(t *testing.T) {
	client := &http.Client{
		Transport: verifyRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("proxyconnect tcp: dial tcp 127.0.0.1:7890: connection refused")
		}),
	}
	_, err := ProbeResponses(context.Background(), client, "https://api.example.invalid/v1", "sk-live-secret-1234567890", "gpt-5-codex")
	if err == nil {
		t.Fatalf("expected transport error")
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T", err)
	}
	if ue.Title != "真实验活请求失败（网络连接异常）" {
		t.Fatalf("Title = %q, want existing title preserved", ue.Title)
	}
	if len(ue.Fix) == 0 || !strings.Contains(ue.Fix[0], "代理") {
		t.Fatalf("expected proxy diagnostic hint in Fix, got %v", ue.Fix)
	}
}

func TestProbeAnthropicMessagesBearerAndXAPIKey(t *testing.T) {
	const key = "sk-ant-verify-secret-123456"

	// 1. Bearer success with trailing /v1 normalized, max_tokens=16, anthropic-version header.
	srvBearer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Errorf("missing anthropic-version header: %q", r.Header.Get("anthropic-version"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_01","type":"message","content":[{"type":"text","text":"你好"}]}`))
	}))
	defer srvBearer.Close()

	res, err := ProbeAnthropicMessages(context.Background(), srvBearer.Client(), srvBearer.URL+"/v1", key, "claude-sonnet-4-5", "bearer")
	if err != nil {
		t.Fatalf("ProbeAnthropicMessages (bearer): %v", err)
	}
	if res.ResponseID != "msg_01" || res.ReplyText != "你好" {
		t.Fatalf("unexpected probe result: %+v", res)
	}

	// 2. Explicit x-api-key auth scheme sends x-api-key without Authorization.
	srvXAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("expected no Authorization header for x-api-key scheme")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("x-api-key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_02","content":[{"type":"text","text":"你好！"}]}`))
	}))
	defer srvXAPI.Close()

	res2, err := ProbeAnthropicMessages(context.Background(), srvXAPI.Client(), srvXAPI.URL, key, "claude-sonnet-4-5", "x-api-key")
	if err != nil {
		t.Fatalf("ProbeAnthropicMessages (x-api-key): %v", err)
	}
	if res2.ResponseID != "msg_02" || res2.ReplyText != "你好！" {
		t.Fatalf("unexpected x-api-key probe result: %+v", res2)
	}

	// 3. Error redacts API key.
	srvErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Request-Id", "req_ant_99")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"type":"not_found_error","message":"model not found for ` + key + `"}}`))
	}))
	defer srvErr.Close()

	_, err = ProbeAnthropicMessages(context.Background(), srvErr.Client(), srvErr.URL, key, "claude-missing", "x-api-key")
	if err == nil {
		t.Fatalf("expected 404 error")
	}
	if strings.Contains(err.Error(), key) {
		t.Fatalf("error leaked secret: %v", err)
	}
	if !strings.Contains(err.Error(), "/v1/messages") {
		t.Fatalf("expected /v1/messages hint in 404 error, got: %v", err)
	}
}

func TestProbeAnthropicMessagesStrictExplicitAuthSchemeAndDefaultOrder(t *testing.T) {
	const key = "sk-ant-strict-secret-998877"

	// 1. Explicit "bearer" MUST NOT silently fall back to x-api-key when server only accepts x-api-key.
	t.Run("explicit bearer fails honestly on x-api-key-only gateway", func(t *testing.T) {
		var hits []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("x-api-key") == key {
				hits = append(hits, "x-api-key")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"msg_should_not_reach","content":[{"type":"text","text":"你好"}]}`))
				return
			}
			hits = append(hits, "bearer")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"missing API key for ` + key + `"}}`))
		}))
		defer srv.Close()

		_, err := ProbeAnthropicMessages(context.Background(), srv.Client(), srv.URL, key, "claude-sonnet-4-5", "bearer")
		if err == nil {
			t.Fatalf("expected explicit bearer probe to fail on x-api-key-only gateway, got nil")
		}
		if strings.Join(hits, ",") != "bearer" {
			t.Fatalf("expected strictly 1 bearer attempt with no fallback, got %v", hits)
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("error leaked secret: %v", err)
		}
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError, got %T", err)
		}
		joined := ue.Title + "\n" + ue.Cause + "\n" + strings.Join(ue.Fix, "\n")
		if !strings.Contains(joined, "agent-onboard configure --agent claude") {
			t.Fatalf("expected reconfigure claude hint in error, got:\n%s", joined)
		}
		if !strings.Contains(joined, "ANTHROPIC_AUTH_TOKEN") {
			t.Fatalf("expected ANTHROPIC_AUTH_TOKEN mention in cause, got:\n%s", joined)
		}
	})

	// 2. Explicit "x-api-key" MUST NOT silently fall back to bearer when server only accepts bearer.
	t.Run("explicit x-api-key fails honestly on bearer-only gateway", func(t *testing.T) {
		var hits []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer "+key {
				hits = append(hits, "bearer")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"msg_should_not_reach","content":[{"type":"text","text":"你好"}]}`))
				return
			}
			hits = append(hits, "x-api-key")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"message":"forbidden"}}`))
		}))
		defer srv.Close()

		_, err := ProbeAnthropicMessages(context.Background(), srv.Client(), srv.URL, key, "claude-sonnet-4-5", "x-api-key")
		if err == nil {
			t.Fatalf("expected explicit x-api-key probe to fail on bearer-only gateway, got nil")
		}
		if strings.Join(hits, ",") != "x-api-key" {
			t.Fatalf("expected strictly 1 x-api-key attempt with no fallback, got %v", hits)
		}
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError, got %T", err)
		}
		joined := ue.Title + "\n" + ue.Cause + "\n" + strings.Join(ue.Fix, "\n")
		if !strings.Contains(joined, "agent-onboard configure --agent claude") || !strings.Contains(joined, "ANTHROPIC_API_KEY") {
			t.Fatalf("expected claude reconfigure & ANTHROPIC_API_KEY hint, got:\n%s", joined)
		}
	})

	// 3. Empty authScheme probes x-api-key first, then falls back to bearer on 401/403.
	t.Run("empty authScheme probes x-api-key then bearer", func(t *testing.T) {
		var hits []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("x-api-key") != "" {
				hits = append(hits, "x-api-key")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") == "Bearer "+key {
				hits = append(hits, "bearer")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"msg_fallback_ok","content":[{"type":"text","text":"你好"}]}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		res, err := ProbeAnthropicMessages(context.Background(), srv.Client(), srv.URL, key, "claude-sonnet-4-5", "")
		if err != nil {
			t.Fatalf("ProbeAnthropicMessages (empty scheme): %v", err)
		}
		if strings.Join(hits, ",") != "x-api-key,bearer" {
			t.Fatalf("probe order = %v, want [x-api-key bearer]", hits)
		}
		if res.ResponseID != "msg_fallback_ok" || res.ReplyText != "你好" {
			t.Fatalf("unexpected probe result: %+v", res)
		}
	})
}
