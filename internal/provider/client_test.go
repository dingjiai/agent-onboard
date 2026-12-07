package provider

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
