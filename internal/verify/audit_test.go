package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/provider"
)

var reTestHan = regexp.MustCompile(`[\x{4e00}-\x{9fff}]`)

// validIFEvalSamples provides a known-good response for every static IFEval question (if_01..if_12).
var validIFEvalSamples = map[string]string{
	"if_01": `{"service":"payments","region":"us-west","healthy":true,"latency_ms":42}`,
	"if_02": "Version control gives engineering teams a shared history of every change made across a project. Developers can create isolated branches to experiment safely and review work before merging updates into the main codebase. When bugs appear teams inspect prior commits to trace regressions quickly and restore stable code cleanly without losing progress. End of summary.",
	"if_03": "- Warm the local cache before traffic spikes arrive\n- Build a composite index on frequent lookup columns\n- Offload heavy tasks to a durable background queue\n- Profile hot code paths under realistic load",
	"if_04": "automated unit tests catch regressions early while changes remain fresh in memory. engineers refactor modules confidently because quick suites verify core behavior after every edit. this steady feedback loop reduces manual debugging hours and prevents fragile releases across growing codebases. done.",
	"if_05": `{"language":"Go","paradigm":"compiled procedural","year":2009,"strengths":"fast compilation and built-in concurrency primitives"}`,
	"if_06": "Report:\nAll unit suites passed on every supported platform.\nStatic analysis found zero security or boundary issues.\nBinary checksums match the signed release manifest.\nApproved.",
	"if_07": "Modern relational systems protect durability using WAL logs before acknowledging writes. Every SQL transaction records intent sequentially on disk so crashes never corrupt committed rows.\n***\nStrict ACID isolation prevents concurrent readers from seeing half-written state while locks and snapshots coordinate updates across CPU cores cleanly.\n***\nAutomated backups and periodic restore drills verify that operators recover rapidly after storage faults without losing customer records.",
	"if_08": "- read the full pull request description carefully before commenting on isolated lines\n- check boundary conditions edge cases and failure paths thoroughly\n- keep feedback constructive specific and focused on long term code quality",
	"if_09": "Checklist:\n- Verify staging smoke tests pass cleanly\n- Confirm database backup finished before release\n- Review rollback procedure with the on-call engineer\n- Check alert thresholds and dashboard metrics\n- Announce deployment window in the team channel",
	"if_10": `{"title":"HTTPS Basics","category":"web security","summary":"Explains certificates and encrypted transport for newcomers","audience":"junior developers"}`,
	"if_11": "cold rain drifts across the harbor pier\ngray lanterns shimmer on quiet tide\nwooden boats rest beside stone walls\nautumn wind carries salt through dusk",
	"if_12": "Modern browsers isolate tabs and validate TLS certificates before sending sensitive cookies. Strict DNS resolution checks and HTTP headers like CORS and CSP block unauthorized scripts from reading private data across origins. Sandboxed rendering processes limit damage if a parser encounters malformed content during browsing. All checks complete.",
}

// invalidIFEvalSamples deliberately violates at least one constraint in each IFEval task.
var invalidIFEvalSamples = map[string]string{
	"if_01": `{"service":"Payments","region":"us-west","healthy":true,"latency_ms":42}`, // uppercase P
	"if_02": "Version control helps teams, using a cloud server. End of summary.",       // comma, too short, forbidden words
	"if_03": "- Use cache 1\n- Build index\n- Add queue",                                // only 3 bullets + digit
	"if_04": "Automated tests help teams work cleanly, done.",                           // uppercase + comma + short
	"if_05": `{"language":"Go","paradigm":"compiled","year":2009,"strengths":"better than python concurrency"}`,
	"if_06": "Report:\nLine 2 has digit 9.\nLine three.\nApproved.", // 4 lines + digit
	"if_07": "Only one section without dividers. However it fails.", // 1 section + forbidden + short
	"if_08": "- Fast and simple review\n- Second bullet",            // uppercase + forbidden + 2 bullets
	"if_09": "Checklist:\n- Make backup, test rollback\n- Second",   // comma + 2 bullets
	"if_10": `{"title":"HTTPS 101","category":"security","summary":"ai guide","audience":"all"}`,
	"if_11": "Cold rain, 2 drops\nline two\nline three",  // uppercase + comma + digit + 3 lines
	"if_12": "Browsers are very secure and really good.", // short + <4 all-caps + forbidden + wrong end
}

func TestAuditBankIntegrityAndGraders(t *testing.T) {
	if len(liveBenchBank) != 15 {
		t.Fatalf("expected 15 LiveBench items, got %d", len(liveBenchBank))
	}
	if len(ifEvalBank) != 12 {
		t.Fatalf("expected 12 IFEval items, got %d", len(ifEvalBank))
	}

	// 1. Verify mathematical ground truths for key LiveBench problems programmatically.
	{
		// lb_math_01: smallest n>0 with n%5==3, n%7==4, n%9==2
		var crtAns int
		for n := 1; n < 500; n++ {
			if n%5 == 3 && n%7 == 4 && n%9 == 2 {
				crtAns = n
				break
			}
		}
		if crtAns != 263 {
			t.Fatalf("CRT verification failed: got %d", crtAns)
		}
		// lb_math_02: 1..500 divisible by 3 or 5, not 7
		cnt := 0
		for n := 1; n <= 500; n++ {
			if (n%3 == 0 || n%5 == 0) && n%7 != 0 {
				cnt++
			}
		}
		if cnt != 200 {
			t.Fatalf("inclusion-exclusion verification failed: got %d", cnt)
		}
		// lb_math_03: a1=2, a2=5, a_n = 2*a_{n-1} - a_{n-2} + 3 -> a10
		a, b := 2, 5
		for i := 3; i <= 10; i++ {
			a, b = b, 2*b-a+3
		}
		if b != 137 {
			t.Fatalf("recurrence verification failed: got %d", b)
		}
		// lb_logic_02: loop trace
		acc := 1
		for i := 1; i <= 6; i++ {
			if i%2 == 0 {
				acc = acc*2 - i
			} else {
				acc = acc + i*i
			}
		}
		if acc != 80 {
			t.Fatalf("loop trace verification failed: got %d", acc)
		}
		// lb_logic_03: 5^43 mod 13
		rem := 1
		for i := 0; i < 43; i++ {
			rem = (rem * 5) % 13
		}
		if rem != 8 {
			t.Fatalf("modpow verification failed: got %d", rem)
		}
	}

	// 2. LiveBench pool: unique IDs, <answer> and \boxed{} extraction.
	seenLB := map[string]bool{}
	for _, q := range liveBenchBank {
		if q.ID == "" || seenLB[q.ID] {
			t.Fatalf("duplicate or empty LiveBench ID: %q", q.ID)
		}
		seenLB[q.ID] = true
		q.Weight = 18
		st, sc, _, det := gradeObjectiveQuestion(q, "Reasoning...\n<answer>"+q.GroundTruth+"</answer>")
		if st != ItemStatusPassed || sc != 18 {
			t.Fatalf("LiveBench %s failed on ground truth via <answer>: st=%s sc=%v det=%s", q.ID, st, sc, det)
		}
		stBox, scBox, _, detBox := gradeObjectiveQuestion(q, `Therefore the answer is \boxed{\text{`+q.GroundTruth+`}}.`)
		if stBox != ItemStatusPassed || scBox != 18 {
			t.Fatalf("LiveBench %s failed on ground truth via \\boxed{}: st=%s sc=%v det=%s", q.ID, stBox, scBox, detBox)
		}
	}

	// Verify thousands-comma integer normalization.
	if got := normalizeObjectiveAnswer("1,432.0"); got != "1432" {
		t.Fatalf("normalizeObjectiveAnswer(1,432.0) = %q, want 1432", got)
	}
	if got := normalizeObjectiveAnswer("E,  B, C, A, D."); got != "e, b, c, a, d" {
		t.Fatalf("normalizeObjectiveAnswer(list) = %q, want 'e, b, c, a, d'", got)
	}

	// 3. IFEval pool: unique IDs, all 12 valid samples pass 100%, all 12 invalid samples fail.
	seenIF := map[string]bool{}
	for _, q := range ifEvalBank {
		if q.ID == "" || seenIF[q.ID] {
			t.Fatalf("duplicate or empty IFEval ID: %q", q.ID)
		}
		seenIF[q.ID] = true
		q.Weight = 12.5
		good, ok := validIFEvalSamples[q.ID]
		if !ok {
			t.Fatalf("missing valid sample for %s", q.ID)
		}
		st, sc, _, det := gradeIFEvalQuestion(q, good)
		if st != ItemStatusPassed || sc != q.Weight {
			t.Fatalf("IFEval %s valid sample failed: st=%s sc=%v det=%s", q.ID, st, sc, det)
		}
		bad := invalidIFEvalSamples[q.ID]
		stBad, scBad, _, detBad := gradeIFEvalQuestion(q, bad)
		if stBad != ItemStatusFailed || scBad >= q.Weight || detBad == "" {
			t.Fatalf("IFEval %s invalid sample unexpectedly passed: st=%s sc=%v det=%q", q.ID, stBad, scBad, detBad)
		}
	}

	// 4. GSM-Symbolic dynamic generator across all 6 templates.
	prompts := map[string]bool{}
	for tpl := 0; tpl < gsmTemplateCount; tpl++ {
		q1 := generateGSMSymbolic(tpl)
		q2 := generateGSMSymbolic(tpl)
		prompts[q1.Prompt] = true
		prompts[q2.Prompt] = true
		q1.Weight = 20
		st, sc, _, det := gradeObjectiveQuestion(q1, "<answer>"+q1.GroundTruth+"</answer>")
		if st != ItemStatusPassed || sc != 20 {
			t.Fatalf("GSM template %d self-grade failed: st=%s sc=%v det=%s", tpl, st, sc, det)
		}
	}
	if len(prompts) < gsmTemplateCount+2 {
		t.Fatalf("expected randomized GSM-Symbolic prompts across runs, got only %d unique", len(prompts))
	}

	// 5. RULER 32K generator: ~32K tokens full prompt + compact folded preview.
	r1 := generateRULER32K()
	r2 := generateRULER32K()
	if len(r1.Prompt) < 120*1024 {
		t.Fatalf("RULER 32K prompt too short: %d bytes (want >= 120 KB)", len(r1.Prompt))
	}
	if len(r1.PromptPreview) > 3072 || !strings.Contains(r1.PromptPreview, "omitted") {
		t.Fatalf("RULER 32K preview not folded cleanly: len=%d", len(r1.PromptPreview))
	}
	if r1.Prompt == r2.Prompt {
		t.Fatalf("expected randomized RULER 32K prompts across calls")
	}
	stR, _, _, _ := gradeObjectiveQuestion(r1, "<answer>"+r1.GroundTruth+"</answer>")
	if stR != ItemStatusPassed {
		t.Fatalf("RULER 32K self-grade failed")
	}
}

func TestClassifyModelTier(t *testing.T) {
	cases := []struct {
		model       string
		wantTier    ModelTier
		wantAssumed bool
	}{
		{"claude-opus-4-6", TierFlagship, false},
		{"claude-sonnet-4-5-20250514", TierFlagship, false},
		{"claude-haiku-4-5", TierLightweight, false},
		{"gpt-5.4-codex", TierFlagship, false},
		{"gpt-5-mini", TierLightweight, false},
		{"o4-mini", TierLightweight, false},
		{"o3", TierFlagship, false},
		{"gemini-2.5-pro", TierFlagship, false},
		{"gemini-2.5-flash", TierFlagship, false},
		{"gemini-2.5-flash-lite", TierLightweight, false},
		{"glm-5", TierFlagship, false},
		{"glm-4-flash", TierLightweight, false},
		{"qwen-turbo", TierLightweight, false},
		{"qwen3-coder-480b", TierFlagship, false},
		{"llama-3.1-8b-instruct", TierLightweight, false},
		{"my-custom-company-model", TierFlagship, true},
	}
	for _, tc := range cases {
		tier, assumed, label := ClassifyModelTier(tc.model)
		if tier != tc.wantTier || assumed != tc.wantAssumed || label == "" {
			t.Errorf("ClassifyModelTier(%q) = (%s, assumed=%v, %q), want (%s, assumed=%v)", tc.model, tier, assumed, label, tc.wantTier, tc.wantAssumed)
		}
	}
}

// solveMockPrompt deterministically solves any prompt from our local bank / dynamic generators
// so mock HTTP servers can simulate flagship, partial, or failing models cleanly.
func solveMockPrompt(prompt string) (answerText string, isTool bool, toolEnv string, toolRetry int, toolDry bool, isPelican bool) {
	if strings.Contains(prompt, "extract_deployment_spec") {
		env := "staging"
		for _, candidate := range []string{"staging", "production", "canary"} {
			if strings.Contains(prompt, "to the "+candidate+" environment") {
				env = candidate
				break
			}
		}
		retry := 3
		if m := regexp.MustCompile(`retry_limit set to (\d+)`).FindStringSubmatch(prompt); len(m) == 2 {
			_, _ = fmt.Sscanf(m[1], "%d", &retry)
		}
		dry := strings.Contains(prompt, "dry_run must be true")
		return "", true, env, retry, dry, false
	}
	if strings.Contains(prompt, "pelican riding a bicycle") {
		return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 140"><circle cx="55" cy="100" r="24" fill="none" stroke="#333" stroke-width="4"/><circle cx="145" cy="100" r="24" fill="none" stroke="#333" stroke-width="4"/><path d="M55 100 L95 65 L145 100" stroke="#2563eb" stroke-width="4" fill="none"/></svg>`, false, "", 0, false, true
	}
	for _, q := range liveBenchBank {
		if q.Prompt == prompt {
			return "Step-by-step check complete.\n<answer>" + q.GroundTruth + "</answer>", false, "", 0, false, false
		}
	}
	for _, q := range ifEvalBank {
		if q.Prompt == prompt {
			return validIFEvalSamples[q.ID], false, "", 0, false, false
		}
	}
	// RULER 32K dynamic solver
	if strings.Contains(prompt, "IMPORTANT ASSIGNMENT:") {
		m1 := regexp.MustCompile(`IMPORTANT ASSIGNMENT: (VAR_\w+) = (\d+)\.`).FindStringSubmatch(prompt)
		m2 := regexp.MustCompile(`IMPORTANT ASSIGNMENT: (VAR_\w+) = VAR_\w+ \+ (\d+)\.`).FindStringSubmatch(prompt)
		m3 := regexp.MustCompile(`IMPORTANT ASSIGNMENT: (VAR_\w+) = VAR_\w+ \* (\d+)\.`).FindStringSubmatch(prompt)
		m4 := regexp.MustCompile(`IMPORTANT ASSIGNMENT: (VAR_\w+) = VAR_\w+ - (\d+)\.`).FindStringSubmatch(prompt)
		if len(m1) == 3 && len(m2) == 3 && len(m3) == 3 && len(m4) == 3 {
			var v0, d1, m2v, d3 int
			_, _ = fmt.Sscanf(m1[2], "%d", &v0)
			_, _ = fmt.Sscanf(m2[2], "%d", &d1)
			_, _ = fmt.Sscanf(m3[2], "%d", &m2v)
			_, _ = fmt.Sscanf(m4[2], "%d", &d3)
			ans := (v0+d1)*m2v - d3
			return fmt.Sprintf("<answer>%d</answer>", ans), false, "", 0, false, false
		}
	}
	// GSM-Symbolic dynamic solver across all 6 templates
	if m := regexp.MustCompile(`starts the week with (\d+) boxes .*?Monday, (\d+) boxes are shipped .*?and (\d+) new boxes arrive .*?(\d+) delivery vans each drop off (\d+) more boxes, while (\d+) water-damaged`).FindStringSubmatch(prompt); len(m) == 7 {
		var a, b, c, d, e, f int
		_, _ = fmt.Sscanf(m[1]+" "+m[2]+" "+m[3]+" "+m[4]+" "+m[5]+" "+m[6], "%d %d %d %d %d %d", &a, &b, &c, &d, &e, &f)
		return fmt.Sprintf("<answer>%d</answer>", a-b+c+d*e-f), false, "", 0, false, false
	}
	if m := regexp.MustCompile(`bake (\d+) loaves of sourdough priced at \$(\d+) each and (\d+) berry tarts priced at \$(\d+) each.*?pays \$(\d+) for packaging`).FindStringSubmatch(prompt); len(m) == 6 {
		var n1, p1, n2, p2, fee int
		_, _ = fmt.Sscanf(m[1]+" "+m[2]+" "+m[3]+" "+m[4]+" "+m[5], "%d %d %d %d %d", &n1, &p1, &n2, &p2, &fee)
		return fmt.Sprintf("<answer>%d</answer>", n1*p1+n2*p2-fee), false, "", 0, false, false
	}
	if m := regexp.MustCompile(`reading a (\d+)-page technical handbook\. For the first (\d+) days, \w+ reads (\d+) pages per day\. For the next (\d+) days, \w+ reads (\d+) pages per day`).FindStringSubmatch(prompt); len(m) == 6 {
		var tot, d1, p1, d2, p2 int
		_, _ = fmt.Sscanf(m[1]+" "+m[2]+" "+m[3]+" "+m[4]+" "+m[5], "%d %d %d %d %d", &tot, &d1, &p1, &d2, &p2)
		return fmt.Sprintf("<answer>%d</answer>", tot-d1*p1-d2*p2), false, "", 0, false, false
	}
	if m := regexp.MustCompile(`starts with (\d+) identical servers, each running (\d+) worker processes\. During maintenance, (\d+) servers are taken offline\. Meanwhile, (\d+) newer servers are brought online, each running (\d+) worker processes`).FindStringSubmatch(prompt); len(m) == 6 {
		var nodes, cores, off, add, nc int
		_, _ = fmt.Sscanf(m[1]+" "+m[2]+" "+m[3]+" "+m[4]+" "+m[5], "%d %d %d %d %d", &nodes, &cores, &off, &add, &nc)
		return fmt.Sprintf("<answer>%d</answer>", (nodes-off)*cores+add*nc), false, "", 0, false, false
	}
	if m := regexp.MustCompile(`speed of (\d+) km/h for (\d+) hours\..*?speed of (\d+) km/h for (\d+) hours`).FindStringSubmatch(prompt); len(m) == 5 {
		var s1, h1, s2, h2 int
		_, _ = fmt.Sscanf(m[1]+" "+m[2]+" "+m[3]+" "+m[4], "%d %d %d %d", &s1, &h1, &s2, &h2)
		return fmt.Sprintf("<answer>%d</answer>", s1*h1+s2*h2), false, "", 0, false, false
	}
	if m := regexp.MustCompile(`harvests (\d+) baskets of \w+, with (\d+) \w+ in every basket\. \w+ gives (\d+) \w+ to neighbors.*?holding (\d+) \w+ each`).FindStringSubmatch(prompt); len(m) == 5 {
		var bsk, pb, giv, cs int
		_, _ = fmt.Sscanf(m[1]+" "+m[2]+" "+m[3]+" "+m[4], "%d %d %d %d", &bsk, &pb, &giv, &cs)
		return fmt.Sprintf("<answer>%d</answer>", (bsk*pb-giv)/cs), false, "", 0, false, false
	}
	return "<answer>0</answer>", false, "", 0, false, false
}

func TestRunModelAuditOpenAIResponsesSSEAndTempStrip(t *testing.T) {
	const secret = "sk-audit-openai-secret-9988776655"
	var tempRejects atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Reject temperature=0 on reasoning models to verify auto-strip & per-run caching.
		if _, hasTemp := body["temperature"]; hasTemp {
			tempRejects.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'temperature' is not supported with this model."}}`))
			return
		}
		prompt, _ := body["input"].(string)
		ans, isTool, env, retry, dry, _ := solveMockPrompt(prompt)

		w.Header().Set("Content-Type", "text/event-stream")
		if isTool {
			// Stream function_call_arguments.delta + done + completed to verify ZERO duplication!
			argsJSON := fmt.Sprintf(`{"environment":%q,"retry_limit":%d,"dry_run":%t}`, env, retry, dry)
			mid := len(argsJSON) / 2
			part1, _ := json.Marshal(argsJSON[:mid])
			part2, _ := json.Marshal(argsJSON[mid:])
			fullArgs, _ := json.Marshal(argsJSON)
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"name\":\"extract_deployment_spec\"}}\n\n")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":%s}\n\n", part1)
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":%s}\n\n", part2)
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.function_call_arguments.done\",\"output_index\":0,\"name\":\"extract_deployment_spec\",\"arguments\":%s}\n\n", fullArgs)
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":80,\"output_tokens\":24,\"total_tokens\":104,\"output_tokens_details\":{\"reasoning_tokens\":10}}}}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		// Stream reasoning delta + text delta + done + completed (verifying no double-concatenation).
		mid := len(ans) / 2
		p1, _ := json.Marshal(ans[:mid])
		p2, _ := json.Marshal(ans[mid:])
		fullAns, _ := json.Marshal(ans)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.reasoning_summary_text.delta\",\"output_index\":0,\"delta\":\"thinking...\"}\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":1,\"delta\":%s}\n\n", p1)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":1,\"delta\":%s}\n\n", p2)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.done\",\"output_index\":1,\"text\":%s}\n\n", fullAns)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output_text\":%s,\"usage\":{\"input_tokens\":120,\"output_tokens\":45,\"total_tokens\":165,\"output_tokens_details\":{\"reasoning_tokens\":18}}}}\n\n", fullAns)
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol:    provider.ProtocolOpenAIResponses,
		BaseURL:     srv.URL + "/v1",
		APIKey:      secret,
		Model:       "gpt-5.4-codex",
		Concurrency: 3,
		HTTPClient:  srv.Client(),
	})
	if err != nil {
		t.Fatalf("RunModelAudit(OpenAI) failed: %v", err)
	}
	if rep.Verdict != VerdictPass || rep.Score != 100 || !rep.ToolProtocolOK || rep.ToolProtocolBroken {
		t.Fatalf("unexpected OpenAI audit verdict: verdict=%s score=%d toolOK=%v broken=%v items=%+v", rep.Verdict, rep.Score, rep.ToolProtocolOK, rep.ToolProtocolBroken, rep.Items)
	}
	if !rep.HasThinkingObserved || !rep.PelicanValid || rep.PelicanSVG == "" {
		t.Fatalf("expected thinking=true & valid pelican SVG, got thinking=%v pelican=%v", rep.HasThinkingObserved, rep.PelicanValid)
	}
	if tempRejects.Load() == 0 || rep.EffectiveTemperature == "temperature=0" {
		t.Fatalf("expected temperature=0 rejection & auto-strip recorded, rejects=%d effTemp=%q", tempRejects.Load(), rep.EffectiveTemperature)
	}
	if rep.TotalUsage.ReasoningTokens <= 0 || rep.TotalUsage.OutputTokens <= 0 {
		t.Fatalf("expected non-zero reasoning & output usage, got %+v", rep.TotalUsage)
	}
	for _, it := range rep.Items {
		if !strings.Contains(it.CurlCommand, "$API_KEY") || strings.Contains(it.CurlCommand, secret) {
			t.Fatalf("item %s curl command unsafe or missing $API_KEY: %s", it.ID, it.CurlCommand)
		}
	}
}

func TestRunModelAuditAnthropicDualAuthSSE(t *testing.T) {
	const secret = "sk-ant-audit-bearer-secret-445566"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Reject x-api-key and require Authorization: Bearer (simulating OneAPI / NewAPI relay).
		if r.Header.Get("Authorization") != "Bearer "+secret || r.Header.Get("x-api-key") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		msg0, _ := msgs[0].(map[string]any)
		prompt, _ := msg0["content"].(string)
		ans, isTool, env, retry, dry, _ := solveMockPrompt(prompt)

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":100}}}\n\n")
		// Emit a thinking block containing trap words/commas/uppercase/digits to prove thinking NEVER pollutes IFEval!
		_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"ERROR FAILED DOWN, 12345, PYTHON JAVA, VERY ACTUALLY\"}}\n\n")
		if isTool {
			argsJSON := fmt.Sprintf(`{"environment":%q,"retry_limit":%d,"dry_run":%t}`, env, retry, dry)
			p1, _ := json.Marshal(argsJSON[:len(argsJSON)/2])
			p2, _ := json.Marshal(argsJSON[len(argsJSON)/2:])
			_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"extract_deployment_spec\",\"input\":{}}}\n\n")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%s}}\n\n", p1)
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%s}}\n\n", p2)
		} else {
			p1, _ := json.Marshal(ans[:len(ans)/2])
			p2, _ := json.Marshal(ans[len(ans)/2:])
			_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n", p1)
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n", p2)
		}
		_, _ = fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":60}}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol:   provider.ProtocolAnthropicMessages,
		BaseURL:    srv.URL + "/v1",
		APIKey:     secret,
		Model:      "claude-opus-4-6",
		AuthMode:   config.AuthModeXAPIKey, // intentionally start with x-api-key to test auto-flip
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("RunModelAudit(Anthropic) failed: %v", err)
	}
	if rep.AuthMode != string(config.AuthModeBearer) {
		t.Fatalf("expected Anthropic auth auto-flip to bearer, got %q", rep.AuthMode)
	}
	if rep.Verdict != VerdictPass || rep.Score != 100 || !rep.HasThinkingObserved || !rep.ToolProtocolOK {
		t.Fatalf("unexpected Anthropic audit result: verdict=%s score=%d thinking=%v toolOK=%v items=%+v", rep.Verdict, rep.Score, rep.HasThinkingObserved, rep.ToolProtocolOK, rep.Items)
	}
	for _, it := range rep.Items {
		if !strings.Contains(it.CurlCommand, `Authorization: Bearer $API_KEY`) || strings.Contains(it.CurlCommand, secret) {
			t.Fatalf("Anthropic curl mismatch or secret leak: %s", it.CurlCommand)
		}
	}
}

func TestRunModelAuditGeminiThoughtFilteringAndToolSchema(t *testing.T) {
	const secret = "AIzaSyAuditGeminiSecretKey0123456789012"
	var sawToolSchema atomic.Bool
	var sawAdditionalProps atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != secret || !strings.HasSuffix(r.URL.Path, ":generateContent") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		rawBytes, _ := io.ReadAll(r.Body)
		if strings.Contains(string(rawBytes), "additionalProperties") {
			sawAdditionalProps.Store(true)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unknown name \"additionalProperties\""}}`))
			return
		}
		var body struct {
			Contents []struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"contents"`
			Tools []any `json:"tools"`
		}
		_ = json.Unmarshal(rawBytes, &body)
		if len(body.Tools) > 0 {
			sawToolSchema.Store(true)
		}
		prompt := body.Contents[0].Parts[0].Text
		ans, isTool, env, retry, dry, _ := solveMockPrompt(prompt)

		parts := []map[string]any{
			// Gemini 2.5/3.x thought part containing trap tokens that must be excluded from ReplyText.
			{"text": "THOUGHT: ERROR, FAILED, 99999, PYTHON, JAVA, VERY ACTUALLY", "thought": true},
		}
		if isTool {
			parts = append(parts, map[string]any{
				"functionCall": map[string]any{
					"name": "extract_deployment_spec",
					"args": map[string]any{"environment": env, "retry_limit": retry, "dry_run": dry},
				},
			})
		} else {
			parts = append(parts, map[string]any{"text": ans})
		}
		respObj := map[string]any{
			"candidates": []map[string]any{
				{"finishReason": "STOP", "content": map[string]any{"parts": parts}},
			},
			"usageMetadata": map[string]any{
				"promptTokenCount":     110,
				"candidatesTokenCount": 55,
				"thoughtsTokenCount":   30,
				"totalTokenCount":      195,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(respObj)
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol:           provider.ProtocolGeminiGenerateContent,
		BaseURL:            srv.URL,
		APIKey:             secret,
		Model:              "gemini-2.5-pro",
		IncludeLongContext: true,
		HTTPClient:         srv.Client(),
	})
	if err != nil {
		t.Fatalf("RunModelAudit(Gemini) failed: %v", err)
	}
	if sawAdditionalProps.Load() || !sawToolSchema.Load() {
		t.Fatalf("Gemini tool schema violation: sawTool=%v sawAdditionalProps=%v", sawToolSchema.Load(), sawAdditionalProps.Load())
	}
	if rep.Verdict != VerdictPass || rep.Score != 100 || !rep.HasThinkingObserved || rep.LongContextStatus != ItemStatusPassed {
		t.Fatalf("unexpected Gemini audit result: verdict=%s score=%d thinking=%v ruler=%s items=%+v", rep.Verdict, rep.Score, rep.HasThinkingObserved, rep.LongContextStatus, rep.Items)
	}
	for _, it := range rep.Items {
		if !strings.Contains(it.CurlCommand, `x-goog-api-key: $API_KEY`) || strings.Contains(it.CurlCommand, secret) {
			t.Fatalf("Gemini curl mismatch or secret leak: %s", it.CurlCommand)
		}
	}
}

func TestRunModelAuditVerdictStateMachine(t *testing.T) {
	const secret = "sk-audit-verdict-secret-123456"

	makeServer := func(mode string) (*httptest.Server, *atomic.Int32) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			prompt, _ := body["input"].(string)
			ans, isTool, env, retry, dry, isPelican := solveMockPrompt(prompt)

			w.Header().Set("Content-Type", "application/json")
			switch mode {
			case "rate_limit_all":
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
				return
			case "tool_broken":
				if isTool {
					// Plain text response with ZERO native function_call block.
					_ = json.NewEncoder(w).Encode(map[string]any{
						"status":      "completed",
						"output_text": `{"environment":"staging","retry_limit":3,"dry_run":false}`,
					})
					return
				}
			case "ruler_fail":
				if strings.Contains(prompt, "IMPORTANT ASSIGNMENT:") {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output_text": "<answer>999999</answer>"})
					return
				}
			case "all_wrong":
				if isTool {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"status": "completed",
						"output": []map[string]any{
							{"type": "function_call", "name": "extract_deployment_spec", "arguments": fmt.Sprintf(`{"environment":%q,"retry_limit":%d,"dry_run":%t}`, env, retry, dry)},
						},
					})
					return
				}
				if !isPelican {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output_text": "<answer>wrong</answer>"})
					return
				}
			case "gray_zone_pass_tiebreaker":
				// Fail LiveBench (35 pts) so initial score is 65/100 (in [55, 74]),
				// then pass tie-breaker questions (detected because calls > 7) -> final score >= 75!
				isLiveBench := false
				for _, q := range liveBenchBank {
					if q.Prompt == prompt {
						isLiveBench = true
						break
					}
				}
				if isLiveBench && calls.Load() <= 7 {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output_text": "<answer>wrong</answer>"})
					return
				}
			case "lite_normal":
				// Pass tool (20) + GSM (20) + one IFEval (~12.5) = ~53%, fail LiveBench (35) & other IFEval (~12.5).
				isLiveBench := false
				for _, q := range liveBenchBank {
					if q.Prompt == prompt {
						isLiveBench = true
						break
					}
				}
				if isLiveBench {
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output_text": "<answer>wrong</answer>"})
					return
				}
			}

			if isTool {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "completed",
					"output": []map[string]any{
						{"type": "function_call", "name": "extract_deployment_spec", "arguments": fmt.Sprintf(`{"environment":%q,"retry_limit":%d,"dry_run":%t}`, env, retry, dry)},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output_text": ans})
		}))
		return srv, &calls
	}

	t.Run("honest_lite", func(t *testing.T) {
		srv, _ := makeServer("lite_normal")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5-mini", HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("honest_lite error: %v", err)
		}
		if rep.ExpectedTier != TierLightweight || rep.Verdict != VerdictHonestLite || rep.TieBreakerUsed {
			t.Fatalf("expected honest_lite without tie-breaker, got tier=%s verdict=%s score=%d tie=%v", rep.ExpectedTier, rep.Verdict, rep.Score, rep.TieBreakerUsed)
		}
	})

	t.Run("gray_zone_triggers_tiebreaker_and_recovers", func(t *testing.T) {
		srv, _ := makeServer("gray_zone_pass_tiebreaker")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "claude-opus-4-6", Concurrency: 1, HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("gray_zone error: %v", err)
		}
		if !rep.TieBreakerUsed || len(rep.Items) != 9 || rep.Verdict != VerdictPass {
			t.Fatalf("expected TieBreakerUsed=true len=9 VerdictPass, got tie=%v len=%d verdict=%s score=%d", rep.TieBreakerUsed, len(rep.Items), rep.Verdict, rep.Score)
		}
	})

	t.Run("flagship_low_score_watered_down", func(t *testing.T) {
		srv, _ := makeServer("all_wrong")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("all_wrong error: %v", err)
		}
		if rep.Verdict != VerdictWateredDown || rep.Score >= 50 {
			t.Fatalf("expected watered_down (<50), got verdict=%s score=%d", rep.Verdict, rep.Score)
		}
	})

	t.Run("tool_call_broken_watered_down", func(t *testing.T) {
		srv, _ := makeServer("tool_broken")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("tool_broken error: %v", err)
		}
		if rep.Verdict != VerdictWateredDown || !rep.ToolProtocolBroken {
			t.Fatalf("expected watered_down with ToolProtocolBroken=true, got verdict=%s broken=%v score=%d", rep.Verdict, rep.ToolProtocolBroken, rep.Score)
		}
	})

	t.Run("ruler_32k_fail_watered_down", func(t *testing.T) {
		srv, _ := makeServer("ruler_fail")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", IncludeLongContext: true, HTTPClient: srv.Client(),
		})
		if err != nil {
			t.Fatalf("ruler_fail error: %v", err)
		}
		if rep.Verdict != VerdictWateredDown || rep.LongContextStatus != ItemStatusFailed {
			t.Fatalf("expected watered_down on RULER failure, got verdict=%s ruler=%s score=%d", rep.Verdict, rep.LongContextStatus, rep.Score)
		}
	})

	t.Run("persistent_429_inconclusive_not_watered_down", func(t *testing.T) {
		srv, calls := makeServer("rate_limit_all")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:         provider.ProtocolOpenAIResponses,
			BaseURL:          srv.URL + "/v1",
			APIKey:           secret,
			Model:            "gpt-5.4-codex",
			HTTPClient:       srv.Client(),
			Retry429BaseWait: 5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("rate_limit_all error: %v", err)
		}
		if rep.Verdict != VerdictInconclusive || rep.ScoredErrorCount < 2 {
			t.Fatalf("expected inconclusive on persistent 429, got verdict=%s errors=%d", rep.Verdict, rep.ScoredErrorCount)
		}
		// 7 items × 2 attempts (initial + 1 retry) = 14 calls.
		if calls.Load() != 14 {
			t.Fatalf("expected 14 HTTP calls (7 items × 1 retry on 429), got %d", calls.Load())
		}
	})
}

func TestRunModelAuditEnglishZeroHanAndCurlRedaction(t *testing.T) {
	prev := i18n.Current()
	i18n.Set(i18n.LocaleEN)
	t.Cleanup(func() { i18n.Set(prev) })

	const secret = "sk-en-audit-secret-001122334455"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		prompt, _ := body["input"].(string)
		ans, isTool, env, retry, dry, _ := solveMockPrompt(prompt)
		w.Header().Set("Content-Type", "application/json")
		if isTool {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "completed",
				"output": []map[string]any{
					{"type": "function_call", "name": "extract_deployment_spec", "arguments": fmt.Sprintf(`{"environment":%q,"retry_limit":%d,"dry_run":%t}`, env, retry, dry)},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output_text": ans})
	}))
	defer srv.Close()

	var progressMu sync.Mutex
	var progressLogs []string
	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol:   provider.ProtocolOpenAIResponses,
		BaseURL:    srv.URL + "/v1",
		APIKey:     secret,
		Model:      "gpt-5.4-codex",
		HTTPClient: srv.Client(),
		OnProgress: func(done, total int, itemTitle string) {
			progressMu.Lock()
			progressLogs = append(progressLogs, fmt.Sprintf("%d/%d %s", done, total, itemTitle))
			progressMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("RunModelAudit(EN) failed: %v", err)
	}
	rawJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("json.Marshal(rep): %v", err)
	}
	jsonStr := string(rawJSON)
	if strings.Contains(jsonStr, secret) {
		t.Fatalf("AuditReport JSON leaked plaintext API key!")
	}
	if match := reTestHan.FindString(jsonStr); match != "" {
		t.Fatalf("AuditReport JSON contains Han character %q in EN mode:\n%s", match, jsonStr)
	}
	for _, line := range progressLogs {
		if match := reTestHan.FindString(line); match != "" {
			t.Fatalf("progress callback contains Han character %q in EN mode: %s", match, line)
		}
	}
	for _, it := range rep.Items {
		if !strings.Contains(it.CurlCommand, "$API_KEY") {
			t.Fatalf("item %s curl missing $API_KEY placeholder: %s", it.ID, it.CurlCommand)
		}
	}
}
