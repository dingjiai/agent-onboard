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

const (
	TierFlagship    ModelTier = "flagship"
	TierLightweight ModelTier = "lightweight"
)

// AuditVerdict represents the overall degradation / authenticity verdict.
type AuditVerdict string

const (
	VerdictPass         AuditVerdict = "pass"
	VerdictHonestLite   AuditVerdict = "honest_lite"
	VerdictDegraded     AuditVerdict = "degraded"
	VerdictWateredDown  AuditVerdict = "watered_down"
	VerdictInconclusive AuditVerdict = "inconclusive"
)

// AuditItemStatus represents the per-question execution and grading status.
type AuditItemStatus string

const (
	ItemStatusPassed  AuditItemStatus = "passed"
	ItemStatusFailed  AuditItemStatus = "failed"
	ItemStatusError   AuditItemStatus = "error"
	ItemStatusVisual  AuditItemStatus = "visual"
	ItemStatusSkipped AuditItemStatus = "skipped"
)

const maxPelicanSVGBytes = 128 * 1024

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
	reSVGExtract       = regexp.MustCompile(`(?is)<svg\b[^>]*>.*?</svg>`)
	reWordTokenTrim    = regexp.MustCompile(`^[^A-Za-z0-9]+|[^A-Za-z0-9]+$`)
)

// ClassifyModelTier maps a model ID to its expected benchmark tier (flagship vs lightweight).
func ClassifyModelTier(modelID string) (tier ModelTier, assumed bool, label string) {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if lower == "" {
		return TierFlagship, true, i18n.T("标称：主力编程档（默认推定）", "Nominal: Flagship / Coding Tier (assumed)")
	}

	// Check lightweight markers FIRST with token boundaries so e.g. "gemini" never matches "mini",
	// while gpt-5-mini, o4-mini, claude-haiku-4-5, gemini-2.5-flash-lite, glm-4-flash, qwen-turbo do.
	if reLightweightToken.MatchString(lower) ||
		strings.Contains(lower, "flash-lite") ||
		strings.Contains(lower, "glm-4-flash") ||
		strings.Contains(lower, "glm-4.5-air") ||
		strings.Contains(lower, "qwen-turbo") {
		return TierLightweight, false, i18n.T("标称：轻量模型档", "Nominal: Lightweight Tier")
	}

	flagshipTokens := []string{
		"opus", "sonnet", "gpt-5", "codex", "gpt-4.1", "gpt-4o",
		"o3", "o4", "o1",
		"gemini-", "deepseek-v4", "deepseek-v3", "deepseek-r1", "deepseek-chat", "deepseek-coder", "deepseek-reasoner",
		"glm-5", "glm-4", "kimi-k2", "kimi-k3", "qwen3-coder", "qwen-max", "qwen-plus", "qwq",
		"grok-4", "grok-3",
	}
	for _, tok := range flagshipTokens {
		if strings.Contains(lower, tok) {
			return TierFlagship, false, i18n.T("标称：旗舰/主力编程档", "Nominal: Flagship / Coding Tier")
		}
	}

	return TierFlagship, true, i18n.T("标称：主力编程档（未知别名默认推定）", "Nominal: Flagship Tier (default for custom alias)")
}

// extractTaggedAnswer pulls the final answer from pure reply text (with thinking already removed).
// Priority: last <answer>...</answer>, then last \boxed{...} (supporting nested braces),
// then short bare reply fallback.
func extractTaggedAnswer(reply string) string {
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return ""
	}
	if matches := reAnswerTag.FindAllStringSubmatch(trimmed, -1); len(matches) > 0 {
		return strings.TrimSpace(matches[len(matches)-1][1])
	}
	if boxed, ok := extractLastBoxed(trimmed); ok {
		return strings.TrimSpace(boxed)
	}
	if len(trimmed) <= 48 && !strings.Contains(trimmed, "\n") {
		return trimmed
	}
	lines := strings.Split(trimmed, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			if len(line) <= 64 {
				return line
			}
			break
		}
	}
	return ""
}

func extractLastBoxed(s string) (string, bool) {
	idx := strings.LastIndex(s, `\boxed{`)
	if idx < 0 {
		return "", false
	}
	start := idx + len(`\boxed{`)
	depth := 1
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start:i], true
			}
		}
	}
	return "", false
}

// normalizeObjectiveAnswer canonicalizes extracted answers for exact comparison.
func normalizeObjectiveAnswer(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Unwrap common LaTeX \text{...} or \mathrm{...} wrappers.
	for _, prefix := range []string{`\text{`, `\mathrm{`, `\textbf{`} {
		if strings.HasPrefix(s, prefix) && strings.HasSuffix(s, "}") {
			s = strings.TrimSpace(s[len(prefix) : len(s)-1])
		}
	}
	// Strip outer markdown emphasis, backticks, dollar signs, and quotes.
	for {
		prev := s
		s = strings.TrimSpace(s)
		s = strings.TrimPrefix(s, "**")
		s = strings.TrimSuffix(s, "**")
		s = strings.Trim(s, "`$\"'“”‘’")
		s = strings.TrimSuffix(s, ".")
		s = strings.TrimSpace(s)
		if s == prev {
			break
		}
	}
	// Handle thousands-separated integers (e.g., "1,432" -> "1432") BEFORE list normalization.
	if reCommaNumber.MatchString(s) {
		s = strings.ReplaceAll(s, ",", "")
	}
	if rePlainNumber.MatchString(s) {
		s = strings.TrimPrefix(s, "+")
		if dot := strings.IndexByte(s, '.'); dot >= 0 {
			s = s[:dot]
		}
		if n, err := strconv.Atoi(s); err == nil {
			return strconv.Itoa(n)
		}
		return s
	}
	// Comma-separated sequence (e.g., "yes, no, no" or "E, B, C, A, D").
	if strings.Contains(s, ",") {
		parts := strings.Split(s, ",")
		norm := make([]string, 0, len(parts))
		for _, p := range parts {
			tok := strings.ToLower(strings.TrimSpace(p))
			if tok != "" {
				norm = append(norm, tok)
			}
		}
		return strings.Join(norm, ", ")
	}
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// gradeObjectiveQuestion grades LiveBench, GSM-Symbolic, and RULER answers via normalized exact match.
func gradeObjectiveQuestion(q AuditQuestion, reply string) (AuditItemStatus, float64, string, string) {
	extracted := extractTaggedAnswer(reply)
	if extracted == "" {
		return ItemStatusFailed, 0, "", i18n.T("未在回复中提取到 <answer> 或有效答案", "No <answer> tag or valid answer extracted")
	}
	gotNorm := normalizeObjectiveAnswer(extracted)
	wantNorm := normalizeObjectiveAnswer(q.GroundTruth)
	if gotNorm == wantNorm {
		return ItemStatusPassed, q.Weight, extracted, i18n.T("精确匹配标准答案", "Exact match with ground truth")
	}
	return ItemStatusFailed, 0, extracted, i18n.Tf("提取答案 %q 与标准答案 %q 不符", "Extracted %q does not match expected %q", extracted, q.GroundTruth)
}

func parseStrictJSONObject(raw string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") || !strings.HasSuffix(trimmed, "}") {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(trimmed)))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, false
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return nil, false
	}
	return obj, true
}

func containsWordBoundaryCI(text, word string) bool {
	pat := `(?i)\b` + regexp.QuoteMeta(strings.TrimSpace(word)) + `\b`
	re, err := regexp.Compile(pat)
	if err != nil {
		return strings.Contains(strings.ToLower(text), strings.ToLower(word))
	}
	return re.MatchString(text)
}

func countAllCapsWords(text string) int {
	count := 0
	for _, field := range strings.Fields(text) {
		tok := reWordTokenTrim.ReplaceAllString(field, "")
		if len(tok) < 2 {
			continue
		}
		upperCount := 0
		hasLower := false
		for _, r := range tok {
			if r >= 'a' && r <= 'z' {
				hasLower = true
				break
			}
			if r >= 'A' && r <= 'Z' {
				upperCount++
			}
		}
		if !hasLower && upperCount >= 2 {
			count++
		}
	}
	return count
}

func checkSingleIFEvalConstraint(c AuditConstraint, reply string) (bool, string) {
	trimmed := strings.TrimSpace(reply)
	switch c.Type {
	case "json_object":
		if _, ok := parseStrictJSONObject(trimmed); ok {
			return true, ""
		}
		return false, i18n.T("非纯合法 JSON 对象（含代码块围栏或语法错误）", "not a raw valid JSON object (fences or syntax error)")

	case "json_required_keys":
		obj, ok := parseStrictJSONObject(trimmed)
		if !ok {
			return false, i18n.T("无法解析 JSON 键名", "JSON keys unreadable")
		}
		var missing []string
		for _, k := range c.Words {
			if _, exists := obj[k]; !exists {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			return false, i18n.Tf("缺少必填 JSON 键：%s", "missing required JSON keys: %s", strings.Join(missing, ", "))
		}
		if c.ExactKey && len(obj) != len(c.Words) {
			return false, i18n.Tf("JSON 键数量不符（实测 %d，要求精确 %d）", "unexpected JSON key count (got %d, want exact %d)", len(obj), len(c.Words))
		}
		return true, ""

	case "no_comma":
		if strings.Contains(trimmed, ",") || strings.Contains(trimmed, "，") {
			return false, i18n.T("违反禁逗号约束（出现了逗号）", "violated no-comma constraint")
		}
		return true, ""

	case "word_count_range":
		wc := len(strings.Fields(trimmed))
		if wc < c.Min || wc > c.Max {
			return false, i18n.Tf("词数 %d 超出要求区间 [%d, %d]", "word count %d outside [%d, %d]", wc, c.Min, c.Max)
		}
		return true, ""

	case "forbidden_words":
		var hit []string
		for _, w := range c.Words {
			if containsWordBoundaryCI(trimmed, w) {
				hit = append(hit, w)
			}
		}
		if len(hit) > 0 {
			return false, i18n.Tf("包含禁用词：%s", "used forbidden word(s): %s", strings.Join(hit, ", "))
		}
		return true, ""

	case "required_keywords":
		lower := strings.ToLower(trimmed)
		var missing []string
		for _, w := range c.Words {
			if !strings.Contains(lower, strings.ToLower(w)) {
				missing = append(missing, w)
			}
		}
		if len(missing) > 0 {
			return false, i18n.Tf("缺少必含关键词：%s", "missing required keyword(s): %s", strings.Join(missing, ", "))
		}
		return true, ""

	case "start_phrase":
		if !strings.HasPrefix(trimmed, c.Text) {
			return false, i18n.Tf("未以指定前缀 %q 开头", "does not start with %q", c.Text)
		}
		return true, ""

	case "end_phrase":
		if !strings.HasSuffix(trimmed, c.Text) {
			return false, i18n.Tf("未以指定句式 %q 结尾", "does not end with %q", c.Text)
		}
		return true, ""

	case "lowercase_only":
		for _, r := range trimmed {
			if r >= 'A' && r <= 'Z' {
				return false, i18n.T("违反全小写约束（出现大写字母）", "violated lowercase-only constraint")
			}
		}
		return true, ""

	case "uppercase_word_min":
		got := countAllCapsWords(trimmed)
		if got < c.Count {
			return false, i18n.Tf("全大写词数量不足（实测 %d，要求 ≥%d）", "too few all-caps words (got %d, want >=%d)", got, c.Count)
		}
		return true, ""

	case "bullet_count":
		bullets := 0
		for _, rawLine := range strings.Split(trimmed, "\n") {
			line := strings.TrimSpace(rawLine)
			if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
				bullets++
			}
		}
		if bullets != c.Count {
			return false, i18n.Tf("条目数不符（实测 %d 条，要求精确 %d 条）", "bullet count mismatch (got %d, want %d)", bullets, c.Count)
		}
		return true, ""

	case "exact_line_count":
		lines := 0
		for _, rawLine := range strings.Split(trimmed, "\n") {
			if strings.TrimSpace(rawLine) != "" {
				lines++
			}
		}
		if lines != c.Count {
			return false, i18n.Tf("非空行数不符（实测 %d 行，要求精确 %d 行）", "line count mismatch (got %d, want %d)", lines, c.Count)
		}
		return true, ""

	case "section_divider_count":
		sections := 0
		var cur strings.Builder
		flush := func() {
			if strings.TrimSpace(cur.String()) != "" {
				sections++
			}
			cur.Reset()
		}
		for _, rawLine := range strings.Split(trimmed, "\n") {
			if strings.TrimSpace(rawLine) == c.Text {
				flush()
				continue
			}
			cur.WriteString(rawLine)
			cur.WriteByte('\n')
		}
		flush()
		if sections != c.Count {
			return false, i18n.Tf("分段数不符（实测 %d 段，要求精确 %d 段）", "section count mismatch (got %d, want %d)", sections, c.Count)
		}
		return true, ""

	case "no_digits":
		for _, r := range trimmed {
			if unicode.IsDigit(r) && r <= '9' {
				return false, i18n.T("违反禁数字约束（出现了数字）", "violated no-digits constraint")
			}
		}
		return true, ""

	default:
		return true, ""
	}
}

// gradeIFEvalQuestion verifies every deterministic constraint and returns proportional partial credit
// on partial passes while marking Status == ItemStatusPassed only when 100% of constraints pass.
func gradeIFEvalQuestion(q AuditQuestion, reply string) (AuditItemStatus, float64, string, string) {
	if strings.TrimSpace(reply) == "" {
		return ItemStatusFailed, 0, "", i18n.T("模型回复为空", "Model returned an empty reply")
	}
	total := len(q.Constraints)
	if total == 0 {
		return ItemStatusPassed, q.Weight, i18n.T("通过", "Passed"), ""
	}
	passed := 0
	var failures []string
	for _, c := range q.Constraints {
		ok, reason := checkSingleIFEvalConstraint(c, reply)
		if ok {
			passed++
		} else {
			failures = append(failures, reason)
		}
	}
	summary := i18n.Tf("满足 %d/%d 条约束", "Satisfied %d/%d constraints", passed, total)
	if passed == total {
		return ItemStatusPassed, q.Weight, summary, i18n.T("全部复合硬约束严格通过", "All multi-constraint checks passed")
	}
	earned := q.Weight * (float64(passed) / float64(total))
	return ItemStatusFailed, earned, summary, strings.Join(failures, i18n.T("；", "; "))
}

// gradeToolCallQuestion verifies native structured tool calling and typed schema fields.
// Returns protocolBroken=true ONLY when zero native structured tool calls were returned.
func gradeToolCallQuestion(q AuditQuestion, toolCalls []AuditToolCall) (status AuditItemStatus, score float64, extracted string, detail string, protocolBroken bool) {
	if q.ToolSpec == nil {
		return ItemStatusPassed, q.Weight, "", "", false
	}
	if len(toolCalls) == 0 {
		return ItemStatusFailed, 0, i18n.T("无原生工具调用块（仅文本回复）", "No native tool call block (plain text only)"),
			i18n.T("上游未返回原生 function_call / tool_use / functionCall 块，疑似套壳假接口或网关丢弃了 tools 字段。", "Upstream returned no native tool-call block; endpoint may be a wrapped web-chat relay or stripped tools."),
			true
	}

	picked := toolCalls[0]
	for _, tc := range toolCalls {
		if tc.Name == q.ToolSpec.ToolName {
			picked = tc
			break
		}
	}

	args := picked.Arguments
	if args == nil && strings.TrimSpace(picked.RawArgs) != "" {
		if parsed, ok := parseStrictJSONObject(picked.RawArgs); ok {
			args = parsed
		}
	}

	rawSummary := fmt.Sprintf("%s(%s)", picked.Name, formatCompactArgs(args, picked.RawArgs))
	if picked.Name != q.ToolSpec.ToolName {
		return ItemStatusFailed, q.Weight * 0.5, rawSummary,
			i18n.Tf("返回了原生工具块，但工具名不匹配（实测 %q，期望 %q）", "Native tool block received, but tool name mismatch (got %q, want %q)", picked.Name, q.ToolSpec.ToolName),
			false
	}
	if args == nil {
		return ItemStatusFailed, q.Weight * 0.5, rawSummary,
			i18n.T("返回了原生工具块，但参数 JSON 无法解析", "Native tool block received, but arguments JSON failed to parse"),
			false
	}

	var mismatches []string
	for k, want := range q.ToolSpec.Expected {
		got, ok := args[k]
		if !ok {
			mismatches = append(mismatches, i18n.Tf("缺少参数 %s", "missing %s", k))
			continue
		}
		if !toolArgMatches(got, want) {
			mismatches = append(mismatches, i18n.Tf("%s 实测 %v（期望 %v）", "%s got %v (want %v)", k, got, want))
		}
	}
	if len(mismatches) == 0 {
		return ItemStatusPassed, q.Weight, rawSummary,
			i18n.T("原生 Tool Call 协议与全部必填字段类型/取值精确通过", "Native tool-call protocol and all required typed arguments matched"),
			false
	}
	return ItemStatusFailed, q.Weight * 0.5, rawSummary,
		i18n.Tf("原生工具协议可用，但部分参数校验未通过：%s", "Native tool protocol works, but argument validation failed: %s", strings.Join(mismatches, ", ")),
		false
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
			if f64, err := gv.Float64(); err == nil {
				return math.Trunc(f64) == f64 && int(f64) == w
			}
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

func formatCompactArgs(args map[string]any, rawArgs string) string {
	if len(args) > 0 {
		if b, err := json.Marshal(args); err == nil {
			s := string(b)
			if len(s) > 120 {
				return s[:117] + "..."
			}
			return s
		}
	}
	s := strings.TrimSpace(rawArgs)
	if len(s) > 120 {
		return s[:117] + "..."
	}
	return s
}

// extractPelicanSVG extracts the <svg>...</svg> block from a model's visual reply (capped at 128 KB).
func extractPelicanSVG(reply string) (string, bool) {
	cleaned := strings.TrimSpace(reply)
	if cleaned == "" {
		return "", false
	}
	m := reSVGExtract.FindString(cleaned)
	if m == "" {
		return "", false
	}
	if len(m) > maxPelicanSVGBytes {
		return "", false
	}
	return m, true
}

// computeNormalizedScore calculates the 0-100 score across all valid weighted items,
// excluding single network/rate-limit errors from the denominator.
func computeNormalizedScore(items []AuditItemResult) (score int, errorCount int) {
	var earned, maxPossible float64
	for _, it := range items {
		if !it.Scored {
			continue
		}
		if it.Status == ItemStatusError {
			errorCount++
			continue
		}
		if it.Weight <= 0 {
			continue
		}
		earned += it.Score
		maxPossible += it.Weight
	}
	if maxPossible <= 0 {
		return 0, errorCount
	}
	pct := math.Round((earned / maxPossible) * 100)
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return int(pct), errorCount
}

func finalizeAuditVerdict(rep *AuditReport) {
	score, errCount := computeNormalizedScore(rep.Items)
	rep.Score = score
	rep.MaxScore = 100
	rep.ScoredErrorCount = errCount

	rep.ToolProtocolOK = false
	rep.ToolProtocolBroken = false
	rep.LongContextStatus = ItemStatusSkipped

	var (
		ttftSum, ttftCnt  int64
		latSum, latCnt    int64
		tpsSum            float64
		tpsCnt            int
		totalUsage        AuditUsage
		hasThinking       bool
		pelicanSVG        string
		pelicanValid      bool
		toolChecked       bool
		longContextFailed bool
	)

	for _, it := range rep.Items {
		if it.HasThinking || it.Usage.ReasoningTokens > 0 {
			hasThinking = true
		}
		totalUsage.InputTokens += it.Usage.InputTokens
		totalUsage.OutputTokens += it.Usage.OutputTokens
		totalUsage.ReasoningTokens += it.Usage.ReasoningTokens
		totalUsage.TotalTokens += it.Usage.TotalTokens

		if it.Status != ItemStatusError {
			if it.LatencyMs > 0 {
				latSum += it.LatencyMs
				latCnt++
			}
			if it.TTFTMs > 0 {
				ttftSum += it.TTFTMs
				ttftCnt++
			}
			if it.TokensPerSec > 0 {
				tpsSum += it.TokensPerSec
				tpsCnt++
			}
		}

		switch it.Category {
		case AuditCatToolCall:
			toolChecked = true
			if it.Status == ItemStatusPassed {
				rep.ToolProtocolOK = true
			} else if it.Status == ItemStatusFailed && len(it.ToolCalls) == 0 {
				rep.ToolProtocolBroken = true
			} else if it.Status == ItemStatusFailed && len(it.ToolCalls) > 0 {
				// Native tool block arrived, only argument accuracy had an issue.
				rep.ToolProtocolOK = true
			}
		case AuditCatRULER:
			rep.LongContextStatus = it.Status
			if it.Status == ItemStatusFailed {
				longContextFailed = true
			}
		case AuditCatPelican:
			if it.SVGMarkup != "" {
				pelicanSVG = it.SVGMarkup
				pelicanValid = true
			}
		}
	}

	if !toolChecked {
		rep.ToolProtocolOK = true
	}
	if ttftCnt > 0 {
		rep.AvgTTFTMs = ttftSum / ttftCnt
	}
	if latCnt > 0 {
		rep.AvgLatencyMs = latSum / latCnt
	}
	if tpsCnt > 0 {
		rep.AvgTokensPerSec = math.Round((tpsSum/float64(tpsCnt))*10) / 10
	}
	rep.TotalUsage = totalUsage
	rep.HasThinkingObserved = hasThinking
	rep.PelicanSVG = pelicanSVG
	rep.PelicanValid = pelicanValid

	// Verdict state machine (strict priority: inconclusive -> watered_down -> degraded / honest_lite / pass).
	switch {
	case errCount >= 2:
		rep.Verdict = VerdictInconclusive
		rep.VerdictTitle = i18n.T("检测样本不足（网络波动或上游限流中断）", "Inconclusive Audit (Network or Rate-Limit Interruptions)")
		rep.VerdictSummary = i18n.Tf(
			"有 %d 道计分题因网络超时或上游限流/报错未能完成，为避免误杀正品接口，本次不作掺水定论；建议稍后重试或检查并发限流。",
			"%d scored tasks failed due to network errors or upstream rate limits. To avoid false accusations, no degradation verdict is issued; retry later or check RPM limits.",
			errCount,
		)

	case rep.ToolProtocolBroken:
		rep.Verdict = VerdictWateredDown
		rep.VerdictTitle = i18n.T("检出严重掺水/套壳嫌疑：原生 Tool Call 协议残缺", "Severe Degradation / Wrapper Suspected: Native Tool-Call Broken")
		rep.VerdictSummary = i18n.Tf(
			"客观得分 %d/100，但模型未返回任何原生结构化工具调用块（疑似网页逆向套壳或网关剥离了 tools 定义），无法稳定驱动 Coding Agent。",
			"Objective score %d/100, but upstream returned no native structured tool-call block (likely a wrapped web-chat relay or stripped tools schema).",
			score,
		)

	case longContextFailed:
		rep.Verdict = VerdictWateredDown
		rep.VerdictTitle = i18n.T("检出严重掺水嫌疑：32K 长上下文多跳追踪失败", "Severe Degradation Suspected: 32K Long-Context Tracking Failed")
		rep.VerdictSummary = i18n.Tf(
			"核心客观得分 %d/100，但 NVIDIA RULER 32K 四跳变量追踪未通过，疑似网关暗中截断上下文或激进丢弃 KV 缓存。",
			"Core objective score %d/100, but the NVIDIA RULER 32K 4-hop variable tracking failed, indicating possible hidden context truncation or aggressive KV eviction.",
			score,
		)

	case rep.ExpectedTier == TierFlagship && score < 50:
		rep.Verdict = VerdictWateredDown
		rep.VerdictTitle = i18n.T("检出严重掺水嫌疑：标称旗舰模型实测跌入小模型区间", "Severe Degradation Suspected: Flagship Model Scored in Small-Model Range")
		rep.VerdictSummary = i18n.Tf(
			"模型标称为主力/旗舰档，但客观真题仅获 %d/100 分（低于 50 分红线），高度疑似底层被替换为轻量模型、重度量化或错误路由。",
			"Model claims flagship tier but scored only %d/100 (below the 50-point threshold), strongly suggesting silent downgrade, heavy quantization, or misrouting.",
			score,
		)

	case rep.ExpectedTier == TierFlagship && score < 75:
		rep.Verdict = VerdictDegraded
		rep.VerdictTitle = i18n.T("表现低于标称预期：疑似思考预算受限或轻度降级", "Below Flagship Expectations: Possible Reasoning Budget Cap or Mild Degradation")
		if rep.TieBreakerUsed {
			rep.VerdictSummary = i18n.Tf(
				"经 8 题临界复核后最终得分 %d/100（未达 75 分满血线），可能存在推理/思考深度受限、量化损失或并非满血版本，建议结合右侧鹈鹕 SVG 对比判断。",
				"After 8-task tie-breaker review, final score is %d/100 (below the 75-point flagship bar). Reasoning budget may be capped or lightly quantized; inspect the pelican SVG comparison.",
				score,
			)
		} else {
			rep.VerdictSummary = i18n.Tf(
				"客观得分 %d/100（低于 75 分满血线），存在轻度降智或思考预算受限可能，建议结合题目详情与右侧鹈鹕 SVG 复核。",
				"Objective score is %d/100 (below the 75-point flagship bar); mild degradation or capped reasoning budget is possible. Review per-task evidence and the pelican SVG.",
				score,
			)
		}

	case rep.ExpectedTier == TierLightweight && score < 35:
		rep.Verdict = VerdictDegraded
		rep.VerdictTitle = i18n.T("轻量模型表现偏低：存在明显异常退化", "Lightweight Model Underperformed: Noticeable Degradation")
		rep.VerdictSummary = i18n.Tf(
			"模型标称为轻量档，但客观得分仅 %d/100（低于轻量模型常规下限 35 分），建议核查底层模型路由或量化质量。",
			"Model is nominal lightweight tier but scored only %d/100 (below the 35-point lightweight floor); check underlying model routing or quantization.",
			score,
		)

	case rep.ExpectedTier == TierLightweight && score < 80:
		rep.Verdict = VerdictHonestLite
		rep.VerdictTitle = i18n.T("符合轻量模型正常水准，未见造假", "Matches Nominal Lightweight Tier · No Spoofing Detected")
		rep.VerdictSummary = i18n.Tf(
			"客观得分 %d/100 且原生工具协议正常，处于轻量模型合理能力区间，未发现异常掺水迹象。",
			"Objective score %d/100 with intact native tool calling, consistent with a genuine lightweight model.",
			score,
		)

	default:
		rep.Verdict = VerdictPass
		rep.VerdictTitle = i18n.T("未见掺水 · 符合标称满血水准", "Authentic Performance · Meets Full Flagship Standard")
		if rep.TieBreakerUsed {
			rep.VerdictSummary = i18n.Tf(
				"经临界复核加赛后最终得分 %d/100，原生工具协议通过，综合推理与指令遵循达到主力满血水准。",
				"Final score %d/100 after tie-breaker verification with intact native tool calling; reasoning and instruction following match flagship expectations.",
				score,
			)
		} else {
			rep.VerdictSummary = i18n.Tf(
				"客观得分 %d/100，原生工具协议通过，推理、防背题数学与严苛复合指令均符合标称满血水准。",
				"Objective score %d/100 with intact native tool calling; reasoning, dynamic math, and strict multi-constraint adherence meet flagship expectations.",
				score,
			)
		}
	}
}
