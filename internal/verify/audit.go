package verify

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

const maxAuditRawExcerptRunes, maxAuditRetry429Wait = 1200, 3 * time.Second

// AuditRunOptions configures a pure in-memory model authenticity & degradation audit.
type AuditRunOptions struct {
	Protocol           provider.Protocol
	BaseURL            string
	APIKey             string
	Model              string
	AuthMode           config.AuthMode
	IncludeLongContext bool
	Concurrency        int
	HTTPClient         *http.Client
	ProxyConfig        *netutil.ProxyConfig
	OnProgress         func(done, total int, itemTitle string)
	Retry429BaseWait   time.Duration
}

type auditRunState struct {
	opts                                                               AuditRunOptions
	client                                                             *http.Client
	normalizedBase, endpoint                                           string
	useBearerAuth, stripTemperature, forceNonStream, forceGeminiStream atomic.Bool
}

func (s *auditRunState) shouldStream() bool {
	if s.opts.Protocol == provider.ProtocolGeminiGenerateContent {
		return s.forceGeminiStream.Load()
	}
	return !s.forceNonStream.Load()
}

// RunModelAudit runs the pure local authenticity & degradation benchmark suite against
// an already-validated endpoint using the target's native wire protocol.
func RunModelAudit(ctx context.Context, opts AuditRunOptions) (*AuditReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Protocol == "" {
		opts.Protocol = provider.ProtocolOpenAIResponses
	}
	if opts.Model = strings.TrimSpace(opts.Model); opts.Model == "" {
		return nil, errors.New(i18n.T("缺少待检测的模型名称", "missing model name for audit"))
	}
	var err error
	if opts.APIKey, err = provider.NormalizeKey(opts.APIKey); err != nil {
		return nil, err
	}
	normBase, endpoint, err := resolveAuditEndpoint(opts.Protocol, opts.BaseURL, opts.Model)
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		proxyCfg := netutil.ResolveOrOverride(ctx, opts.ProxyConfig)
		tr := netutil.NewTransport(proxyCfg)
		tr.ResponseHeaderTimeout = 180 * time.Second
		defer tr.CloseIdleConnections()
		client = &http.Client{Transport: tr, CheckRedirect: netutil.NewHTTPClient(0, proxyCfg).CheckRedirect}
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 3
	}
	if opts.Retry429BaseWait <= 0 {
		opts.Retry429BaseWait = 1200 * time.Millisecond
	}
	conc, st := min(4, opts.Concurrency), &auditRunState{opts: opts, client: client, normalizedBase: normBase, endpoint: endpoint}
	st.useBearerAuth.Store(opts.Protocol == provider.ProtocolOpenAIResponses || (opts.Protocol == provider.ProtocolAnthropicMessages && opts.AuthMode == config.AuthModeBearer))

	auditStart, deck := time.Now(), buildAuditDeck(opts.IncludeLongContext)
	totalPlanned, doneCounter := len(deck.Initial), atomic.Int32{}
	results := st.runBatch(ctx, deck.Initial, conc, false, &doneCounter, totalPlanned)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	tier, tierAssumed, tierLabel := ClassifyModelTier(opts.Model)
	initialScore, initialErrors := computeNormalizedScore(results)
	toolBroken := slices.ContainsFunc(results, func(r AuditItemResult) bool {
		return r.Category == AuditCatToolCall && r.Status == ItemStatusFailed && len(r.ToolCalls) == 0
	})
	tieBreakerUsed := tier == TierFlagship && !toolBroken && initialErrors < 2 && initialScore >= 55 && initialScore <= 74
	if tieBreakerUsed {
		extra := buildTieBreakerQuestions(deck.UsedLiveBench, deck.UsedGSMTemplate)
		totalPlanned += len(extra)
		results = append(results, st.runBatch(ctx, extra, conc, true, &doneCounter, totalPlanned)...)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	tempDesc, streamDesc, authStr := "temperature=0", "stream=true (SSE)", string(config.AuthModeXAPIKey)
	if st.useBearerAuth.Load() {
		authStr = string(config.AuthModeBearer)
	}
	if st.stripTemperature.Load() {
		tempDesc = i18n.T("已自动省略（推理/思考模型不支持 temperature=0）", "omitted (reasoning/thinking model)")
	}
	if opts.Protocol == provider.ProtocolGeminiGenerateContent {
		authStr, streamDesc = "x-goog-api-key", "generateContent (JSON)"
		if st.forceGeminiStream.Load() {
			streamDesc = "streamGenerateContent (SSE)"
		}
	} else if st.forceNonStream.Load() {
		streamDesc = "stream=false (JSON)"
	}
	report := &AuditReport{
		Protocol: string(opts.Protocol), Endpoint: redact.ScrubLogText(endpoint, opts.APIKey), AuthMode: authStr,
		Model: opts.Model, ExpectedTier: tier, TierAssumed: tierAssumed, TierLabel: tierLabel,
		EffectiveTemperature: tempDesc, StreamMode: streamDesc, IncludeLongContext: opts.IncludeLongContext,
		TieBreakerUsed: tieBreakerUsed, TotalDurationMs: time.Since(auditStart).Milliseconds(), Items: results,
	}
	finalizeAuditVerdict(report)
	return report, nil
}

func resolveAuditEndpoint(proto provider.Protocol, rawBase, model string) (string, string, error) {
	switch proto {
	case provider.ProtocolAnthropicMessages:
		b, err := provider.NormalizeAnthropicBaseURL(rawBase)
		return b, strings.TrimRight(b, "/") + provider.ProtocolMeta[proto].VerifyPath, err
	case provider.ProtocolGeminiGenerateContent:
		b, err := provider.NormalizeGeminiBaseURL(rawBase)
		return b, strings.TrimRight(b, "/") + "/v1beta/models/" + url.PathEscape(strings.TrimSpace(model)) + ":generateContent", err
	default:
		b, err := provider.NormalizeBaseURL(rawBase)
		return b, strings.TrimRight(b, "/") + provider.ProtocolMeta[provider.ProtocolOpenAIResponses].VerifyPath, err
	}
}

func auditAuthHeaders(proto provider.Protocol, useBearer bool, key string) [][2]string {
	switch proto {
	case provider.ProtocolGeminiGenerateContent:
		return [][2]string{{"x-goog-api-key", key}}
	case provider.ProtocolAnthropicMessages:
		auth := [2]string{"x-api-key", key}
		if useBearer {
			auth = [2]string{"Authorization", "Bearer " + key}
		}
		return [][2]string{auth, {"anthropic-version", provider.AnthropicVersion}}
	default:
		return [][2]string{{"Authorization", "Bearer " + key}}
	}
}

func (s *auditRunState) runBatch(ctx context.Context, questions []AuditQuestion, concurrency int, isTieBreaker bool, doneCounter *atomic.Int32, totalPlanned int) []AuditItemResult {
	out, sem := make([]AuditItemResult, len(questions)), make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, q := range questions {
		wg.Add(1)
		go func(idx int, q AuditQuestion) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			out[idx] = s.executeQuestion(ctx, q, isTieBreaker)
			if s.opts.OnProgress != nil {
				s.opts.OnProgress(int(doneCounter.Add(1)), totalPlanned, out[idx].Title)
			}
		}(i, q)
	}
	wg.Wait()
	return out
}

type parsedModelResponse struct {
	ReplyText, ThinkingText, RawExcerpt, EndpointUsed, SSEError, UpstreamErr string
	HasThinking, Truncated, UsedStream, AuthFailed, RateLimited              bool
	ToolCalls                                                                []AuditToolCall
	Usage                                                                    AuditUsage
	LatencyMs, TTFTMs                                                        int64
	HTTPStatus                                                               int
	RetryAfter                                                               time.Duration
}

func (s *auditRunState) executeQuestion(ctx context.Context, q AuditQuestion, isTieBreaker bool) AuditItemResult {
	title, timeout := i18n.T(q.TitleZH, q.TitleEN), 90*time.Second
	if isTieBreaker {
		title = i18n.Tf("[临界复核] %s", "[Tie-Breaker] %s", title)
	}
	if q.Category == AuditCatRULER || q.Category == AuditCatPelican {
		timeout = 180 * time.Second
	}
	itemCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	qRes, reqErr := s.callWithAdaptiveRetries(itemCtx, q)
	usedStream, endpointUsed := s.shouldStream(), s.endpoint
	if qRes != nil {
		usedStream = qRes.UsedStream
		if qRes.EndpointUsed != "" {
			endpointUsed = qRes.EndpointUsed
		}
	}
	previewRaw := marshalPrettyNoEscape(s.buildPayload(q, true, usedStream, !s.stripTemperature.Load()))
	res := AuditItemResult{
		ID: q.ID, Category: q.Category, Source: q.Source, Title: title,
		Scored: q.Scored, TieBreaker: isTieBreaker, Weight: q.Weight, GroundTruth: q.GroundTruth,
		PromptPreview: q.PromptPreview, RequestPreview: redact.ScrubLogText(previewRaw, s.opts.APIKey),
		CurlCommand: buildSanitizedCurl(s.opts.Protocol, endpointUsed, s.useBearerAuth.Load(), previewRaw, usedStream, s.opts.APIKey),
	}
	if reqErr != nil {
		errText := redact.ScrubLogText(reqErr.Error(), s.opts.APIKey)
		res.Status, res.ErrorMessage, res.Detail = ItemStatusError, errText, errText
		if qRes != nil {
			res.HTTPStatus, res.LatencyMs, res.RawResponseExcerpt = qRes.HTTPStatus, qRes.LatencyMs, redact.ScrubLogText(qRes.RawExcerpt, s.opts.APIKey)
			if (q.Category == AuditCatToolCall || q.Category == AuditCatRULER) && !qRes.AuthFailed && isDeterministicCapabilityReject(qRes.HTTPStatus) {
				res.Status, res.Score = ItemStatusFailed, 0
			}
		}
		return res
	}
	res.HTTPStatus, res.LatencyMs, res.TTFTMs, res.Usage = qRes.HTTPStatus, qRes.LatencyMs, qRes.TTFTMs, qRes.Usage
	res.HasThinking, res.Truncated, res.ToolCalls = qRes.HasThinking || qRes.Usage.ReasoningTokens > 0, qRes.Truncated, qRes.ToolCalls
	res.RawResponseExcerpt, res.TokensPerSec = redact.ScrubLogText(qRes.RawExcerpt, s.opts.APIKey), computeTokensPerSec(qRes)
	cleanReply := redact.ScrubLogText(qRes.ReplyText, s.opts.APIKey)

	switch q.Category {
	case AuditCatLiveBench, AuditCatGSM, AuditCatRULER:
		res.Status, res.Score, res.ExtractedAnswer, res.Detail = gradeObjectiveQuestion(q, cleanReply)
	case AuditCatIFEval:
		res.Status, res.Score, res.ExtractedAnswer, res.Detail = gradeIFEvalQuestion(q, cleanReply)
	case AuditCatToolCall:
		res.Status, res.Score, res.ExtractedAnswer, res.Detail, _ = gradeToolCallQuestion(q, qRes.ToolCalls)
	case AuditCatPelican:
		svg, ok := extractPelicanSVG(cleanReply)
		res.Status, res.SVGMarkup = ItemStatusVisual, svg
		if ok {
			res.ExtractedAnswer, res.Detail = i18n.Tf("已提取有效 SVG（%d 字节）", "Valid SVG extracted (%d bytes)", len(svg)), i18n.T("视觉验尸项（不计入客观 100 分），请在右侧对比画布直观检视构图。", "Visual inspection item (unscored); compare composition in the right-hand canvas.")
		} else if qRes.Truncated {
			res.ExtractedAnswer, res.Detail = i18n.T("SVG 输出超出 Token 上限被截断", "SVG output truncated at token limit"), i18n.T("输出因思考+绘图超出 Token 上限被截断（不影响客观总分）。", "Output was truncated after reasoning + SVG exceeded the token budget (does not affect objective score).")
		} else {
			res.ExtractedAnswer, res.Detail = i18n.T("未输出有效 <svg> 闭合标签", "No valid closed <svg> markup returned"), i18n.T("模型未能输出完整可解析的 SVG 代码。", "Model did not return complete parseable SVG markup.")
		}
	}
	if qRes.Truncated && res.Status != ItemStatusPassed && q.Category != AuditCatToolCall && q.Category != AuditCatPelican {
		res.Detail = i18n.Tf("%s（输出因 token 上限被截断）", "%s (output truncated at token limit)", res.Detail)
	}
	return res
}

func isDeterministicCapabilityReject(status int) bool {
	switch status {
	case http.StatusBadRequest,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge,
		http.StatusUnprocessableEntity,
		http.StatusNotImplemented:
		return true
	default:
		return false
	}
}

func computeTokensPerSec(r *parsedModelResponse) float64 {
	outTok, genMs := r.Usage.OutputTokens, r.LatencyMs
	if outTok <= 0 && len(r.ReplyText) > 0 {
		outTok = max(1, len(r.ReplyText)/4)
	}
	if genMs <= 0 || outTok <= 0 {
		return 0
	}
	if r.UsedStream && r.TTFTMs > 0 && genMs > r.TTFTMs {
		genMs -= r.TTFTMs
	}
	return math.Round((float64(outTok)/(float64(max(int64(50), genMs))/1000.0))*10) / 10
}

func (s *auditRunState) callWithAdaptiveRetries(ctx context.Context, q AuditQuestion) (*parsedModelResponse, error) {
	var retried429, retriedTemp, retriedStream, retriedAuth bool
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		useStream, includeTemp, useBearer, endpoint := s.shouldStream(), !s.stripTemperature.Load(), s.useBearerAuth.Load(), s.endpoint
		if s.opts.Protocol == provider.ProtocolGeminiGenerateContent && useStream {
			endpoint = strings.TrimRight(s.normalizedBase, "/") + "/v1beta/models/" + url.PathEscape(s.opts.Model) + ":streamGenerateContent?alt=sse"
		}
		payload := s.buildPayload(q, false, useStream, includeTemp)
		resp, netErr := s.doSingleAuditCall(ctx, endpoint, useBearer, payload, useStream, q.Category)
		if netErr != nil {
			return resp, netErr
		}
		if s.opts.Protocol == provider.ProtocolAnthropicMessages && resp.AuthFailed && !retriedAuth {
			retriedAuth = true
			if altResp, altErr := s.doSingleAuditCall(ctx, endpoint, !useBearer, payload, useStream, q.Category); altErr == nil && !altResp.AuthFailed {
				s.useBearerAuth.Store(!useBearer)
				resp = altResp
			}
		}
		lowerErr := strings.ToLower(resp.UpstreamErr)
		is4xx := resp.HTTPStatus == http.StatusBadRequest || resp.HTTPStatus == http.StatusUnprocessableEntity
		if is4xx && includeTemp && !retriedTemp && strings.Contains(lowerErr, "temperature") &&
			containsAny(lowerErr, "unsupported", "not supported", "not allowed", "cannot be set", "may only be set", "must be 1", "invalid", "thinking", "reasoning", "not accepted") {
			s.stripTemperature.Store(true)
			retriedTemp = true
			continue
		}
		if (is4xx || resp.HTTPStatus == http.StatusNotFound) && !retriedStream {
			if useStream && s.opts.Protocol != provider.ProtocolGeminiGenerateContent && strings.Contains(lowerErr, "stream") && containsAny(lowerErr, "not supported", "unsupported", "must be false") {
				s.forceNonStream.Store(true)
				retriedStream = true
				continue
			}
			if !useStream && containsAny(lowerErr, "stream must be true", "stream is required", "only stream") {
				s.forceGeminiStream.Store(s.opts.Protocol == provider.ProtocolGeminiGenerateContent)
				s.forceNonStream.Store(false)
				retriedStream = true
				continue
			}
		}
		if resp.RateLimited && !retried429 {
			retried429 = true
			wait := resp.RetryAfter
			if wait <= 0 {
				wait = s.opts.Retry429BaseWait + time.Duration(cryptoRandInt(0, 400))*time.Millisecond
			}
			t := time.NewTimer(min(wait, maxAuditRetry429Wait))
			select {
			case <-ctx.Done():
				t.Stop()
				return resp, ctx.Err()
			case <-t.C:
				continue
			}
		}
		if resp.SSEError != "" {
			return resp, errors.New(resp.SSEError)
		}
		if msg := strings.TrimSpace(resp.UpstreamErr); msg != "" {
			return resp, fmt.Errorf("HTTP %d: %s", resp.HTTPStatus, msg)
		}
		if resp.HTTPStatus < 200 || resp.HTTPStatus >= 300 {
			return resp, fmt.Errorf("HTTP %d", resp.HTTPStatus)
		}
		return resp, nil
	}
}

func (s *auditRunState) buildPayload(q AuditQuestion, forPreview, useStream, includeTemp bool) map[string]any {
	promptText, maxOut := q.Prompt, q.MaxOutputTokens
	if forPreview && q.PromptPreview != "" {
		promptText = q.PromptPreview
	}
	if maxOut <= 0 {
		maxOut = 2048
	}
	t := [4]string{"object", "string", "integer", "boolean"}
	if s.opts.Protocol == provider.ProtocolGeminiGenerateContent {
		t = [4]string{"OBJECT", "STRING", "INTEGER", "BOOLEAN"}
	}
	toolSchema := map[string]any{
		"type": t[0], "required": []string{"environment", "retry_limit", "dry_run"},
		"properties": map[string]any{"environment": map[string]any{"type": t[1], "enum": []string{"staging", "production", "canary"}}, "retry_limit": map[string]any{"type": t[2]}, "dry_run": map[string]any{"type": t[3]}},
	}
	const toolName, toolDesc = "extract_deployment_spec", "Extract structured deployment specification parameters from a release request."
	if s.opts.Protocol == provider.ProtocolGeminiGenerateContent {
		genCfg := map[string]any{"maxOutputTokens": maxOut}
		if includeTemp {
			genCfg["temperature"] = 0
		}
		p := map[string]any{"contents": []map[string]any{{"role": "user", "parts": []map[string]any{{"text": promptText}}}}, "generationConfig": genCfg}
		if q.Category == AuditCatToolCall {
			p["tools"] = []map[string]any{{"functionDeclarations": []map[string]any{{"name": toolName, "description": toolDesc, "parameters": toolSchema}}}}
		}
		return p
	}
	p := map[string]any{"model": s.opts.Model}
	if s.opts.Protocol == provider.ProtocolAnthropicMessages {
		p["max_tokens"], p["messages"] = maxOut, []map[string]any{{"role": "user", "content": promptText}}
		if q.Category == AuditCatToolCall {
			p["tools"] = []map[string]any{{"name": toolName, "description": toolDesc, "input_schema": toolSchema}}
		}
	} else {
		p["input"], p["max_output_tokens"] = promptText, maxOut
		if q.Category == AuditCatToolCall {
			p["tools"] = []map[string]any{{"type": "function", "name": toolName, "description": toolDesc, "parameters": toolSchema}}
		}
	}
	if useStream {
		p["stream"] = true
	}
	if includeTemp {
		p["temperature"] = 0
	}
	return p
}

func (s *auditRunState) doSingleAuditCall(ctx context.Context, endpoint string, useBearer bool, payload map[string]any, useStream bool, cat AuditCategory) (*parsedModelResponse, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if useStream {
		req.Header.Set("Accept", "text/event-stream, application/json")
	}
	for _, h := range auditAuthHeaders(s.opts.Protocol, useBearer, s.opts.APIKey) {
		req.Header.Set(h[0], h[1])
	}

	start := time.Now()
	resp, err := s.client.Do(req)
	if err != nil {
		return &parsedModelResponse{LatencyMs: time.Since(start).Milliseconds(), EndpointUsed: endpoint, UsedStream: useStream}, provider.SanitizeTransportError(err, s.opts.APIKey)
	}
	defer resp.Body.Close()

	out := &parsedModelResponse{HTTPStatus: resp.StatusCode, EndpointUsed: endpoint, UsedStream: useStream}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 529 {
			out.RateLimited = true
			if secs, sErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); sErr == nil && secs > 0 {
				out.RetryAfter = min(maxAuditRetry429Wait, max(500*time.Millisecond, time.Duration(secs)*time.Second))
			}
		}
		rawErrBody, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		out.LatencyMs, out.RawExcerpt = time.Since(start).Milliseconds(), truncateRunes(string(rawErrBody), maxAuditRawExcerptRunes)
		if _, out.UpstreamErr = provider.InspectJSONErrorPayload(rawErrBody, s.opts.APIKey); out.UpstreamErr == "" {
			out.UpstreamErr = truncateRunes(string(rawErrBody), 240)
		}
		out.AuthFailed = resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
			((resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) && provider.IsAuthFailureMessage(strings.ToLower(out.UpstreamErr)))
		return out, nil
	}

	br := bufio.NewReaderSize(io.LimitReader(resp.Body, 4<<20), 32*1024)
	p, _ := br.Peek(64)
	pt := bytes.TrimSpace(p)
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") || bytes.HasPrefix(pt, []byte("data:")) || bytes.HasPrefix(pt, []byte("event:")) {
		out.UsedStream = true
		sseReadErr := s.consumeAuditSSE(br, start, out)
		out.LatencyMs = time.Since(start).Milliseconds()
		if out.TTFTMs == 0 && out.SSEError == "" && sseReadErr == nil {
			out.TTFTMs = out.LatencyMs
		}
		if sseReadErr != nil && out.SSEError == "" {
			if cat != AuditCatPelican {
				return out, provider.SanitizeTransportError(sseReadErr, s.opts.APIKey)
			}
			if _, ok := extractPelicanSVG(out.ReplyText); !ok {
				return out, provider.SanitizeTransportError(sseReadErr, s.opts.APIKey)
			}
		}
		return out, nil
	}
	rawBody, readErr := io.ReadAll(br)
	out.LatencyMs, out.TTFTMs, out.UsedStream = time.Since(start).Milliseconds(), time.Since(start).Milliseconds(), false
	if readErr != nil {
		return out, provider.SanitizeTransportError(readErr, s.opts.APIKey)
	}
	out.RawExcerpt = truncateRunes(string(rawBody), maxAuditRawExcerptRunes)
	if hasErr, errMsg := provider.InspectJSONErrorPayload(rawBody, s.opts.APIKey); hasErr {
		out.UpstreamErr, out.AuthFailed = errMsg, provider.IsAuthFailureMessage(strings.ToLower(errMsg))
		return out, nil
	}
	switch s.opts.Protocol {
	case provider.ProtocolAnthropicMessages:
		parseAuditAnthropicJSON(rawBody, out)
	case provider.ProtocolGeminiGenerateContent:
		parseAuditGeminiJSON(rawBody, out)
	default:
		parseAuditOpenAIJSON(rawBody, out)
	}
	return out, nil
}

func marshalPrettyNoEscape(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if enc.Encode(v) != nil {
		return "{}"
	}
	return strings.TrimRight(buf.String(), "\n")
}

func truncateRunes(s string, maxRunes int) string {
	trimmed := strings.TrimSpace(s)
	if r := []rune(trimmed); len(r) > maxRunes {
		return string(r[:maxRunes-3]) + "..."
	}
	return trimmed
}

func newAuditToolCall(name, rawArgs string) AuditToolCall {
	trimmed := strings.TrimSpace(rawArgs)
	args, _ := parseStrictJSONObject(trimmed)
	return AuditToolCall{Name: name, Arguments: args, RawArgs: trimmed}
}

// --- Shared wire structs & non-streaming JSON parsers ---

type wireTokenUsage struct {
	InputTokens         int `json:"input_tokens"`
	OutputTokens        int `json:"output_tokens"`
	TotalTokens         int `json:"total_tokens"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

type anthropicWireBlock struct {
	Type, Text, Thinking, Name string
	Input                      json.RawMessage
}

func parseAuditOpenAIJSON(body []byte, out *parsedModelResponse) {
	var parsed struct {
		Status            string
		IncompleteDetails *struct{ Reason string } `json:"incomplete_details"`
		OutputText        string                   `json:"output_text"`
		Choices           json.RawMessage
		Output            []struct {
			Type, Name, Arguments string
			Content               []struct{ Type, Text string }
		}
		Usage *wireTokenUsage
	}
	if json.Unmarshal(body, &parsed) != nil {
		out.UpstreamErr = i18n.T("无法解析 OpenAI Responses JSON 响应", "failed to parse OpenAI Responses JSON payload")
		return
	}
	if ch := bytes.TrimSpace(parsed.Choices); len(ch) > 0 && !bytes.Equal(ch, []byte("null")) && len(parsed.Output) == 0 && strings.TrimSpace(parsed.OutputText) == "" {
		out.UpstreamErr = i18n.T("服务商协议不兼容：/v1/responses 返回了旧版 Chat Completions 格式（含 choices 字段）", "Incompatible provider protocol: /v1/responses returned legacy Chat Completions format (choices field)")
		return
	}
	out.Truncated = parsed.Status == "incomplete" || (parsed.IncompleteDetails != nil && parsed.IncompleteDetails.Reason == "max_output_tokens")
	if u := parsed.Usage; u != nil {
		out.Usage = AuditUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, TotalTokens: u.TotalTokens}
		if u.OutputTokensDetails != nil && u.OutputTokensDetails.ReasoningTokens > 0 {
			out.Usage.ReasoningTokens, out.HasThinking = u.OutputTokensDetails.ReasoningTokens, true
		}
	}
	var textBuf strings.Builder
	for _, item := range parsed.Output {
		switch item.Type {
		case "reasoning":
			out.HasThinking = true
		case "function_call":
			out.ToolCalls = append(out.ToolCalls, newAuditToolCall(item.Name, item.Arguments))
		default:
			for _, c := range item.Content {
				if c.Type == "" || c.Type == "output_text" || c.Type == "text" {
					textBuf.WriteString(c.Text)
				}
			}
		}
	}
	if out.ReplyText = textBuf.String(); out.ReplyText == "" {
		out.ReplyText = parsed.OutputText
	}
}

func parseAuditAnthropicJSON(body []byte, out *parsedModelResponse) {
	var parsed struct {
		StopReason string `json:"stop_reason"`
		Content    []anthropicWireBlock
		Usage      *wireTokenUsage
	}
	if json.Unmarshal(body, &parsed) != nil {
		out.UpstreamErr = i18n.T("无法解析 Anthropic Messages JSON 响应", "failed to parse Anthropic Messages JSON payload")
		return
	}
	out.Truncated = parsed.StopReason == "max_tokens"
	if u := parsed.Usage; u != nil {
		out.Usage = AuditUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, TotalTokens: u.InputTokens + u.OutputTokens}
	}
	var textBuf, thinkBuf strings.Builder
	for _, blk := range parsed.Content {
		switch blk.Type {
		case "thinking", "redacted_thinking":
			out.HasThinking = true
			thinkBuf.WriteString(blk.Thinking)
		case "tool_use":
			out.ToolCalls = append(out.ToolCalls, newAuditToolCall(blk.Name, string(blk.Input)))
		case "", "text":
			textBuf.WriteString(blk.Text)
		}
	}
	out.ReplyText, out.ThinkingText = textBuf.String(), thinkBuf.String()
}

func parseAuditGeminiJSON(body []byte, out *parsedModelResponse) {
	var parsed struct {
		Candidates []struct {
			FinishReason string
			Content      struct {
				Parts []struct {
					Text         string
					Thought      bool
					FunctionCall *struct {
						Name string
						Args json.RawMessage
					}
				}
			}
		}
		UsageMetadata *struct{ PromptTokenCount, CandidatesTokenCount, ThoughtsTokenCount, TotalTokenCount int }
	}
	if json.Unmarshal(body, &parsed) != nil {
		out.UpstreamErr = i18n.T("无法解析 Gemini generateContent JSON 响应", "failed to parse Gemini generateContent JSON payload")
		return
	}
	if u := parsed.UsageMetadata; u != nil {
		out.Usage = AuditUsage{InputTokens: u.PromptTokenCount, OutputTokens: u.CandidatesTokenCount, ReasoningTokens: u.ThoughtsTokenCount, TotalTokens: u.TotalTokenCount}
		out.HasThinking = out.HasThinking || u.ThoughtsTokenCount > 0
	}
	if len(parsed.Candidates) > 0 {
		out.Truncated = strings.EqualFold(parsed.Candidates[0].FinishReason, "MAX_TOKENS")
		var textBuf, thinkBuf strings.Builder
		for _, p := range parsed.Candidates[0].Content.Parts {
			if p.Thought {
				// STRICT: never pollute graded ReplyText with Gemini thought parts.
				out.HasThinking = true
				thinkBuf.WriteString(p.Text)
			} else if p.FunctionCall != nil {
				out.ToolCalls = append(out.ToolCalls, newAuditToolCall(p.FunctionCall.Name, string(p.FunctionCall.Args)))
			} else {
				textBuf.WriteString(p.Text)
			}
		}
		out.ReplyText, out.ThinkingText = textBuf.String(), thinkBuf.String()
	}
}

// --- Deduplicated streaming SSE accumulator ---

type sseSlot struct {
	Type, Name, DoneText, DoneArgs string
	Text, Think, Args              strings.Builder
	GotDelta                       bool
}

type auditSSEAcc struct {
	start          time.Time
	out            *parsedModelResponse
	slots          map[int]*sseSlot
	oaGotTextDelta bool
	oaCompleted    parsedModelResponse
}

func (a *auditSSEAcc) slot(idx int) *sseSlot {
	if a.slots[idx] == nil {
		a.slots[idx] = &sseSlot{}
	}
	return a.slots[idx]
}

func (a *auditSSEAcc) markTTFT() {
	if a.out.TTFTMs == 0 {
		a.out.TTFTMs = max(int64(1), time.Since(a.start).Milliseconds())
	}
}

func (a *auditSSEAcc) writeDelta(dst *strings.Builder, s string) bool {
	if s == "" {
		return false
	}
	a.markTTFT()
	dst.WriteString(s)
	return true
}

func (s *auditRunState) consumeAuditSSE(br *bufio.Reader, start time.Time, out *parsedModelResponse) error {
	acc := &auditSSEAcc{start: start, out: out, slots: map[int]*sseSlot{}}
	var excerptBuf strings.Builder
	var readErr error
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 && excerptBuf.Len() < maxAuditRawExcerptRunes*3 {
			excerptBuf.WriteString(line)
		}
		payload, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		payload = strings.TrimSpace(payload)
		if ok && payload != "" && payload != "[DONE]" {
			raw := []byte(payload)
			if hasErr, errMsg := provider.InspectJSONErrorPayload(raw, s.opts.APIKey); hasErr {
				out.SSEError, out.AuthFailed = errMsg, provider.IsAuthFailureMessage(strings.ToLower(errMsg))
				if out.SSEError == "" {
					out.SSEError = i18n.T("上游 SSE 返回错误事件", "Upstream SSE returned an error event")
				}
				break
			}
			switch s.opts.Protocol {
			case provider.ProtocolAnthropicMessages:
				acc.handleAnthropic(raw)
			case provider.ProtocolGeminiGenerateContent:
				acc.handleGemini(raw)
			default:
				acc.handleOpenAI(raw)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
		if out.SSEError != "" {
			break
		}
	}
	out.RawExcerpt = truncateRunes(excerptBuf.String(), maxAuditRawExcerptRunes)
	if out.SSEError == "" {
		acc.finalize(s.opts.Protocol)
	}
	return readErr
}

func (a *auditSSEAcc) handleOpenAI(payload []byte) {
	var evt struct {
		Type, Text, Arguments, Name string
		OutputIndex                 int `json:"output_index"`
		Delta, Response             json.RawMessage
		Item                        *struct{ Type, Name, Arguments string }
	}
	if json.Unmarshal(payload, &evt) != nil {
		return
	}
	var deltaStr string
	_ = json.Unmarshal(evt.Delta, &deltaStr)
	switch evt.Type {
	case "error", "response.failed":
		a.out.SSEError = i18n.Tf("上游 SSE 返回错误事件（%s）", "Upstream SSE returned an error event (%s)", evt.Type)
	case "response.output_text.delta":
		a.oaGotTextDelta = a.writeDelta(&a.slot(evt.OutputIndex).Text, deltaStr) || a.oaGotTextDelta
	case "response.output_text.done":
		if evt.Text != "" {
			a.slot(evt.OutputIndex).DoneText = evt.Text
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.reasoning.delta":
		a.markTTFT()
		a.out.HasThinking = true
	case "response.output_item.added", "response.output_item.done":
		if evt.Item != nil && evt.Item.Type == "reasoning" {
			a.out.HasThinking = true
		} else if evt.Item != nil && evt.Item.Type == "function_call" {
			a.markTTFT()
			slot := a.slot(evt.OutputIndex)
			slot.Type = "function_call"
			if evt.Item.Name != "" {
				slot.Name = evt.Item.Name
			}
			// Ignore empty "{}" placeholder emitted before argument deltas arrive.
			if args := strings.TrimSpace(evt.Item.Arguments); args != "" && args != "{}" && (evt.Type == "response.output_item.done" || slot.DoneArgs == "") {
				slot.DoneArgs = args
			}
		}
	case "response.function_call_arguments.delta":
		if deltaStr != "" {
			s := a.slot(evt.OutputIndex)
			s.Type, s.GotDelta = "function_call", a.writeDelta(&s.Args, deltaStr) || s.GotDelta
		}
	case "response.function_call_arguments.done":
		s := a.slot(evt.OutputIndex)
		s.Type = "function_call"
		if evt.Name != "" && s.Name == "" {
			s.Name = evt.Name
		}
		if evt.Arguments != "" {
			s.DoneArgs = evt.Arguments
		}
	case "response.completed", "response.incomplete":
		a.out.Truncated = a.out.Truncated || evt.Type == "response.incomplete"
		if len(evt.Response) > 0 {
			parseAuditOpenAIJSON(evt.Response, &a.oaCompleted)
		}
	}
}

func (a *auditSSEAcc) handleAnthropic(payload []byte) {
	var evt struct {
		Type         string
		Index        int
		Message      *struct{ Usage *wireTokenUsage }
		ContentBlock *anthropicWireBlock `json:"content_block"`
		Delta        *struct {
			Type, Text, Thinking string
			PartialJSON          string `json:"partial_json"`
			StopReason           string `json:"stop_reason"`
		}
		Usage *wireTokenUsage
	}
	if json.Unmarshal(payload, &evt) != nil {
		return
	}
	if evt.Message != nil && evt.Message.Usage != nil {
		evt.Usage = evt.Message.Usage
	}
	if evt.Usage != nil {
		a.out.Usage.InputTokens, a.out.Usage.OutputTokens = max(a.out.Usage.InputTokens, evt.Usage.InputTokens), max(a.out.Usage.OutputTokens, evt.Usage.OutputTokens)
	}
	switch evt.Type {
	case "error":
		a.out.SSEError = i18n.T("上游 Anthropic SSE 返回错误事件", "Upstream Anthropic SSE returned an error event")
	case "content_block_start":
		if cb := evt.ContentBlock; cb != nil {
			blk := &sseSlot{Type: cb.Type, Name: cb.Name}
			a.writeDelta(&blk.Text, cb.Text)
			if cb.Thinking != "" || cb.Type == "thinking" || cb.Type == "redacted_thinking" {
				a.out.HasThinking = true
				a.writeDelta(&blk.Think, cb.Thinking)
			}
			if cb.Type == "tool_use" {
				a.markTTFT()
				if rawIn := strings.TrimSpace(string(cb.Input)); rawIn != "" && rawIn != "{}" {
					blk.DoneArgs = rawIn
				}
			}
			a.slots[evt.Index] = blk
		}
	case "content_block_delta":
		if evt.Delta != nil {
			blk := a.slot(evt.Index)
			switch evt.Delta.Type {
			case "text_delta":
				a.writeDelta(&blk.Text, evt.Delta.Text)
			case "thinking_delta":
				a.out.HasThinking = a.writeDelta(&blk.Think, evt.Delta.Thinking) || a.out.HasThinking
			case "input_json_delta":
				a.writeDelta(&blk.Args, evt.Delta.PartialJSON)
			}
		}
	case "message_delta":
		a.out.Truncated = a.out.Truncated || (evt.Delta != nil && evt.Delta.StopReason == "max_tokens")
	}
}

func (a *auditSSEAcc) handleGemini(payload []byte) {
	var frame parsedModelResponse
	parseAuditGeminiJSON(payload, &frame)
	a.out.HasThinking, a.out.Truncated = a.out.HasThinking || frame.HasThinking, a.out.Truncated || frame.Truncated
	a.writeDelta(&a.slot(0).Think, frame.ThinkingText)
	a.writeDelta(&a.slot(0).Text, frame.ReplyText)
	if len(frame.ToolCalls) > 0 {
		a.markTTFT()
		a.out.ToolCalls = append(a.out.ToolCalls, frame.ToolCalls...)
	}
	if frame.Usage.TotalTokens > 0 || frame.Usage.OutputTokens > 0 || frame.Usage.InputTokens > 0 {
		a.out.Usage = frame.Usage
	}
}

func (a *auditSSEAcc) finalize(proto provider.Protocol) {
	var textBuf, doneTextBuf, thinkBuf strings.Builder
	for _, idx := range slices.Sorted(maps.Keys(a.slots)) {
		s := a.slots[idx]
		if s.Type == "tool_use" || s.Type == "function_call" {
			rawArgs := strings.TrimSpace(s.DoneArgs)
			if rawArgs == "" || (s.Type == "tool_use" && strings.TrimSpace(s.Args.String()) != "") || (s.GotDelta && len(s.Args.String()) > len(rawArgs)) {
				rawArgs = strings.TrimSpace(s.Args.String())
			}
			a.out.ToolCalls = append(a.out.ToolCalls, newAuditToolCall(s.Name, rawArgs))
			continue
		}
		textBuf.WriteString(s.Text.String())
		doneTextBuf.WriteString(s.DoneText)
		thinkBuf.WriteString(s.Think.String())
	}
	if proto != provider.ProtocolOpenAIResponses {
		a.out.ReplyText, a.out.ThinkingText = textBuf.String(), thinkBuf.String()
		if proto == provider.ProtocolAnthropicMessages && a.out.Usage.TotalTokens == 0 {
			a.out.Usage.TotalTokens = a.out.Usage.InputTokens + a.out.Usage.OutputTokens
		}
		return
	}
	switch {
	case a.oaGotTextDelta:
		a.out.ReplyText = textBuf.String()
	case doneTextBuf.Len() > 0:
		a.out.ReplyText = doneTextBuf.String()
	default:
		a.out.ReplyText = a.oaCompleted.ReplyText
	}
	if len(a.out.ToolCalls) == 0 {
		a.out.ToolCalls = a.oaCompleted.ToolCalls
	}
	a.out.HasThinking, a.out.Truncated = a.out.HasThinking || a.oaCompleted.HasThinking, a.out.Truncated || a.oaCompleted.Truncated
	if a.oaCompleted.Usage.TotalTokens > 0 || a.oaCompleted.Usage.OutputTokens > 0 {
		a.out.Usage = a.oaCompleted.Usage
	}
}

// buildSanitizedCurl scrubs endpoint & JSON payload FIRST and injects the literal $API_KEY header LAST
// so redact.ScrubText never overwrites $API_KEY with [REDACTED].
func buildSanitizedCurl(proto provider.Protocol, endpoint string, useBearer bool, bodyJSON string, useStream bool, apiKey string) string {
	var b strings.Builder
	streamFlag := ""
	if useStream {
		streamFlag = " -N"
	}
	fmt.Fprintf(&b, "curl%s -X POST '%s' -H \"Content-Type: application/json\"", streamFlag, strings.ReplaceAll(redact.ScrubLogText(endpoint, apiKey), "'", `'\''`))
	for _, h := range auditAuthHeaders(proto, useBearer, "$API_KEY") {
		fmt.Fprintf(&b, ` -H "%s: %s"`, h[0], h[1])
	}
	fmt.Fprintf(&b, " -d '%s'", strings.ReplaceAll(redact.ScrubLogText(bodyJSON, apiKey), "'", `'\''`))
	return b.String()
}
