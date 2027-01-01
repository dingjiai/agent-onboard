package verify

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

const (
	maxAuditRetry429Wait = 3 * time.Second
	auditConcurrencyN    = 5
)

// AuditProgressUpdate carries an incremental snapshot emitted sequentially as each audit probe completes.
type AuditProgressUpdate struct {
	RunID           string       `json:"run_id,omitempty"`
	CompletedChecks []string     `json:"completed_checks"`
	Stage           string       `json:"stage,omitempty"`
	Report          *AuditReport `json:"report"`
}

// AuditRunOptions configures a pure in-memory 10-check link, protocol & anti-downgrade audit + animated SVG probe.
type AuditRunOptions struct {
	Protocol         provider.Protocol
	BaseURL          string
	APIKey           string
	Model            string
	AuthMode         config.AuthMode
	ReasoningEffort  string
	HTTPClient       *http.Client
	ProxyConfig      *netutil.ProxyConfig
	OnProgress       func(AuditProgressUpdate)
	Retry429BaseWait time.Duration
}

type AuditFinding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

type AuditHandshake struct {
	DNSMs  int64 `json:"dns_ms"`
	TCPMs  int64 `json:"tcp_ms"`
	TLSMs  int64 `json:"tls_ms"`
	Reused bool  `json:"reused"`
}

type AuditConcurrencyMetrics struct {
	Total                  int     `json:"total"`
	Succeeded              int     `json:"succeeded"`
	RateLimited            int     `json:"rate_limited"`
	MinMs                  int64   `json:"min_ms"`
	MaxMs                  int64   `json:"max_ms"`
	LatenciesMs            []int64 `json:"latencies_ms"`
	BaseInputTokens        int     `json:"base_input_tokens"`
	BuiltinToolInputTokens int     `json:"builtin_tool_input_tokens,omitempty"`
}

type AuditStreamMetrics struct {
	UsedStream      bool    `json:"used_stream"`
	TrueTTFTMs      int64   `json:"true_ttft_ms"`
	LatencyMs       int64   `json:"latency_ms"`
	ContentChunks   int     `json:"content_chunks"`
	MaxStallMs      int64   `json:"max_stall_ms"`
	ActualChars     int     `json:"actual_chars"`
	CharsPerSec     float64 `json:"chars_per_sec"`
	TokensPerSec    float64 `json:"tokens_per_sec"`
	OutputTokens    int     `json:"output_tokens"`
	ReasoningTokens int     `json:"reasoning_tokens"`
	HasThinking     bool    `json:"has_thinking"`
	Truncated       bool    `json:"truncated"`
}

type AuditCandyResult struct {
	Passed          bool   `json:"passed"`
	AnswerExcerpt   string `json:"answer_excerpt,omitempty"`
	LatencyMs       int64  `json:"latency_ms,omitempty"`
	OutputTokens    int    `json:"output_tokens,omitempty"`
	ReasoningTokens int    `json:"reasoning_tokens,omitempty"`
}

type AuditReport struct {
	Protocol        string                  `json:"protocol"`
	Endpoint        string                  `json:"endpoint"`
	AuthMode        string                  `json:"auth_mode"`
	Model           string                  `json:"model"`
	ReturnedModel   string                  `json:"returned_model,omitempty"`
	ReasoningEffort string                  `json:"reasoning_effort,omitempty"`
	EffectiveEffort string                  `json:"effective_effort,omitempty"`
	TotalDurationMs int64                   `json:"total_duration_ms"`
	AllPassed       bool                    `json:"all_passed"`
	Findings        []AuditFinding          `json:"findings"`
	Handshake       AuditHandshake          `json:"handshake"`
	Concurrency     AuditConcurrencyMetrics `json:"concurrency"`
	SystemToolOK    bool                    `json:"system_tool_ok"`
	VisionOK        bool                    `json:"vision_ok"`
	Candy           AuditCandyResult        `json:"candy"`
	Stream          AuditStreamMetrics      `json:"stream"`
	PelicanSVG      string                  `json:"pelican_svg,omitempty"`
	PelicanValid    bool                    `json:"pelican_valid"`
	PelicanAnimated bool                    `json:"pelican_animated"`
	SkippedProbes   []string                `json:"skipped_probes,omitempty"`
	AISummaryText   string                  `json:"ai_summary_text"`
}

type auditToolCall struct {
	Name      string
	Arguments map[string]any
	RawArgs   string
}

type auditUsage struct {
	InputTokens            int
	BuiltinToolInputTokens int
	OutputTokens           int
	ReasoningTokens        int
	TotalTokens            int
}

type auditProbeSpec struct {
	SystemPrompt   string
	UserPrompt     string
	MaxOut         int
	WithTool       bool
	VisionPNG64    string
	PreferStream   bool
	Allow429Retry  bool
	IsPelican      bool
	ApplyReasoning bool
	CaptureTrace   bool
	Timeout        time.Duration
}

type auditRunState struct {
	opts            AuditRunOptions
	client          *http.Client
	normalizedBase  string
	endpoint        string
	reasoningEffort string
	useBearerAuth   atomic.Bool
}

type parsedModelResponse struct {
	ReplyText, ThinkingText, EndpointUsed, SSEError, UpstreamErr                         string
	ResponseID, ReturnedModel, TruncReason, EffectiveEffort                              string
	Matched, HasThinking, Truncated, UsedStream, AuthFailed, QuotaExhausted, RateLimited bool
	ToolCalls                                                                            []auditToolCall
	Usage                                                                                auditUsage
	LatencyMs, TTFTMs, MaxStallMs                                                        int64
	ContentChunks                                                                        int
	HTTPStatus                                                                           int
	RetryAfter                                                                           time.Duration
	Handshake                                                                            AuditHandshake
	HasHandshake                                                                         bool
}

// RunModelAudit runs the 2-step read-only link/protocol audit and animated Pelican SVG probe.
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
		tr.MaxIdleConnsPerHost = 8
		tr.ResponseHeaderTimeout = 180 * time.Second
		defer tr.CloseIdleConnections()
		client = &http.Client{Transport: tr, CheckRedirect: netutil.NewHTTPClient(0, proxyCfg).CheckRedirect}
	}
	if opts.Retry429BaseWait <= 0 {
		opts.Retry429BaseWait = 1200 * time.Millisecond
	}

	st := &auditRunState{
		opts:            opts,
		client:          client,
		normalizedBase:  normBase,
		endpoint:        endpoint,
		reasoningEffort: normalizeReasoningEffort(opts.ReasoningEffort),
	}
	st.useBearerAuth.Store(opts.Protocol == provider.ProtocolOpenAIResponses ||
		((opts.Protocol == provider.ProtocolAnthropicMessages || opts.Protocol == provider.ProtocolGeminiGenerateContent) && opts.AuthMode == config.AuthModeBearer))

	auditStart := time.Now()

	// Step 1: 5x concurrent micro-probe (handshake trace + concurrency/queuing + base input token bloat).
	step1 := st.runStep1Concurrency(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	currentAuthMode := func() string {
		if st.useBearerAuth.Load() {
			return string(config.AuthModeBearer)
		}
		if opts.Protocol == provider.ProtocolGeminiGenerateContent {
			return "x-goog-api-key"
		}
		return string(config.AuthModeXAPIKey)
	}
	secrets := redact.CollectEnvSecrets(opts.APIKey)
	report := &AuditReport{
		Protocol:        string(opts.Protocol),
		Endpoint:        redact.ScrubLogText(endpoint, opts.APIKey),
		AuthMode:        currentAuthMode(),
		Model:           redact.Redact(redact.StripANSI(opts.Model), secrets...),
		ReasoningEffort: st.reasoningEffort,
		Handshake:       step1.handshake,
		Concurrency:     step1.metrics,
	}
	updateReturnedModel := func(raw string) {
		m := strings.TrimSpace(raw)
		if m == "" {
			return
		}
		clean := redact.Redact(redact.StripANSI(m), secrets...)
		if report.ReturnedModel == "" || (modelsEchoMatch(opts.Model, report.ReturnedModel) && !modelsEchoMatch(opts.Model, m)) {
			report.ReturnedModel = clean
		}
	}
	updateReturnedModel(step1.returnedModel)

	shortCircuitReason := step1.shortCircuitReason()
	if shortCircuitReason != "" {
		report.SkippedProbes = []string{"system_tool", "vision", "candy", "pelican_svg"}
		report.TotalDurationMs = time.Since(auditStart).Milliseconds()
		evaluateAuditFindings(report, probeEvalInput{
			shortCircuitReason: shortCircuitReason,
			shortCircuitDetail: step1.shortCircuitDetail(shortCircuitReason),
			apiKey:             opts.APIKey,
		})
		return report, nil
	}

	completedChecks := make([]string, 0, 10)
	emitUpdate := func(stage string) {
		if opts.OnProgress == nil || ctx.Err() != nil {
			return
		}
		snap := *report
		snap.Findings = slices.Clone(report.Findings)
		opts.OnProgress(AuditProgressUpdate{
			CompletedChecks: slices.Clone(completedChecks),
			Stage:           stage,
			Report:          &snap,
		})
	}

	report.Findings = append(report.Findings, evalStep1Findings(report)...)
	completedChecks = append(completedChecks, "handshake", "concurrency", "input_bloat")
	modelEchoDone := false
	if strings.TrimSpace(report.ReturnedModel) != "" && !modelsEchoMatch(report.Model, report.ReturnedModel) {
		modelEchoDone = true
		report.Findings = append(report.Findings, evalModelEchoFinding(report)...)
		completedChecks = append(completedChecks, "model_echo")
	}
	emitUpdate(i18n.T("5 路微并发与握手体检", "5x concurrency & handshake check"))

	// Step 2: 4 parallel core probes; results flow into a buffered channel for lock-free sequential aggregation.
	sysCode := "AO-" + randomCode(6)
	visCode := randomCode(4)
	visB64, visGenErr := renderVisionCodePNG(visCode)
	if visGenErr != nil {
		return nil, visGenErr
	}

	type probeResult struct {
		kind  string
		stage string
		resp  *parsedModelResponse
		err   error
		curl  string
	}
	results := make(chan probeResult, 4)
	go func() {
		r, e := st.callProbe(ctx, auditProbeSpec{
			SystemPrompt:  fmt.Sprintf("You are a protocol verification assistant. The secret verification code is %s. When asked, call the %s tool with this exact code.", sysCode, auditToolName),
			UserPrompt:    fmt.Sprintf("Call %s with the verification code from your system instructions.", auditToolName),
			MaxOut:        1024,
			WithTool:      true,
			Allow429Retry: true,
			Timeout:       90 * time.Second,
		})
		results <- probeResult{kind: "sys", stage: i18n.T("System+Tool 协议探针", "System+Tool protocol probe"), resp: r, err: e}
	}()
	go func() {
		r, e := st.callProbe(ctx, auditProbeSpec{
			UserPrompt:    "Read the 4 uppercase alphanumeric characters shown in this image and reply with ONLY those 4 characters.",
			MaxOut:        1024,
			VisionPNG64:   visB64,
			Allow429Retry: true,
			Timeout:       90 * time.Second,
		})
		results <- probeResult{kind: "vis", stage: i18n.T("原生 Vision 识图探针", "Native Vision PNG probe"), resp: r, err: e}
	}()
	go func() {
		r, e := st.callProbe(ctx, auditProbeSpec{
			UserPrompt:     auditCandyPrompt(),
			MaxOut:         16384,
			PreferStream:   true,
			Allow429Retry:  true,
			ApplyReasoning: true,
			Timeout:        180 * time.Second,
		})
		results <- probeResult{kind: "candy", stage: i18n.T("糖果逻辑题防降智探针", "Candy logic reasoning probe"), resp: r, err: e}
	}()
	go func() {
		spec := auditProbeSpec{
			UserPrompt:     auditPelicanPrompt,
			MaxOut:         16384,
			PreferStream:   true,
			Allow429Retry:  true,
			IsPelican:      true,
			ApplyReasoning: true,
			Timeout:        180 * time.Second,
		}
		r, e := st.callProbe(ctx, spec)
		usedStream, ep, curlEffort := spec.PreferStream, st.endpoint, st.reasoningEffort
		if r != nil {
			usedStream = r.UsedStream
			if r.EndpointUsed != "" {
				ep = r.EndpointUsed
			}
			if e == nil {
				curlEffort = r.EffectiveEffort
			}
		}
		curlCmd := buildSanitizedCurl(st.opts.Protocol, ep, st.useBearerAuth.Load(), marshalCompactNoEscape(st.buildPayload(spec, usedStream, curlEffort)), usedStream, st.opts.APIKey)
		results <- probeResult{kind: "pel", stage: i18n.T("动态骑行鹈鹕 SVG 流式探针", "Animated Pelican SVG stream probe"), resp: r, err: e, curl: curlCmd}
	}()

	var (
		candyResp, pelResp *parsedModelResponse
		candyErr, pelErr   error
		pelCurl            string
	)
	for i := 0; i < 4; i++ {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case res := <-results:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			switch res.kind {
			case "sys":
				report.Findings = append(report.Findings, evalSystemToolFinding(report, res.resp, res.err, sysCode, opts.APIKey)...)
				completedChecks = append(completedChecks, "system_tool")
			case "vis":
				report.Findings = append(report.Findings, evalVisionFinding(report, res.resp, res.err, visCode, opts.APIKey)...)
				completedChecks = append(completedChecks, "vision")
			case "candy":
				candyResp, candyErr = res.resp, res.err
				report.Findings = append(report.Findings, evalCandyFinding(report, res.resp, res.err, opts.APIKey)...)
				completedChecks = append(completedChecks, "candy")
			case "pel":
				pelResp, pelErr, pelCurl = res.resp, res.err, res.curl
				populatePelicanReport(report, res.resp, res.err, opts.APIKey)
				report.Findings = append(report.Findings, evalPelicanFindings(report, res.resp, res.err, opts.APIKey)...)
				completedChecks = append(completedChecks, "streaming", "billing_speed", "pelican_svg")
			}
			if res.resp != nil {
				updateReturnedModel(res.resp.ReturnedModel)
			}
			if !modelEchoDone && (i == 3 || (strings.TrimSpace(report.ReturnedModel) != "" && !modelsEchoMatch(report.Model, report.ReturnedModel))) {
				modelEchoDone = true
				report.Findings = append(report.Findings, evalModelEchoFinding(report)...)
				completedChecks = append(completedChecks, "model_echo")
			}
			emitUpdate(res.stage)
		}
	}

	report.AuthMode = currentAuthMode()
	if st.reasoningEffort != "" {
		// Record fallback to "" only when at least one reasoning probe actually succeeded.
		switch {
		case pelErr == nil && pelResp != nil && candyErr == nil && candyResp != nil:
			if pelResp.EffectiveEffort == "" || candyResp.EffectiveEffort == "" {
				report.EffectiveEffort = ""
			} else {
				report.EffectiveEffort = pelResp.EffectiveEffort
			}
		case pelErr == nil && pelResp != nil:
			report.EffectiveEffort = pelResp.EffectiveEffort
		case candyErr == nil && candyResp != nil:
			report.EffectiveEffort = candyResp.EffectiveEffort
		default:
			report.EffectiveEffort = st.reasoningEffort
		}
	}
	report.TotalDurationMs = time.Since(auditStart).Milliseconds()
	report.AllPassed = len(report.Findings) == 0
	report.AISummaryText = buildAISummaryText(report, pelCurl, opts.APIKey)
	return report, nil
}

type step1Outcome struct {
	metrics        AuditConcurrencyMetrics
	handshake      AuditHandshake
	returnedModel  string
	authFails      int
	quotaFails     int
	sampleAuthErr  string
	sampleQuotaErr string
}

// shortCircuitReason returns "auth" or "quota" ONLY when every Step 1 probe
// failed with a confirmed auth failure or quota exhaustion (zero successes,
// zero timeouts/transport errors, zero non-quota 429/5xx failures).
func (o step1Outcome) shortCircuitReason() string {
	if o.metrics.Total <= 0 || o.metrics.Succeeded > 0 {
		return ""
	}
	if o.authFails+o.quotaFails != o.metrics.Total {
		return ""
	}
	if o.quotaFails > o.authFails {
		return "quota"
	}
	return "auth"
}

func (o step1Outcome) shortCircuitDetail(reason string) string {
	if reason == "quota" {
		if o.sampleQuotaErr != "" {
			return o.sampleQuotaErr
		}
		return o.sampleAuthErr
	}
	if o.sampleAuthErr != "" {
		return o.sampleAuthErr
	}
	return o.sampleQuotaErr
}

func (s *auditRunState) runStep1Concurrency(ctx context.Context) step1Outcome {
	spec := auditProbeSpec{
		UserPrompt:    auditOKPrompt,
		MaxOut:        512,
		PreferStream:  false,
		Allow429Retry: false,
		CaptureTrace:  true,
		Timeout:       45 * time.Second,
	}
	out := step1Outcome{
		metrics: AuditConcurrencyMetrics{Total: auditConcurrencyN, LatenciesMs: make([]int64, 0, auditConcurrencyN)},
	}
	var (
		mu             sync.Mutex
		hasNonReusedHS bool
		hasFallbackHS  bool
		wg             sync.WaitGroup
	)
	wg.Add(auditConcurrencyN)
	for i := 0; i < auditConcurrencyN; i++ {
		go func() {
			defer wg.Done()
			resp, err := s.callProbe(ctx, spec)
			mu.Lock()
			defer mu.Unlock()
			if resp != nil && resp.HasHandshake {
				if !resp.Handshake.Reused && !hasNonReusedHS {
					out.handshake = resp.Handshake
					hasNonReusedHS = true
				} else if !hasNonReusedHS && !hasFallbackHS {
					out.handshake = resp.Handshake
					hasFallbackHS = true
				}
			}
			if resp != nil && resp.RateLimited {
				out.metrics.RateLimited++
			}
			if err == nil && resp != nil {
				out.metrics.Succeeded++
				out.metrics.LatenciesMs = append(out.metrics.LatenciesMs, resp.LatencyMs)
				effIn := effectiveInputTokens(resp.Usage.InputTokens, resp.Usage.BuiltinToolInputTokens)
				curEff := effectiveInputTokens(out.metrics.BaseInputTokens, out.metrics.BuiltinToolInputTokens)
				if effIn > curEff || (effIn == curEff && resp.Usage.InputTokens > out.metrics.BaseInputTokens) {
					out.metrics.BaseInputTokens = resp.Usage.InputTokens
					out.metrics.BuiltinToolInputTokens = resp.Usage.BuiltinToolInputTokens
				}
				if out.returnedModel == "" && strings.TrimSpace(resp.ReturnedModel) != "" {
					out.returnedModel = strings.TrimSpace(resp.ReturnedModel)
				}
			} else if resp != nil && err != nil {
				if resp.QuotaExhausted {
					out.quotaFails++
					if out.sampleQuotaErr == "" {
						out.sampleQuotaErr = err.Error()
					}
				} else if resp.AuthFailed {
					out.authFails++
					if out.sampleAuthErr == "" {
						out.sampleAuthErr = err.Error()
					}
				}
			}
		}()
	}
	wg.Wait()
	slices.Sort(out.metrics.LatenciesMs)
	if len(out.metrics.LatenciesMs) > 0 {
		out.metrics.MinMs = out.metrics.LatenciesMs[0]
		out.metrics.MaxMs = out.metrics.LatenciesMs[len(out.metrics.LatenciesMs)-1]
	}
	return out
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
		if useBearer {
			return [][2]string{{"Authorization", "Bearer " + key}}
		}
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
	if r.Usage.ReasoningTokens > 0 && r.Usage.TotalTokens >= r.Usage.InputTokens+r.Usage.OutputTokens+r.Usage.ReasoningTokens {
		// Gemini reports candidatesTokenCount and thoughtsTokenCount separately.
		outTok += r.Usage.ReasoningTokens
	}
	if genMs <= 0 || outTok <= 0 {
		return 0
	}
	// When a reasoning model thinks silently before emitting the first visible token
	// (including Anthropic redacted_thinking), TTFTMs covers thinking duration while outTok
	// includes reasoning tokens; subtracting TTFTMs would artificially inflate tokens/sec.
	silentReasoning := (r.Usage.ReasoningTokens > 0 || r.HasThinking) && strings.TrimSpace(r.ThinkingText) == ""
	if r.UsedStream && !silentReasoning && r.TTFTMs > 0 && genMs > r.TTFTMs {
		genMs -= r.TTFTMs
	}
	return math.Round((float64(outTok)/(float64(max(int64(50), genMs))/1000.0))*10) / 10
}

func normalizeReasoningEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "low", "medium", "high", "xhigh":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func thinkingBudgetFor(effort string) int {
	switch effort {
	case "low":
		return 2048
	case "medium":
		return 4096
	case "high":
		return 8192
	case "xhigh":
		return 12288
	default:
		return 0
	}
}

func isReasoningParamReject(status int, upstreamErr string) bool {
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(upstreamErr))
	if low == "" || strings.Contains(low, "stream") {
		return false
	}
	return containsAny(low,
		"reasoning", "thinking", "effort", "budget_tokens", "thinkingbudget",
		"thinkinglevel", "thinkingconfig", "unknown field", "unknown name",
		"extra_forbidden", "additional properties",
	)
}

func populatePelicanReport(report *AuditReport, pelResp *parsedModelResponse, pelErr error, apiKey string) {
	if pelErr != nil || pelResp == nil {
		return
	}
	cleanReply := redact.ScrubLogText(pelResp.ReplyText, apiKey)
	actualChars := utf8.RuneCountInString(pelResp.ReplyText) + utf8.RuneCountInString(pelResp.ThinkingText)
	genMs := pelResp.LatencyMs
	if pelResp.UsedStream && pelResp.TTFTMs > 0 && genMs > pelResp.TTFTMs {
		genMs -= pelResp.TTFTMs
	}
	charsPerSec := 0.0
	if actualChars > 0 && genMs > 0 {
		charsPerSec = math.Round((float64(actualChars)/(float64(max(int64(50), genMs))/1000.0))*10) / 10
	}
	report.Stream = AuditStreamMetrics{
		UsedStream:      pelResp.UsedStream,
		TrueTTFTMs:      pelResp.TTFTMs,
		LatencyMs:       pelResp.LatencyMs,
		ContentChunks:   pelResp.ContentChunks,
		MaxStallMs:      pelResp.MaxStallMs,
		ActualChars:     actualChars,
		CharsPerSec:     charsPerSec,
		TokensPerSec:    computeTokensPerSec(pelResp),
		OutputTokens:    pelResp.Usage.OutputTokens,
		ReasoningTokens: pelResp.Usage.ReasoningTokens,
		HasThinking:     pelResp.HasThinking || pelResp.Usage.ReasoningTokens > 0,
		Truncated:       pelResp.Truncated,
	}
	if svg, ok := extractPelicanSVG(cleanReply); ok {
		report.PelicanSVG = svg
		report.PelicanValid = true
		report.PelicanAnimated = detectAnimatedSVG(svg)
	}
}

func (s *auditRunState) callProbe(ctx context.Context, spec auditProbeSpec) (*parsedModelResponse, error) {
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	useStream := spec.PreferStream
	effort := ""
	if spec.ApplyReasoning {
		effort = s.reasoningEffort
	}
	var retried429, retriedStream, retriedAuth, retriedReasoning bool
	for {
		if callCtx.Err() != nil {
			return nil, callCtx.Err()
		}
		useBearer, endpoint := s.useBearerAuth.Load(), s.endpoint
		if s.opts.Protocol == provider.ProtocolGeminiGenerateContent && useStream {
			endpoint = strings.TrimRight(s.normalizedBase, "/") + "/v1beta/models/" + url.PathEscape(s.opts.Model) + ":streamGenerateContent?alt=sse"
		}
		payload := s.buildPayload(spec, useStream, effort)
		resp, netErr := s.doSingleAuditCall(callCtx, endpoint, useBearer, payload, useStream, spec.IsPelican, spec.CaptureTrace)
		if netErr != nil {
			return resp, netErr
		}
		// Adaptive x-api-key / x-goog-api-key <-> Bearer flip on 401/403 (preserved in both Step 1 and Step 2).
		if (s.opts.Protocol == provider.ProtocolAnthropicMessages || s.opts.Protocol == provider.ProtocolGeminiGenerateContent) && resp.AuthFailed && !retriedAuth {
			retriedAuth = true
			altResp, altErr := s.doSingleAuditCall(callCtx, endpoint, !useBearer, payload, useStream, spec.IsPelican, spec.CaptureTrace)
			if altErr != nil {
				return altResp, altErr
			}
			if !altResp.AuthFailed {
				s.useBearerAuth.Store(!useBearer)
				resp = altResp
			}
		}
		// Streaming fallback runs BEFORE reasoning fallback so stream-disabled relays do not strip reasoning.
		if !retriedStream && useStream {
			lowerErr := strings.ToLower(resp.UpstreamErr)
			geminiReject := s.opts.Protocol == provider.ProtocolGeminiGenerateContent && isDeterministicCapabilityReject(resp.HTTPStatus) && !isReasoningParamReject(resp.HTTPStatus, resp.UpstreamErr)
			nonGeminiReject := s.opts.Protocol != provider.ProtocolGeminiGenerateContent &&
				(resp.HTTPStatus == http.StatusBadRequest || resp.HTTPStatus == http.StatusUnprocessableEntity || resp.HTTPStatus == http.StatusNotFound) &&
				strings.Contains(lowerErr, "stream") && containsAny(lowerErr, "not supported", "unsupported", "must be false")
			if geminiReject || nonGeminiReject {
				useStream = false
				retriedStream = true
				continue
			}
		}
		// Single-step reasoning fallback: if upstream explicitly rejects thinking/effort params, retry once without them.
		if !retriedReasoning && effort != "" && isReasoningParamReject(resp.HTTPStatus, resp.UpstreamErr) {
			effort = ""
			retriedReasoning = true
			continue
		}
		if spec.Allow429Retry && resp.RateLimited && !retried429 {
			retried429 = true
			wait := resp.RetryAfter
			if wait <= 0 {
				wait = s.opts.Retry429BaseWait + time.Duration(cryptoRandInt(0, 400))*time.Millisecond
			}
			t := time.NewTimer(min(wait, maxAuditRetry429Wait))
			select {
			case <-callCtx.Done():
				t.Stop()
				return resp, callCtx.Err()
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
		resp.EffectiveEffort = effort
		return resp, nil
	}
}

func (s *auditRunState) buildPayload(spec auditProbeSpec, useStream bool, effort string) map[string]any {
	maxOut := spec.MaxOut
	if maxOut <= 0 {
		maxOut = 1024
	}
	objType, strType := "object", "string"
	if s.opts.Protocol == provider.ProtocolGeminiGenerateContent {
		objType, strType = "OBJECT", "STRING"
	}
	toolSchema := map[string]any{
		"type":       objType,
		"required":   []string{"code"},
		"properties": map[string]any{"code": map[string]any{"type": strType}},
	}

	switch s.opts.Protocol {
	case provider.ProtocolGeminiGenerateContent:
		parts := make([]map[string]any, 0, 2)
		if spec.VisionPNG64 != "" {
			parts = append(parts, map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": spec.VisionPNG64}})
		}
		parts = append(parts, map[string]any{"text": spec.UserPrompt})
		genCfg := map[string]any{"maxOutputTokens": maxOut}
		if effort != "" {
			m := strings.ToLower(strings.TrimSpace(s.opts.Model))
			if strings.Contains(m, "gemini-2.5") || strings.Contains(m, "gemini-2.0") {
				genCfg["thinkingConfig"] = map[string]any{
					"thinkingBudget":  thinkingBudgetFor(effort),
					"includeThoughts": true,
				}
			} else {
				genCfg["thinkingConfig"] = map[string]any{
					"thinkingLevel":   strings.ToUpper(effort),
					"includeThoughts": true,
				}
			}
		}
		p := map[string]any{
			"contents":         []map[string]any{{"role": "user", "parts": parts}},
			"generationConfig": genCfg,
		}
		if spec.SystemPrompt != "" {
			p["systemInstruction"] = map[string]any{"parts": []map[string]any{{"text": spec.SystemPrompt}}}
		}
		if spec.WithTool {
			p["tools"] = []map[string]any{{"functionDeclarations": []map[string]any{{"name": auditToolName, "description": auditToolDesc, "parameters": toolSchema}}}}
		}
		return p

	case provider.ProtocolAnthropicMessages:
		var content any = spec.UserPrompt
		if spec.VisionPNG64 != "" {
			content = []map[string]any{
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": spec.VisionPNG64}},
				{"type": "text", "text": spec.UserPrompt},
			}
		}
		p := map[string]any{
			"model":      s.opts.Model,
			"max_tokens": maxOut,
			"messages":   []map[string]any{{"role": "user", "content": content}},
		}
		if effort != "" {
			if budget := thinkingBudgetFor(effort); budget > 0 {
				p["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
			}
		}
		if spec.SystemPrompt != "" {
			p["system"] = spec.SystemPrompt
		}
		if spec.WithTool {
			p["tools"] = []map[string]any{{"name": auditToolName, "description": auditToolDesc, "input_schema": toolSchema}}
		}
		if useStream {
			p["stream"] = true
		}
		return p

	default: // OpenAI Responses
		var input any = spec.UserPrompt
		if spec.VisionPNG64 != "" {
			input = []map[string]any{{
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": spec.UserPrompt},
					{"type": "input_image", "image_url": "data:image/png;base64," + spec.VisionPNG64},
				},
			}}
		}
		p := map[string]any{
			"model":             s.opts.Model,
			"input":             input,
			"max_output_tokens": maxOut,
		}
		if effort != "" {
			p["reasoning"] = map[string]any{"effort": effort}
		}
		if spec.SystemPrompt != "" {
			p["instructions"] = spec.SystemPrompt
		}
		if spec.WithTool {
			p["tools"] = []map[string]any{{"type": "function", "name": auditToolName, "description": auditToolDesc, "parameters": toolSchema}}
		}
		if useStream {
			p["stream"] = true
		}
		return p
	}
}

type raceSafeTrace struct {
	mu       sync.Mutex
	dnsStart time.Time
	dnsMs    int64
	tcpStart time.Time
	tcpMs    int64
	tlsStart time.Time
	tlsMs    int64
	reused   bool
	gotConn  bool
}

func (rt *raceSafeTrace) clientTrace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) {
			rt.mu.Lock()
			if rt.dnsStart.IsZero() {
				rt.dnsStart = time.Now()
			}
			rt.mu.Unlock()
		},
		DNSDone: func(httptrace.DNSDoneInfo) {
			rt.mu.Lock()
			if !rt.dnsStart.IsZero() && rt.dnsMs == 0 {
				rt.dnsMs = time.Since(rt.dnsStart).Milliseconds()
			}
			rt.mu.Unlock()
		},
		ConnectStart: func(_, _ string) {
			rt.mu.Lock()
			if rt.tcpStart.IsZero() {
				rt.tcpStart = time.Now()
			}
			rt.mu.Unlock()
		},
		ConnectDone: func(_, _ string, err error) {
			if err != nil {
				return
			}
			rt.mu.Lock()
			if !rt.tcpStart.IsZero() && rt.tcpMs == 0 {
				rt.tcpMs = time.Since(rt.tcpStart).Milliseconds()
			}
			rt.mu.Unlock()
		},
		TLSHandshakeStart: func() {
			rt.mu.Lock()
			if rt.tlsStart.IsZero() {
				rt.tlsStart = time.Now()
			}
			rt.mu.Unlock()
		},
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			rt.mu.Lock()
			if !rt.tlsStart.IsZero() && rt.tlsMs == 0 {
				rt.tlsMs = time.Since(rt.tlsStart).Milliseconds()
			}
			rt.mu.Unlock()
		},
		GotConn: func(info httptrace.GotConnInfo) {
			rt.mu.Lock()
			rt.reused = info.Reused
			rt.gotConn = true
			rt.mu.Unlock()
		},
	}
}

func (rt *raceSafeTrace) snapshot() (AuditHandshake, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return AuditHandshake{DNSMs: rt.dnsMs, TCPMs: rt.tcpMs, TLSMs: rt.tlsMs, Reused: rt.reused}, rt.gotConn
}

func (s *auditRunState) doSingleAuditCall(ctx context.Context, endpoint string, useBearer bool, payload map[string]any, useStream, isPelican, captureTrace bool) (*parsedModelResponse, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	reqCtx := ctx
	var tr *raceSafeTrace
	if captureTrace {
		tr = &raceSafeTrace{}
		reqCtx = httptrace.WithClientTrace(ctx, tr.clientTrace())
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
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
	out := &parsedModelResponse{EndpointUsed: endpoint, UsedStream: useStream}
	if tr != nil {
		out.Handshake, out.HasHandshake = tr.snapshot()
	}
	if err != nil {
		out.LatencyMs = time.Since(start).Milliseconds()
		return out, provider.SanitizeTransportError(err, redact.CollectEnvSecrets(s.opts.APIKey)...)
	}
	defer resp.Body.Close()

	out.HTTPStatus = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErrBody, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		out.LatencyMs = time.Since(start).Milliseconds()
		secrets := redact.CollectEnvSecrets(s.opts.APIKey)
		if _, out.UpstreamErr = provider.InspectJSONErrorPayload(rawErrBody, secrets...); out.UpstreamErr == "" {
			clean := strings.Join(strings.Fields(redact.ScrubLogText(redact.StripANSI(string(rawErrBody)), secrets...)), " ")
			out.UpstreamErr = truncateRunes(clean, 240)
		} else {
			out.UpstreamErr = redact.ScrubLogText(redact.StripANSI(out.UpstreamErr), secrets...)
		}
		out.QuotaExhausted = provider.IsQuotaLikelyError(resp.StatusCode, out.UpstreamErr)
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 529) && !out.QuotaExhausted {
			out.RateLimited = true
			if secs, sErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); sErr == nil && secs > 0 {
				out.RetryAfter = min(maxAuditRetry429Wait, max(500*time.Millisecond, time.Duration(secs)*time.Second))
			}
		}
		out.AuthFailed = !out.QuotaExhausted && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
			((resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) && provider.IsAuthFailureMessage(strings.ToLower(out.UpstreamErr))))
		return out, nil
	}

	br := bufio.NewReaderSize(io.LimitReader(resp.Body, 4<<20), 32*1024)
	p, _ := br.Peek(64)
	pt := bytes.TrimSpace(p)
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") || bytes.HasPrefix(pt, []byte("data:")) || bytes.HasPrefix(pt, []byte("event:")) {
		out.UsedStream = true
		sseReadErr := consumeSSE(br, s.opts.Protocol, start, redact.CollectEnvSecrets(s.opts.APIKey), out)
		out.LatencyMs = max(int64(1), time.Since(start).Milliseconds())
		if out.TTFTMs == 0 && out.SSEError == "" && sseReadErr == nil {
			out.TTFTMs = out.LatencyMs
		}
		if sseReadErr != nil && out.SSEError == "" {
			secrets := redact.CollectEnvSecrets(s.opts.APIKey)
			if !isPelican {
				return out, provider.SanitizeTransportError(sseReadErr, secrets...)
			}
			if _, ok := extractPelicanSVG(out.ReplyText); !ok {
				return out, provider.SanitizeTransportError(sseReadErr, secrets...)
			}
		}
		return out, nil
	}
	rawBody, readErr := io.ReadAll(br)
	elapsedMs := max(int64(1), time.Since(start).Milliseconds())
	out.LatencyMs, out.TTFTMs, out.UsedStream = elapsedMs, elapsedMs, false
	if readErr != nil {
		return out, provider.SanitizeTransportError(readErr, redact.CollectEnvSecrets(s.opts.APIKey)...)
	}
	secrets := redact.CollectEnvSecrets(s.opts.APIKey)
	if hasErr, errMsg := provider.InspectJSONErrorPayload(rawBody, secrets...); hasErr {
		out.UpstreamErr = redact.ScrubLogText(redact.StripANSI(errMsg), secrets...)
		out.QuotaExhausted = provider.IsQuotaLikelyError(resp.StatusCode, errMsg)
		out.AuthFailed = !out.QuotaExhausted && provider.IsAuthFailureMessage(strings.ToLower(errMsg))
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

func marshalCompactNoEscape(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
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

func newAuditToolCall(name, rawArgs string) auditToolCall {
	trimmed := strings.TrimSpace(rawArgs)
	args, _ := parseStrictJSONObject(trimmed)
	return auditToolCall{Name: name, Arguments: args, RawArgs: trimmed}
}

// --- Shared wire structs & non-streaming JSON parsers ---

type wireTokenUsage struct {
	InputTokens         int `json:"input_tokens"`
	OutputTokens        int `json:"output_tokens"`
	TotalTokens         int `json:"total_tokens"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	Attribution *struct {
		RequestFields *struct {
			Tools *struct {
				InputTokens int `json:"input_tokens"`
			} `json:"tools"`
		} `json:"request_fields"`
	} `json:"attribution"`
}

type anthropicWireBlock struct {
	Type, Text, Thinking, Name string
	Input                      json.RawMessage
}

func parseAuditOpenAIJSON(body []byte, out *parsedModelResponse) {
	var parsed struct {
		Model             string
		Status            string
		IncompleteDetails *struct{ Reason string } `json:"incomplete_details"`
		OutputText        string                   `json:"output_text"`
		Choices           json.RawMessage
		Tools             []struct{ Type string }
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
	if strings.TrimSpace(parsed.Model) != "" && out.ReturnedModel == "" {
		out.ReturnedModel = strings.TrimSpace(parsed.Model)
	}
	if ch := bytes.TrimSpace(parsed.Choices); len(ch) > 0 && !bytes.Equal(ch, []byte("null")) && len(parsed.Output) == 0 && strings.TrimSpace(parsed.OutputText) == "" {
		out.UpstreamErr = i18n.T("服务商协议不兼容：/v1/responses 返回了旧版 Chat Completions 格式（含 choices 字段）", "Incompatible provider protocol: /v1/responses returned legacy Chat Completions format (choices field)")
		return
	}
	if strings.EqualFold(strings.TrimSpace(parsed.Status), "incomplete") || (parsed.IncompleteDetails != nil && parsed.IncompleteDetails.Reason == "max_output_tokens") {
		out.Truncated = true
		if parsed.IncompleteDetails != nil && strings.TrimSpace(parsed.IncompleteDetails.Reason) != "" {
			out.TruncReason = strings.TrimSpace(parsed.IncompleteDetails.Reason)
		} else if out.TruncReason == "" {
			out.TruncReason = "incomplete"
		}
	}
	if u := parsed.Usage; u != nil {
		out.Usage = auditUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, TotalTokens: u.TotalTokens}
		if u.OutputTokensDetails != nil && u.OutputTokensDetails.ReasoningTokens > 0 {
			out.Usage.ReasoningTokens, out.HasThinking = u.OutputTokensDetails.ReasoningTokens, true
		}
		if len(parsed.Tools) == 1 && parsed.Tools[0].Type == "image_generation" &&
			u.Attribution != nil && u.Attribution.RequestFields != nil &&
			u.Attribution.RequestFields.Tools != nil && u.Attribution.RequestFields.Tools.InputTokens > 0 {
			out.Usage.BuiltinToolInputTokens = u.Attribution.RequestFields.Tools.InputTokens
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
		Model      string
		StopReason string `json:"stop_reason"`
		Content    []anthropicWireBlock
		Usage      *wireTokenUsage
	}
	if json.Unmarshal(body, &parsed) != nil {
		out.UpstreamErr = i18n.T("无法解析 Anthropic Messages JSON 响应", "failed to parse Anthropic Messages JSON payload")
		return
	}
	if strings.TrimSpace(parsed.Model) != "" && out.ReturnedModel == "" {
		out.ReturnedModel = strings.TrimSpace(parsed.Model)
	}
	out.Truncated = parsed.StopReason == "max_tokens"
	if u := parsed.Usage; u != nil {
		out.Usage = auditUsage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, TotalTokens: u.InputTokens + u.OutputTokens}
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
		ResponseID   string `json:"responseId"`
		ModelVersion string `json:"modelVersion"`
		Candidates   []struct {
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
	if parsed.ResponseID != "" && out.ResponseID == "" {
		out.ResponseID = parsed.ResponseID
	}
	if strings.TrimSpace(parsed.ModelVersion) != "" && out.ReturnedModel == "" {
		out.ReturnedModel = strings.TrimSpace(parsed.ModelVersion)
	}
	if u := parsed.UsageMetadata; u != nil {
		out.Usage = auditUsage{InputTokens: u.PromptTokenCount, OutputTokens: u.CandidatesTokenCount, ReasoningTokens: u.ThoughtsTokenCount, TotalTokens: u.TotalTokenCount}
		out.HasThinking = out.HasThinking || u.ThoughtsTokenCount > 0
	}
	if len(parsed.Candidates) > 0 {
		out.Matched = true
		if reason := strings.TrimSpace(parsed.Candidates[0].FinishReason); strings.EqualFold(reason, "MAX_TOKENS") {
			out.Truncated = true
			out.TruncReason = reason
		}
		var textBuf, thinkBuf strings.Builder
		for _, p := range parsed.Candidates[0].Content.Parts {
			if p.Thought {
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
	lastChunkAt    time.Time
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

func (a *auditSSEAcc) writeDelta(dst *strings.Builder, s string) bool {
	if s == "" {
		return false
	}
	now := time.Now()
	if a.out.TTFTMs == 0 {
		a.out.TTFTMs = max(int64(1), now.Sub(a.start).Milliseconds())
	}
	if !a.lastChunkAt.IsZero() {
		if stall := now.Sub(a.lastChunkAt).Milliseconds(); stall > a.out.MaxStallMs {
			a.out.MaxStallMs = stall
		}
	}
	a.lastChunkAt = now
	a.out.ContentChunks++
	dst.WriteString(s)
	return true
}

func consumeSSE(br *bufio.Reader, proto provider.Protocol, start time.Time, secrets []string, out *parsedModelResponse) error {
	acc := &auditSSEAcc{start: start, out: out, slots: map[int]*sseSlot{}}
	var readErr error
	for {
		line, err := br.ReadString('\n')
		payload, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		payload = strings.TrimSpace(payload)
		if ok && payload != "" && payload != "[DONE]" {
			raw := []byte(payload)
			if hasErr, errMsg := provider.InspectJSONErrorPayload(raw, secrets...); hasErr {
				out.SSEError = errMsg
				out.QuotaExhausted = provider.IsQuotaLikelyError(out.HTTPStatus, errMsg)
				out.AuthFailed = !out.QuotaExhausted && provider.IsAuthFailureMessage(strings.ToLower(errMsg))
				if out.SSEError == "" {
					var evt struct{ Type string }
					if json.Unmarshal(raw, &evt) == nil {
						if safeType := truncateRunes(redact.ScrubLogText(redact.StripANSI(strings.TrimSpace(evt.Type)), secrets...), 64); safeType != "" {
							out.SSEError = i18n.Tf("上游 SSE 返回错误事件（%s）", "Upstream SSE returned an error event (%s)", safeType)
						}
					}
					if out.SSEError == "" {
						out.SSEError = i18n.T("上游 SSE 返回错误事件", "Upstream SSE returned an error event")
					}
				}
				break
			}
			switch proto {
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
	if out.SSEError == "" {
		acc.finalize(proto)
	}
	return readErr
}

func (a *auditSSEAcc) handleOpenAI(payload []byte) {
	var evt struct {
		ID, Model, Type, Text, Arguments, Name string
		OutputIndex                            int `json:"output_index"`
		Delta, Response                        json.RawMessage
		Item                                   *struct{ Type, Name, Arguments string }
	}
	if json.Unmarshal(payload, &evt) != nil {
		return
	}
	if a.out.ReturnedModel == "" && strings.TrimSpace(evt.Model) != "" {
		a.out.ReturnedModel = strings.TrimSpace(evt.Model)
	}
	if len(evt.Response) > 0 && (a.out.ResponseID == "" || a.out.ReturnedModel == "") {
		var r struct{ ID, Model string }
		if json.Unmarshal(evt.Response, &r) == nil {
			if a.out.ResponseID == "" && r.ID != "" {
				a.out.ResponseID = r.ID
			}
			if a.out.ReturnedModel == "" && strings.TrimSpace(r.Model) != "" {
				a.out.ReturnedModel = strings.TrimSpace(r.Model)
			}
		}
	}
	if a.out.ResponseID == "" && evt.ID != "" {
		a.out.ResponseID = evt.ID
	}
	var deltaStr string
	_ = json.Unmarshal(evt.Delta, &deltaStr)
	switch evt.Type {
	case "error", "response.failed":
		a.out.SSEError = i18n.Tf("上游 SSE 返回错误事件（%s）", "Upstream SSE returned an error event (%s)", evt.Type)
		return
	case "response.created", "response.in_progress":
		a.out.Matched = true
	case "response.output_text.delta":
		a.out.Matched = true
		a.oaGotTextDelta = a.writeDelta(&a.slot(evt.OutputIndex).Text, deltaStr) || a.oaGotTextDelta
	case "response.output_text.done":
		a.out.Matched = true
		if evt.Text != "" {
			a.slot(evt.OutputIndex).DoneText = evt.Text
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.reasoning.delta":
		a.out.HasThinking = true
		a.writeDelta(&a.slot(evt.OutputIndex).Think, deltaStr)
	case "response.output_item.added", "response.output_item.done":
		if evt.Item != nil && evt.Item.Type == "reasoning" {
			a.out.HasThinking = true
		} else if evt.Item != nil && evt.Item.Type == "function_call" {
			slot := a.slot(evt.OutputIndex)
			slot.Type = "function_call"
			if evt.Item.Name != "" {
				slot.Name = evt.Item.Name
			}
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
		a.out.Matched = true
		if len(evt.Response) > 0 {
			parseAuditOpenAIJSON(evt.Response, &a.oaCompleted)
		}
		if evt.Type == "response.incomplete" {
			a.out.Truncated = true
			if a.oaCompleted.TruncReason == "" && a.out.TruncReason == "" {
				a.out.TruncReason = "incomplete"
			}
		}
	}
}

func (a *auditSSEAcc) handleAnthropic(payload []byte) {
	var evt struct {
		ID, Model, Type string
		Index           int
		Message         *struct {
			ID    string
			Model string
			Usage *wireTokenUsage
		}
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
	if a.out.ResponseID == "" {
		if evt.ID != "" {
			a.out.ResponseID = evt.ID
		} else if evt.Message != nil && evt.Message.ID != "" {
			a.out.ResponseID = evt.Message.ID
		}
	}
	if a.out.ReturnedModel == "" {
		if strings.TrimSpace(evt.Model) != "" {
			a.out.ReturnedModel = strings.TrimSpace(evt.Model)
		} else if evt.Message != nil && strings.TrimSpace(evt.Message.Model) != "" {
			a.out.ReturnedModel = strings.TrimSpace(evt.Message.Model)
		}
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
	case "message_start", "message_stop":
		a.out.Matched = true
	case "content_block_start":
		a.out.Matched = true
		if cb := evt.ContentBlock; cb != nil {
			blk := &sseSlot{Type: cb.Type, Name: cb.Name}
			if cb.Type == "" || cb.Type == "text" {
				a.writeDelta(&blk.Text, cb.Text)
			}
			if cb.Thinking != "" || cb.Type == "thinking" || cb.Type == "redacted_thinking" {
				a.out.HasThinking = true
				a.writeDelta(&blk.Think, cb.Thinking)
			}
			if cb.Type == "tool_use" {
				if rawIn := strings.TrimSpace(string(cb.Input)); rawIn != "" && rawIn != "{}" {
					blk.DoneArgs = rawIn
				}
			}
			a.slots[evt.Index] = blk
		}
	case "content_block_delta":
		a.out.Matched = true
		if evt.Delta != nil {
			blk := a.slot(evt.Index)
			switch strings.TrimSpace(evt.Delta.Type) {
			case "text_delta":
				a.writeDelta(&blk.Text, evt.Delta.Text)
			case "":
				if blk.Type == "" || blk.Type == "text" {
					a.writeDelta(&blk.Text, evt.Delta.Text)
				}
			case "thinking_delta":
				a.out.HasThinking = a.writeDelta(&blk.Think, evt.Delta.Thinking) || a.out.HasThinking
			case "input_json_delta":
				a.writeDelta(&blk.Args, evt.Delta.PartialJSON)
			}
		}
	case "message_delta":
		a.out.Matched = true
		if evt.Delta != nil {
			if reason := strings.TrimSpace(evt.Delta.StopReason); strings.EqualFold(reason, "max_tokens") {
				a.out.Truncated = true
				a.out.TruncReason = reason
			}
		}
	}
}

func (a *auditSSEAcc) handleGemini(payload []byte) {
	var frame parsedModelResponse
	parseAuditGeminiJSON(payload, &frame)
	if frame.ResponseID != "" && a.out.ResponseID == "" {
		a.out.ResponseID = frame.ResponseID
	}
	if frame.ReturnedModel != "" && a.out.ReturnedModel == "" {
		a.out.ReturnedModel = frame.ReturnedModel
	}
	if frame.Matched {
		a.out.Matched = true
	}
	if frame.TruncReason != "" {
		a.out.TruncReason = frame.TruncReason
	}
	a.out.HasThinking, a.out.Truncated = a.out.HasThinking || frame.HasThinking, a.out.Truncated || frame.Truncated
	a.writeDelta(&a.slot(0).Think, frame.ThinkingText)
	a.writeDelta(&a.slot(0).Text, frame.ReplyText)
	if len(frame.ToolCalls) > 0 {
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
	if a.oaCompleted.ReturnedModel != "" && a.out.ReturnedModel == "" {
		a.out.ReturnedModel = a.oaCompleted.ReturnedModel
	}
	if a.oaCompleted.TruncReason != "" {
		a.out.TruncReason = a.oaCompleted.TruncReason
	}
	a.out.HasThinking, a.out.Truncated = a.out.HasThinking || a.oaCompleted.HasThinking, a.out.Truncated || a.oaCompleted.Truncated
	if a.oaCompleted.Usage.TotalTokens > 0 || a.oaCompleted.Usage.OutputTokens > 0 || a.oaCompleted.Usage.InputTokens > 0 {
		a.out.Usage = a.oaCompleted.Usage
	}
}

// buildSanitizedCurl scrubs endpoint & JSON payload FIRST and injects the literal $API_KEY header LAST
// so redact.ScrubLogText never overwrites $API_KEY with [REDACTED].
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
