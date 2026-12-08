package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestEmbeddedRegistryEmptyInV1(t *testing.T) {
	var r Registry = EmbeddedRegistry{}
	if list := r.List(); len(list) != 0 {
		t.Fatalf("v1 registry must be empty, got %d entries", len(list))
	}
}

func TestNormalizeBaseURLAndCandidates(t *testing.T) {
	u, err := NormalizeBaseURL("  https://api.example.com/  ")
	if err != nil {
		t.Fatalf("NormalizeBaseURL: %v", err)
	}
	if u != "https://api.example.com" {
		t.Fatalf("got %q", u)
	}
	cands := CandidateBaseURLs(u)
	if len(cands) != 2 || cands[0] != "https://api.example.com/v1" || cands[1] != "https://api.example.com" {
		t.Fatalf("unexpected candidates: %v", cands)
	}

	u2, err := NormalizeBaseURL("https://api.example.com/v1/")
	if err != nil {
		t.Fatalf("NormalizeBaseURL /v1: %v", err)
	}
	cands2 := CandidateBaseURLs(u2)
	if len(cands2) != 1 || cands2[0] != "https://api.example.com/v1" {
		t.Fatalf("unexpected /v1 candidates: %v", cands2)
	}
}

func TestSelectDefaultCodexModel(t *testing.T) {
	models := []string{
		"text-embedding-3-large",
		"gpt-4o",
		"gpt-5.2",
		"gpt-5.3-codex-mini",
		"gpt-5.3-codex",
		"gpt-5.1-codex",
	}
	got := SelectDefaultCodexModel(models)
	if got != "gpt-5.3-codex" {
		t.Fatalf("got %q, want gpt-5.3-codex", got)
	}

	fallback := SelectDefaultCodexModel([]string{"custom-model-alpha", "custom-model-beta"})
	if fallback != "custom-model-alpha" {
		t.Fatalf("fallback got %q, want custom-model-alpha", fallback)
	}
}

func TestProbeModelsSuccessAutoAppendsV1(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-valid-key-12345678" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-5.4-codex"}]}`))
	}))
	defer srv.Close()

	res, err := ProbeModels(context.Background(), srv.Client(), srv.URL, "sk-valid-key-12345678")
	if err != nil {
		t.Fatalf("ProbeModels: %v", err)
	}
	if res.ResolvedBaseURL != srv.URL+"/v1" {
		t.Fatalf("ResolvedBaseURL = %q", res.ResolvedBaseURL)
	}
	if res.SelectedModel != "gpt-5.4-codex" {
		t.Fatalf("SelectedModel = %q", res.SelectedModel)
	}
	if !res.ModelsEndpointAvailable {
		t.Fatalf("expected ModelsEndpointAvailable=true")
	}
}

func TestProbeModelsUnauthorizedRedactsKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	secret := "sk-bad-secret-1234567890"
	_, err := ProbeModels(context.Background(), srv.Client(), srv.URL+"/v1", secret)
	if err == nil {
		t.Fatalf("expected error on 401")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func TestProbeModels404FallsBackGracefully(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	res, err := ProbeModels(context.Background(), srv.Client(), srv.URL, "sk-valid-key-12345678")
	if err != nil {
		t.Fatalf("expected 404 fallback, got err: %v", err)
	}
	if res.ModelsEndpointAvailable {
		t.Fatalf("expected ModelsEndpointAvailable=false")
	}
	if res.SelectedModel != FallbackCodexModel {
		t.Fatalf("SelectedModel = %q, want %q", res.SelectedModel, FallbackCodexModel)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestProbeModelsEnrichesTransportErrorHints(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "api.example.invalid"}
		}),
	}
	_, err := ProbeModels(context.Background(), client, "https://api.example.invalid/v1", "sk-valid-key-12345678")
	if err == nil {
		t.Fatalf("expected transport error")
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T", err)
	}
	if ue.Title != "无法连接到接口地址" {
		t.Fatalf("Title = %q, want existing title preserved", ue.Title)
	}
	if len(ue.Fix) == 0 || !strings.Contains(ue.Fix[0], "DNS") {
		t.Fatalf("expected DNS diagnostic hint in Fix, got %v", ue.Fix)
	}
}

func TestNormalizeAnthropicBaseURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://gw.example.com", "https://gw.example.com"},
		{"https://gw.example.com/v1", "https://gw.example.com"},
		{"https://gw.example.com/v1/", "https://gw.example.com"},
		{"https://gw.example.com/proxy/v1/", "https://gw.example.com/proxy"},
		{"api.anthropic.com/v1", "https://api.anthropic.com"},
	}
	for _, tc := range cases {
		got, err := NormalizeAnthropicBaseURL(tc.in)
		if err != nil {
			t.Fatalf("NormalizeAnthropicBaseURL(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormalizeAnthropicBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestProbeAnthropicCountTokens(t *testing.T) {
	const key = "sk-ant-test-key-12345678"

	// 1. Native Anthropic free POST /v1/messages/count_tokens with fixed x-api-key + anthropic-version.
	var okHits int
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okHits++
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/count_tokens" {
			t.Errorf("unexpected request %s %s, want POST /v1/messages/count_tokens", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("anthropic-version") != AnthropicVersion {
			t.Errorf("missing anthropic-version header: %q", r.Header.Get("anthropic-version"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected Authorization header on Anthropic count_tokens: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("x-api-key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("invalid count_tokens JSON body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		gotModel = body.Model
		if len(body.Messages) != 1 || body.Messages[0].Role != "user" || body.Messages[0].Content != "hi" {
			t.Errorf("unexpected count_tokens messages: %+v", body.Messages)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"input_tokens":8}`))
	}))
	defer srv.Close()

	// 1a. Default model (FallbackClaudeModel) when RequestedModel is empty; trailing /v1 stripped.
	res1, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol:      ProtocolAnthropicMessages,
		BaseURL:       srv.URL + "/v1/",
		APIKey:        key,
		FallbackModel: FallbackClaudeModel,
	})
	if err != nil {
		t.Fatalf("count_tokens default model probe: %v", err)
	}
	if okHits != 1 || gotModel != FallbackClaudeModel {
		t.Fatalf("hits=%d gotModel=%q, want 1 / %q", okHits, gotModel, FallbackClaudeModel)
	}
	if res1.ResolvedBaseURL != srv.URL || res1.SelectedModel != FallbackClaudeModel || !res1.ModelsEndpointAvailable {
		t.Fatalf("unexpected count_tokens result: %+v", res1)
	}

	// 1b. RequestedModel overrides FallbackModel in count_tokens payload.
	resCustom, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
		Protocol:       ProtocolAnthropicMessages,
		BaseURL:        srv.URL,
		APIKey:         key,
		RequestedModel: "custom-claude-model",
		FallbackModel:  FallbackClaudeModel,
	})
	if err != nil {
		t.Fatalf("count_tokens requested model probe: %v", err)
	}
	if gotModel != "custom-claude-model" || resCustom.SelectedModel != "custom-claude-model" || !resCustom.ModelsEndpointAvailable {
		t.Fatalf("unexpected custom model result (gotModel=%q): %+v", gotModel, resCustom)
	}

	// 2. 401 fails immediately after 1 request (zero fallback/retry).
	var unauthHits int
	srvUnauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unauthHits++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srvUnauth.Close()

	if _, err := ProbeModelsWithOptions(context.Background(), srvUnauth.Client(), ProbeModelsOptions{
		Protocol:      ProtocolAnthropicMessages,
		BaseURL:       srvUnauth.URL,
		APIKey:        key,
		FallbackModel: FallbackClaudeModel,
	}); err == nil {
		t.Fatalf("expected 401 error")
	}
	if unauthHits != 1 {
		t.Fatalf("expected strictly 1 request without fallback on 401, got %d", unauthHits)
	}

	// 3. 404/405 degrades gracefully to FallbackModel with ModelsEndpointAvailable=false.
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		var hits int
		srvMissing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits++
			w.WriteHeader(status)
		}))
		resMissing, err := ProbeModelsWithOptions(context.Background(), srvMissing.Client(), ProbeModelsOptions{
			Protocol:      ProtocolAnthropicMessages,
			BaseURL:       srvMissing.URL + "/v1",
			APIKey:        key,
			FallbackModel: FallbackClaudeModel,
		})
		srvMissing.Close()
		if err != nil {
			t.Fatalf("count_tokens %d fallback: %v", status, err)
		}
		if hits != 1 || resMissing.ModelsEndpointAvailable || resMissing.SelectedModel != FallbackClaudeModel || resMissing.ResolvedBaseURL != srvMissing.URL {
			t.Fatalf("unexpected %d fallback result (hits=%d): %+v", status, hits, resMissing)
		}
	}

	// 4. 400 model-rejected error returns clear Chinese guidance with --model hint and redacts API key.
	srvBadModel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"unsupported model for ` + key + `"}}`))
	}))
	defer srvBadModel.Close()

	_, err = ProbeModelsWithOptions(context.Background(), srvBadModel.Client(), ProbeModelsOptions{
		Protocol:      ProtocolAnthropicMessages,
		BaseURL:       srvBadModel.URL,
		APIKey:        key,
		FallbackModel: FallbackClaudeModel,
	})
	if err == nil {
		t.Fatalf("expected 400 error on unsupported model")
	}
	if strings.Contains(err.Error(), key) {
		t.Fatalf("400 error leaked API key: %v", err)
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T", err)
	}
	joined := ue.Title + "\n" + ue.Cause + "\n" + strings.Join(ue.Fix, "\n")
	if !strings.Contains(joined, "--model") {
		t.Fatalf("expected --model guidance in 400 error, got:\n%s", joined)
	}
}

func TestNormalizeBaseURLRejectsQueryAndFragment(t *testing.T) {
	for _, raw := range []string{
		"https://api.example.com/v1?api_key=sk-123",
		"https://api.example.com/v1?",
		"https://api.example.com/v1#section",
		"https://api.example.com/v1#",
	} {
		if _, err := NormalizeBaseURL(raw); err == nil {
			t.Fatalf("expected NormalizeBaseURL(%q) to reject query/fragment", raw)
		} else {
			var ue *ui.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("expected *ui.UserError for %q, got %T", raw, err)
			}
		}
	}
}

type errBodyReader struct{}

func (errBodyReader) Read([]byte) (int, error) { return 0, errors.New("stream reset") }
func (errBodyReader) Close() error             { return nil }

func TestProbeModelsValidates2xxPayloadAndReadErrors(t *testing.T) {
	const key = "sk-valid-key-12345678"

	// 1. OpenAI 200 HTML portal, 200 {"error":...}, and 200 missing data must fail (never accept key).
	badOpenAIBodies := []struct {
		name string
		body string
	}{
		{"html_portal", "<html><body>Captive Portal Login</body></html>"},
		{"http200_error_obj", `{"error":{"message":"invalid key ` + key + `"}}`},
		{"missing_data", `{"ok":true}`},
		{"null_data", `{"data":null}`},
	}
	for _, tc := range badOpenAIBodies {
		t.Run("openai_"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := ProbeModels(context.Background(), srv.Client(), srv.URL+"/v1", key)
			if err == nil {
				t.Fatalf("expected error for OpenAI 200 %s", tc.name)
			}
			if strings.Contains(err.Error(), key) {
				t.Fatalf("error leaked API key: %v", err)
			}
			var ue *ui.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("expected *ui.UserError, got %T", err)
			}
		})
	}

	// 2. OpenAI candidate 1 returns 200 HTML, candidate 2 returns valid models JSON -> succeeds on candidate 2.
	t.Run("openai_falls_through_invalid_candidate", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("<html>not api</html>"))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"error":null,"data":[{"id":"gpt-5.3-codex"}]}`))
		}))
		defer srv.Close()

		res, err := ProbeModels(context.Background(), srv.Client(), srv.URL, key)
		if err != nil {
			t.Fatalf("expected fallback to second candidate to succeed, got: %v", err)
		}
		if res.ResolvedBaseURL != srv.URL || res.SelectedModel != "gpt-5.3-codex" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	// 3. Anthropic 200 HTML portal, 200 {"error":...}, and 200 missing input_tokens must fail.
	badAnthropicBodies := []struct {
		name string
		body string
	}{
		{"html_portal", "<html>Login</html>"},
		{"http200_error_obj", `{"error":{"message":"invalid key ` + key + `"}}`},
		{"missing_input_tokens", `{"ok":true}`},
	}
	for _, tc := range badAnthropicBodies {
		t.Run("anthropic_"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := ProbeModelsWithOptions(context.Background(), srv.Client(), ProbeModelsOptions{
				Protocol: ProtocolAnthropicMessages,
				BaseURL:  srv.URL,
				APIKey:   key,
			})
			if err == nil {
				t.Fatalf("expected error for Anthropic 200 %s", tc.name)
			}
			if strings.Contains(err.Error(), key) {
				t.Fatalf("error leaked API key: %v", err)
			}
			var ue *ui.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("expected *ui.UserError, got %T", err)
			}
		})
	}

	// 4. io.ReadAll body errors are surfaced on both OpenAI and Anthropic.
	for _, proto := range []Protocol{ProtocolOpenAIResponses, ProtocolAnthropicMessages} {
		t.Run("read_error_"+string(proto), func(t *testing.T) {
			client := &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.ReadCloser(errBodyReader{}),
					}, nil
				}),
			}
			_, err := ProbeModelsWithOptions(context.Background(), client, ProbeModelsOptions{
				Protocol: proto,
				BaseURL:  "https://api.example.invalid/v1",
				APIKey:   key,
			})
			if err == nil || !strings.Contains(err.Error(), "stream reset") {
				t.Fatalf("expected body read error for %s, got: %v", proto, err)
			}
		})
	}
}

func TestProbeModelsUsesProxyConfigForDeadProxyHint(t *testing.T) {
	deadProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINETDead,
		Source:      "direct",
		Alive:       false,
		ProbeTarget: "127.0.0.1:7890",
	}
	client := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial tcp 1.2.3.4:443: connectex: connection refused")
		}),
	}
	_, err := ProbeModelsWithOptions(context.Background(), client, ProbeModelsOptions{
		Protocol:    ProtocolOpenAIResponses,
		BaseURL:     "https://api.example.invalid/v1",
		APIKey:      "sk-valid-key-12345678",
		ProxyConfig: &deadProxy,
	})
	if err == nil {
		t.Fatalf("expected transport error")
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T", err)
	}
	if len(ue.Fix) == 0 || !strings.Contains(ue.Fix[0], "127.0.0.1:7890") {
		t.Fatalf("expected dead WinINET proxy hint mentioning 127.0.0.1:7890, got Fix=%v", ue.Fix)
	}
}

func TestNormalizeBaseURLRejectsEmbeddedUserinfoAndRedactsCredentials(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		forbidden []string
	}{
		{
			name:      "standard_userinfo",
			raw:       "https://alice:s3cr3tPass@api.example.com/v1",
			forbidden: []string{"alice", "s3cr3tPass"},
		},
		{
			name:      "username_only",
			raw:       "https://myuser@api.example.com/v1",
			forbidden: []string{"myuser@"},
		},
		{
			name:      "slash_in_password",
			raw:       "https://alice:pa/ssw0rd@api.example.com/v1",
			forbidden: []string{"alice", "pa/ssw0rd", "ssw0rd"},
		},
		{
			name:      "numeric_port_prefix_in_password",
			raw:       "https://alice:123/topsecret@api.example.com/v1",
			forbidden: []string{"alice", "123/topsecret", "topsecret"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeBaseURL(tc.raw)
			if err == nil {
				t.Fatalf("expected NormalizeBaseURL(%q) to reject userinfo, got %q", tc.raw, got)
			}
			var ue *ui.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
			}
			rendered := err.Error() + "\n" + ue.Cause
			for _, secret := range tc.forbidden {
				if strings.Contains(rendered, secret) {
					t.Fatalf("NormalizeBaseURL error leaked %q:\n%s", secret, rendered)
				}
			}
		})
	}
}

func TestNormalizeAndCandidateBaseURLsCaseInsensitiveV1(t *testing.T) {
	norm, err := NormalizeBaseURL("  https://api.example.com/V1/  ")
	if err != nil {
		t.Fatalf("NormalizeBaseURL(/V1/): %v", err)
	}
	if norm != "https://api.example.com/v1" {
		t.Fatalf("NormalizeBaseURL(/V1/) = %q, want https://api.example.com/v1", norm)
	}

	// Direct CandidateBaseURLs call with uppercase /V1 must NOT append /V1/v1.
	cands := CandidateBaseURLs("https://api.example.com/V1")
	if len(cands) != 1 || cands[0] != "https://api.example.com/V1" {
		t.Fatalf("CandidateBaseURLs(/V1) = %v, want single candidate without /v1 duplication", cands)
	}

	ant, err := NormalizeAnthropicBaseURL("https://gw.example.com/proxy/V1/")
	if err != nil {
		t.Fatalf("NormalizeAnthropicBaseURL(/V1/): %v", err)
	}
	if ant != "https://gw.example.com/proxy" {
		t.Fatalf("NormalizeAnthropicBaseURL(/V1/) = %q, want https://gw.example.com/proxy", ant)
	}
}

func TestClassifyBaseURLTransport(t *testing.T) {
	cases := []struct {
		raw  string
		want BaseURLTransport
	}{
		// HTTPS & scheme-less (defaults to HTTPS)
		{"https://api.openai.com/v1", TransportHTTPS},
		{"HTTPS://192.168.1.50:8443/v1", TransportHTTPS},
		{"api.anthropic.com", TransportHTTPS},

		// Loopback HTTP
		{"http://localhost:11434/v1", TransportLoopbackHTTP},
		{"http://ollama.localhost:11434/v1", TransportLoopbackHTTP},
		{"http://127.0.0.1:11434/v1", TransportLoopbackHTTP},
		{"http://127.25.0.9:8000/v1", TransportLoopbackHTTP},
		{"http://[::1]:11434/v1", TransportLoopbackHTTP},

		// Private / Intranet / Tailscale / Link-Local HTTP
		{"http://10.0.0.15:8000/v1", TransportPrivateHTTP},
		{"http://172.16.0.1:8000/v1", TransportPrivateHTTP},
		{"http://172.31.255.254:8000/v1", TransportPrivateHTTP},
		{"http://192.168.1.100:11434/v1", TransportPrivateHTTP},
		{"http://100.64.0.1:8000/v1", TransportPrivateHTTP},
		{"http://100.100.100.100:8000/v1", TransportPrivateHTTP}, // Tailscale CGNAT
		{"http://100.127.255.254:8000/v1", TransportPrivateHTTP},
		{"http://[fc00::1]:8000/v1", TransportPrivateHTTP},
		{"http://[fd12:3456:789a::1]:8000/v1", TransportPrivateHTTP},
		{"http://[fe80::1]:11434/v1", TransportPrivateHTTP},
		{"http://[fe80::1%eth0]:11434/v1", TransportPrivateHTTP},
		{"http://[fe80::1%25eth0]:11434/v1", TransportPrivateHTTP},

		// Public Plaintext HTTP
		{"http://api.openai.com/v1", TransportPublicPlaintextHTTP},
		{"http://relay.example.com:8080/v1", TransportPublicPlaintextHTTP},
		{"http://8.8.8.8:8000/v1", TransportPublicPlaintextHTTP},
		{"http://100.63.255.255:8000/v1", TransportPublicPlaintextHTTP}, // Below 100.64.0.0/10
		{"http://100.128.0.1:8000/v1", TransportPublicPlaintextHTTP},    // Above 100.64.0.0/10
		{"http://172.15.255.255:8000/v1", TransportPublicPlaintextHTTP},
		{"http://172.32.0.1:8000/v1", TransportPublicPlaintextHTTP},
		{"http://[2001:4860:4860::8888]:8000/v1", TransportPublicPlaintextHTTP},
	}

	for _, tc := range cases {
		if got := ClassifyBaseURLTransport(tc.raw); got != tc.want {
			t.Errorf("ClassifyBaseURLTransport(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestProtocolMetaOpenAI405FallbackAndOrgPrefixScoring(t *testing.T) {
	if spec, ok := LookupProtocolMeta(ProtocolOpenAIResponses); !ok || spec.VerifyPath != "/responses" || spec.ModelsProbePath != "/models" {
		t.Fatalf("unexpected OpenAI ProtocolMeta: %+v ok=%v", spec, ok)
	}
	if spec, ok := LookupProtocolMeta(ProtocolAnthropicMessages); !ok || spec.VerifyPath != "/v1/messages" || spec.ModelsProbePath != "/v1/messages/count_tokens" {
		t.Fatalf("unexpected Anthropic ProtocolMeta: %+v ok=%v", spec, ok)
	}

	// OpenAI /models 405 Method Not Allowed degrades gracefully like 404.
	srv405 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer srv405.Close()

	res, err := ProbeModels(context.Background(), srv405.Client(), srv405.URL+"/v1", "sk-valid-key-12345678")
	if err != nil {
		t.Fatalf("expected 405 graceful fallback, got: %v", err)
	}
	if res.ModelsEndpointAvailable || res.SelectedModel != FallbackCodexModel {
		t.Fatalf("unexpected 405 fallback result: %+v", res)
	}

	// Numeric org prefix ("org-100/...") must not outrank newer model version ("openai/gpt-5.4-codex").
	picked := SelectDefaultCodexModel([]string{"org-100/gpt-5-codex", "openai/gpt-5.4-codex"})
	if picked != "openai/gpt-5.4-codex" {
		t.Fatalf("SelectDefaultCodexModel picked %q, want openai/gpt-5.4-codex", picked)
	}
}
