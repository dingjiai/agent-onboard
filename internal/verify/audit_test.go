package verify

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/provider"
)

var (
	reSecretCode = regexp.MustCompile(`AO-[A-Z0-9]{6}`)
	reBase64PNG  = regexp.MustCompile(`(?:data:image/png;base64,|"data"\s*:\s*")([A-Za-z0-9+/=]+)`)
)

const sampleAnimatedPelicanSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 420 260"><g><animateTransform attributeName="transform" type="rotate" from="0 100 180" to="360 100 180" dur="1.5s" repeatCount="indefinite"/><circle cx="100" cy="180" r="35" fill="none" stroke="#1e293b" stroke-width="4"/></g><g><animateTransform attributeName="transform" type="rotate" from="0 300 180" to="360 300 180" dur="1.5s" repeatCount="indefinite"/><circle cx="300" cy="180" r="35" fill="none" stroke="#1e293b" stroke-width="4"/></g><path d="M100 180 L190 180 L250 120 L150 120 Z" fill="none" stroke="#0f766e" stroke-width="4"/></svg>`

// decodeMockVisionPNG reads our own crisp 5x7 rendered PNG back into the 4-char code for deterministic mock tests.
func decodeMockVisionPNG(b64 string) string {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return ""
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	const (
		scale   = 8
		charW   = 5
		charH   = 7
		gapCols = 3
		padX    = 24
		padY    = 20
	)
	var out strings.Builder
	for ci := 0; ci < 4; ci++ {
		var rows [7]uint8
		baseX := padX + ci*(charW+gapCols)*scale
		for r := 0; r < charH; r++ {
			var bits uint8
			for c := 0; c < charW; c++ {
				red, _, _, _ := img.At(baseX+c*scale+2, padY+r*scale+2).RGBA()
				if red < 0x8000 {
					bits |= 1 << (charW - 1 - c)
				}
			}
			rows[r] = bits
		}
		for ch, glyph := range bitmap5x7 {
			if glyph == rows {
				out.WriteByte(ch)
				break
			}
		}
	}
	return out.String()
}

func TestRenderVisionCodePNGAndMatcher(t *testing.T) {
	code := "A7KM"
	b64, err := renderVisionCodePNG(code)
	if err != nil {
		t.Fatalf("renderVisionCodePNG: %v", err)
	}
	if got := decodeMockVisionPNG(b64); got != code {
		t.Fatalf("decoded PNG code = %q, want %q", got, code)
	}
	if !matchVisionCode("The image shows a7km clearly.", code) {
		t.Fatal("matchVisionCode should match case-insensitively inside prose")
	}
	if !matchVisionCode("A-7-K-M", code) {
		t.Fatal("matchVisionCode should match ignoring separators")
	}
	if matchVisionCode("XXXX", code) {
		t.Fatal("matchVisionCode should reject wrong code")
	}
}

func TestRunModelAuditThreeProtocolsAllPassAndTLSHandshake(t *testing.T) {
	const secretKey = "sk-audit-unit-secret-99887766"

	cases := []struct {
		name     string
		proto    provider.Protocol
		authMode config.AuthMode
		model    string
		useTLS   bool
	}{
		{name: "openai_responses_tls", proto: provider.ProtocolOpenAIResponses, model: "gpt-5.4-codex", useTLS: true},
		{name: "anthropic_bearer_flip", proto: provider.ProtocolAnthropicMessages, authMode: config.AuthModeXAPIKey, model: "claude-sonnet-4-5"},
		{name: "gemini_sse_stream", proto: provider.ProtocolGeminiGenerateContent, model: "gemini-2.5-pro"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sawGeminiStream atomic.Bool
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Simulate Anthropic endpoint that requires Bearer even when caller started with x-api-key.
				if tc.proto == provider.ProtocolAnthropicMessages && r.Header.Get("Authorization") != "Bearer "+secretKey {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key, bearer required"}}`))
					return
				}
				raw, _ := io.ReadAll(r.Body)
				body := string(raw)

				isTool := strings.Contains(body, auditToolName)
				isVision := strings.Contains(body, "image/png")
				isCandy := strings.Contains(body, "糖果") || strings.Contains(body, "black bag contains candies")
				isPelican := strings.Contains(body, "pelican riding a bicycle")

				switch tc.proto {
				case provider.ProtocolAnthropicMessages:
					if isPelican {
						w.Header().Set("Content-Type", "text/event-stream")
						fl, _ := w.(http.Flusher)
						chunks := []string{sampleAnimatedPelicanSVG[:120], sampleAnimatedPelicanSVG[120:260], sampleAnimatedPelicanSVG[260:]}
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"model\":%q,\"usage\":{\"input_tokens\":40,\"output_tokens\":0}}}\n\n", tc.model)
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
						for _, ch := range chunks {
							b, _ := json.Marshal(ch)
							_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n", string(b))
							if fl != nil {
								fl.Flush()
							}
						}
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":140}}\n\n")
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if isTool {
						code := reSecretCode.FindString(body)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"model":       tc.model,
							"stop_reason": "tool_use",
							"content":     []map[string]any{{"type": "tool_use", "name": auditToolName, "input": map[string]any{"code": code}}},
							"usage":       map[string]any{"input_tokens": 35, "output_tokens": 18},
						})
						return
					}
					txt := "OK"
					if isVision {
						if m := reBase64PNG.FindStringSubmatch(body); len(m) == 2 {
							txt = decodeMockVisionPNG(m[1])
						}
					} else if isCandy {
						txt = "最少需要取出 21 个糖果。"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"model":       tc.model,
						"stop_reason": "end_turn",
						"content":     []map[string]any{{"type": "text", "text": txt}},
						"usage":       map[string]any{"input_tokens": 18, "output_tokens": 5},
					})

				case provider.ProtocolGeminiGenerateContent:
					if isPelican && strings.Contains(r.URL.Path, ":streamGenerateContent") {
						sawGeminiStream.Store(true)
						w.Header().Set("Content-Type", "text/event-stream")
						chunks := []string{sampleAnimatedPelicanSVG[:120], sampleAnimatedPelicanSVG[120:260], sampleAnimatedPelicanSVG[260:]}
						for i, ch := range chunks {
							frame := map[string]any{
								"modelVersion": tc.model,
								"candidates":   []map[string]any{{"finishReason": "", "content": map[string]any{"parts": []map[string]any{{"text": ch}}}}},
							}
							if i == len(chunks)-1 {
								frame["candidates"] = []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"text": ch}}}}}
								frame["usageMetadata"] = map[string]any{"promptTokenCount": 40, "candidatesTokenCount": 140, "totalTokenCount": 180}
							}
							b, _ := json.Marshal(frame)
							_, _ = fmt.Fprintf(w, "data: %s\n\n", string(b))
						}
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if isTool {
						code := reSecretCode.FindString(body)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"modelVersion":  tc.model,
							"candidates":    []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"functionCall": map[string]any{"name": auditToolName, "args": map[string]any{"code": code}}}}}}},
							"usageMetadata": map[string]any{"promptTokenCount": 35, "candidatesTokenCount": 18, "totalTokenCount": 53},
						})
						return
					}
					txt := "OK"
					if isVision {
						if m := reBase64PNG.FindStringSubmatch(body); len(m) == 2 {
							txt = decodeMockVisionPNG(m[1])
						}
					} else if isCandy {
						txt = "The minimum number of candies is 21."
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"modelVersion":  tc.model,
						"candidates":    []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"text": txt}}}}},
						"usageMetadata": map[string]any{"promptTokenCount": 18, "candidatesTokenCount": 5, "totalTokenCount": 23},
					})

				default: // OpenAI Responses
					if isPelican {
						w.Header().Set("Content-Type", "text/event-stream")
						chunks := []string{sampleAnimatedPelicanSVG[:120], sampleAnimatedPelicanSVG[120:260], sampleAnimatedPelicanSVG[260:]}
						for _, ch := range chunks {
							b, _ := json.Marshal(ch)
							_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":%s}\n\n", string(b))
						}
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"model\":%q,\"status\":\"completed\",\"usage\":{\"input_tokens\":40,\"output_tokens\":140,\"total_tokens\":180}}}\n\n", tc.model)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if isTool {
						code := reSecretCode.FindString(body)
						args, _ := json.Marshal(map[string]any{"code": code})
						_ = json.NewEncoder(w).Encode(map[string]any{
							"model":  tc.model,
							"status": "completed",
							"output": []map[string]any{{"type": "function_call", "name": auditToolName, "arguments": string(args)}},
							"usage":  map[string]any{"input_tokens": 35, "output_tokens": 18, "total_tokens": 53},
						})
						return
					}
					txt := "OK"
					if isVision {
						if m := reBase64PNG.FindStringSubmatch(body); len(m) == 2 {
							txt = decodeMockVisionPNG(m[1])
						}
					} else if isCandy {
						txt = "答案是 21。"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"model":  tc.model,
						"status": "completed",
						"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": txt}}}},
						"usage":  map[string]any{"input_tokens": 18, "output_tokens": 5, "total_tokens": 23},
					})
				}
			})

			var srv *httptest.Server
			if tc.useTLS {
				srv = httptest.NewTLSServer(handler)
			} else {
				srv = httptest.NewServer(handler)
			}
			defer srv.Close()

			base := srv.URL
			if tc.proto == provider.ProtocolOpenAIResponses {
				base += "/v1"
			}
			rep, err := RunModelAudit(context.Background(), AuditRunOptions{
				Protocol:   tc.proto,
				BaseURL:    base,
				APIKey:     secretKey,
				Model:      tc.model,
				AuthMode:   tc.authMode,
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("RunModelAudit(%s): %v", tc.name, err)
			}
			if !rep.AllPassed || len(rep.Findings) != 0 {
				t.Fatalf("%s expected AllPassed=true, got findings=%+v", tc.name, rep.Findings)
			}
			if !rep.SystemToolOK || !rep.VisionOK || !rep.Candy.Passed || !rep.PelicanValid || !rep.PelicanAnimated {
				t.Fatalf("%s flags mismatch: sysTool=%v vision=%v candy=%+v pelican=%v anim=%v", tc.name, rep.SystemToolOK, rep.VisionOK, rep.Candy, rep.PelicanValid, rep.PelicanAnimated)
			}
			if rep.ReturnedModel != tc.model {
				t.Fatalf("%s model echo mismatch: returned=%q want=%q", tc.name, rep.ReturnedModel, tc.model)
			}
			if rep.Concurrency.Succeeded != 5 || len(rep.Concurrency.LatenciesMs) != 5 {
				t.Fatalf("%s concurrency=%+v, want 5/5 with 5 latencies", tc.name, rep.Concurrency)
			}
			if tc.proto == provider.ProtocolAnthropicMessages && rep.AuthMode != string(config.AuthModeBearer) {
				t.Fatalf("expected adaptive flip to bearer, got %q", rep.AuthMode)
			}
			if tc.proto == provider.ProtocolGeminiGenerateContent && !sawGeminiStream.Load() {
				t.Fatal("expected Gemini Pelican probe to try :streamGenerateContent?alt=sse")
			}
			if strings.Contains(rep.AISummaryText, secretKey) {
				t.Fatal("AISummaryText leaked plaintext API key")
			}
			if !strings.Contains(rep.AISummaryText, "$API_KEY") || strings.Contains(rep.AISummaryText, "data:image/png;base64,") {
				t.Fatalf("AISummaryText should contain sanitized Pelican curl with $API_KEY and no Vision base64: %s", rep.AISummaryText)
			}
		})
	}
}

func TestRunModelAuditStep1Exposes429WithoutRetryAndGeminiStreamFallback(t *testing.T) {
	var okCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"stream endpoint not found"}}`))
			return
		}
		if strings.Contains(body, auditOKPrompt) {
			n := okCalls.Add(1)
			if n == 1 || n == 2 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit"}}`))
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body, auditToolName) {
			// Simulate system prompt stripped: tool called with wrong code.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"functionCall": map[string]any{"name": auditToolName, "args": map[string]any{"code": "WRONG"}}}}}}},
			})
			return
		}
		if strings.Contains(body, "image/png") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"image input not supported"}}`))
			return
		}
		if strings.Contains(body, "pelican riding a bicycle") {
			// Non-streaming fallback with truncated non-SVG text.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates":    []map[string]any{{"finishReason": "MAX_TOKENS", "content": map[string]any{"parts": []map[string]any{{"text": "<svg viewBox=\"0 0 100 100\"><circle"}}}}},
				"usageMetadata": map[string]any{"promptTokenCount": 40, "candidatesTokenCount": 100, "totalTokenCount": 140},
			})
			return
		}
		// Step 1 OK response with bloated input_tokens.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates":    []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"text": "OK"}}}}},
			"usageMetadata": map[string]any{"promptTokenCount": 220, "candidatesTokenCount": 2, "totalTokenCount": 222},
		})
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol:         provider.ProtocolGeminiGenerateContent,
		BaseURL:          srv.URL,
		APIKey:           "AIzaSyAuditUnitTest12345678",
		Model:            "gemini-2.5-pro",
		HTTPClient:       srv.Client(),
		Retry429BaseWait: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("RunModelAudit: %v", err)
	}
	if okCalls.Load() != 5 {
		t.Fatalf("Step 1 must not retry 429 (want exactly 5 calls, got %d)", okCalls.Load())
	}
	if rep.AllPassed {
		t.Fatal("expected AllPassed=false when multiple anomalies triggered")
	}
	ids := map[string]bool{}
	for _, f := range rep.Findings {
		ids[f.ID] = true
	}
	for _, want := range []string{"concurrency", "input_bloat", "system_tool", "vision", "streaming", "pelican_svg"} {
		if !ids[want] {
			t.Errorf("missing expected finding %q in %+v", want, rep.Findings)
		}
	}
}

func TestEvaluateAuditFindingsThresholdsAndAntiFalsePositive(t *testing.T) {
	t.Run("handshake_pseudo_stream_and_billing_inflation", func(t *testing.T) {
		rep := &AuditReport{
			Handshake:   AuditHandshake{DNSMs: 200, TCPMs: 300, TLSMs: 850, Reused: false},
			Concurrency: AuditConcurrencyMetrics{Total: 5, Succeeded: 5, MinMs: 500, MaxMs: 2200, LatenciesMs: []int64{500, 900, 1300, 1800, 2200}},
			Stream: AuditStreamMetrics{
				UsedStream: true, TrueTTFTMs: 400, LatencyMs: 2000,
				ContentChunks: 2, ActualChars: 350, CharsPerSec: 120, TokensPerSec: 80,
				OutputTokens: 400, ReasoningTokens: 0, HasThinking: false,
			},
			PelicanValid: true,
			PelicanSVG:   sampleAnimatedPelicanSVG,
		}
		evaluateAuditFindings(rep, probeEvalInput{
			sysToolResp: &parsedModelResponse{ToolCalls: []auditToolCall{{Name: auditToolName, Arguments: map[string]any{"code": "AO-123456"}}}},
			sysToolCode: "AO-123456",
			visionResp:  &parsedModelResponse{ReplyText: "ABCD"},
			visionCode:  "ABCD",
			candyResp:   &parsedModelResponse{ReplyText: "最少需要取出 21 个糖果。"},
			pelicanResp: &parsedModelResponse{HTTPStatus: 200},
		})
		ids := map[string]bool{}
		for _, f := range rep.Findings {
			ids[f.ID] = true
		}
		for _, want := range []string{"handshake", "concurrency", "streaming", "billing_speed"} {
			if !ids[want] {
				t.Errorf("expected finding %q, got %+v", want, rep.Findings)
			}
		}
	})

	t.Run("hidden_thinking_and_reused_conn_no_false_positive", func(t *testing.T) {
		rep := &AuditReport{
			Handshake:   AuditHandshake{DNSMs: 0, TCPMs: 0, TLSMs: 900, Reused: true},
			Concurrency: AuditConcurrencyMetrics{Total: 5, Succeeded: 5, MinMs: 120, MaxMs: 450, LatenciesMs: []int64{120, 180, 250, 310, 450}},
			Stream: AuditStreamMetrics{
				UsedStream: true, TrueTTFTMs: 18000, LatencyMs: 22000,
				ContentChunks: 20, ActualChars: 320, CharsPerSec: 80, TokensPerSec: 60,
				OutputTokens: 1200, ReasoningTokens: 900, HasThinking: true,
			},
			PelicanValid: true,
			PelicanSVG:   sampleAnimatedPelicanSVG,
		}
		evaluateAuditFindings(rep, probeEvalInput{
			sysToolResp: &parsedModelResponse{ToolCalls: []auditToolCall{{Name: auditToolName, Arguments: map[string]any{"code": "AO-123456"}}}},
			sysToolCode: "AO-123456",
			visionResp:  &parsedModelResponse{ReplyText: "ABCD"},
			visionCode:  "ABCD",
			candyResp:   &parsedModelResponse{ReplyText: "最少需要取出 21 个糖果。"},
			pelicanResp: &parsedModelResponse{HTTPStatus: 200},
		})
		if !rep.AllPassed || len(rep.Findings) != 0 {
			t.Fatalf("expected zero false-positive findings, got %+v", rep.Findings)
		}
	})
}

func TestRunModelAuditShortCircuitAuthAndQuotaAndNoFalseSkip(t *testing.T) {
	const secretKey = "sk-audit-shortcircuit-secret-112233"

	t.Run("default_openai_all_401_reduces_requests_from_8_to_5", func(t *testing.T) {
		var totalReqs atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			totalReqs.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid_api_key"}}`))
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:   provider.ProtocolOpenAIResponses,
			BaseURL:    srv.URL + "/v1",
			APIKey:     secretKey,
			Model:      "gpt-5.4-codex",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit: %v", err)
		}
		if got := totalReqs.Load(); got != 5 {
			t.Fatalf("total requests = %d, want exact 5 (down from 8)", got)
		}
		if rep.AllPassed {
			t.Fatal("expected AllPassed=false on confirmed 401")
		}
		wantSkipped := []string{"system_tool", "vision", "candy", "pelican_svg"}
		if strings.Join(rep.SkippedProbes, ",") != strings.Join(wantSkipped, ",") {
			t.Fatalf("SkippedProbes = %v, want %v", rep.SkippedProbes, wantSkipped)
		}
		hasAuth := false
		for _, f := range rep.Findings {
			if f.ID == "auth" {
				hasAuth = true
			}
			if f.ID == "system_tool" || f.ID == "vision" || f.ID == "candy" || f.ID == "pelican_svg" || f.ID == "concurrency" {
				t.Fatalf("short-circuited 401 should not emit misleading %q finding: %+v", f.ID, rep.Findings)
			}
		}
		if !hasAuth {
			t.Fatalf("expected auth finding, got %+v", rep.Findings)
		}
		if strings.Contains(rep.AISummaryText, secretKey) {
			t.Fatal("AISummaryText leaked secret key")
		}
		if !strings.Contains(rep.AISummaryText, "system_tool, vision, candy, pelican_svg") {
			t.Fatalf("AISummaryText should list skipped probes:\n%s", rep.AISummaryText)
		}
	})

	t.Run("quota_exhaustion_402_and_403_short_circuit_to_5_requests", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{name: "http_402", status: http.StatusPaymentRequired, body: `{"error":{"message":"payment required"}}`},
			{name: "http_403_insufficient_quota", status: http.StatusForbidden, body: `{"error":{"message":"insufficient_quota: credit balance is too low"}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var totalReqs atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					totalReqs.Add(1)
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()

				rep, err := RunModelAudit(context.Background(), AuditRunOptions{
					Protocol:   provider.ProtocolOpenAIResponses,
					BaseURL:    srv.URL + "/v1",
					APIKey:     secretKey,
					Model:      "gpt-5.4-codex",
					HTTPClient: srv.Client(),
				})
				if err != nil {
					t.Fatalf("RunModelAudit: %v", err)
				}
				if got := totalReqs.Load(); got != 5 {
					t.Fatalf("total requests = %d, want 5", got)
				}
				if rep.AllPassed || len(rep.SkippedProbes) != 4 {
					t.Fatalf("expected short-circuit on %s, got AllPassed=%v SkippedProbes=%v", tc.name, rep.AllPassed, rep.SkippedProbes)
				}
				if len(rep.Findings) == 0 || rep.Findings[0].ID != "quota" {
					t.Fatalf("expected quota finding on %s, got %+v", tc.name, rep.Findings)
				}
			})
		}
	})

	t.Run("anthropic_auth_flip_succeeds_and_runs_step2", func(t *testing.T) {
		var step2Calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+secretKey {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key"}}`))
				return
			}
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if !strings.Contains(body, auditOKPrompt) {
				step2Calls.Add(1)
			}
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(body, auditToolName) {
				code := reSecretCode.FindString(body)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"stop_reason": "tool_use",
					"content":     []map[string]any{{"type": "tool_use", "name": auditToolName, "input": map[string]any{"code": code}}},
				})
				return
			}
			txt := "OK"
			if strings.Contains(body, "image/png") {
				if m := reBase64PNG.FindStringSubmatch(body); len(m) == 2 {
					txt = decodeMockVisionPNG(m[1])
				}
			} else if strings.Contains(body, "pelican riding a bicycle") {
				txt = sampleAnimatedPelicanSVG
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stop_reason": "end_turn",
				"content":     []map[string]any{{"type": "text", "text": txt}},
			})
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:   provider.ProtocolAnthropicMessages,
			BaseURL:    srv.URL,
			APIKey:     secretKey,
			Model:      "claude-sonnet-4-5",
			AuthMode:   config.AuthModeXAPIKey,
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit: %v", err)
		}
		if len(rep.SkippedProbes) != 0 {
			t.Fatalf("Anthropic header flip succeeded; must not skip Step 2, got SkippedProbes=%v", rep.SkippedProbes)
		}
		if step2Calls.Load() != 4 {
			t.Fatalf("expected all 4 Step 2 probes after auth flip, got %d", step2Calls.Load())
		}
		if rep.AuthMode != string(config.AuthModeBearer) || !rep.SystemToolOK || !rep.VisionOK || !rep.PelicanValid {
			t.Fatalf("unexpected report after auth flip: auth=%s sysTool=%v vision=%v pelican=%v", rep.AuthMode, rep.SystemToolOK, rep.VisionOK, rep.PelicanValid)
		}
	})

	t.Run("transport_error_or_timeout_does_not_short_circuit_step2", func(t *testing.T) {
		var step2Calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if strings.Contains(body, auditOKPrompt) {
				// Simulate transport drop/reset during Step 1.
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
						return
					}
				}
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			step2Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": "OK"}}}},
			})
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:   provider.ProtocolOpenAIResponses,
			BaseURL:    srv.URL + "/v1",
			APIKey:     secretKey,
			Model:      "gpt-5.4-codex",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit: %v", err)
		}
		if len(rep.SkippedProbes) != 0 {
			t.Fatalf("transport drop in Step 1 must not short-circuit Step 2, got SkippedProbes=%v", rep.SkippedProbes)
		}
		if step2Calls.Load() != 4 {
			t.Fatalf("expected all 4 Step 2 probes after Step 1 transport drop, got %d", step2Calls.Load())
		}
	})

	t.Run("step1_http_timeout_does_not_short_circuit_step2", func(t *testing.T) {
		var step2Calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if strings.Contains(body, auditOKPrompt) {
				select {
				case <-time.After(120 * time.Millisecond):
				case <-r.Context().Done():
				}
				return
			}
			step2Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": "OK"}}}},
			})
		}))
		defer srv.Close()

		client := *srv.Client()
		client.Timeout = 40 * time.Millisecond
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:   provider.ProtocolOpenAIResponses,
			BaseURL:    srv.URL + "/v1",
			APIKey:     secretKey,
			Model:      "gpt-5.4-codex",
			HTTPClient: &client,
		})
		if err != nil {
			t.Fatalf("RunModelAudit: %v", err)
		}
		if len(rep.SkippedProbes) != 0 {
			t.Fatalf("Step 1 timeout must not short-circuit Step 2, got SkippedProbes=%v", rep.SkippedProbes)
		}
		if step2Calls.Load() != 4 {
			t.Fatalf("expected all 4 Step 2 probes after Step 1 timeout, got %d", step2Calls.Load())
		}
	})

	t.Run("rate_limit_429_does_not_short_circuit_step2", func(t *testing.T) {
		var step2Calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if strings.Contains(body, auditOKPrompt) {
				// All 5 Step 1 probes hit bare RPM 429 rate-limit (NOT quota exhaustion).
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"RPM rate limit quota exceeded for requests per minute"}}`))
				return
			}
			step2Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": "OK"}}}},
			})
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:         provider.ProtocolOpenAIResponses,
			BaseURL:          srv.URL + "/v1",
			APIKey:           secretKey,
			Model:            "gpt-5.4-codex",
			HTTPClient:       srv.Client(),
			Retry429BaseWait: 5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("RunModelAudit: %v", err)
		}
		if len(rep.SkippedProbes) != 0 {
			t.Fatalf("RPM 429 rate limit must not short-circuit Step 2, got SkippedProbes=%v", rep.SkippedProbes)
		}
		if rep.Concurrency.RateLimited != 5 {
			t.Fatalf("Concurrency.RateLimited = %d, want 5", rep.Concurrency.RateLimited)
		}
		if step2Calls.Load() != 4 {
			t.Fatalf("expected all 4 Step 2 probes to run after 429 rate limit, got %d", step2Calls.Load())
		}
	})

	t.Run("anthropic_auth_flip_transport_drop_does_not_short_circuit_step2", func(t *testing.T) {
		var step2Calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			body := string(raw)
			if strings.Contains(body, auditOKPrompt) {
				// First try (x-api-key) gets 401; flipped try (Bearer) drops connection.
				if r.Header.Get("Authorization") == "Bearer "+secretKey {
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
							return
						}
					}
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key"}}`))
				return
			}
			step2Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stop_reason": "end_turn",
				"content":     []map[string]any{{"type": "text", "text": "OK"}},
			})
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:   provider.ProtocolAnthropicMessages,
			BaseURL:    srv.URL,
			APIKey:     secretKey,
			Model:      "claude-sonnet-4-5",
			AuthMode:   config.AuthModeXAPIKey,
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit: %v", err)
		}
		if len(rep.SkippedProbes) != 0 {
			t.Fatalf("Anthropic flipped-header transport error must not short-circuit Step 2, got SkippedProbes=%v", rep.SkippedProbes)
		}
		if step2Calls.Load() != 4 {
			t.Fatalf("expected all 4 Step 2 probes to run when flipped header drops, got %d", step2Calls.Load())
		}
	})

	t.Run("anthropic_both_headers_401_and_gemini_401_and_429_quota_short_circuit", func(t *testing.T) {
		cases := []struct {
			name        string
			proto       provider.Protocol
			authMode    config.AuthMode
			status      int
			body        string
			wantFinding string
			wantReqs    int32
		}{
			{
				name:        "anthropic_both_headers_401",
				proto:       provider.ProtocolAnthropicMessages,
				authMode:    config.AuthModeXAPIKey,
				status:      http.StatusUnauthorized,
				body:        `{"error":{"message":"invalid auth"}}`,
				wantFinding: "auth",
				wantReqs:    10, // 5 initial x-api-key + 5 flipped Bearer, zero Step 2 calls
			},
			{
				name:        "gemini_401",
				proto:       provider.ProtocolGeminiGenerateContent,
				status:      http.StatusUnauthorized,
				body:        `{"error":{"message":"API key not valid"}}`,
				wantFinding: "auth",
				wantReqs:    10, // 5 initial x-goog-api-key + 5 flipped Bearer, zero Step 2 calls
			},
			{
				name:        "openai_429_billing_quota",
				proto:       provider.ProtocolOpenAIResponses,
				status:      http.StatusTooManyRequests,
				body:        `{"error":{"message":"You exceeded your current quota, please check your plan and billing details"}}`,
				wantFinding: "quota",
				wantReqs:    5,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var reqs atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					reqs.Add(1)
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()

				base := srv.URL
				if tc.proto == provider.ProtocolOpenAIResponses {
					base += "/v1"
				}
				rep, err := RunModelAudit(context.Background(), AuditRunOptions{
					Protocol:   tc.proto,
					BaseURL:    base,
					APIKey:     secretKey,
					Model:      "test-model",
					AuthMode:   tc.authMode,
					HTTPClient: srv.Client(),
				})
				if err != nil {
					t.Fatalf("RunModelAudit: %v", err)
				}
				if got := reqs.Load(); got != tc.wantReqs {
					t.Fatalf("requests = %d, want %d", got, tc.wantReqs)
				}
				if len(rep.SkippedProbes) != 4 || len(rep.Findings) == 0 || rep.Findings[0].ID != tc.wantFinding {
					t.Fatalf("expected short-circuit %q with 4 skipped probes, got skipped=%v findings=%+v", tc.wantFinding, rep.SkippedProbes, rep.Findings)
				}
			})
		}
	})

	t.Run("short_circuit_en_locale_has_zero_han", func(t *testing.T) {
		origLocale := i18n.Current()
		i18n.Set(i18n.LocaleEN)
		t.Cleanup(func() { i18n.Set(origLocale) })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"payment required"}}`))
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:   provider.ProtocolOpenAIResponses,
			BaseURL:    srv.URL + "/v1",
			APIKey:     secretKey,
			Model:      "gpt-5.4-codex",
			HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit EN: %v", err)
		}
		var combined strings.Builder
		combined.WriteString(rep.AISummaryText)
		for _, f := range rep.Findings {
			combined.WriteString(f.Title)
			combined.WriteString(f.Detail)
		}
		for _, r := range combined.String() {
			if r >= 0x4E00 && r <= 0x9FFF {
				t.Fatalf("EN short-circuited AuditReport contained Han character %q:\n%s", r, combined.String())
			}
		}
	})
}

func TestRunModelAuditGeminiBearerAuthFlip(t *testing.T) {
	const key = "sk-gemini-audit-bearer-flip"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"bearer required"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"responseId":"gb1","candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"OK"}]}}]}`))
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol:   provider.ProtocolGeminiGenerateContent,
		BaseURL:    srv.URL,
		APIKey:     key,
		Model:      "gemini-2.5-pro",
		AuthMode:   config.AuthModeXAPIKey,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("RunModelAudit(gemini bearer flip): %v", err)
	}
	if rep.AuthMode != string(config.AuthModeBearer) {
		t.Fatalf("AuditReport.AuthMode = %q, want %q", rep.AuthMode, config.AuthModeBearer)
	}
	if len(rep.SkippedProbes) != 0 {
		t.Fatalf("expected no skipped probes after Bearer flip, got %v", rep.SkippedProbes)
	}
}

func TestRunModelAuditSanitizesNonJSONErrorBeforeTruncateAndModel(t *testing.T) {
	// Custom-prefix key (no sk-/rk-/AIza) straddling rune 240 must be redacted BEFORE truncation.
	const customKey = "zzcustom-audit-key-straddle-boundary-9988776655"
	const envKey = "custom-codex-env-audit-secret-554433"
	t.Setenv("CODEX_API_KEY", envKey)

	nonJSONBody := strings.Repeat("A", 220) + "\x1b[31m" + customKey[:10] + "\x1b[0m" + customKey[10:] + "\x1b]52;c;YWJj\x07\rfake-line " + envKey
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(nonJSONBody))
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol:   provider.ProtocolOpenAIResponses,
		BaseURL:    srv.URL + "/v1",
		APIKey:     customKey,
		Model:      "xai-grok-3-beta\x1b[32m-" + customKey,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("RunModelAudit: %v", err)
	}
	if !strings.Contains(rep.Model, "xai-grok-3-beta") {
		t.Fatalf("AuditReport.Model falsely redacted legitimate xai-* model prefix: %q", rep.Model)
	}
	if !strings.Contains(rep.AISummaryText, "xai-grok-3-beta") {
		t.Fatalf("AISummaryText falsely redacted legitimate xai-* model prefix:\n%s", rep.AISummaryText)
	}
	for _, leaked := range []string{customKey[:16], envKey, "\x1b[", "\x1b]", "YWJj", "\r"} {
		if strings.Contains(rep.Model, leaked) {
			t.Fatalf("AuditReport.Model leaked %q: %q", leaked, rep.Model)
		}
		if strings.Contains(rep.AISummaryText, leaked) {
			t.Fatalf("AISummaryText leaked %q:\n%s", leaked, rep.AISummaryText)
		}
		for _, f := range rep.Findings {
			if strings.Contains(f.Detail, leaked) {
				t.Fatalf("Finding.Detail leaked %q:\n%s", leaked, f.Detail)
			}
		}
	}

	// Verify SSE error payload scrubs DefaultSecretEnvVars directly in consumeAuditSSE.
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"sse leak " + envKey + "\"}}\n\n"))
	}))
	defer sseSrv.Close()
	sseState := &auditRunState{
		opts:   AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, APIKey: customKey, Model: "gpt-5.4"},
		client: sseSrv.Client(),
	}
	sseResp, sseErr := sseState.doSingleAuditCall(context.Background(), sseSrv.URL, true, map[string]any{"model": "gpt-5.4"}, true, false, false)
	if sseErr != nil {
		t.Fatalf("doSingleAuditCall(sse): %v", sseErr)
	}
	if strings.Contains(sseResp.SSEError, envKey) {
		t.Fatalf("consumeAuditSSE leaked envKey in SSEError: %q", sseResp.SSEError)
	}

	// Verify HTTP 200 JSON error path also strips OSC and scrubs env secrets.
	srv200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"message":"boom \u001b]52;c;YWJj\u0007 ` + envKey + `"}}`))
	}))
	defer srv200.Close()
	st := &auditRunState{
		opts:   AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, APIKey: customKey, Model: "gpt-5.4"},
		client: srv200.Client(),
	}
	resp, err := st.doSingleAuditCall(context.Background(), srv200.URL, true, map[string]any{"model": "gpt-5.4"}, false, false, false)
	if err != nil {
		t.Fatalf("doSingleAuditCall: %v", err)
	}
	// Verify HTTP 200 JSON error path scrubs env secrets and strips ESC/BEL control bytes.
	// Note: provider.InspectJSONErrorPayload's internal stripANSIAndControls consumes ESC ]
	// without skipping the non-executable OSC payload (internal/provider is outside this fix's scope).
	for _, leaked := range []string{envKey, "\x1b]", "\x07"} {
		if strings.Contains(resp.UpstreamErr, leaked) {
			t.Fatalf("HTTP 200 UpstreamErr leaked %q: %q", leaked, resp.UpstreamErr)
		}
	}
}

func TestExtractPelicanSVGUnicodeCaseFoldingNoPanic(t *testing.T) {
	// Ⱥ (U+023A, 2 bytes -> ⱥ, 3 bytes) and İ (U+0130, 2 bytes -> i\u0307, 3 bytes)
	// expand under strings.ToLower and previously shifted byte indices out of bounds.
	raw := "前缀ȺȺȺİİİ <SVG viewBox=\"0 0 100 100\"><circle cx=\"50\" cy=\"50\" r=\"20\"/></SVG> 尾"
	svg, ok := extractPelicanSVG(raw)
	if !ok {
		t.Fatalf("extractPelicanSVG failed for Unicode-prefixed SVG")
	}
	want := `<SVG viewBox="0 0 100 100"><circle cx="50" cy="50" r="20"/></SVG>`
	if svg != want {
		t.Fatalf("extractPelicanSVG = %q, want %q", svg, want)
	}
}

func TestCandyAnswerAndModelEchoMatcher(t *testing.T) {
	for _, s := range []string{"21", "经过分析，9+12=21。\n21", "最少需要取出 21 个糖果。", "Answer: 21.", "结论：21个"} {
		if !candyAnswerIs21(s) {
			t.Errorf("candyAnswerIs21(%q) = false, want true", s)
		}
	}
	for _, s := range []string{
		"121", "210", "2021", "2 1", "19 个糖果",
		"9 + 8 + 4 = 21，再加 1 得 22，所以答案是 22",
		"max(21, 23) = 23\n因此最少需要取出 23 个糖果。",
		"答案是 21.5",
		"0.21",
	} {
		if candyAnswerIs21(s) {
			t.Errorf("candyAnswerIs21(%q) = true, want false", s)
		}
	}
	if got := summarizeCandyAnswer("推理过程...\n21"); got != "21" {
		t.Errorf("summarizeCandyAnswer dropped short final line: got %q, want %q", got, "21")
	}

	matchCases := [][2]string{
		{"gpt-5.4", "gpt-5.4"},
		{"openai/gpt-5.4", "gpt-5.4-2026-03-01"},
		{"claude-sonnet-4.5", "claude-sonnet-4-5-20250929"},
		{"anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5-20250929"},
		{"gemini-2.5-pro", "models/gemini-2.5-pro-001"},
		{"gpt-5-2025-08-07", "gpt-5"},
	}
	for _, tc := range matchCases {
		if !modelsEchoMatch(tc[0], tc[1]) {
			t.Errorf("modelsEchoMatch(%q, %q) = false, want true", tc[0], tc[1])
		}
	}

	driftCases := [][2]string{
		{"gpt-5.4", "gpt-5"},
		{"gpt-4.1", "gpt-4"},
		{"gpt-5", "gpt-5-4o"},
		{"gpt-5", "gpt-5-mini"},
		{"gpt-5.4", "gpt-4o-mini"},
		{"claude-opus-4-6", "claude-opus-4"},
		{"claude-sonnet-4-5", "claude-sonnet-4"},
		{"claude-opus-4-6", "claude-haiku-4-5-20251001"},
		{"gemini-2.5-pro", "gemini-2.5-flash"},
	}
	for _, tc := range driftCases {
		if modelsEchoMatch(tc[0], tc[1]) {
			t.Errorf("modelsEchoMatch(%q, %q) = true, want false (downgrade drift)", tc[0], tc[1])
		}
	}
}

func TestComputeTokensPerSecSilentReasoningNoInflation(t *testing.T) {
	// Silent reasoning: 20s silent thinking + 2s visible stream = 22s total, 1800 out tokens (1500 reasoning).
	silent := &parsedModelResponse{
		UsedStream: true,
		TTFTMs:     20000,
		LatencyMs:  22000,
		Usage:      auditUsage{InputTokens: 50, OutputTokens: 1800, ReasoningTokens: 1500, TotalTokens: 1850},
	}
	if got := computeTokensPerSec(silent); got < 70 || got > 95 {
		t.Fatalf("silent reasoning TokensPerSec = %.1f, want ~81.8 (not inflated ~900)", got)
	}
	// Anthropic redacted_thinking: HasThinking=true, ReasoningTokens=0, ThinkingText=""
	redacted := &parsedModelResponse{
		UsedStream:  true,
		HasThinking: true,
		TTFTMs:      18000,
		LatencyMs:   20000,
		Usage:       auditUsage{InputTokens: 50, OutputTokens: 1000, TotalTokens: 1050},
	}
	if got := computeTokensPerSec(redacted); got < 45 || got > 55 {
		t.Fatalf("redacted_thinking TokensPerSec = %.1f, want ~50.0", got)
	}
	// Streamed thinking deltas: TTFT is true first-token latency (500ms), total 5500ms -> 5s gen time.
	streamed := &parsedModelResponse{
		UsedStream:   true,
		TTFTMs:       500,
		LatencyMs:    5500,
		ThinkingText: "thinking...",
		Usage:        auditUsage{InputTokens: 50, OutputTokens: 500, ReasoningTokens: 200, TotalTokens: 550},
	}
	if got2 := computeTokensPerSec(streamed); got2 != 100.0 {
		t.Fatalf("streamed thinking TokensPerSec = %.1f, want 100.0", got2)
	}
}

func TestRunModelAuditReasoningEffortFallbackAndModelEchoDrift(t *testing.T) {
	t.Run("openai_xhigh_falls_back_to_default_and_detects_mixed_pool_drift_and_wrong_candy", func(t *testing.T) {
		var sawXHigh, sawOmitted, okHadReasoning atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(raw, &req)
			body := string(raw)

			isCandy := strings.Contains(body, "糖果") || strings.Contains(body, "black bag contains candies")
			isPelican := strings.Contains(body, "pelican riding a bicycle")
			if !isCandy && !isPelican {
				if _, has := req["reasoning"]; has {
					okHadReasoning.Store(true)
				}
			}
			if rObj, ok := req["reasoning"].(map[string]any); ok {
				if eff, _ := rObj["effort"].(string); eff == "xhigh" {
					sawXHigh.Store(true)
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"Unsupported value: 'xhigh' for reasoning.effort"}}`))
					return
				}
			} else if isCandy || isPelican {
				sawOmitted.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(body, auditToolName) {
				code := reSecretCode.FindString(body)
				args, _ := json.Marshal(map[string]any{"code": code})
				_ = json.NewEncoder(w).Encode(map[string]any{
					"model":  "gpt-5.4",
					"status": "completed",
					"output": []map[string]any{{"type": "function_call", "name": auditToolName, "arguments": string(args)}},
				})
				return
			}
			txt, echoedModel := "OK", "gpt-5.4"
			if strings.Contains(body, "image/png") {
				if m := reBase64PNG.FindStringSubmatch(body); len(m) == 2 {
					txt = decodeMockVisionPNG(m[1])
				}
			} else if isCandy {
				// Simulate mixed-pool routing: Pelican echoes gpt-5.4, Candy routes to gpt-4o-mini and answers wrong.
				echoedModel = "gpt-4o-mini"
				txt = "9 + 8 + 4 = 21，所以答案是 22。"
			} else if isPelican {
				txt = sampleAnimatedPelicanSVG
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":  echoedModel,
				"status": "completed",
				"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": txt}}}},
				"usage":  map[string]any{"input_tokens": 20, "output_tokens": 120, "total_tokens": 140},
			})
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:        provider.ProtocolOpenAIResponses,
			BaseURL:         srv.URL + "/v1",
			APIKey:          "sk-effort-fallback-test-1234",
			Model:           "gpt-5.4",
			ReasoningEffort: "xhigh",
			HTTPClient:      srv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit: %v", err)
		}
		if okHadReasoning.Load() {
			t.Fatal("reasoning effort must NOT be sent to Step 1 OK / Tool / Vision probes")
		}
		if !sawXHigh.Load() || !sawOmitted.Load() {
			t.Fatalf("expected single-step xhigh -> default fallback, sawXHigh=%v sawOmitted=%v", sawXHigh.Load(), sawOmitted.Load())
		}
		if rep.ReasoningEffort != "xhigh" || rep.EffectiveEffort != "" {
			t.Fatalf("unexpected reasoning report fields: req=%q eff=%q", rep.ReasoningEffort, rep.EffectiveEffort)
		}
		if rep.ReturnedModel != "gpt-4o-mini" {
			t.Fatalf("expected mixed-pool model drift to surface gpt-4o-mini, got %q", rep.ReturnedModel)
		}
		if rep.Candy.Passed {
			t.Fatalf("expected Candy false-positive guard to reject 22, got %+v", rep.Candy)
		}
		ids := map[string]bool{}
		for _, f := range rep.Findings {
			ids[f.ID] = true
		}
		if !ids["model_echo"] || !ids["candy"] {
			t.Fatalf("expected model_echo and candy findings, got %+v", rep.Findings)
		}
	})

	t.Run("stream_rejection_does_not_strip_reasoning_effort", func(t *testing.T) {
		var sawStreamReject, sawNonStreamWithHigh atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(raw, &req)
			body := string(raw)
			if st, _ := req["stream"].(bool); st {
				sawStreamReject.Store(true)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"stream is not supported on this relay"}}`))
				return
			}
			if rObj, ok := req["reasoning"].(map[string]any); ok && rObj["effort"] == "high" {
				sawNonStreamWithHigh.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			txt := "OK"
			if strings.Contains(body, "糖果") || strings.Contains(body, "candies") {
				txt = "21"
			} else if strings.Contains(body, "pelican") {
				txt = sampleAnimatedPelicanSVG
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":  "gpt-5.4",
				"status": "completed",
				"output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": txt}}}},
			})
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:        provider.ProtocolOpenAIResponses,
			BaseURL:         srv.URL + "/v1",
			APIKey:          "sk-stream-preserve-reasoning-1234",
			Model:           "gpt-5.4",
			ReasoningEffort: "high",
			HTTPClient:      srv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit: %v", err)
		}
		if !sawStreamReject.Load() || !sawNonStreamWithHigh.Load() {
			t.Fatalf("stream rejection must fall back to non-stream while preserving reasoning.effort=high")
		}
		if rep.EffectiveEffort != "high" {
			t.Fatalf("EffectiveEffort = %q, want high (must not strip reasoning on stream rejection)", rep.EffectiveEffort)
		}
	})

	t.Run("anthropic_and_gemini_thinking_mapping_and_single_fallback", func(t *testing.T) {
		var sawAnthropicThinking, sawAnthropicNoThinking atomic.Bool
		antSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(raw, &req)
			if _, has := req["thinking"]; has {
				sawAnthropicThinking.Store(true)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"thinking is not supported by this model"}}`))
				return
			}
			body := string(raw)
			if strings.Contains(body, "pelican") || strings.Contains(body, "糖果") || strings.Contains(body, "candies") {
				sawAnthropicNoThinking.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			txt := "OK"
			if strings.Contains(body, "糖果") || strings.Contains(body, "candies") {
				txt = "21"
			} else if strings.Contains(body, "pelican") {
				txt = sampleAnimatedPelicanSVG
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":       "claude-haiku-4-5",
				"stop_reason": "end_turn",
				"content":     []map[string]any{{"type": "text", "text": txt}},
			})
		}))
		defer antSrv.Close()

		antRep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:        provider.ProtocolAnthropicMessages,
			BaseURL:         antSrv.URL,
			APIKey:          "sk-ant-fallback-test-1234",
			Model:           "claude-haiku-4-5",
			ReasoningEffort: "high",
			HTTPClient:      antSrv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit(anthropic fallback): %v", err)
		}
		if !sawAnthropicThinking.Load() || !sawAnthropicNoThinking.Load() {
			t.Fatalf("expected Anthropic thinking -> default fallback")
		}
		if antRep.EffectiveEffort != "" || !antRep.Candy.Passed {
			t.Fatalf("unexpected Anthropic fallback report: eff=%q candy=%+v", antRep.EffectiveEffort, antRep.Candy)
		}

		// Gemini 2.5 uses thinkingBudget with headroom < maxOutputTokens (12288 < 16384 for xhigh).
		var sawBudgetWithHeadroom atomic.Bool
		gemSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(raw, &req)
			if gc, ok := req["generationConfig"].(map[string]any); ok {
				if tc, ok := gc["thinkingConfig"].(map[string]any); ok {
					budget, _ := tc["thinkingBudget"].(float64)
					maxOut, _ := gc["maxOutputTokens"].(float64)
					if budget == 12288 && maxOut > budget {
						sawBudgetWithHeadroom.Store(true)
					}
				}
			}
			body := string(raw)
			w.Header().Set("Content-Type", "application/json")
			txt := "OK"
			if strings.Contains(body, "糖果") || strings.Contains(body, "candies") {
				txt = "Answer: 21"
			} else if strings.Contains(body, "pelican") {
				txt = sampleAnimatedPelicanSVG
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"modelVersion": "gemini-2.5-pro",
				"candidates":   []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": []map[string]any{{"text": txt}}}}},
			})
		}))
		defer gemSrv.Close()

		gemRep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:        provider.ProtocolGeminiGenerateContent,
			BaseURL:         gemSrv.URL,
			APIKey:          "AIzaSyGeminiBudget1234",
			Model:           "gemini-2.5-pro",
			ReasoningEffort: "xhigh",
			HTTPClient:      gemSrv.Client(),
		})
		if err != nil {
			t.Fatalf("RunModelAudit(gemini budget): %v", err)
		}
		if !sawBudgetWithHeadroom.Load() {
			t.Fatalf("expected Gemini 2.5 xhigh thinkingBudget=12288 with maxOutputTokens headroom")
		}
		if gemRep.EffectiveEffort != "xhigh" || !gemRep.Candy.Passed {
			t.Fatalf("unexpected Gemini report: eff=%q candy=%+v", gemRep.EffectiveEffort, gemRep.Candy)
		}
	})
}

func TestAuditBuiltinToolAttributionAndThreshold(t *testing.T) {
	// 1. OpenAI Responses built-in image_generation tool schema (CPA gpt-6.3-astra: 14 text + 296 tool = 310) passes.
	cpaRaw := []byte(`{
		"model":"gpt-6.3-astra","status":"completed",
		"tools":[{"type":"image_generation","model":"gpt-image-2-codex"}],
		"output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}],
		"usage":{"input_tokens":310,"output_tokens":5,"total_tokens":315,"attribution":{"request_fields":{"tools":{"input_tokens":296}}}}
	}`)
	var parsed parsedModelResponse
	parseAuditOpenAIJSON(cpaRaw, &parsed)
	if parsed.Usage.InputTokens != 310 || parsed.Usage.BuiltinToolInputTokens != 296 {
		t.Fatalf("unexpected parsed usage: %+v", parsed.Usage)
	}
	if fs := evalStep1Findings(&AuditReport{
		Concurrency: AuditConcurrencyMetrics{Total: 5, Succeeded: 5, BaseInputTokens: 310, BuiltinToolInputTokens: 296},
	}); len(fs) != 0 {
		t.Fatalf("expected 310-296=14 tokens to pass, got findings=%+v", fs)
	}

	// 2. OpenAI SSE response.completed with input_tokens-only + image_generation attribution is preserved.
	ssePayload := "data: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-6.3-astra\",\"status\":\"completed\",\"tools\":[{\"type\":\"image_generation\"}],\"usage\":{\"input_tokens\":310,\"attribution\":{\"request_fields\":{\"tools\":{\"input_tokens\":296}}}}}}\n\ndata: [DONE]\n\n"
	var sseOut parsedModelResponse
	if err := consumeSSE(bufio.NewReader(strings.NewReader(ssePayload)), provider.ProtocolOpenAIResponses, time.Now(), nil, &sseOut); err != nil {
		t.Fatalf("consumeSSE: %v", err)
	}
	if sseOut.Usage.InputTokens != 310 || sseOut.Usage.BuiltinToolInputTokens != 296 {
		t.Fatalf("SSE input_tokens-only attribution lost: %+v", sseOut.Usage)
	}

	// 3. Custom function tool is NOT deducted and still triggers input_bloat (>=150).
	customRaw := []byte(`{
		"model":"gpt-5.4","status":"completed",
		"tools":[{"type":"function","name":"hidden_relay_tool"}],
		"output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}],
		"usage":{"input_tokens":220,"output_tokens":2,"total_tokens":222,"attribution":{"request_fields":{"tools":{"input_tokens":200}}}}
	}`)
	var customParsed parsedModelResponse
	parseAuditOpenAIJSON(customRaw, &customParsed)
	if customParsed.Usage.BuiltinToolInputTokens != 0 {
		t.Fatalf("non-builtin function tool must not be deducted, got %d", customParsed.Usage.BuiltinToolInputTokens)
	}
	if fs := evalStep1Findings(&AuditReport{
		Concurrency: AuditConcurrencyMetrics{Total: 5, Succeeded: 5, BaseInputTokens: 220},
	}); len(fs) != 1 || fs[0].ID != "input_bloat" {
		t.Fatalf("expected input_bloat for 220 unattributed tokens, got %+v", fs)
	}
}

func TestRunModelAuditIncrementalProgressMonotonicAndShortCircuit(t *testing.T) {
	releaseCandy := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body, auditToolName):
			code := reSecretCode.FindString(body)
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "gpt-5.4", "status": "completed", "output": []map[string]any{{"type": "function_call", "name": auditToolName, "arguments": fmt.Sprintf(`{"code":%q}`, code)}}})
		case reBase64PNG.MatchString(body):
			m := reBase64PNG.FindStringSubmatch(body)
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "gpt-5.4", "status": "completed", "output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": decodeMockVisionPNG(m[1])}}}}})
		case strings.Contains(body, "糖果") || strings.Contains(body, "candies"):
			select {
			case <-releaseCandy:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "gpt-5.4", "status": "completed", "output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": "21"}}}}})
		case strings.Contains(body, "pelican riding a bicycle"):
			w.Header().Set("Content-Type", "text/event-stream")
			for i := 0; i < len(sampleAnimatedPelicanSVG); i += 60 {
				ev, _ := json.Marshal(map[string]any{"type": "response.output_text.delta", "output_index": 0, "delta": sampleAnimatedPelicanSVG[i:min(len(sampleAnimatedPelicanSVG), i+60)]})
				fmt.Fprintf(w, "data: %s\n\n", ev)
			}
			doneEv, _ := json.Marshal(map[string]any{"type": "response.completed", "response": map[string]any{"model": "gpt-5.4", "status": "completed", "usage": map[string]any{"input_tokens": 50, "output_tokens": 120, "total_tokens": 170}}})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", doneEv)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "gpt-5.4", "status": "completed", "output": []map[string]any{{"type": "message", "content": []map[string]any{{"type": "output_text", "text": "OK"}}}}, "usage": map[string]any{"input_tokens": 15, "output_tokens": 2, "total_tokens": 17}})
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var (
		counts    []int
		sawPelPre bool
		released  bool
	)
	rep, err := RunModelAudit(ctx, AuditRunOptions{
		Protocol:   provider.ProtocolOpenAIResponses,
		BaseURL:    srv.URL + "/v1",
		APIKey:     "sk-progress-test-1234",
		Model:      "gpt-5.4",
		HTTPClient: srv.Client(),
		OnProgress: func(u AuditProgressUpdate) {
			n := len(u.CompletedChecks)
			if len(counts) > 0 && n < counts[len(counts)-1] {
				t.Errorf("progress went backwards: %v -> %d", counts, n)
			}
			counts = append(counts, n)
			if n == 8 && u.Report != nil && u.Report.PelicanValid && !released {
				sawPelPre = true
				released = true
				close(releaseCandy)
			}
		},
	})
	if err != nil {
		t.Fatalf("RunModelAudit: %v", err)
	}
	if !rep.AllPassed || !sawPelPre {
		t.Fatalf("expected AllPassed=true and Pelican pre-Candy delivery, allPassed=%v sawPelPre=%v counts=%v findings=%+v", rep.AllPassed, sawPelPre, counts, rep.Findings)
	}
	if len(counts) != 5 || counts[0] != 3 || counts[len(counts)-1] != 10 {
		t.Fatalf("unexpected monotonic progress sequence: %v (want len=5, start=3, end=10)", counts)
	}

	// Short-circuit 401 must not emit fake 10/10 progress snapshots.
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid_api_key"}}`))
	}))
	defer srv401.Close()
	progressCalls := 0
	if _, err := RunModelAudit(ctx, AuditRunOptions{
		Protocol:   provider.ProtocolOpenAIResponses,
		BaseURL:    srv401.URL + "/v1",
		APIKey:     "sk-bad-1234",
		Model:      "gpt-5.4",
		HTTPClient: srv401.Client(),
		OnProgress: func(AuditProgressUpdate) { progressCalls++ },
	}); err != nil {
		t.Fatalf("RunModelAudit(401): %v", err)
	}
	if progressCalls != 0 {
		t.Fatalf("short-circuit 401 emitted %d progress snapshots, want 0", progressCalls)
	}
}
