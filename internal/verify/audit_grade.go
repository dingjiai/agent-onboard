package verify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// ModelTier represents the expected capability tier inferred from a model ID.
type ModelTier string

// AuditVerdict represents the overall degradation / authenticity verdict.
type AuditVerdict string

// AuditItemStatus represents the per-question execution and grading status.
type AuditItemStatus string

const (
	TierFlagship    ModelTier = "flagship"
	TierLightweight ModelTier = "lightweight"

	VerdictPass         AuditVerdict = "pass"
	VerdictHonestLite   AuditVerdict = "honest_lite"
	VerdictDegraded     AuditVerdict = "degraded"
	VerdictWateredDown  AuditVerdict = "watered_down"
	VerdictInconclusive AuditVerdict = "inconclusive"

	ItemStatusPassed  AuditItemStatus = "passed"
	ItemStatusFailed  AuditItemStatus = "failed"
	ItemStatusError   AuditItemStatus = "error"
	ItemStatusVisual  AuditItemStatus = "visual"
	ItemStatusSkipped AuditItemStatus = "skipped"

	maxPelicanSVGBytes = 128 * 1024
)

// AuditToolCall holds a single native structured tool invocation parsed from the upstream response.
type AuditToolCall struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
	RawArgs   string         `json:"raw_args,omitempty"`
}

// AuditUsage summarizes token usage returned by the upstream API.
type AuditUsage struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
	TotalTokens     int `json:"total_tokens"`
}

// AuditItemResult stores the full reproducible evidence and deterministic grade for one question.
type AuditItemResult struct {
	ID                 string          `json:"id"`
	Category           AuditCategory   `json:"category"`
	Source             string          `json:"source"`
	Title              string          `json:"title"`
	Scored             bool            `json:"scored"`
	TieBreaker         bool            `json:"tie_breaker,omitempty"`
	Weight             float64         `json:"weight"`
	Score              float64         `json:"score"`
	Status             AuditItemStatus `json:"status"`
	GroundTruth        string          `json:"ground_truth"`
	ExtractedAnswer    string          `json:"extracted_answer"`
	Detail             string          `json:"detail,omitempty"`
	PromptPreview      string          `json:"prompt_preview"`
	RequestPreview     string          `json:"request_preview"`
	RawResponseExcerpt string          `json:"raw_response_excerpt"`
	CurlCommand        string          `json:"curl_command"`
	LatencyMs          int64           `json:"latency_ms"`
	TTFTMs             int64           `json:"ttft_ms"`
	TokensPerSec       float64         `json:"tokens_per_sec,omitempty"`
	Usage              AuditUsage      `json:"usage"`
	HasThinking        bool            `json:"has_thinking,omitempty"`
	Truncated          bool            `json:"truncated,omitempty"`
	ToolCalls          []AuditToolCall `json:"tool_calls,omitempty"`
	SVGMarkup          string          `json:"svg_markup,omitempty"`
	HTTPStatus         int             `json:"http_status,omitempty"`
	ErrorMessage       string          `json:"error_message,omitempty"`
}

// AuditReport is the top-level structured output returned by RunModelAudit.
type AuditReport struct {
	Protocol             string            `json:"protocol"`
	Endpoint             string            `json:"endpoint"`
	AuthMode             string            `json:"auth_mode"`
	Model                string            `json:"model"`
	ExpectedTier         ModelTier         `json:"expected_tier"`
	TierAssumed          bool              `json:"tier_assumed,omitempty"`
	TierLabel            string            `json:"tier_label"`
	EffectiveTemperature string            `json:"effective_temperature"`
	StreamMode           string            `json:"stream_mode"`
	IncludeLongContext   bool              `json:"include_long_context"`
	Verdict              AuditVerdict      `json:"verdict"`
	VerdictTitle         string            `json:"verdict_title"`
	VerdictSummary       string            `json:"verdict_summary"`
	Score                int               `json:"score"`
	MaxScore             int               `json:"max_score"`
	TieBreakerUsed       bool              `json:"tie_breaker_used,omitempty"`
	ToolProtocolOK       bool              `json:"tool_protocol_ok"`
	ToolProtocolBroken   bool              `json:"tool_protocol_broken"`
	LongContextStatus    AuditItemStatus   `json:"long_context_status,omitempty"`
	HasThinkingObserved  bool              `json:"has_thinking_observed"`
	ScoredErrorCount     int               `json:"scored_error_count,omitempty"`
	AvgTTFTMs            int64             `json:"avg_ttft_ms"`
	AvgLatencyMs         int64             `json:"avg_latency_ms"`
	AvgTokensPerSec      float64           `json:"avg_tokens_per_sec"`
	TotalDurationMs      int64             `json:"total_duration_ms"`
	TotalUsage           AuditUsage        `json:"total_usage"`
	PelicanSVG           string            `json:"pelican_svg,omitempty"`
	PelicanValid         bool              `json:"pelican_valid"`
	Items                []AuditItemResult `json:"items"`
}

var (
	reAnswerTag        = regexp.MustCompile(`(?is)<answer>\s*(.*?)\s*</answer>`)
	reCommaNumber      = regexp.MustCompile(`^[+-]?\d{1,3}(?:,\d{3})+(?:\.0+)?$`)
	rePlainNumber      = regexp.MustCompile(`^[+-]?\d+(?:\.0+)?$`)
	reLightweightToken = regexp.MustCompile(`(?i)(?:^|[-_./:\s])(?:haiku|mini|nano|lite|small|tiny|spark|0\.5b|1\.5b|1b|2b|3b|4b|7b|8b|9b|12b|14b)(?:$|[-_./:\s])`)
	reWordTokenTrim    = regexp.MustCompile(`^[^A-Za-z0-9]+|[^A-Za-z0-9]+$`)
)

// ClassifyModelTier maps a model ID to its expected benchmark tier (flagship vs lightweight).
func ClassifyModelTier(modelID string) (ModelTier, bool, string) {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if lower == "" {
		return TierFlagship, true, i18n.T("标称：主力编程档（默认推定）", "Nominal: Flagship / Coding Tier (assumed)")
	}
	if reLightweightToken.MatchString(lower) || containsAny(lower, "flash-lite", "glm-4-flash", "glm-4.5-air", "qwen-turbo") {
		return TierLightweight, false, i18n.T("标称：轻量模型档", "Nominal: Lightweight Tier")
	}
	if containsAny(lower, "opus", "sonnet", "claude-", "gpt-", "chatgpt-", "codex", "o3", "o4", "o1",
		"gemini-", "deepseek-", "glm-5", "glm-4", "kimi-k", "qwen3-coder", "qwen-max", "qwen-plus", "qwq", "grok-") {
		return TierFlagship, false, i18n.T("标称：旗舰/主力编程档", "Nominal: Flagship / Coding Tier")
	}
	return TierFlagship, true, i18n.T("标称：主力编程档（未知别名默认推定）", "Nominal: Flagship Tier (default for custom alias)")
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func extractTaggedAnswer(reply string) string {
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return ""
	}
	if m := reAnswerTag.FindAllStringSubmatch(trimmed, -1); len(m) > 0 {
		return strings.TrimSpace(m[len(m)-1][1])
	}
	if idx := strings.LastIndex(trimmed, `\boxed{`); idx >= 0 {
		for i, depth := idx+7, 1; i < len(trimmed); i++ {
			if trimmed[i] == '{' {
				depth++
			} else if trimmed[i] == '}' {
				if depth--; depth == 0 {
					return strings.TrimSpace(trimmed[idx+7 : i])
				}
			}
		}
	}
	if len(trimmed) <= 48 && !strings.Contains(trimmed, "\n") {
		return trimmed
	}
	lines := strings.Split(trimmed, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			if len(line) <= 64 {
				return line
			}
			return ""
		}
	}
	return ""
}

func normalizeObjectiveAnswer(raw string) string {
	s := strings.TrimSpace(raw)
	for _, pfx := range []string{`\text{`, `\mathrm{`, `\textbf{`} {
		if strings.HasPrefix(s, pfx) && strings.HasSuffix(s, "}") {
			s = strings.TrimSpace(s[len(pfx) : len(s)-1])
		}
	}
	for {
		prev := s
		s = strings.TrimSpace(strings.TrimSuffix(strings.Trim(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(s), "**"), "**"), "`$\"'“”‘’"), "."))
		if s == prev {
			break
		}
	}
	if reCommaNumber.MatchString(s) {
		s = strings.ReplaceAll(s, ",", "")
	}
	if rePlainNumber.MatchString(s) {
		s, _, _ = strings.Cut(strings.TrimPrefix(s, "+"), ".")
		if n, err := strconv.Atoi(s); err == nil {
			return strconv.Itoa(n)
		}
		return s
	}
	if strings.Contains(s, ",") {
		var norm []string
		for _, p := range strings.Split(s, ",") {
			if tok := strings.ToLower(strings.TrimSpace(p)); tok != "" {
				norm = append(norm, tok)
			}
		}
		return strings.Join(norm, ", ")
	}
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func gradeObjectiveQuestion(q AuditQuestion, reply string) (AuditItemStatus, float64, string, string) {
	extracted := extractTaggedAnswer(reply)
	if extracted == "" {
		return ItemStatusFailed, 0, "", i18n.T("未在回复中提取到 <answer> 或有效答案", "No <answer> tag or valid answer extracted")
	}
	if normalizeObjectiveAnswer(extracted) == normalizeObjectiveAnswer(q.GroundTruth) {
		return ItemStatusPassed, q.Weight, extracted, i18n.T("精确匹配标准答案", "Exact match with ground truth")
	}
	return ItemStatusFailed, 0, extracted, i18n.Tf("提取答案 %q 与标准答案 %q 不符", "Extracted %q does not match expected %q", extracted, q.GroundTruth)
}

func parseStrictJSONObject(raw string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(trimmed)))
	dec.UseNumber()
	var obj map[string]any
	if dec.Decode(&obj) != nil || obj == nil {
		return nil, false
	}
	var extra any
	return obj, dec.Decode(&extra) != nil
}

func countLinesMatching(s string, pred func(string) bool) int {
	n := 0
	for _, rawLine := range strings.Split(s, "\n") {
		if pred(strings.TrimSpace(rawLine)) {
			n++
		}
	}
	return n
}

func countAllCapsWords(text string) int {
	count := 0
	for _, field := range strings.Fields(text) {
		tok := reWordTokenTrim.ReplaceAllString(field, "")
		if len(tok) < 2 || strings.ContainsFunc(tok, func(r rune) bool { return r >= 'a' && r <= 'z' }) {
			continue
		}
		if upper := 0; func() bool {
			for _, r := range tok {
				if r >= 'A' && r <= 'Z' {
					upper++
				}
			}
			return upper >= 2
		}() {
			count++
		}
	}
	return count
}

func filterStrings(items []string, pred func(string) bool) []string {
	var out []string
	for _, item := range items {
		if pred(item) {
			out = append(out, item)
		}
	}
	return out
}

func checkSingleIFEvalConstraint(c AuditConstraint, reply string) (bool, string) {
	trimmed := strings.TrimSpace(reply)
	switch c.Type {
	case "json_object":
		if _, ok := parseStrictJSONObject(trimmed); !ok {
			return false, i18n.T("非纯合法 JSON 对象（含代码块围栏或语法错误）", "not a raw valid JSON object (fences or syntax error)")
		}
	case "json_required_keys":
		obj, ok := parseStrictJSONObject(trimmed)
		if !ok {
			return false, i18n.T("无法解析 JSON 键名", "JSON keys unreadable")
		}
		if missing := filterStrings(c.Words, func(k string) bool { _, ok := obj[k]; return !ok }); len(missing) > 0 {
			return false, i18n.Tf("缺少必填 JSON 键：%s", "missing required JSON keys: %s", strings.Join(missing, ", "))
		}
		if c.ExactKey && len(obj) != len(c.Words) {
			return false, i18n.Tf("JSON 键数量不符（实测 %d，要求精确 %d）", "unexpected JSON key count (got %d, want exact %d)", len(obj), len(c.Words))
		}
	case "no_comma":
		if strings.ContainsAny(trimmed, ",，") {
			return false, i18n.T("违反禁逗号约束（出现了逗号）", "violated no-comma constraint")
		}
	case "word_count_range":
		if wc := len(strings.Fields(trimmed)); wc < c.Min || wc > c.Max {
			return false, i18n.Tf("词数 %d 超出要求区间 [%d, %d]", "word count %d outside [%d, %d]", wc, c.Min, c.Max)
		}
	case "forbidden_words":
		if hit := filterStrings(c.Words, func(w string) bool {
			re, err := regexp.Compile(`(?i)\b` + regexp.QuoteMeta(strings.TrimSpace(w)) + `\b`)
			return (err == nil && re.MatchString(trimmed)) || (err != nil && strings.Contains(strings.ToLower(trimmed), strings.ToLower(w)))
		}); len(hit) > 0 {
			return false, i18n.Tf("包含禁用词：%s", "used forbidden word(s): %s", strings.Join(hit, ", "))
		}
	case "required_keywords":
		lower := strings.ToLower(trimmed)
		if missing := filterStrings(c.Words, func(w string) bool { return !strings.Contains(lower, strings.ToLower(w)) }); len(missing) > 0 {
			return false, i18n.Tf("缺少必含关键词：%s", "missing required keyword(s): %s", strings.Join(missing, ", "))
		}
	case "start_phrase":
		if !strings.HasPrefix(trimmed, c.Text) {
			return false, i18n.Tf("未以指定前缀 %q 开头", "does not start with %q", c.Text)
		}
	case "end_phrase":
		if !strings.HasSuffix(trimmed, c.Text) {
			return false, i18n.Tf("未以指定句式 %q 结尾", "does not end with %q", c.Text)
		}
	case "lowercase_only":
		if strings.ContainsFunc(trimmed, func(r rune) bool { return r >= 'A' && r <= 'Z' }) {
			return false, i18n.T("违反全小写约束（出现大写字母）", "violated lowercase-only constraint")
		}
	case "uppercase_word_min":
		if got := countAllCapsWords(trimmed); got < c.Count {
			return false, i18n.Tf("全大写词数量不足（实测 %d，要求 ≥%d）", "too few all-caps words (got %d, want >=%d)", got, c.Count)
		}
	case "bullet_count":
		if n := countLinesMatching(trimmed, func(l string) bool { return strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "* ") }); n != c.Count {
			return false, i18n.Tf("条目数不符（实测 %d 条，要求精确 %d 条）", "bullet count mismatch (got %d, want %d)", n, c.Count)
		}
	case "exact_line_count":
		if n := countLinesMatching(trimmed, func(l string) bool { return l != "" }); n != c.Count {
			return false, i18n.Tf("非空行数不符（实测 %d 行，要求精确 %d 行）", "line count mismatch (got %d, want %d)", n, c.Count)
		}
	case "no_digits":
		if strings.ContainsFunc(trimmed, func(r rune) bool { return unicode.IsDigit(r) && r <= '9' }) {
			return false, i18n.T("违反禁数字约束（出现了数字）", "violated no-digits constraint")
		}
	}
	return true, ""
}

func gradeIFEvalQuestion(q AuditQuestion, reply string) (AuditItemStatus, float64, string, string) {
	if strings.TrimSpace(reply) == "" {
		return ItemStatusFailed, 0, "", i18n.T("模型回复为空", "Model returned an empty reply")
	}
	if len(q.Constraints) == 0 {
		return ItemStatusPassed, q.Weight, i18n.T("通过", "Passed"), ""
	}
	passed, failures := 0, []string(nil)
	for _, c := range q.Constraints {
		if ok, reason := checkSingleIFEvalConstraint(c, reply); ok {
			passed++
		} else {
			failures = append(failures, reason)
		}
	}
	summary := i18n.Tf("满足 %d/%d 条约束", "Satisfied %d/%d constraints", passed, len(q.Constraints))
	if passed == len(q.Constraints) {
		return ItemStatusPassed, q.Weight, summary, i18n.T("全部复合硬约束严格通过", "All multi-constraint checks passed")
	}
	return ItemStatusFailed, q.Weight * (float64(passed) / float64(len(q.Constraints))), summary, strings.Join(failures, i18n.T("；", "; "))
}

func gradeToolCallQuestion(q AuditQuestion, toolCalls []AuditToolCall) (AuditItemStatus, float64, string, string, bool) {
	if q.ToolSpec == nil {
		return ItemStatusPassed, q.Weight, "", "", false
	}
	if len(toolCalls) == 0 {
		return ItemStatusFailed, 0, i18n.T("无原生工具调用块（仅文本回复）", "No native tool call block (plain text only)"),
			i18n.T("上游未返回原生 function_call / tool_use / functionCall 块，疑似套壳假接口或网关丢弃了 tools 字段。", "Upstream returned no native tool-call block; endpoint may be a wrapped web-chat relay or stripped tools."), true
	}
	picked := toolCalls[0]
	for _, tc := range toolCalls {
		if tc.Name == q.ToolSpec.ToolName {
			picked = tc
			break
		}
	}
	args, rawDisp := picked.Arguments, strings.TrimSpace(picked.RawArgs)
	if args == nil && rawDisp != "" {
		args, _ = parseStrictJSONObject(rawDisp)
	}
	if len(args) > 0 {
		if b, err := json.Marshal(args); err == nil {
			rawDisp = string(b)
		}
	}
	summary := fmt.Sprintf("%s(%s)", picked.Name, truncateRunes(rawDisp, 120))
	if picked.Name != q.ToolSpec.ToolName {
		return ItemStatusFailed, q.Weight * 0.5, summary, i18n.Tf("返回了原生工具块，但工具名不匹配（实测 %q，期望 %q）", "Native tool block received, but tool name mismatch (got %q, want %q)", picked.Name, q.ToolSpec.ToolName), false
	}
	if args == nil {
		return ItemStatusFailed, q.Weight * 0.5, summary, i18n.T("返回了原生工具块，但参数 JSON 无法解析", "Native tool block received, but arguments JSON failed to parse"), false
	}
	var mismatches []string
	for k, want := range q.ToolSpec.Expected {
		if got, ok := args[k]; !ok {
			mismatches = append(mismatches, i18n.Tf("缺少参数 %s", "missing %s", k))
		} else if !toolArgMatches(got, want) {
			mismatches = append(mismatches, i18n.Tf("%s 实测 %v（期望 %v）", "%s got %v (want %v)", k, got, want))
		}
	}
	if len(mismatches) == 0 {
		return ItemStatusPassed, q.Weight, summary, i18n.T("原生 Tool Call 协议与全部必填字段类型/取值精确通过", "Native tool-call protocol and all required typed arguments matched"), false
	}
	return ItemStatusFailed, q.Weight * 0.5, summary, i18n.Tf("原生工具协议可用，但部分参数校验未通过：%s", "Native tool protocol works, but argument validation failed: %s", strings.Join(mismatches, ", ")), false
}

func toolArgMatches(got, want any) bool {
	switch w := want.(type) {
	case string:
		gs, ok := got.(string)
		return ok && strings.EqualFold(strings.TrimSpace(gs), w)
	case bool:
		gb, ok := got.(bool)
		return ok && gb == w
	case int:
		switch gv := got.(type) {
		case json.Number:
			if i64, err := gv.Int64(); err == nil {
				return int(i64) == w
			}
			f64, err := gv.Float64()
			return err == nil && math.Trunc(f64) == f64 && int(f64) == w
		case float64:
			return math.Trunc(gv) == gv && int(gv) == w
		case int:
			return gv == w
		}
		return false
	default:
		return fmt.Sprint(got) == fmt.Sprint(want)
	}
}

func extractPelicanSVG(reply string) (string, bool) {
	trimmed := strings.TrimSpace(reply)
	lower := strings.ToLower(trimmed)
	start := -1
	for off := 0; off < len(lower); {
		idx := strings.Index(lower[off:], "<svg")
		if idx < 0 {
			break
		}
		pos := off + idx
		if after := pos + 4; after < len(lower) && (lower[after] == '>' || lower[after] == ' ' || lower[after] == '\t' || lower[after] == '\n' || lower[after] == '\r') {
			start = pos
			break
		}
		off = pos + 4
	}
	if start < 0 {
		return "", false
	}
	end := strings.LastIndex(lower[start:], "</svg>")
	if end < 0 {
		return "", false
	}
	svg := trimmed[start : start+end+len("</svg>")]
	return svg, len(svg) <= maxPelicanSVGBytes
}

func computeNormalizedScore(items []AuditItemResult) (int, int) {
	var earned, maxPossible float64
	errorCount := 0
	for _, it := range items {
		if !it.Scored {
			continue
		}
		if it.Status == ItemStatusError {
			errorCount++
		} else if it.Weight > 0 {
			earned, maxPossible = earned+it.Score, maxPossible+it.Weight
		}
	}
	if maxPossible <= 0 {
		return 0, errorCount
	}
	return max(0, min(100, int(math.Round((earned/maxPossible)*100)))), errorCount
}

func finalizeAuditVerdict(rep *AuditReport) {
	score, errCount := computeNormalizedScore(rep.Items)
	rep.Score, rep.MaxScore, rep.ScoredErrorCount = score, 100, errCount
	rep.ToolProtocolOK, rep.ToolProtocolBroken, rep.LongContextStatus = false, false, ItemStatusSkipped

	type metricAcc struct {
		ttftSum, ttftCnt, latSum, latCnt int64
		tpsSum                           float64
		tpsCnt                           int
	}
	addMetric := func(a *metricAcc, it AuditItemResult) {
		if it.LatencyMs > 0 {
			a.latSum, a.latCnt = a.latSum+it.LatencyMs, a.latCnt+1
		}
		if it.TTFTMs > 0 {
			a.ttftSum, a.ttftCnt = a.ttftSum+it.TTFTMs, a.ttftCnt+1
		}
		if it.TokensPerSec > 0 {
			a.tpsSum, a.tpsCnt = a.tpsSum+it.TokensPerSec, a.tpsCnt+1
		}
	}
	var coreM, allM metricAcc
	var toolChecked, longContextFailed bool
	for _, it := range rep.Items {
		rep.HasThinkingObserved = rep.HasThinkingObserved || it.HasThinking || it.Usage.ReasoningTokens > 0
		rep.TotalUsage.InputTokens += it.Usage.InputTokens
		rep.TotalUsage.OutputTokens += it.Usage.OutputTokens
		rep.TotalUsage.ReasoningTokens += it.Usage.ReasoningTokens
		rep.TotalUsage.TotalTokens += it.Usage.TotalTokens
		if it.Status != ItemStatusError && it.HTTPStatus >= 200 && it.HTTPStatus < 300 {
			addMetric(&allM, it)
			if it.Category != AuditCatPelican && it.Category != AuditCatRULER {
				addMetric(&coreM, it)
			}
		}
		switch it.Category {
		case AuditCatToolCall:
			toolChecked = true
			rep.ToolProtocolOK = it.Status == ItemStatusPassed || (it.Status == ItemStatusFailed && len(it.ToolCalls) > 0)
			rep.ToolProtocolBroken = it.Status == ItemStatusFailed && len(it.ToolCalls) == 0
		case AuditCatRULER:
			rep.LongContextStatus, longContextFailed = it.Status, it.Status == ItemStatusFailed
		case AuditCatPelican:
			if it.SVGMarkup != "" {
				rep.PelicanSVG, rep.PelicanValid = it.SVGMarkup, true
			}
		}
	}
	rep.ToolProtocolOK = rep.ToolProtocolOK || !toolChecked
	pick := func(c, a metricAcc) metricAcc {
		if c.latCnt > 0 || c.ttftCnt > 0 || c.tpsCnt > 0 {
			return c
		}
		return a
	}
	m := pick(coreM, allM)
	if m.ttftCnt > 0 {
		rep.AvgTTFTMs = m.ttftSum / m.ttftCnt
	}
	if m.latCnt > 0 {
		rep.AvgLatencyMs = m.latSum / m.latCnt
	}
	if m.tpsCnt > 0 {
		rep.AvgTokensPerSec = math.Round((m.tpsSum/float64(m.tpsCnt))*10) / 10
	}

	scorePrefix := i18n.T("客观得分", "Objective score")
	if rep.TieBreakerUsed {
		scorePrefix = i18n.T("经 8 题临界复核后最终得分", "Final score after 8-task tie-breaker review:")
	}
	setV := func(v AuditVerdict, title, summary string) {
		rep.Verdict, rep.VerdictTitle, rep.VerdictSummary = v, title, summary
	}
	switch {
	case errCount >= 2:
		setV(VerdictInconclusive, i18n.T("检测样本不足（网络波动或上游限流中断）", "Inconclusive Audit (Network or Rate-Limit Interruptions)"), i18n.Tf("有 %d 道计分题因网络超时或上游限流/报错未能完成，为避免误杀正品接口，本次不作掺水定论；建议稍后重试或检查并发限流。", "%d scored tasks failed due to network errors or upstream rate limits. To avoid false accusations, no degradation verdict is issued; retry later or check RPM limits.", errCount))
	case rep.ToolProtocolBroken:
		setV(VerdictWateredDown, i18n.T("检出严重掺水/套壳嫌疑：原生 Tool Call 协议残缺", "Severe Degradation / Wrapper Suspected: Native Tool-Call Broken"), i18n.Tf("客观得分 %d/100，但模型未返回任何原生结构化工具调用块（疑似网页逆向套壳或网关剥离了 tools 定义），无法稳定驱动 Coding Agent。", "Objective score %d/100, but upstream returned no native structured tool-call block (likely a wrapped web-chat relay or stripped tools schema).", score))
	case longContextFailed:
		setV(VerdictWateredDown, i18n.T("检出严重掺水嫌疑：32K 长上下文多跳追踪失败", "Severe Degradation Suspected: 32K Long-Context Tracking Failed"), i18n.Tf("核心客观得分 %d/100，但 NVIDIA RULER 32K 四跳变量追踪未通过，疑似网关暗中截断上下文或激进丢弃 KV 缓存。", "Core objective score %d/100, but the NVIDIA RULER 32K 4-hop variable tracking failed, indicating possible hidden context truncation or aggressive KV eviction.", score))
	case rep.ExpectedTier == TierFlagship && score < 50:
		setV(VerdictWateredDown, i18n.T("检出严重掺水嫌疑：标称旗舰模型实测跌入小模型区间", "Severe Degradation Suspected: Flagship Model Scored in Small-Model Range"), i18n.Tf("模型标称为主力/旗舰档，但客观真题仅获 %d/100 分（低于 50 分红线），高度疑似底层被替换为轻量模型、重度量化或错误路由。", "Model claims flagship tier but scored only %d/100 (below the 50-point threshold), strongly suggesting silent downgrade, heavy quantization, or misrouting.", score))
	case rep.ExpectedTier == TierFlagship && score < 75:
		setV(VerdictDegraded, i18n.T("表现低于标称预期：疑似思考预算受限或轻度降级", "Below Flagship Expectations: Possible Reasoning Budget Cap or Mild Degradation"), i18n.Tf("%s %d/100（未达 75 分满血线），可能存在推理/思考深度受限或轻度量化降级，建议结合题目证据与右侧鹈鹕 SVG 复核。", "%s %d/100 (below the 75-point flagship bar); reasoning budget may be capped or lightly degraded. Review task evidence and the pelican SVG.", scorePrefix, score))
	case rep.ExpectedTier == TierLightweight && score < 35:
		setV(VerdictDegraded, i18n.T("轻量模型表现偏低：存在明显异常退化", "Lightweight Model Underperformed: Noticeable Degradation"), i18n.Tf("模型标称为轻量档，但客观得分仅 %d/100（低于轻量模型常规下限 35 分），建议核查底层模型路由或量化质量。", "Model is nominal lightweight tier but scored only %d/100 (below the 35-point lightweight floor); check underlying model routing or quantization.", score))
	case rep.ExpectedTier == TierLightweight && score < 80:
		setV(VerdictHonestLite, i18n.T("符合轻量模型正常水准，未见造假", "Matches Nominal Lightweight Tier · No Spoofing Detected"), i18n.Tf("客观得分 %d/100 且原生工具协议正常，处于轻量模型合理能力区间，未发现异常掺水迹象。", "Objective score %d/100 with intact native tool calling, consistent with a genuine lightweight model.", score))
	default:
		setV(VerdictPass, i18n.T("未见掺水 · 符合标称满血水准", "Authentic Performance · Meets Full Flagship Standard"), i18n.Tf("%s %d/100，原生工具协议通过，综合推理与严苛指令遵循达到主力满血水准。", "%s %d/100 with intact native tool calling; reasoning and strict instruction following meet flagship expectations.", scorePrefix, score))
	}
}
