package verify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
