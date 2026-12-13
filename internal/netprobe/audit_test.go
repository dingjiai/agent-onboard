package netprobe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var reAuditSecretCode = regexp.MustCompile(`AO-[A-Z0-9]{6}`)

const mockPelicanSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 420 260"><g><animateTransform attributeName="transform" type="rotate" from="0 100 180" to="360 100 180" dur="1.5s" repeatCount="indefinite"/><circle cx="100" cy="180" r="35" fill="none" stroke="#1e293b" stroke-width="4"/></g></svg>`

func newMockAuditServer(t *testing.T, proto provider.Protocol, wantAuthCheck func(*http.Request) bool, hitCounter *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hitCounter != nil {
			hitCounter.Add(1)
		}
		if wantAuthCheck != nil && !wantAuthCheck(r) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"unauthorized"}}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		isTool := strings.Contains(bodyStr, "confirm_channel")
		isPelican := strings.Contains(bodyStr, "pelican riding a bicycle")
		code := reAuditSecretCode.FindString(bodyStr)

		switch proto {
		case provider.ProtocolAnthropicMessages:
			if isPelican {
				w.Header().Set("Content-Type", "text/event-stream")
				chunks := []string{mockPelicanSVG[:80], mockPelicanSVG[80:160], mockPelicanSVG[160:]}
				_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
				for _, ch := range chunks {
					b, _ := json.Marshal(ch)
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n", string(b))
				}
				_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":80}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if isTool {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"stop_reason": "tool_use",
					"content":     []map[string]any{{"type": "tool_use", "name": "confirm_channel", "input": map[string]any{"code": code}}},
					"usage":       map[string]any{"input_tokens": 30, "output_tokens": 12},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stop_reason": "end_turn",
				"content":     []map[string]any{{"type": "text", "text": "OK"}},
				"usage":       map[string]any{"input_tokens": 20, "output_tokens": 5},
			})

		case provider.ProtocolGeminiGenerateContent:
			if isPelican {
				w.Header().Set("Content-Type", "text/event-stream")
				chunks := []string{mockPelicanSVG[:80], mockPelicanSVG[80:160], mockPelicanSVG[160:]}
				for i, ch := range chunks {
					frame := map[string]any{"candidates": []map[string]any{{"content": map[string]any{"parts": []map[string]any{{"text": ch}}}}}}
					if i == len(chunks)-1 {
						frame["usageMetadata"] = map[string]any{"promptTokenCount": 30, "candidatesTokenCount": 80, "totalTokenCount": 110}
					}
					b, _ := json.Marshal(frame)
					_, _ = fmt.Fprintf(w, "data: %s\n\n", string(b))
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if isTool {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"candidates":    []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"functionCall": map[string]any{"name": "confirm_channel", "args": map[string]any{"code": code}}}}}}},
					"usageMetadata": map[string]any{"promptTokenCount": 30, "candidatesTokenCount": 12, "totalTokenCount": 42},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates":    []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"text": "OK"}}}}},
				"usageMetadata": map[string]any{"promptTokenCount": 20, "candidatesTokenCount": 5, "totalTokenCount": 25},
			})

		default:
			if isPelican {
				w.Header().Set("Content-Type", "text/event-stream")
				chunks := []string{mockPelicanSVG[:80], mockPelicanSVG[80:160], mockPelicanSVG[160:]}
				for _, ch := range chunks {
					b, _ := json.Marshal(ch)
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":%s}\n\n", string(b))
				}
				_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":30,\"output_tokens\":80,\"total_tokens\":110}}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if isTool {
				argBytes, _ := json.Marshal(map[string]any{"code": code})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "completed",
					"output": []map[string]any{{"type": "function_call", "name": "confirm_channel", "arguments": string(argBytes)}},
					"usage":  map[string]any{"input_tokens": 30, "output_tokens": 12, "total_tokens": 42},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": "OK"}}}},
				"usage":  map[string]any{"input_tokens": 20, "output_tokens": 5, "total_tokens": 25},
			})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAuditModelDirectCredentialsSecurityAndProtocols(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("saved_profile_reuses_key_when_empty_and_allows_loopback_http", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		codexHome := filepath.Join(root, "codex")
		savedKey := "sk-saved-audit-reuse-99887766"

		var hits atomic.Int32
		srv := newMockAuditServer(t, provider.ProtocolOpenAIResponses, func(r *http.Request) bool {
			return r.Header.Get("Authorization") == "Bearer "+savedKey
		}, &hits)

		adapter := codex.NewCLI()
		if err := profile.Save(appHome, profile.SavedProfile{
			AgentID: agent.AuthScope(adapter),
			BaseURL: srv.URL + "/v1",
			APIKey:  savedKey,
			Model:   "gpt-5-mini",
		}); err != nil {
			t.Fatalf("profile.Save: %v", err)
		}

		var logBuf bytes.Buffer
		r := &Runner{
			UI:            ui.NewPrinter(strings.NewReader(""), &logBuf, &logBuf),
			AppHome:       appHome,
			AgentHomes:    map[string]string{"codex": codexHome},
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
		}
		rep, err := r.AuditModelDirect(context.Background(), adapter, AuditModelOptions{
			Agent: "codex",
			Model: "gpt-5-mini",
		})
		if err != nil {
			t.Fatalf("AuditModelDirect with saved profile failed: %v", err)
		}
		if hits.Load() == 0 || !rep.SystemToolOK || !rep.PelicanValid || !rep.PelicanAnimated {
			t.Fatalf("unexpected audit report: hits=%d sysTool=%v pelican=%v anim=%v", hits.Load(), rep.SystemToolOK, rep.PelicanValid, rep.PelicanAnimated)
		}
		if strings.Contains(logBuf.String(), savedKey) || strings.Contains(rep.AISummaryText, savedKey) {
			t.Fatalf("saved API key leaked into UI logs or AISummaryText")
		}
	})

	t.Run("changed_base_url_rejects_saved_key_reuse", func(t *testing.T) {
		root := t.TempDir()
		appHome := filepath.Join(root, "app")
		codexHome := filepath.Join(root, "codex")
		adapter := codex.NewCLI()
		if err := profile.Save(appHome, profile.SavedProfile{
			AgentID: agent.AuthScope(adapter),
			BaseURL: "https://old-relay.example.com/v1",
			APIKey:  "sk-old-saved-key-11223344",
			Model:   "gpt-5-codex",
		}); err != nil {
			t.Fatalf("profile.Save: %v", err)
		}

		var hits atomic.Int32
		srv := newMockAuditServer(t, provider.ProtocolOpenAIResponses, nil, &hits)
		r := &Runner{
			UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			AppHome:       appHome,
			AgentHomes:    map[string]string{"codex": codexHome},
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
		}
		_, err := r.AuditModelDirect(context.Background(), adapter, AuditModelOptions{
			Agent:   "codex",
			BaseURL: srv.URL + "/v1",
		})
		if err == nil {
			t.Fatal("expected error when changing BaseURL with empty APIKey")
		}
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 outbound hits when key reuse refused, got %d", hits.Load())
		}
	})

	t.Run("public_plaintext_http_blocked_zero_outbound", func(t *testing.T) {
		var hits atomic.Int32
		srv := newMockAuditServer(t, provider.ProtocolOpenAIResponses, nil, &hits)
		r := &Runner{
			UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			AppHome:       t.TempDir(),
			AgentHomes:    map[string]string{"codex": t.TempDir()},
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
		}
		_, err := r.AuditModelDirect(context.Background(), codex.NewCLI(), AuditModelOptions{
			Agent:   "codex",
			BaseURL: "http://public-relay.example.com/v1",
			APIKey:  "sk-public-key-12345678",
			Model:   "gpt-5-codex",
		})
		var ue *ui.UserError
		if !errors.As(err, &ue) || ue.Code != "insecure_http_required" {
			t.Fatalf("expected insecure_http_required UserError, got %v", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 outbound hits on public plaintext HTTP block, got %d", hits.Load())
		}
	})

	t.Run("three_native_protocols_run_cleanly", func(t *testing.T) {
		cases := []struct {
			name     string
			adapter  agent.Adapter
			proto    provider.Protocol
			model    string
			authMode string
			key      string
			checkHdr func(*http.Request, string) bool
		}{
			{
				name: "openai_responses", adapter: codex.NewCLI(), proto: provider.ProtocolOpenAIResponses,
				model: "gpt-5-mini", key: "sk-openai-audit-11112222",
				checkHdr: func(r *http.Request, k string) bool { return r.Header.Get("Authorization") == "Bearer "+k },
			},
			{
				name: "anthropic_messages", adapter: claude.NewCLI(), proto: provider.ProtocolAnthropicMessages,
				model: "claude-haiku-4-5", authMode: string(config.AuthModeXAPIKey), key: "sk-ant-audit-33334444",
				checkHdr: func(r *http.Request, k string) bool { return r.Header.Get("x-api-key") == k },
			},
			{
				name: "gemini_generate_content", adapter: antigravity.NewCLI(), proto: provider.ProtocolGeminiGenerateContent,
				model: "gemini-2.5-flash-lite", key: "AIzaSyAuditTestKey55556666",
				checkHdr: func(r *http.Request, k string) bool { return r.Header.Get("x-goog-api-key") == k },
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := newMockAuditServer(t, tc.proto, func(r *http.Request) bool {
					return tc.checkHdr(r, tc.key)
				}, nil)
				base := srv.URL
				if tc.proto == provider.ProtocolOpenAIResponses {
					base = srv.URL + "/v1"
				}
				r := &Runner{
					UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
					AppHome:       t.TempDir(),
					AgentHomes:    map[string]string{"codex": t.TempDir(), "claude": t.TempDir(), "antigravity": t.TempDir()},
					HTTPClient:    srv.Client(),
					ProxyOverride: &direct,
				}
				rep, err := r.AuditModelDirect(context.Background(), tc.adapter, AuditModelOptions{
					Agent:    tc.adapter.Meta().ID,
					BaseURL:  base,
					APIKey:   tc.key,
					Model:    tc.model,
					AuthMode: tc.authMode,
				})
				if err != nil {
					t.Fatalf("AuditModelDirect(%s) failed: %v", tc.name, err)
				}
				if rep.Protocol != string(tc.proto) || !rep.SystemToolOK || !rep.PelicanValid || rep.Concurrency.Succeeded != 5 {
					t.Fatalf("unexpected report for %s: proto=%s sysTool=%v pelican=%v conc=%+v",
						tc.name, rep.Protocol, rep.SystemToolOK, rep.PelicanValid, rep.Concurrency)
				}
			})
		}
	})
}
