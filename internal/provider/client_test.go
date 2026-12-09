package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestNormalizeBaseURLCandidatesAndTransportClassification(t *testing.T) {
	got, err := NormalizeBaseURL("  api.example.com/V1/ ")
	if err != nil || got != "https://api.example.com/v1" {
		t.Fatalf("NormalizeBaseURL = %q, err=%v", got, err)
	}
	if cands := CandidateBaseURLs(got); len(cands) != 1 || cands[0] != "https://api.example.com/v1" {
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
			if r.Header.Get("Authorization") != "Bearer "+key {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"bad key ` + key + `"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"},{"id":"gpt-4o"}]}`))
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

	res, err := ProbeModels(context.Background(), srv.Client(), srv.URL, key)
	if err != nil || !res.ModelsEndpointAvailable || res.ResolvedBaseURL != srv.URL+"/v1" || res.SelectedModel != "gpt-5.4-codex" {
		t.Fatalf("ProbeModels unexpected: res=%+v err=%v", res, err)
	}

	if _, err := ProbeModels(context.Background(), srv.Client(), srv.URL, "sk-wrong-key-99999999"); err == nil || strings.Contains(err.Error(), "sk-wrong-key-99999999") {
		t.Fatalf("expected redacted 401 error, got %v", err)
	}

	if _, err := ProbeModels(context.Background(), srv.Client(), srv.URL+"/err200", key); err == nil {
		t.Fatalf("expected HTTP 200 error envelope to fail")
	}

	fb, err := ProbeModels(context.Background(), srv.Client(), srv.URL+"/nomodels", key)
	if err != nil || fb.ModelsEndpointAvailable {
		t.Fatalf("expected 404 graceful fallback, got res=%+v err=%v", fb, err)
	}

	ares, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol: ProtocolAnthropicMessages,
		BaseURL:  srv.URL + "/v1",
		APIKey:   key,
	})
	if err != nil || !ares.ModelsEndpointAvailable || ares.ResolvedBaseURL != srv.URL {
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
