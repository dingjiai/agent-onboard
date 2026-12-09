package verify

import (
	"context"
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
