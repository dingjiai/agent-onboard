package verify

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const (
	defaultAuditConcurrency      = 3
	maxAuditConcurrency          = 4
	defaultAuditItemTimeout      = 90 * time.Second
	longContextAuditItemTimeout  = 120 * time.Second
	auditResponseHeaderTimeout   = 120 * time.Second
	maxAuditResponseBytes        = 4 << 20 // 4 MiB
	maxAuditRawExcerptRunes      = 1200
	defaultAuditRetry429BaseWait = 1200 * time.Millisecond
	maxAuditRetry429Wait         = 3 * time.Second
)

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
	Retry429BaseWait   time.Duration // Optional test seam; defaults to 1.2s
}

type auditRunState struct {
	opts              AuditRunOptions
	client            *http.Client
	normalizedBase    string
	endpoint          string
	stripTemperature  atomic.Bool
	forceNonStream    atomic.Bool
	forceGeminiStream atomic.Bool
	authMode          atomic.Value // stores config.AuthMode
	retry429Wait      time.Duration
}

func (s *auditRunState) currentAuthMode() config.AuthMode {
	if v, ok := s.authMode.Load().(config.AuthMode); ok && v != "" {
		return v
	}
	return config.AuthModeXAPIKey
}

// RunModelAudit runs the pure local authenticity & degradation benchmark suite against
// an already-validated endpoint using the target's native wire protocol.
func RunModelAudit(ctx context.Context, opts AuditRunOptions) (*AuditReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	proto := opts.Protocol
	if proto == "" {
		proto = provider.ProtocolOpenAIResponses
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		return nil, errors.New(i18n.T("缺少待检测的模型名称", "missing model name for audit"))
	}
	apiKey, err := provider.NormalizeKey(opts.APIKey)
	if err != nil {
		return nil, err
	}
	opts.APIKey = apiKey
	opts.Model = model
	opts.Protocol = proto

	normBase, endpoint, err := resolveAuditEndpoint(proto, opts.BaseURL, model)
	if err != nil {
		return nil, err
	}

	var proxyCfg netutil.ProxyConfig
	if opts.ProxyConfig != nil {
		proxyCfg = *opts.ProxyConfig
	}
	client := opts.HTTPClient
	var ownedTransport *http.Transport
	if client == nil {
		if opts.ProxyConfig == nil {
			proxyCfg = netutil.ResolveProxy(ctx)
		}
		tr := netutil.NewTransport(proxyCfg)
		tr.ResponseHeaderTimeout = auditResponseHeaderTimeout
		ownedTransport = tr
		baseClient := netutil.NewHTTPClient(0, proxyCfg)
		client = &http.Client{
			Transport:     tr,
			CheckRedirect: baseClient.CheckRedirect,
		}
	}
	if ownedTransport != nil {
		defer ownedTransport.CloseIdleConnections()
	}

	conc := opts.Concurrency
	if conc <= 0 {
		conc = defaultAuditConcurrency
	}
	if conc > maxAuditConcurrency {
		conc = maxAuditConcurrency
	}

	retryWait := opts.Retry429BaseWait
	if retryWait <= 0 {
		retryWait = defaultAuditRetry429BaseWait
	}

	st := &auditRunState{
		opts:           opts,
		client:         client,
		normalizedBase: normBase,
		endpoint:       endpoint,
		retry429Wait:   retryWait,
	}
	initAuth := opts.AuthMode
	if proto == provider.ProtocolAnthropicMessages {
		if initAuth != config.AuthModeBearer {
			initAuth = config.AuthModeXAPIKey
		}
	} else if proto == provider.ProtocolGeminiGenerateContent {
		initAuth = config.AuthModeXAPIKey
	} else {
		initAuth = config.AuthModeBearer
	}
	st.authMode.Store(initAuth)

	auditStart := time.Now()
	deck := buildAuditDeck(opts.IncludeLongContext)
	totalPlanned := len(deck.Initial)
	var doneCounter atomic.Int32

	results := st.runBatch(ctx, deck.Initial, conc, false, &doneCounter, totalPlanned)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	tier, tierAssumed, tierLabel := ClassifyModelTier(model)

	// Check gray-zone tie-breaker trigger:
	// Flagship tier + no tool protocol veto + <2 scored errors + initial score in [55, 74].
	initialScore, initialErrors := computeNormalizedScore(results)
	toolBroken := false
	for _, r := range results {
		if r.Category == AuditCatToolCall && r.Status == ItemStatusFailed && len(r.ToolCalls) == 0 {
			toolBroken = true
		}
	}
	tieBreakerUsed := false
	if tier == TierFlagship && !toolBroken && initialErrors < 2 && initialScore >= 55 && initialScore <= 74 {
		tieBreakerUsed = true
		extra := buildTieBreakerQuestions(deck.UsedLiveBench, deck.UsedGSMTemplate)
		totalPlanned += len(extra)
		extraResults := st.runBatch(ctx, extra, conc, true, &doneCounter, totalPlanned)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		results = append(results, extraResults...)
	}

	tempDesc := "temperature=0"
	if st.stripTemperature.Load() {
		tempDesc = i18n.T("已自动省略（推理/思考模型不支持 temperature=0）", "omitted (reasoning/thinking model)")
	}

	streamDesc := "stream=true (SSE)"
	if proto == provider.ProtocolGeminiGenerateContent {
		if st.forceGeminiStream.Load() {
			streamDesc = "streamGenerateContent (SSE)"
		} else {
			streamDesc = "generateContent (JSON)"
		}
	} else if st.forceNonStream.Load() {
		streamDesc = "stream=false (JSON)"
	}

	authStr := string(st.currentAuthMode())
	if proto == provider.ProtocolGeminiGenerateContent {
		authStr = "x-goog-api-key"
	}

	report := &AuditReport{
		Protocol:             string(proto),
		Endpoint:             ui.ScrubLogText(endpoint, apiKey),
		AuthMode:             authStr,
		Model:                model,
		ExpectedTier:         tier,
		TierAssumed:          tierAssumed,
		TierLabel:            tierLabel,
		EffectiveTemperature: tempDesc,
		StreamMode:           streamDesc,
		IncludeLongContext:   opts.IncludeLongContext,
		TieBreakerUsed:       tieBreakerUsed,
		TotalDurationMs:      time.Since(auditStart).Milliseconds(),
		Items:                results,
	}
	finalizeAuditVerdict(report)
	return report, nil
}

func resolveAuditEndpoint(proto provider.Protocol, rawBase, model string) (string, string, error) {
	switch proto {
	case provider.ProtocolAnthropicMessages:
		base, err := provider.NormalizeAnthropicBaseURL(rawBase)
		if err != nil {
			return "", "", err
		}
		return base, strings.TrimRight(base, "/") + provider.ProtocolMeta[proto].VerifyPath, nil
	case provider.ProtocolGeminiGenerateContent:
		base, err := provider.NormalizeGeminiBaseURL(rawBase)
		if err != nil {
			return "", "", err
		}
		ep := strings.TrimRight(base, "/") + "/v1beta/models/" + url.PathEscape(strings.TrimSpace(model)) + ":generateContent"
		return base, ep, nil
	default:
		base, err := provider.NormalizeBaseURL(rawBase)
		if err != nil {
			return "", "", err
		}
		return base, strings.TrimRight(base, "/") + provider.ProtocolMeta[provider.ProtocolOpenAIResponses].VerifyPath, nil
	}
}

func (s *auditRunState) runBatch(
	ctx context.Context,
	questions []AuditQuestion,
	concurrency int,
	isTieBreaker bool,
	doneCounter *atomic.Int32,
	totalPlanned int,
) []AuditItemResult {
	out := make([]AuditItemResult, len(questions))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	for i, q := range questions {
		i, q := i, q
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			res := s.executeQuestion(ctx, q, isTieBreaker)
			out[i] = res
			if s.opts.OnProgress != nil {
				done := int(doneCounter.Add(1))
				s.opts.OnProgress(done, totalPlanned, res.Title)
			}
		}()
	}
	wg.Wait()
	return out
}

type parsedModelResponse struct {
	ReplyText    string
	ThinkingText string
	HasThinking  bool
	Truncated    bool
	ToolCalls    []AuditToolCall
	Usage        AuditUsage
	RawExcerpt   string
	LatencyMs    int64
	TTFTMs       int64
	HTTPStatus   int
	UsedStream   bool
	EndpointUsed string
	PayloadSent  map[string]any
	SSEError     string
	UpstreamErr  string
	AuthFailed   bool
	RateLimited  bool
	RetryAfter   time.Duration
}

func (s *auditRunState) executeQuestion(ctx context.Context, q AuditQuestion, isTieBreaker bool) AuditItemResult {
	title := i18n.T(q.TitleZH, q.TitleEN)
	if isTieBreaker {
		title = i18n.Tf("[临界复核] %s", "[Tie-Breaker] %s", title)
	}
	itemTimeout := defaultAuditItemTimeout
	if q.Category == AuditCatRULER {
		itemTimeout = longContextAuditItemTimeout
	}
	itemCtx, cancel := context.WithTimeout(ctx, itemTimeout)
	defer cancel()

	qRes, reqErr := s.callWithAdaptiveRetries(itemCtx, q)

	// Build preview JSON & sanitized curl reflecting the actual parameters sent.
	previewPayload := s.buildPayload(q, true, qRes != nil && qRes.UsedStream, !s.stripTemperature.Load())
	previewJSONRaw := marshalPrettyNoEscape(previewPayload)
	previewJSON := ui.ScrubLogText(previewJSONRaw, s.opts.APIKey)

	endpointUsed := s.endpoint
	if qRes != nil && qRes.EndpointUsed != "" {
		endpointUsed = qRes.EndpointUsed
	}
	usedStream := s.opts.Protocol != provider.ProtocolGeminiGenerateContent && !s.forceNonStream.Load()
	if qRes != nil {
		usedStream = qRes.UsedStream
	}
	curlCmd := buildSanitizedCurl(s.opts.Protocol, endpointUsed, s.currentAuthMode(), previewJSONRaw, usedStream, s.opts.APIKey)

	res := AuditItemResult{
		ID:             q.ID,
		Category:       q.Category,
		Source:         q.Source,
		Title:          title,
		Scored:         q.Scored,
		TieBreaker:     isTieBreaker,
		Weight:         q.Weight,
		GroundTruth:    q.GroundTruth,
		PromptPreview:  q.PromptPreview,
		RequestPreview: previewJSON,
		CurlCommand:    curlCmd,
	}

	if reqErr != nil {
		res.Status = ItemStatusError
		if qRes != nil {
			res.HTTPStatus = qRes.HTTPStatus
			res.LatencyMs = qRes.LatencyMs
			res.RawResponseExcerpt = ui.ScrubLogText(qRes.RawExcerpt, s.opts.APIKey)
		}
		res.ErrorMessage = ui.ScrubLogText(reqErr.Error(), s.opts.APIKey)
		res.Detail = res.ErrorMessage
		return res
	}

	res.HTTPStatus = qRes.HTTPStatus
	res.LatencyMs = qRes.LatencyMs
	res.TTFTMs = qRes.TTFTMs
	res.Usage = qRes.Usage
	res.HasThinking = qRes.HasThinking || qRes.Usage.ReasoningTokens > 0
	res.Truncated = qRes.Truncated
	res.ToolCalls = qRes.ToolCalls
	res.RawResponseExcerpt = ui.ScrubLogText(qRes.RawExcerpt, s.opts.APIKey)
	res.TokensPerSec = computeTokensPerSec(qRes)

	cleanReply := ui.ScrubLogText(qRes.ReplyText, s.opts.APIKey)

	switch q.Category {
	case AuditCatLiveBench, AuditCatGSM, AuditCatRULER:
		st, sc, ext, det := gradeObjectiveQuestion(q, cleanReply)
		if qRes.Truncated && st != ItemStatusPassed {
			det = i18n.Tf("%s（输出因思考耗尽 token 上限被截断）", "%s (output truncated after exhausting token budget)", det)
		}
		res.Status, res.Score, res.ExtractedAnswer, res.Detail = st, sc, ext, det

	case AuditCatIFEval:
		st, sc, ext, det := gradeIFEvalQuestion(q, cleanReply)
		if qRes.Truncated && st != ItemStatusPassed {
			det = i18n.Tf("%s（输出被 token 上限截断）", "%s (output truncated at token limit)", det)
		}
		res.Status, res.Score, res.ExtractedAnswer, res.Detail = st, sc, ext, det

	case AuditCatToolCall:
		st, sc, ext, det, _ := gradeToolCallQuestion(q, qRes.ToolCalls)
		res.Status, res.Score, res.ExtractedAnswer, res.Detail = st, sc, ext, det

	case AuditCatPelican:
		svg, ok := extractPelicanSVG(cleanReply)
		res.Status = ItemStatusVisual
		res.SVGMarkup = svg
		if ok {
			res.ExtractedAnswer = i18n.Tf("已提取有效 SVG（%d 字节）", "Valid SVG extracted (%d bytes)", len(svg))
			res.Detail = i18n.T("视觉验尸项（不计入客观 100 分），请在右侧对比画布直观检视构图。", "Visual inspection item (unscored); compare composition in the right-hand canvas.")
		} else {
			res.ExtractedAnswer = i18n.T("未输出有效 <svg> 闭合标签", "No valid closed <svg> markup returned")
			res.Detail = i18n.T("模型未能输出完整可解析的 SVG 代码。", "Model did not return complete parseable SVG markup.")
		}
	}

	return res
}

func computeTokensPerSec(r *parsedModelResponse) float64 {
	if r == nil || r.LatencyMs <= 0 {
		return 0
	}
	outTok := r.Usage.OutputTokens
	if outTok <= 0 && len(r.ReplyText) > 0 {
		outTok = max(1, len(r.ReplyText)/4)
	}
	if outTok <= 0 {
		return 0
	}
	genMs := r.LatencyMs
	if r.UsedStream && r.TTFTMs > 0 && r.LatencyMs > r.TTFTMs {
		genMs = r.LatencyMs - r.TTFTMs
	}
	if genMs < 50 {
		genMs = 50
	}
	tps := float64(outTok) / (float64(genMs) / 1000.0)
	return math.Round(tps*10) / 10
}

func (s *auditRunState) callWithAdaptiveRetries(ctx context.Context, q AuditQuestion) (*parsedModelResponse, error) {
	retried429 := false
	retriedTemp := false
	retriedStream := false
	retriedAuth := false

	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		useStream := s.shouldStream()
		includeTemp := !s.stripTemperature.Load()
		authMode := s.currentAuthMode()
		endpoint := s.endpointFor(useStream)
		payload := s.buildPayload(q, false, useStream, includeTemp)

		resp, netErr := s.doSingleAuditCall(ctx, endpoint, authMode, payload, useStream)
		if netErr != nil {
			return resp, netErr
		}

		// 1. Anthropic x-api-key <-> Bearer automatic fallback on auth error.
		if s.opts.Protocol == provider.ProtocolAnthropicMessages && resp.AuthFailed && !retriedAuth {
			retriedAuth = true
			alt := config.AuthModeBearer
			if authMode == config.AuthModeBearer {
				alt = config.AuthModeXAPIKey
			}
			altResp, altErr := s.doSingleAuditCall(ctx, endpoint, alt, payload, useStream)
			if altErr == nil && !altResp.AuthFailed {
				s.authMode.Store(alt)
				resp = altResp
			}
		}

		// 2. Temperature unsupported on reasoning/thinking models -> strip & cache per-run.
		// Check includeTemp (what THIS request actually sent) so concurrent workers in flight
		// when another worker flips s.stripTemperature still retry cleanly without temperature.
		if (resp.HTTPStatus == http.StatusBadRequest || resp.HTTPStatus == http.StatusUnprocessableEntity) &&
			includeTemp && !retriedTemp && isTemperatureRejection(resp.UpstreamErr) {
			s.stripTemperature.Store(true)
			retriedTemp = true
			continue
		}

		// 3. Stream mode mismatch (forced stream or unsupported stream).
		if (resp.HTTPStatus == http.StatusBadRequest || resp.HTTPStatus == http.StatusUnprocessableEntity || resp.HTTPStatus == http.StatusNotFound) && !retriedStream {
			lowerErr := strings.ToLower(resp.UpstreamErr)
			if useStream && s.opts.Protocol != provider.ProtocolGeminiGenerateContent && isStreamUnsupportedError(lowerErr) {
				s.forceNonStream.Store(true)
				retriedStream = true
				continue
			}
			if !useStream && isStreamRequiredError(lowerErr) {
				if s.opts.Protocol == provider.ProtocolGeminiGenerateContent {
					s.forceGeminiStream.Store(true)
				} else {
					s.forceNonStream.Store(false)
				}
				retriedStream = true
				continue
			}
		}

		// 4. HTTP 429 rate-limit backoff retry (once per question).
		if resp.RateLimited && !retried429 {
			retried429 = true
			wait := resp.RetryAfter
			if wait <= 0 {
				jitter := time.Duration(cryptoRandInt(0, 400)) * time.Millisecond
				wait = s.retry429Wait + jitter
			}
			if wait > maxAuditRetry429Wait {
				wait = maxAuditRetry429Wait
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return resp, ctx.Err()
			case <-timer.C:
			}
			continue
		}

		if resp.SSEError != "" {
			return resp, errors.New(resp.SSEError)
		}
		if resp.HTTPStatus < 200 || resp.HTTPStatus >= 300 || resp.UpstreamErr != "" {
			msg := strings.TrimSpace(resp.UpstreamErr)
			if msg == "" {
				msg = fmt.Sprintf("HTTP %d", resp.HTTPStatus)
			} else if resp.HTTPStatus > 0 {
				msg = fmt.Sprintf("HTTP %d: %s", resp.HTTPStatus, msg)
			}
			return resp, errors.New(msg)
		}
		return resp, nil
	}
}

func (s *auditRunState) shouldStream() bool {
	if s.opts.Protocol == provider.ProtocolGeminiGenerateContent {
		return s.forceGeminiStream.Load()
	}
	return !s.forceNonStream.Load()
}

func (s *auditRunState) endpointFor(useStream bool) string {
	if s.opts.Protocol == provider.ProtocolGeminiGenerateContent && useStream {
		return strings.TrimRight(s.normalizedBase, "/") + "/v1beta/models/" + url.PathEscape(s.opts.Model) + ":streamGenerateContent?alt=sse"
	}
	return s.endpoint
}

func isTemperatureRejection(errMsg string) bool {
	lower := strings.ToLower(errMsg)
	if !strings.Contains(lower, "temperature") {
		return false
	}
	for _, kw := range []string{
		"unsupported", "not supported", "not allowed", "cannot be set",
		"may only be set", "must be 1", "invalid", "thinking", "reasoning", "not accepted",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func isStreamRequiredError(lowerErr string) bool {
	return strings.Contains(lowerErr, "stream must be true") ||
		strings.Contains(lowerErr, "stream is required") ||
		strings.Contains(lowerErr, "only stream")
}

func isStreamUnsupportedError(lowerErr string) bool {
	if !strings.Contains(lowerErr, "stream") {
		return false
	}
	return strings.Contains(lowerErr, "not supported") ||
		strings.Contains(lowerErr, "unsupported") ||
		strings.Contains(lowerErr, "must be false")
}

func (s *auditRunState) buildHeaders(authMode config.AuthMode, useStream bool) map[string]string {
	h := map[string]string{
		"Content-Type": "application/json",
	}
	if useStream {
		h["Accept"] = "text/event-stream, application/json"
	} else {
		h["Accept"] = "application/json"
	}
	switch s.opts.Protocol {
	case provider.ProtocolAnthropicMessages:
		h["anthropic-version"] = provider.AnthropicVersion
		if authMode == config.AuthModeBearer {
			h["Authorization"] = "Bearer " + s.opts.APIKey
		} else {
			h["x-api-key"] = s.opts.APIKey
		}
	case provider.ProtocolGeminiGenerateContent:
		h["x-goog-api-key"] = s.opts.APIKey
	default:
		h["Authorization"] = "Bearer " + s.opts.APIKey
	}
	return h
}

func (s *auditRunState) buildPayload(q AuditQuestion, forPreview bool, useStream bool, includeTemp bool) map[string]any {
	promptText := q.Prompt
	if forPreview && q.PromptPreview != "" {
		promptText = q.PromptPreview
	}
	maxOut := q.MaxOutputTokens
	if maxOut <= 0 {
		maxOut = 2048
	}

	switch s.opts.Protocol {
	case provider.ProtocolAnthropicMessages:
		p := map[string]any{
			"model":      s.opts.Model,
			"max_tokens": maxOut,
			"messages": []map[string]any{
				{"role": "user", "content": promptText},
			},
		}
		if useStream {
			p["stream"] = true
		}
		if includeTemp {
			p["temperature"] = 0
		}
		if q.Category == AuditCatToolCall {
			p["tools"] = []map[string]any{
				{
					"name":        "extract_deployment_spec",
					"description": "Extract structured deployment specification parameters from a release request.",
					"input_schema": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"environment": map[string]any{"type": "string", "enum": []string{"staging", "production", "canary"}},
							"retry_limit": map[string]any{"type": "integer"},
							"dry_run":     map[string]any{"type": "boolean"},
						},
						"required": []string{"environment", "retry_limit", "dry_run"},
					},
				},
			}
		}
		return p

	case provider.ProtocolGeminiGenerateContent:
		genCfg := map[string]any{
			"maxOutputTokens": maxOut,
		}
		if includeTemp {
			genCfg["temperature"] = 0
		}
		p := map[string]any{
			"contents": []map[string]any{
				{"role": "user", "parts": []map[string]any{{"text": promptText}}},
			},
			"generationConfig": genCfg,
		}
		if q.Category == AuditCatToolCall {
			// Gemini v1beta strictly forbids additionalProperties inside functionDeclarations.parameters.
			p["tools"] = []map[string]any{
				{
					"functionDeclarations": []map[string]any{
						{
							"name":        "extract_deployment_spec",
							"description": "Extract structured deployment specification parameters from a release request.",
							"parameters": map[string]any{
								"type": "OBJECT",
								"properties": map[string]any{
									"environment": map[string]any{"type": "STRING", "enum": []string{"staging", "production", "canary"}},
									"retry_limit": map[string]any{"type": "INTEGER"},
									"dry_run":     map[string]any{"type": "BOOLEAN"},
								},
								"required": []string{"environment", "retry_limit", "dry_run"},
							},
						},
					},
				},
			}
		}
		return p

	default: // ProtocolOpenAIResponses
		p := map[string]any{
			"model":             s.opts.Model,
			"input":             promptText,
			"max_output_tokens": maxOut,
		}
		if useStream {
			p["stream"] = true
		}
		if includeTemp {
			p["temperature"] = 0
		}
		if q.Category == AuditCatToolCall {
			// Responses API uses flat function tool schema without strict:true to maximize relay compatibility.
			p["tools"] = []map[string]any{
				{
					"type":        "function",
					"name":        "extract_deployment_spec",
					"description": "Extract structured deployment specification parameters from a release request.",
					"parameters": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"environment": map[string]any{"type": "string", "enum": []string{"staging", "production", "canary"}},
							"retry_limit": map[string]any{"type": "integer"},
							"dry_run":     map[string]any{"type": "boolean"},
						},
						"required": []string{"environment", "retry_limit", "dry_run"},
					},
				},
			}
		}
		return p
	}
}

func (s *auditRunState) doSingleAuditCall(
	ctx context.Context,
	endpoint string,
	authMode config.AuthMode,
	payload map[string]any,
	useStream bool,
) (*parsedModelResponse, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	for k, v := range s.buildHeaders(authMode, useStream) {
		req.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := s.client.Do(req)
	if err != nil {
		return &parsedModelResponse{
			LatencyMs:    time.Since(start).Milliseconds(),
			EndpointUsed: endpoint,
			UsedStream:   useStream,
			PayloadSent:  payload,
		}, provider.SanitizeTransportError(err, s.opts.APIKey)
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	out := &parsedModelResponse{
		HTTPStatus:   resp.StatusCode,
		EndpointUsed: endpoint,
		UsedStream:   useStream,
		PayloadSent:  payload,
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		out.RateLimited = true
		out.RetryAfter = parseRetryAfterHeader(resp.Header.Get("Retry-After"))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErrBody, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		out.LatencyMs = time.Since(start).Milliseconds()
		out.RawExcerpt = truncateRunes(string(rawErrBody), maxAuditRawExcerptRunes)
		_, errMsg := provider.InspectJSONErrorPayload(rawErrBody, s.opts.APIKey)
		if errMsg == "" {
			errMsg = truncateRunes(strings.TrimSpace(string(rawErrBody)), 240)
		}
		out.UpstreamErr = errMsg
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
			((resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) &&
				provider.IsAuthFailureMessage(strings.ToLower(errMsg))) {
			out.AuthFailed = true
		}
		return out, nil
	}

	// Detect SSE incrementally using bufio.Reader peek so true TTFT is recorded on the first token frame.
	limReader := io.LimitReader(resp.Body, maxAuditResponseBytes)
	br := bufio.NewReaderSize(limReader, 32*1024)
	sseDetected := strings.Contains(strings.ToLower(ct), "text/event-stream")
	if !sseDetected {
		if peeked, _ := br.Peek(64); len(peeked) > 0 {
			trimmed := bytes.TrimSpace(peeked)
			if bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:")) {
				sseDetected = true
			}
		}
	}

	if sseDetected {
		out.UsedStream = true
		s.consumeAuditSSE(br, start, out)
		out.LatencyMs = time.Since(start).Milliseconds()
		if out.TTFTMs == 0 && out.LatencyMs > 0 && out.SSEError == "" {
			out.TTFTMs = out.LatencyMs
		}
		return out, nil
	}

	rawBody, readErr := io.ReadAll(br)
	out.LatencyMs = time.Since(start).Milliseconds()
	out.TTFTMs = out.LatencyMs
	out.UsedStream = false
	if readErr != nil {
		return out, provider.SanitizeTransportError(readErr, s.opts.APIKey)
	}
	out.RawExcerpt = truncateRunes(string(rawBody), maxAuditRawExcerptRunes)

	if hasErr, errMsg := provider.InspectJSONErrorPayload(rawBody, s.opts.APIKey); hasErr {
		out.UpstreamErr = errMsg
		if provider.IsAuthFailureMessage(strings.ToLower(errMsg)) {
			out.AuthFailed = true
		}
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

func parseRetryAfterHeader(val string) time.Duration {
	v := strings.TrimSpace(val)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		d := time.Duration(secs) * time.Second
		if d < 500*time.Millisecond {
			return 500 * time.Millisecond
		}
		if d > maxAuditRetry429Wait {
			return maxAuditRetry429Wait
		}
		return d
	}
	return 0
}

func marshalPrettyNoEscape(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimRight(buf.String(), "\n")
}

func truncateRunes(s string, maxRunes int) string {
	trimmed := strings.TrimSpace(s)
	runes := []rune(trimmed)
	if len(runes) <= maxRunes {
		return trimmed
	}
	return string(runes[:maxRunes-3]) + "..."
}

// --- Non-streaming JSON parsers for the 3 native protocols ---

func parseAuditOpenAIJSON(body []byte, out *parsedModelResponse) {
	var parsed struct {
		Status            string `json:"status"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		OutputText string `json:"output_text"`
		Output     []struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage *struct {
			InputTokens         int `json:"input_tokens"`
			OutputTokens        int `json:"output_tokens"`
			TotalTokens         int `json:"total_tokens"`
			OutputTokensDetails *struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		out.UpstreamErr = i18n.T("无法解析 OpenAI Responses JSON 响应", "failed to parse OpenAI Responses JSON payload")
		return
	}
	if parsed.Status == "incomplete" || (parsed.IncompleteDetails != nil && parsed.IncompleteDetails.Reason == "max_output_tokens") {
		out.Truncated = true
	}
	if parsed.Usage != nil {
		out.Usage.InputTokens = parsed.Usage.InputTokens
		out.Usage.OutputTokens = parsed.Usage.OutputTokens
		out.Usage.TotalTokens = parsed.Usage.TotalTokens
		if parsed.Usage.OutputTokensDetails != nil {
			out.Usage.ReasoningTokens = parsed.Usage.OutputTokensDetails.ReasoningTokens
			if out.Usage.ReasoningTokens > 0 {
				out.HasThinking = true
			}
		}
	}
	var textParts []string
	for _, item := range parsed.Output {
		switch item.Type {
		case "reasoning":
			out.HasThinking = true
		case "function_call":
			tc := AuditToolCall{Name: item.Name, RawArgs: item.Arguments}
			if args, ok := parseStrictJSONObject(item.Arguments); ok {
				tc.Arguments = args
			}
			out.ToolCalls = append(out.ToolCalls, tc)
		default:
			for _, c := range item.Content {
				if c.Type == "" || c.Type == "output_text" || c.Type == "text" {
					if c.Text != "" {
						textParts = append(textParts, c.Text)
					}
				}
			}
		}
	}
	if len(textParts) > 0 {
		out.ReplyText = strings.Join(textParts, "")
	} else if strings.TrimSpace(parsed.OutputText) != "" {
		out.ReplyText = parsed.OutputText
	}
}

func parseAuditAnthropicJSON(body []byte, out *parsedModelResponse) {
	var parsed struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
		Usage *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		out.UpstreamErr = i18n.T("无法解析 Anthropic Messages JSON 响应", "failed to parse Anthropic Messages JSON payload")
		return
	}
	if parsed.StopReason == "max_tokens" {
		out.Truncated = true
	}
	if parsed.Usage != nil {
		out.Usage.InputTokens = parsed.Usage.InputTokens
		out.Usage.OutputTokens = parsed.Usage.OutputTokens
		out.Usage.TotalTokens = parsed.Usage.InputTokens + parsed.Usage.OutputTokens
	}
	var textParts []string
	var thinkParts []string
	for _, block := range parsed.Content {
		switch block.Type {
		case "thinking", "redacted_thinking":
			out.HasThinking = true
			if block.Thinking != "" {
				thinkParts = append(thinkParts, block.Thinking)
			}
		case "tool_use":
			rawArgs := strings.TrimSpace(string(block.Input))
			tc := AuditToolCall{Name: block.Name, RawArgs: rawArgs}
			if args, ok := parseStrictJSONObject(rawArgs); ok {
				tc.Arguments = args
			}
			out.ToolCalls = append(out.ToolCalls, tc)
		case "", "text":
			if block.Text != "" {
				textParts = append(textParts, block.Text)
			}
		}
	}
	out.ReplyText = strings.Join(textParts, "")
	out.ThinkingText = strings.Join(thinkParts, "\n")
}

func parseAuditGeminiJSON(body []byte, out *parsedModelResponse) {
	var parsed struct {
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []struct {
					Text         string `json:"text"`
					Thought      bool   `json:"thought"`
					FunctionCall *struct {
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata *struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
			TotalTokenCount      int `json:"totalTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		out.UpstreamErr = i18n.T("无法解析 Gemini generateContent JSON 响应", "failed to parse Gemini generateContent JSON payload")
		return
	}
	if parsed.UsageMetadata != nil {
		out.Usage.InputTokens = parsed.UsageMetadata.PromptTokenCount
		out.Usage.OutputTokens = parsed.UsageMetadata.CandidatesTokenCount
		out.Usage.ReasoningTokens = parsed.UsageMetadata.ThoughtsTokenCount
		out.Usage.TotalTokens = parsed.UsageMetadata.TotalTokenCount
		if out.Usage.ReasoningTokens > 0 {
			out.HasThinking = true
		}
	}
	if len(parsed.Candidates) == 0 {
		return
	}
	cand := parsed.Candidates[0]
	if strings.EqualFold(cand.FinishReason, "MAX_TOKENS") {
		out.Truncated = true
	}
	var textParts []string
	var thinkParts []string
	for _, p := range cand.Content.Parts {
		if p.Thought {
			// STRICT: never pollute graded ReplyText with Gemini thought parts.
			out.HasThinking = true
			if p.Text != "" {
				thinkParts = append(thinkParts, p.Text)
			}
			continue
		}
		if p.FunctionCall != nil {
			rawArgs := strings.TrimSpace(string(p.FunctionCall.Args))
			tc := AuditToolCall{Name: p.FunctionCall.Name, RawArgs: rawArgs}
			if args, ok := parseStrictJSONObject(rawArgs); ok {
				tc.Arguments = args
			}
			out.ToolCalls = append(out.ToolCalls, tc)
			continue
		}
		if p.Text != "" {
			textParts = append(textParts, p.Text)
		}
	}
	out.ReplyText = strings.Join(textParts, "")
	out.ThinkingText = strings.Join(thinkParts, "\n")
}

// --- Deduplicated streaming SSE parser for all 3 native protocols ---

type openaiToolSlot struct {
	Name      string
	ArgDeltas strings.Builder
	GotDelta  bool
	DoneArgs  string
}

type anthropicBlockSlot struct {
	Type         string
	Name         string
	TextBuf      strings.Builder
	ThinkBuf     strings.Builder
	ArgsBuf      strings.Builder
	InitialInput string
}

func (s *auditRunState) consumeAuditSSE(br *bufio.Reader, start time.Time, out *parsedModelResponse) {
	recordTTFT := func() {
		if out.TTFTMs == 0 {
			ms := time.Since(start).Milliseconds()
			if ms <= 0 {
				ms = 1
			}
			out.TTFTMs = ms
		}
	}

	var excerptBuf strings.Builder

	// OpenAI accumulators
	oaTextSlots := map[int]*strings.Builder{}
	oaGotTextDelta := false
	oaDoneTextSlots := map[int]string{}
	oaToolSlots := map[int]*openaiToolSlot{}
	var oaCompletedFallback parsedModelResponse

	// Anthropic accumulators
	anBlocks := map[int]*anthropicBlockSlot{}

	// Gemini accumulators
	var gemText strings.Builder
	var gemThink strings.Builder
	var gemTools []AuditToolCall

	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			if excerptBuf.Len() < maxAuditRawExcerptRunes*3 {
				excerptBuf.WriteString(line)
			}
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload != "" && payload != "[DONE]" {
					if hasErr, errMsg := provider.InspectJSONErrorPayload([]byte(payload), s.opts.APIKey); hasErr {
						if errMsg == "" {
							errMsg = i18n.T("上游 SSE 返回错误事件", "Upstream SSE returned an error event")
						}
						out.SSEError = errMsg
						if provider.IsAuthFailureMessage(strings.ToLower(errMsg)) {
							out.AuthFailed = true
						}
						break
					}

					switch s.opts.Protocol {
					case provider.ProtocolAnthropicMessages:
						consumeAnthropicSSEFrame([]byte(payload), anBlocks, out, recordTTFT)
					case provider.ProtocolGeminiGenerateContent:
						consumeGeminiSSEFrame([]byte(payload), &gemText, &gemThink, &gemTools, out, recordTTFT)
					default:
						consumeOpenAISSEFrame([]byte(payload), oaTextSlots, &oaGotTextDelta, oaDoneTextSlots, oaToolSlots, &oaCompletedFallback, out, recordTTFT)
					}
					if out.SSEError != "" {
						break
					}
				}
			}
		}
		if err != nil {
			break
		}
	}

	out.RawExcerpt = truncateRunes(excerptBuf.String(), maxAuditRawExcerptRunes)
	if out.SSEError != "" {
		return
	}

	switch s.opts.Protocol {
	case provider.ProtocolAnthropicMessages:
		idxs := sortedKeys(anBlocks)
		var textParts, thinkParts []string
		for _, idx := range idxs {
			blk := anBlocks[idx]
			switch blk.Type {
			case "thinking", "redacted_thinking":
				out.HasThinking = true
				if blk.ThinkBuf.Len() > 0 {
					thinkParts = append(thinkParts, blk.ThinkBuf.String())
				}
			case "tool_use":
				rawArgs := strings.TrimSpace(blk.ArgsBuf.String())
				if rawArgs == "" {
					rawArgs = strings.TrimSpace(blk.InitialInput)
				}
				tc := AuditToolCall{Name: blk.Name, RawArgs: rawArgs}
				if args, ok := parseStrictJSONObject(rawArgs); ok {
					tc.Arguments = args
				}
				out.ToolCalls = append(out.ToolCalls, tc)
			default:
				if blk.TextBuf.Len() > 0 {
					textParts = append(textParts, blk.TextBuf.String())
				}
			}
		}
		out.ReplyText = strings.Join(textParts, "")
		out.ThinkingText = strings.Join(thinkParts, "\n")
		if out.Usage.TotalTokens == 0 && (out.Usage.InputTokens > 0 || out.Usage.OutputTokens > 0) {
			out.Usage.TotalTokens = out.Usage.InputTokens + out.Usage.OutputTokens
		}

	case provider.ProtocolGeminiGenerateContent:
		out.ReplyText = gemText.String()
		out.ThinkingText = gemThink.String()
		out.ToolCalls = gemTools

	default: // OpenAI Responses finalization with strict deduplication
		if oaGotTextDelta {
			var parts []string
			for _, idx := range sortedKeys(oaTextSlots) {
				parts = append(parts, oaTextSlots[idx].String())
			}
			out.ReplyText = strings.Join(parts, "")
		} else if len(oaDoneTextSlots) > 0 {
			var parts []string
			for _, idx := range sortedKeys(oaDoneTextSlots) {
				parts = append(parts, oaDoneTextSlots[idx])
			}
			out.ReplyText = strings.Join(parts, "")
		} else if oaCompletedFallback.ReplyText != "" {
			out.ReplyText = oaCompletedFallback.ReplyText
		}

		if len(oaToolSlots) > 0 {
			for _, idx := range sortedKeys(oaToolSlots) {
				slot := oaToolSlots[idx]
				rawArgs := strings.TrimSpace(slot.DoneArgs)
				if rawArgs == "" || (slot.GotDelta && len(slot.ArgDeltas.String()) > len(rawArgs)) {
					rawArgs = strings.TrimSpace(slot.ArgDeltas.String())
				}
				tc := AuditToolCall{Name: slot.Name, RawArgs: rawArgs}
				if args, ok := parseStrictJSONObject(rawArgs); ok {
					tc.Arguments = args
				}
				out.ToolCalls = append(out.ToolCalls, tc)
			}
		} else if len(oaCompletedFallback.ToolCalls) > 0 {
			out.ToolCalls = oaCompletedFallback.ToolCalls
		}

		if oaCompletedFallback.HasThinking {
			out.HasThinking = true
		}
		if oaCompletedFallback.Truncated {
			out.Truncated = true
		}
		if oaCompletedFallback.Usage.TotalTokens > 0 || oaCompletedFallback.Usage.OutputTokens > 0 {
			out.Usage = oaCompletedFallback.Usage
		}
	}
}

func consumeOpenAISSEFrame(
	payload []byte,
	textSlots map[int]*strings.Builder,
	gotTextDelta *bool,
	doneTextSlots map[int]string,
	toolSlots map[int]*openaiToolSlot,
	completedFallback *parsedModelResponse,
	out *parsedModelResponse,
	recordTTFT func(),
) {
	var evt struct {
		Type        string          `json:"type"`
		OutputIndex int             `json:"output_index"`
		Delta       json.RawMessage `json:"delta"`
		Text        string          `json:"text"`
		Arguments   string          `json:"arguments"`
		Name        string          `json:"name"`
		Item        *struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"item"`
		Response json.RawMessage `json:"response"`
	}
	if json.Unmarshal(payload, &evt) != nil {
		return
	}
	if evt.Type == "error" || evt.Type == "response.failed" {
		out.SSEError = i18n.Tf("上游 SSE 返回错误事件（%s）", "Upstream SSE returned an error event (%s)", evt.Type)
		return
	}

	switch evt.Type {
	case "response.output_text.delta":
		var frag string
		if json.Unmarshal(evt.Delta, &frag) == nil && frag != "" {
			recordTTFT()
			*gotTextDelta = true
			sb := textSlots[evt.OutputIndex]
			if sb == nil {
				sb = &strings.Builder{}
				textSlots[evt.OutputIndex] = sb
			}
			sb.WriteString(frag)
		}
	case "response.output_text.done":
		if evt.Text != "" {
			doneTextSlots[evt.OutputIndex] = evt.Text
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.reasoning.delta":
		recordTTFT()
		out.HasThinking = true
	case "response.output_item.added":
		if evt.Item != nil {
			switch evt.Item.Type {
			case "reasoning":
				out.HasThinking = true
			case "function_call":
				recordTTFT()
				slot := toolSlots[evt.OutputIndex]
				if slot == nil {
					slot = &openaiToolSlot{}
					toolSlots[evt.OutputIndex] = slot
				}
				if evt.Item.Name != "" {
					slot.Name = evt.Item.Name
				}
				if evt.Item.Arguments != "" && slot.DoneArgs == "" {
					slot.DoneArgs = evt.Item.Arguments
				}
			}
		}
	case "response.function_call_arguments.delta":
		var frag string
		if json.Unmarshal(evt.Delta, &frag) == nil && frag != "" {
			recordTTFT()
			slot := toolSlots[evt.OutputIndex]
			if slot == nil {
				slot = &openaiToolSlot{}
				toolSlots[evt.OutputIndex] = slot
			}
			slot.GotDelta = true
			slot.ArgDeltas.WriteString(frag)
		}
	case "response.function_call_arguments.done":
		slot := toolSlots[evt.OutputIndex]
		if slot == nil {
			slot = &openaiToolSlot{}
			toolSlots[evt.OutputIndex] = slot
		}
		if evt.Name != "" && slot.Name == "" {
			slot.Name = evt.Name
		}
		if evt.Arguments != "" {
			slot.DoneArgs = evt.Arguments
		}
	case "response.output_item.done":
		if evt.Item != nil && evt.Item.Type == "function_call" {
			slot := toolSlots[evt.OutputIndex]
			if slot == nil {
				slot = &openaiToolSlot{}
				toolSlots[evt.OutputIndex] = slot
			}
			if evt.Item.Name != "" {
				slot.Name = evt.Item.Name
			}
			if evt.Item.Arguments != "" {
				slot.DoneArgs = evt.Item.Arguments
			}
		}
	case "response.completed", "response.incomplete":
		if evt.Type == "response.incomplete" {
			out.Truncated = true
		}
		if len(evt.Response) > 0 {
			parseAuditOpenAIJSON(evt.Response, completedFallback)
		}
	}
}

func consumeAnthropicSSEFrame(
	payload []byte,
	blocks map[int]*anthropicBlockSlot,
	out *parsedModelResponse,
	recordTTFT func(),
) {
	var evt struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message *struct {
			Usage *struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
		ContentBlock *struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta *struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(payload, &evt) != nil {
		return
	}
	if evt.Type == "error" {
		out.SSEError = i18n.T("上游 Anthropic SSE 返回错误事件", "Upstream Anthropic SSE returned an error event")
		return
	}
	switch evt.Type {
	case "message_start":
		if evt.Message != nil && evt.Message.Usage != nil {
			out.Usage.InputTokens = evt.Message.Usage.InputTokens
			if evt.Message.Usage.OutputTokens > 0 {
				out.Usage.OutputTokens = evt.Message.Usage.OutputTokens
			}
		}
	case "content_block_start":
		if evt.ContentBlock != nil {
			blk := &anthropicBlockSlot{
				Type: evt.ContentBlock.Type,
				Name: evt.ContentBlock.Name,
			}
			if evt.ContentBlock.Text != "" {
				recordTTFT()
				blk.TextBuf.WriteString(evt.ContentBlock.Text)
			}
			if evt.ContentBlock.Thinking != "" {
				recordTTFT()
				out.HasThinking = true
				blk.ThinkBuf.WriteString(evt.ContentBlock.Thinking)
			}
			if blk.Type == "thinking" || blk.Type == "redacted_thinking" {
				out.HasThinking = true
			}
			if blk.Type == "tool_use" {
				recordTTFT()
				rawIn := strings.TrimSpace(string(evt.ContentBlock.Input))
				if rawIn != "" && rawIn != "{}" {
					blk.InitialInput = rawIn
				}
			}
			blocks[evt.Index] = blk
		}
	case "content_block_delta":
		if evt.Delta == nil {
			return
		}
		blk := blocks[evt.Index]
		if blk == nil {
			blk = &anthropicBlockSlot{Type: "text"}
			blocks[evt.Index] = blk
		}
		switch evt.Delta.Type {
		case "text_delta":
			if evt.Delta.Text != "" {
				recordTTFT()
				blk.TextBuf.WriteString(evt.Delta.Text)
			}
		case "thinking_delta":
			if evt.Delta.Thinking != "" {
				recordTTFT()
				out.HasThinking = true
				blk.ThinkBuf.WriteString(evt.Delta.Thinking)
			}
		case "input_json_delta":
			if evt.Delta.PartialJSON != "" {
				recordTTFT()
				blk.ArgsBuf.WriteString(evt.Delta.PartialJSON)
			}
		}
	case "message_delta":
		if evt.Delta != nil && evt.Delta.StopReason == "max_tokens" {
			out.Truncated = true
		}
		if evt.Usage != nil {
			if evt.Usage.OutputTokens > 0 {
				out.Usage.OutputTokens = evt.Usage.OutputTokens
			}
			if evt.Usage.InputTokens > 0 {
				out.Usage.InputTokens = evt.Usage.InputTokens
			}
		}
	}
}

func consumeGeminiSSEFrame(
	payload []byte,
	textBuf, thinkBuf *strings.Builder,
	tools *[]AuditToolCall,
	out *parsedModelResponse,
	recordTTFT func(),
) {
	var frame parsedModelResponse
	parseAuditGeminiJSON(payload, &frame)
	if frame.UpstreamErr != "" {
		return
	}
	if frame.HasThinking {
		out.HasThinking = true
	}
	if frame.Truncated {
		out.Truncated = true
	}
	if frame.ThinkingText != "" {
		recordTTFT()
		thinkBuf.WriteString(frame.ThinkingText)
	}
	if frame.ReplyText != "" {
		recordTTFT()
		textBuf.WriteString(frame.ReplyText)
	}
	if len(frame.ToolCalls) > 0 {
		recordTTFT()
		*tools = append(*tools, frame.ToolCalls...)
	}
	if frame.Usage.TotalTokens > 0 || frame.Usage.OutputTokens > 0 || frame.Usage.InputTokens > 0 {
		out.Usage = frame.Usage
	}
}

func sortedKeys[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

// buildSanitizedCurl constructs a reproducible curl command that NEVER interpolates the real API key,
// scrubbing endpoint & JSON payload FIRST and injecting the literal $API_KEY header template LAST
// so redact.ScrubText never overwrites $API_KEY with [REDACTED].
func buildSanitizedCurl(proto provider.Protocol, endpoint string, authMode config.AuthMode, bodyJSON string, useStream bool, apiKey string) string {
	safeEndpoint := ui.ScrubLogText(endpoint, apiKey)
	safeBody := ui.ScrubLogText(bodyJSON, apiKey)
	escapedBody := strings.ReplaceAll(safeBody, "'", `'\''`)

	var b strings.Builder
	b.WriteString("curl")
	if useStream {
		b.WriteString(" -N")
	}
	fmt.Fprintf(&b, " -X POST '%s'", strings.ReplaceAll(safeEndpoint, "'", `'\''`))
	b.WriteString(` -H "Content-Type: application/json"`)
	switch proto {
	case provider.ProtocolAnthropicMessages:
		if authMode == config.AuthModeBearer {
			b.WriteString(` -H "Authorization: Bearer $API_KEY"`)
		} else {
			b.WriteString(` -H "x-api-key: $API_KEY"`)
		}
		fmt.Fprintf(&b, ` -H "anthropic-version: %s"`, provider.AnthropicVersion)
	case provider.ProtocolGeminiGenerateContent:
		b.WriteString(` -H "x-goog-api-key: $API_KEY"`)
	default:
		b.WriteString(` -H "Authorization: Bearer $API_KEY"`)
	}
	fmt.Fprintf(&b, " -d '%s'", escapedBody)
	return b.String()
}
