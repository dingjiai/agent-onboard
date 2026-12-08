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

func TestProbeAnthropicMessagesFixedXAPIKey(t *testing.T) {
	const key = "sk-ant-verify-secret-123456"

	// 1. Sends single deterministic POST /v1/messages with x-api-key (no Authorization),
	//    strips trailing /v1, sets anthropic-version: 2023-06-01.
	var okHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okHits++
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
		if r.Header.Get("Authorization") != "" {
			t.Errorf("expected no Authorization header, got %q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("x-api-key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_01","type":"message","content":[{"type":"text","text":"你好"}]}`))
	}))
	defer srv.Close()

	res, err := ProbeAnthropicMessages(context.Background(), srv.Client(), srv.URL+"/v1", key, "claude-sonnet-4-5")
	if err != nil {
		t.Fatalf("ProbeAnthropicMessages: %v", err)
	}
	if okHits != 1 || res.ResponseID != "msg_01" || res.ReplyText != "你好" {
		t.Fatalf("unexpected probe result (hits=%d): %+v", okHits, res)
	}

	// 2. 401 fails immediately after 1 request (zero fallback) and redacts API key.
	var unauthHits int
	srvUnauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unauthHits++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key ` + key + `"}}`))
	}))
	defer srvUnauth.Close()

	_, err = ProbeAnthropicMessages(context.Background(), srvUnauth.Client(), srvUnauth.URL, key, "claude-sonnet-4-5")
	if err == nil {
		t.Fatalf("expected 401 error")
	}
	if unauthHits != 1 {
		t.Fatalf("expected strictly 1 attempt with no fallback, got %d", unauthHits)
	}
	if strings.Contains(err.Error(), key) {
		t.Fatalf("error leaked secret: %v", err)
	}

	// 3. 404 redacts API key and reports /v1/messages diagnosis.
	srvErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Request-Id", "req_ant_99")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"type":"not_found_error","message":"model not found for ` + key + `"}}`))
	}))
	defer srvErr.Close()

	_, err = ProbeAnthropicMessages(context.Background(), srvErr.Client(), srvErr.URL, key, "claude-missing")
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
