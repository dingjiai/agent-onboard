package verify

import (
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
				isPelican := strings.Contains(body, "pelican riding a bicycle")

				switch tc.proto {
				case provider.ProtocolAnthropicMessages:
					if isPelican {
						w.Header().Set("Content-Type", "text/event-stream")
						fl, _ := w.(http.Flusher)
						chunks := []string{sampleAnimatedPelicanSVG[:120], sampleAnimatedPelicanSVG[120:260], sampleAnimatedPelicanSVG[260:]}
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":40,\"output_tokens\":0}}}\n\n")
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
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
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
								"candidates": []map[string]any{{"finishReason": "", "content": map[string]any{"parts": []map[string]any{{"text": ch}}}}},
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
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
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
						_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":40,\"output_tokens\":140,\"total_tokens\":180}}}\n\n")
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if isTool {
						code := reSecretCode.FindString(body)
						args, _ := json.Marshal(map[string]any{"code": code})
						_ = json.NewEncoder(w).Encode(map[string]any{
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
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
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
			if !rep.SystemToolOK || !rep.VisionOK || !rep.PelicanValid || !rep.PelicanAnimated {
				t.Fatalf("%s flags mismatch: sysTool=%v vision=%v pelican=%v anim=%v", tc.name, rep.SystemToolOK, rep.VisionOK, rep.PelicanValid, rep.PelicanAnimated)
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
			pelicanResp: &parsedModelResponse{HTTPStatus: 200},
		})
		if !rep.AllPassed || len(rep.Findings) != 0 {
			t.Fatalf("expected zero false-positive findings, got %+v", rep.Findings)
		}
	})
}
