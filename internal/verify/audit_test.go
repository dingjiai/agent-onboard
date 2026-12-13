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

var validIFEvalSamples = map[string]string{
	"if_01": `{"service":"payments","region":"us-west","healthy":true,"latency_ms":42}`,
	"if_02": "Version control gives engineering teams a shared history of every change made across a project. Developers can create isolated branches to experiment safely and review work before merging updates into the main codebase. When bugs appear teams inspect prior commits to trace regressions quickly and restore stable code cleanly without losing progress. End of summary.",
	"if_03": "- Warm the local cache before traffic spikes arrive\n- Build a composite index on frequent lookup columns\n- Offload heavy tasks to a durable background queue\n- Profile hot code paths under realistic load",
	"if_04": "automated unit tests catch regressions early while changes remain fresh in memory. engineers refactor modules confidently because quick suites verify core behavior after every edit. this steady feedback loop reduces manual debugging hours and prevents fragile releases across growing codebases. done.",
	"if_05": `{"language":"Go","paradigm":"compiled procedural","year":2009,"strengths":"fast compilation and built-in concurrency primitives"}`,
	"if_06": "Report:\nAll unit suites passed on every supported platform.\nStatic analysis found zero security or boundary issues.\nBinary checksums match the signed release manifest.\nApproved.",
	"if_07": "Modern relational systems protect durability using WAL logs before acknowledging writes so sudden power failures or crashes never corrupt committed rows.\nStrict ACID isolation prevents concurrent readers from observing partial state while SQL locks and snapshots coordinate updates across CPU cores reliably.\nAutomated nightly backups and periodic restore drills verify that operators recover rapidly after unexpected storage faults without losing important customer records.",
	"if_08": "- read the full pull request description carefully before commenting on isolated lines\n- check boundary conditions edge cases and failure paths thoroughly\n- keep feedback constructive specific and focused on long term code quality",
	"if_09": "Checklist:\n- Verify staging smoke tests pass cleanly\n- Confirm database backup finished before release\n- Review rollback procedure with the on-call engineer\n- Check alert thresholds and dashboard metrics\n- Announce deployment window in the team channel",
	"if_10": `{"title":"HTTPS Basics","category":"web security","summary":"Explains certificates and encrypted transport for newcomers","audience":"junior developers"}`,
	"if_11": "cold rain drifts across the harbor pier\ngray lanterns shimmer on quiet tide\nwooden boats rest beside stone walls\nautumn wind carries salt through dusk",
	"if_12": "Modern browsers isolate tabs and validate TLS certificates before sending sensitive cookies. Strict DNS resolution checks and HTTP headers like CORS and CSP block unauthorized scripts from reading private data across origins. Sandboxed rendering processes limit damage if a parser encounters malformed content during browsing. All checks complete.",
}

var invalidIFEvalSamples = map[string]string{
	"if_01": `{"service":"Payments","region":"us-west","healthy":true,"latency_ms":42}`,
	"if_02": "Version control helps teams, using a cloud server. End of summary.",
	"if_03": "- Use cache 1\n- Build index\n- Add queue",
	"if_04": "Automated tests help teams work cleanly, done.",
	"if_05": `{"language":"Go","paradigm":"compiled","year":2009,"strengths":"better than python concurrency"}`,
	"if_06": "Report:\nLine 2 has digit 9.\nLine three.\nApproved.",
	"if_07": "Only one line here. However it fails.",
	"if_08": "- Fast and simple review\n- Second bullet",
	"if_09": "Checklist:\n- Make backup, test rollback\n- Second",
	"if_10": `{"title":"HTTPS 101","category":"security","summary":"ai guide","audience":"all"}`,
	"if_11": "Cold rain, 2 drops\nline two\nline three",
	"if_12": "Browsers are very secure and really good.",
}

func writeMockOpenAIResp(w http.ResponseWriter, text string, tool *AuditToolCall) {
	w.Header().Set("Content-Type", "application/json")
	if tool != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "completed",
			"output": []map[string]any{{"type": "function_call", "name": tool.Name, "arguments": tool.RawArgs}},
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "output_text": text})
}

func TestAuditBankIntegrityAndGraders(t *testing.T) {
	if len(liveBenchBank) != 15 || len(ifEvalBank) != 12 {
		t.Fatalf("unexpected bank sizes: livebench=%d ifeval=%d", len(liveBenchBank), len(ifEvalBank))
	}

	// Programmatically verify math & logic ground truths across the static LiveBench pool.
	crt := 0
	for n := 1; n < 500 && crt == 0; n++ {
		if n%5 == 3 && n%7 == 4 && n%9 == 2 {
			crt = n
		}
	}
	incEx := 0
	for n := 1; n <= 500; n++ {
		if (n%3 == 0 || n%5 == 0) && n%7 != 0 {
			incEx++
		}
	}
	a, b := 2, 5
	for i := 3; i <= 10; i++ {
		a, b = b, 2*b-a+3
	}
	trailZeros := 137/5 + 137/25 + 137/125
	divisors := (6 + 1) * (5 + 1) * (2 + 1) // 12^3 * 15^2 = 2^6 * 3^5 * 5^2
	var grid [6][5]int
	grid[0][0] = 1
	for x := 0; x <= 5; x++ {
		for y := 0; y <= 4; y++ {
			if (x == 0 && y == 0) || (x == 2 && y == 2) {
				continue
			}
			if x > 0 {
				grid[x][y] += grid[x-1][y]
			}
			if y > 0 {
				grid[x][y] += grid[x][y-1]
			}
		}
	}
	baseSum := (3*49 + 5*7 + 4) + (2*25 + 4*5 + 3)
	acc := 1
	for i := 1; i <= 6; i++ {
		if i%2 == 0 {
			acc = acc*2 - i
		} else {
			acc += i * i
		}
	}
	modPow := 1
	for i := 0; i < 43; i++ {
		modPow = (modPow * 5) % 13
	}
	mathChecks := map[string]int{
		"lb_math_01": crt, "lb_math_02": incEx, "lb_math_03": b, "lb_math_04": trailZeros,
		"lb_math_05": divisors, "lb_math_06": grid[5][4], "lb_logic_01": baseSum, "lb_logic_02": acc, "lb_logic_03": modPow,
	}

	seenLB := map[string]bool{}
	for _, q := range liveBenchBank {
		if q.ID == "" || seenLB[q.ID] {
			t.Fatalf("duplicate/empty LiveBench ID: %q", q.ID)
		}
		seenLB[q.ID] = true
		if want, ok := mathChecks[q.ID]; ok && q.GroundTruth != fmt.Sprintf("%d", want) {
			t.Fatalf("%s ground truth=%q, computed=%d", q.ID, q.GroundTruth, want)
		}
		q.Weight = 18
		if st, sc, _, det := gradeObjectiveQuestion(q, "Steps...\n<answer>"+q.GroundTruth+"</answer>"); st != ItemStatusPassed || sc != 18 {
			t.Fatalf("LiveBench %s <answer> failed: %s %v %s", q.ID, st, sc, det)
		}
		if st, sc, _, det := gradeObjectiveQuestion(q, `Answer: \boxed{\text{`+q.GroundTruth+`}}.`); st != ItemStatusPassed || sc != 18 {
			t.Fatalf("LiveBench %s \\boxed failed: %s %v %s", q.ID, st, sc, det)
		}
	}
	if normalizeObjectiveAnswer("1,432.0") != "1432" || normalizeObjectiveAnswer("E,  B, C, A, D.") != "e, b, c, a, d" {
		t.Fatalf("answer normalization failed")
	}

	seenIF := map[string]bool{}
	for _, q := range ifEvalBank {
		if q.ID == "" || seenIF[q.ID] {
			t.Fatalf("duplicate/empty IFEval ID: %q", q.ID)
		}
		seenIF[q.ID] = true
		q.Weight = 12.5
		if st, sc, _, det := gradeIFEvalQuestion(q, validIFEvalSamples[q.ID]); st != ItemStatusPassed || sc != q.Weight {
			t.Fatalf("IFEval %s valid sample failed: %s %v %s", q.ID, st, sc, det)
		}
		if st, sc, _, det := gradeIFEvalQuestion(q, invalidIFEvalSamples[q.ID]); st != ItemStatusFailed || sc >= q.Weight || det == "" {
			t.Fatalf("IFEval %s invalid sample unexpectedly passed: %s %v %q", q.ID, st, sc, det)
		}
	}

	prompts := map[string]bool{}
	for tpl := 0; tpl < gsmTemplateCount; tpl++ {
		q1, q2 := generateGSMSymbolic(tpl), generateGSMSymbolic(tpl)
		prompts[q1.Prompt], prompts[q2.Prompt] = true, true
		q1.Weight = 20
		if st, sc, _, det := gradeObjectiveQuestion(q1, "<answer>"+q1.GroundTruth+"</answer>"); st != ItemStatusPassed || sc != 20 {
			t.Fatalf("GSM template %d failed: %s %v %s", tpl, st, sc, det)
		}
	}
	if len(prompts) < gsmTemplateCount+2 {
		t.Fatalf("expected randomized GSM prompts, got %d unique", len(prompts))
	}

	r1, r2 := generateRULER32K(), generateRULER32K()
	if len(r1.Prompt) < 120*1024 || len(r1.PromptPreview) > 3072 || !strings.Contains(r1.PromptPreview, "omitted") || r1.Prompt == r2.Prompt {
		t.Fatalf("RULER 32K invariants failed: len=%d previewLen=%d", len(r1.Prompt), len(r1.PromptPreview))
	}
	if st, _, _, _ := gradeObjectiveQuestion(r1, "<answer>"+r1.GroundTruth+"</answer>"); st != ItemStatusPassed {
		t.Fatalf("RULER 32K self-grade failed")
	}
}

func TestClassifyModelTier(t *testing.T) {
	cases := []struct {
		model       string
		wantTier    ModelTier
		wantAssumed bool
	}{
		{"claude-opus-4-6", TierFlagship, false}, {"claude-sonnet-4-5-20250514", TierFlagship, false},
		{"claude-haiku-4-5", TierLightweight, false}, {"gpt-5.4-codex", TierFlagship, false},
		{"gpt-6.3-astra", TierFlagship, false}, {"chatgpt-5", TierFlagship, false},
		{"claude-5-next", TierFlagship, false}, {"gpt-6-mini", TierLightweight, false},
		{"gpt-5-mini", TierLightweight, false}, {"o4-mini", TierLightweight, false},
		{"o3", TierFlagship, false}, {"gemini-2.5-pro", TierFlagship, false},
		{"gemini-2.5-flash", TierFlagship, false}, {"gemini-2.5-flash-lite", TierLightweight, false},
		{"glm-5", TierFlagship, false}, {"glm-4-flash", TierLightweight, false},
		{"qwen-turbo", TierLightweight, false}, {"qwen3-coder-480b", TierFlagship, false},
		{"llama-3.1-8b-instruct", TierLightweight, false}, {"my-custom-company-model", TierFlagship, true},
	}
	for _, tc := range cases {
		if tier, assumed, label := ClassifyModelTier(tc.model); tier != tc.wantTier || assumed != tc.wantAssumed || label == "" {
			t.Errorf("ClassifyModelTier(%q) = (%s, %v, %q), want (%s, %v)", tc.model, tier, assumed, label, tc.wantTier, tc.wantAssumed)
		}
	}
}

func solveMockPrompt(prompt string) (answerText string, tool *AuditToolCall, isPelican bool) {
	if strings.Contains(prompt, "extract_deployment_spec") {
		env, retry := "staging", 3
		for _, c := range []string{"staging", "production", "canary"} {
			if strings.Contains(prompt, "to the "+c+" environment") {
				env = c
			}
		}
		if m := regexp.MustCompile(`retry_limit set to (\d+)`).FindStringSubmatch(prompt); len(m) == 2 {
			_, _ = fmt.Sscanf(m[1], "%d", &retry)
		}
		dry := strings.Contains(prompt, "dry_run must be true")
		args := fmt.Sprintf(`{"environment":%q,"retry_limit":%d,"dry_run":%t}`, env, retry, dry)
		return "", &AuditToolCall{Name: "extract_deployment_spec", RawArgs: args, Arguments: map[string]any{"environment": env, "retry_limit": retry, "dry_run": dry}}, false
	}
	if strings.Contains(prompt, "pelican riding a bicycle") {
		return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 140"><circle cx="55" cy="100" r="24" fill="none" stroke="#333" stroke-width="4"/><circle cx="145" cy="100" r="24" fill="none" stroke="#333" stroke-width="4"/></svg>`, nil, true
	}
	for _, q := range liveBenchBank {
		if q.Prompt == prompt {
			return "Step-by-step check complete.\n<answer>" + q.GroundTruth + "</answer>", nil, false
		}
	}
	for _, q := range ifEvalBank {
		if q.Prompt == prompt {
			return validIFEvalSamples[q.ID], nil, false
		}
	}
	if strings.Contains(prompt, "IMPORTANT ASSIGNMENT:") {
		m1 := regexp.MustCompile(`IMPORTANT ASSIGNMENT: VAR_\w+ = (\d+)\.`).FindStringSubmatch(prompt)
		m2 := regexp.MustCompile(`IMPORTANT ASSIGNMENT: VAR_\w+ = VAR_\w+ \+ (\d+)\.`).FindStringSubmatch(prompt)
		m3 := regexp.MustCompile(`IMPORTANT ASSIGNMENT: VAR_\w+ = VAR_\w+ \* (\d+)\.`).FindStringSubmatch(prompt)
		m4 := regexp.MustCompile(`IMPORTANT ASSIGNMENT: VAR_\w+ = VAR_\w+ - (\d+)\.`).FindStringSubmatch(prompt)
		if len(m1) == 2 && len(m2) == 2 && len(m3) == 2 && len(m4) == 2 {
			var v0, d1, m2v, d3 int
			_, _ = fmt.Sscanf(m1[1]+" "+m2[1]+" "+m3[1]+" "+m4[1], "%d %d %d %d", &v0, &d1, &m2v, &d3)
			return fmt.Sprintf("<answer>%d</answer>", (v0+d1)*m2v-d3), nil, false
		}
	}
	gsmPatterns := []struct {
		re   string
		calc func([]int) int
	}{
		{`starts the week with (\d+) boxes .*?Monday, (\d+) boxes are shipped .*?and (\d+) new boxes arrive .*?(\d+) delivery vans each drop off (\d+) more boxes, while (\d+) water-damaged`, func(n []int) int { return n[0] - n[1] + n[2] + n[3]*n[4] - n[5] }},
		{`bake (\d+) loaves of sourdough priced at \$(\d+) each and (\d+) berry tarts priced at \$(\d+) each.*?pays \$(\d+) for packaging`, func(n []int) int { return n[0]*n[1] + n[2]*n[3] - n[4] }},
		{`reading a (\d+)-page technical handbook\. For the first (\d+) days, \w+ reads (\d+) pages per day\. For the next (\d+) days, \w+ reads (\d+) pages per day`, func(n []int) int { return n[0] - n[1]*n[2] - n[3]*n[4] }},
		{`starts with (\d+) identical servers, each running (\d+) worker processes\. During maintenance, (\d+) servers are taken offline\. Meanwhile, (\d+) newer servers are brought online, each running (\d+) worker processes`, func(n []int) int { return (n[0]-n[2])*n[1] + n[3]*n[4] }},
		{`speed of (\d+) km/h for (\d+) hours\..*?speed of (\d+) km/h for (\d+) hours`, func(n []int) int { return n[0]*n[1] + n[2]*n[3] }},
		{`harvests (\d+) baskets of \w+, with (\d+) \w+ in every basket\. \w+ gives (\d+) \w+ to neighbors.*?holding (\d+) \w+ each`, func(n []int) int { return (n[0]*n[1] - n[2]) / n[3] }},
	}
	for _, pat := range gsmPatterns {
		if m := regexp.MustCompile(pat.re).FindStringSubmatch(prompt); len(m) > 1 {
			nums := make([]int, len(m)-1)
			for i := 1; i < len(m); i++ {
				_, _ = fmt.Sscanf(m[i], "%d", &nums[i-1])
			}
			return fmt.Sprintf("<answer>%d</answer>", pat.calc(nums)), nil, false
		}
	}
	return "<answer>0</answer>", nil, false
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
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, hasTemp := body["temperature"]; hasTemp {
			tempRejects.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'temperature' is not supported with this model."}}`))
			return
		}
		ans, tool, _ := solveMockPrompt(body["input"].(string))
		w.Header().Set("Content-Type", "text/event-stream")
		if tool != nil {
			// Include empty "{}" placeholder in output_item.added + deltas + completed to test placeholder filter & dedup.
			mid := len(tool.RawArgs) / 2
			p1, _ := json.Marshal(tool.RawArgs[:mid])
			p2, _ := json.Marshal(tool.RawArgs[mid:])
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"name\":\"extract_deployment_spec\",\"arguments\":\"{}\"}}\n\n")
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":%s}\n\n", p1)
			_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":%s}\n\n", p2)
			_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":80,\"output_tokens\":24,\"total_tokens\":104,\"output_tokens_details\":{\"reasoning_tokens\":10}}}}\n\ndata: [DONE]\n\n")
			return
		}
		mid := len(ans) / 2
		p1, _ := json.Marshal(ans[:mid])
		p2, _ := json.Marshal(ans[mid:])
		fullAns, _ := json.Marshal(ans)
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.reasoning_summary_text.delta\",\"output_index\":0,\"delta\":\"thinking...\"}\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":1,\"delta\":%s}\n\n", p1)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":1,\"delta\":%s}\n\n", p2)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.done\",\"output_index\":1,\"text\":%s}\n\n", fullAns)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output_text\":%s,\"usage\":{\"input_tokens\":120,\"output_tokens\":45,\"total_tokens\":165,\"output_tokens_details\":{\"reasoning_tokens\":18}}}}\n\ndata: [DONE]\n\n", fullAns)
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", Concurrency: 3, HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("RunModelAudit(OpenAI) failed: %v", err)
	}
	if rep.Verdict != VerdictPass || rep.Score != 100 || !rep.ToolProtocolOK || !rep.HasThinkingObserved || !rep.PelicanValid {
		t.Fatalf("unexpected OpenAI audit result: verdict=%s score=%d toolOK=%v thinking=%v pelican=%v", rep.Verdict, rep.Score, rep.ToolProtocolOK, rep.HasThinkingObserved, rep.PelicanValid)
	}
	if tempRejects.Load() == 0 || rep.EffectiveTemperature == "temperature=0" || rep.TotalUsage.ReasoningTokens <= 0 {
		t.Fatalf("expected temp strip + reasoning tokens, rejects=%d effTemp=%q usage=%+v", tempRejects.Load(), rep.EffectiveTemperature, rep.TotalUsage)
	}
	for _, it := range rep.Items {
		if !strings.Contains(it.CurlCommand, "$API_KEY") || strings.Contains(it.CurlCommand, secret) {
			t.Fatalf("item %s curl unsafe: %s", it.ID, it.CurlCommand)
		}
	}

	// Verify legacy Chat Completions `choices` envelope on /v1/responses is rejected as protocol error.
	var legacyOut parsedModelResponse
	parseAuditOpenAIJSON([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"message":{"content":"hi"}}]}`), &legacyOut)
	if !strings.Contains(legacyOut.UpstreamErr, "Chat Completions") {
		t.Fatalf("expected legacy choices protocol error, got %q", legacyOut.UpstreamErr)
	}
}

func TestRunModelAuditAnthropicDualAuthSSE(t *testing.T) {
	const secret = "sk-ant-audit-bearer-secret-445566"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("Authorization") != "Bearer "+secret || r.Header.Get("x-api-key") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`))
			return
		}
		var body struct{ Messages []struct{ Content string } }
		_ = json.NewDecoder(r.Body).Decode(&body)
		ans, tool, _ := solveMockPrompt(body.Messages[0].Content)

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":100}}}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"ERROR FAILED DOWN, 12345, PYTHON JAVA, VERY ACTUALLY\"}}\n\n")
		if tool != nil {
			p1, _ := json.Marshal(tool.RawArgs[:len(tool.RawArgs)/2])
			p2, _ := json.Marshal(tool.RawArgs[len(tool.RawArgs)/2:])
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
		_, _ = fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":60}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol: provider.ProtocolAnthropicMessages, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "claude-opus-4-6", AuthMode: config.AuthModeXAPIKey, HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("RunModelAudit(Anthropic) failed: %v", err)
	}
	if rep.AuthMode != string(config.AuthModeBearer) || rep.Verdict != VerdictPass || rep.Score != 100 || !rep.HasThinkingObserved || !rep.ToolProtocolOK {
		t.Fatalf("unexpected Anthropic result: auth=%q verdict=%s score=%d thinking=%v toolOK=%v", rep.AuthMode, rep.Verdict, rep.Score, rep.HasThinkingObserved, rep.ToolProtocolOK)
	}
	for _, it := range rep.Items {
		if !strings.Contains(it.CurlCommand, `Authorization: Bearer $API_KEY`) || strings.Contains(it.CurlCommand, secret) {
			t.Fatalf("Anthropic curl unsafe: %s", it.CurlCommand)
		}
	}
}

func TestRunModelAuditGeminiThoughtFilteringAndToolSchema(t *testing.T) {
	const secret = "AIzaSyAuditGeminiSecretKey0123456789012"
	var sawToolSchema, sawAdditionalProps atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != secret || !strings.HasSuffix(r.URL.Path, ":generateContent") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		rawBytes, _ := io.ReadAll(r.Body)
		if strings.Contains(string(rawBytes), "additionalProperties") {
			sawAdditionalProps.Store(true)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body struct {
			Contents []struct{ Parts []struct{ Text string } }
			Tools    []any
		}
		_ = json.Unmarshal(rawBytes, &body)
		if len(body.Tools) > 0 {
			sawToolSchema.Store(true)
		}
		ans, tool, _ := solveMockPrompt(body.Contents[0].Parts[0].Text)
		parts := []map[string]any{{"text": "THOUGHT: ERROR, FAILED, 99999, PYTHON, JAVA, VERY ACTUALLY", "thought": true}}
		if tool != nil {
			parts = append(parts, map[string]any{"functionCall": map[string]any{"name": tool.Name, "args": tool.Arguments}})
		} else {
			parts = append(parts, map[string]any{"text": ans})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates":    []map[string]any{{"finishReason": "STOP", "content": map[string]any{"parts": parts}}},
			"usageMetadata": map[string]any{"promptTokenCount": 110, "candidatesTokenCount": 55, "thoughtsTokenCount": 30, "totalTokenCount": 195},
		})
	}))
	defer srv.Close()

	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol: provider.ProtocolGeminiGenerateContent, BaseURL: srv.URL, APIKey: secret, Model: "gemini-2.5-pro", IncludeLongContext: true, HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("RunModelAudit(Gemini) failed: %v", err)
	}
	if sawAdditionalProps.Load() || !sawToolSchema.Load() || rep.Verdict != VerdictPass || rep.Score != 100 || !rep.HasThinkingObserved || rep.LongContextStatus != ItemStatusPassed {
		t.Fatalf("unexpected Gemini result: tool=%v addProps=%v verdict=%s score=%d thinking=%v ruler=%s", sawToolSchema.Load(), sawAdditionalProps.Load(), rep.Verdict, rep.Score, rep.HasThinkingObserved, rep.LongContextStatus)
	}
	for _, it := range rep.Items {
		if !strings.Contains(it.CurlCommand, `x-goog-api-key: $API_KEY`) || strings.Contains(it.CurlCommand, secret) {
			t.Fatalf("Gemini curl unsafe: %s", it.CurlCommand)
		}
	}
}

func TestRunModelAuditVerdictStateMachine(t *testing.T) {
	const secret = "sk-audit-verdict-secret-123456"
	isLiveBenchPrompt := func(p string) bool {
		for _, q := range liveBenchBank {
			if q.Prompt == p {
				return true
			}
		}
		return false
	}
	makeServer := func(mode string) (*httptest.Server, *atomic.Int32) {
		var calls atomic.Int32
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			prompt, _ := body["input"].(string)
			ans, tool, isPelican := solveMockPrompt(prompt)
			switch mode {
			case "rate_limit_all":
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit exceeded"}}`))
				return
			case "tool_broken":
				if tool != nil {
					writeMockOpenAIResp(w, `{"environment":"staging","retry_limit":3,"dry_run":false}`, nil)
					return
				}
			case "ruler_fail":
				if strings.Contains(prompt, "IMPORTANT ASSIGNMENT:") {
					writeMockOpenAIResp(w, "<answer>999999</answer>", nil)
					return
				}
			case "all_wrong":
				if tool == nil && !isPelican {
					writeMockOpenAIResp(w, "<answer>wrong</answer>", nil)
					return
				}
			case "gray_zone_pass_tiebreaker":
				if isLiveBenchPrompt(prompt) && calls.Load() <= 7 {
					writeMockOpenAIResp(w, "<answer>wrong</answer>", nil)
					return
				}
			case "lite_normal":
				if isLiveBenchPrompt(prompt) {
					writeMockOpenAIResp(w, "<answer>wrong</answer>", nil)
					return
				}
			}
			writeMockOpenAIResp(w, ans, tool)
		})), &calls
	}

	t.Run("honest_lite", func(t *testing.T) {
		srv, _ := makeServer("lite_normal")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5-mini", HTTPClient: srv.Client()})
		if err != nil || rep.ExpectedTier != TierLightweight || rep.Verdict != VerdictHonestLite || rep.TieBreakerUsed {
			t.Fatalf("unexpected honest_lite: err=%v tier=%s verdict=%s score=%d tie=%v", err, rep.ExpectedTier, rep.Verdict, rep.Score, rep.TieBreakerUsed)
		}
	})
	t.Run("gray_zone_triggers_tiebreaker_and_recovers", func(t *testing.T) {
		srv, _ := makeServer("gray_zone_pass_tiebreaker")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "claude-opus-4-6", Concurrency: 1, HTTPClient: srv.Client()})
		if err != nil || !rep.TieBreakerUsed || len(rep.Items) != 9 || rep.Verdict != VerdictPass {
			t.Fatalf("unexpected tiebreaker: err=%v tie=%v len=%d verdict=%s score=%d", err, rep.TieBreakerUsed, len(rep.Items), rep.Verdict, rep.Score)
		}
	})
	t.Run("flagship_low_score_watered_down", func(t *testing.T) {
		srv, _ := makeServer("all_wrong")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", HTTPClient: srv.Client()})
		if err != nil || rep.Verdict != VerdictWateredDown || rep.Score >= 50 {
			t.Fatalf("unexpected all_wrong: err=%v verdict=%s score=%d", err, rep.Verdict, rep.Score)
		}
	})
	t.Run("tool_call_broken_watered_down", func(t *testing.T) {
		srv, _ := makeServer("tool_broken")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", HTTPClient: srv.Client()})
		if err != nil || rep.Verdict != VerdictWateredDown || !rep.ToolProtocolBroken {
			t.Fatalf("unexpected tool_broken: err=%v verdict=%s broken=%v", err, rep.Verdict, rep.ToolProtocolBroken)
		}
	})
	t.Run("ruler_32k_fail_watered_down", func(t *testing.T) {
		srv, _ := makeServer("ruler_fail")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", IncludeLongContext: true, HTTPClient: srv.Client()})
		if err != nil || rep.Verdict != VerdictWateredDown || rep.LongContextStatus != ItemStatusFailed {
			t.Fatalf("unexpected ruler_fail: err=%v verdict=%s ruler=%s", err, rep.Verdict, rep.LongContextStatus)
		}
	})
	t.Run("persistent_429_inconclusive_not_watered_down", func(t *testing.T) {
		srv, calls := makeServer("rate_limit_all")
		defer srv.Close()
		rep, err := RunModelAudit(context.Background(), AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", HTTPClient: srv.Client(), Retry429BaseWait: 5 * time.Millisecond})
		if err != nil || rep.Verdict != VerdictInconclusive || rep.ScoredErrorCount < 2 || calls.Load() != 14 {
			t.Fatalf("unexpected 429 inconclusive: err=%v verdict=%s errors=%d calls=%d", err, rep.Verdict, rep.ScoredErrorCount, calls.Load())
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
		ans, tool, _ := solveMockPrompt(body["input"].(string))
		writeMockOpenAIResp(w, ans, tool)
	}))
	defer srv.Close()

	var mu sync.Mutex
	var progressLogs []string
	rep, err := RunModelAudit(context.Background(), AuditRunOptions{
		Protocol: provider.ProtocolOpenAIResponses, BaseURL: srv.URL + "/v1", APIKey: secret, Model: "gpt-5.4-codex", HTTPClient: srv.Client(),
		OnProgress: func(done, total int, itemTitle string) {
			mu.Lock()
			progressLogs = append(progressLogs, fmt.Sprintf("%d/%d %s", done, total, itemTitle))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("RunModelAudit(EN) failed: %v", err)
	}
	rawJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("json.Marshal(rep): %v", err)
	}
	if s := string(rawJSON); strings.Contains(s, secret) || reTestHan.MatchString(s) {
		t.Fatalf("EN report leaked secret or Han character")
	}
	for _, line := range progressLogs {
		if reTestHan.MatchString(line) {
			t.Fatalf("EN progress contains Han: %s", line)
		}
	}
	for _, it := range rep.Items {
		if !strings.Contains(it.CurlCommand, "$API_KEY") {
			t.Fatalf("item %s curl missing $API_KEY: %s", it.ID, it.CurlCommand)
		}
	}
}

func TestAuditSVGExtractionTimeoutAndLatencyMetrics(t *testing.T) {
	// 1. Nested <svg> extraction must preserve outer closing tag (never truncate at inner </svg>).
	nested := "Here is your drawing:\n<svg viewBox=\"0 0 200 200\"><g><svg x=\"10\" y=\"10\"><circle cx=\"5\" cy=\"5\" r=\"4\"/></svg></g></svg>\nEnjoy!"
	gotSVG, ok := extractPelicanSVG(nested)
	if !ok || !strings.HasPrefix(gotSVG, "<svg viewBox=") || !strings.HasSuffix(gotSVG, "</svg></g></svg>") {
		t.Fatalf("nested SVG truncated or failed: ok=%v got=%q", ok, gotSVG)
	}

	// 2. SSE mid-stream context.DeadlineExceeded must NOT be swallowed as normal completion.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\"<svg viewBox=\\\"0 0 100 100\\\"><circle\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	st := &auditRunState{
		opts:     AuditRunOptions{Protocol: provider.ProtocolOpenAIResponses, APIKey: "sk-timeout-test-123456", Model: "gpt-6.3-astra"},
		client:   srv.Client(),
		endpoint: srv.URL + "/v1/responses",
	}
	st.useBearerAuth.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	_, err := st.doSingleAuditCall(ctx, st.endpoint, true, map[string]any{"model": "gpt-6.3-astra", "input": "draw", "stream": true}, true, AuditCatPelican)
	if err == nil {
		t.Fatal("expected timeout error when SSE stream breaks mid-SVG, got nil")
	}

	// 3. Slow Pelican SVG & RULER latency AND fast 4xx failed items must NOT pollute AvgLatencyMs/AvgTTFTMs of core objective tasks.
	rep := &AuditReport{
		ExpectedTier: TierFlagship,
		Items: []AuditItemResult{
			{Category: AuditCatLiveBench, Scored: true, Weight: 35, Score: 35, Status: ItemStatusPassed, HTTPStatus: http.StatusOK, LatencyMs: 3000, TTFTMs: 600, TokensPerSec: 80},
			{Category: AuditCatToolCall, Scored: true, Weight: 65, Score: 65, Status: ItemStatusPassed, HTTPStatus: http.StatusOK, LatencyMs: 4000, TTFTMs: 800, TokensPerSec: 100, ToolCalls: []AuditToolCall{{Name: "extract_deployment_spec"}}},
			{Category: AuditCatPelican, Scored: false, Status: ItemStatusVisual, HTTPStatus: http.StatusOK, LatencyMs: 90000, TTFTMs: 45000, TokensPerSec: 10, SVGMarkup: "<svg></svg>"},
			{Category: AuditCatToolCall, Scored: true, Weight: 10, Score: 0, Status: ItemStatusFailed, HTTPStatus: http.StatusBadRequest, LatencyMs: 40},
		},
	}
	finalizeAuditVerdict(rep)
	if rep.AvgLatencyMs != 3500 || rep.AvgTTFTMs != 700 || rep.AvgTokensPerSec != 90 {
		t.Fatalf("Pelican or fast 4xx polluted core metrics: avgLat=%d avgTTFT=%d avgTPS=%.1f (want 3500, 700, 90.0)", rep.AvgLatencyMs, rep.AvgTTFTMs, rep.AvgTokensPerSec)
	}
}

func TestRunModelAuditDeterministicHTTPRejectAndRetry529(t *testing.T) {
	const secret = "sk-audit-http-reject-secret-123456"

	runWithFault := func(targetCat AuditCategory, statusCode int, includeRULER bool, hang bool) *AuditReport {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			prompt, _ := body["input"].(string)
			ans, tool, _ := solveMockPrompt(prompt)
			isTarget := (targetCat == AuditCatToolCall && tool != nil) ||
				(targetCat == AuditCatRULER && strings.Contains(prompt, "IMPORTANT ASSIGNMENT:"))
			if isTarget {
				if hang {
					// Simulate network/connection drop via hijacked EOF (HTTPStatus == 0).
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
							return
						}
					}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(statusCode)
				_, _ = fmt.Fprintf(w, `{"error":{"message":"upstream rejected capability with %d"}}`, statusCode)
				return
			}
			writeMockOpenAIResp(w, ans, tool)
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:           provider.ProtocolOpenAIResponses,
			BaseURL:            srv.URL + "/v1",
			APIKey:             secret,
			Model:              "gpt-5.4-codex",
			IncludeLongContext: includeRULER,
			Concurrency:        2,
			HTTPClient:         srv.Client(),
			Retry429BaseWait:   5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("RunModelAudit failed: %v", err)
		}
		return rep
	}

	// 1. ToolCall receiving HTTP 400 / 422 / 501 must become ItemStatusFailed -> ToolProtocolBroken + VerdictWateredDown (never 100/100 VerdictPass).
	for _, code := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusNotImplemented} {
		t.Run(fmt.Sprintf("tool_call_http_%d_watered_down", code), func(t *testing.T) {
			rep := runWithFault(AuditCatToolCall, code, false, false)
			var toolItem *AuditItemResult
			for i := range rep.Items {
				if rep.Items[i].Category == AuditCatToolCall {
					toolItem = &rep.Items[i]
					break
				}
			}
			if toolItem == nil || toolItem.Status != ItemStatusFailed || toolItem.Score != 0 || toolItem.HTTPStatus != code || toolItem.ErrorMessage == "" {
				t.Fatalf("unexpected tool item for HTTP %d: %+v", code, toolItem)
			}
			if !rep.ToolProtocolBroken || rep.Verdict != VerdictWateredDown || rep.Score >= 100 {
				t.Fatalf("HTTP %d on ToolCall bypassed audit: verdict=%s score=%d broken=%v", code, rep.Verdict, rep.Score, rep.ToolProtocolBroken)
			}
		})
	}

	// 2. RULER receiving HTTP 400 / 413 / 422 must become ItemStatusFailed -> LongContextStatus == ItemStatusFailed + VerdictWateredDown.
	for _, code := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity} {
		t.Run(fmt.Sprintf("ruler_http_%d_watered_down", code), func(t *testing.T) {
			rep := runWithFault(AuditCatRULER, code, true, false)
			var rulerItem *AuditItemResult
			for i := range rep.Items {
				if rep.Items[i].Category == AuditCatRULER {
					rulerItem = &rep.Items[i]
					break
				}
			}
			if rulerItem == nil || rulerItem.Status != ItemStatusFailed || rulerItem.Score != 0 || rulerItem.HTTPStatus != code || rulerItem.ErrorMessage == "" {
				t.Fatalf("unexpected RULER item for HTTP %d: %+v", code, rulerItem)
			}
			if rep.LongContextStatus != ItemStatusFailed || rep.Verdict != VerdictWateredDown {
				t.Fatalf("HTTP %d on RULER bypassed audit: verdict=%s rulerStatus=%s", code, rep.Verdict, rep.LongContextStatus)
			}
		})
	}

	// 3. Transient/infra failures (408, 429, 500, network drop) on ToolCall must stay ItemStatusError (no false watered_down).
	for _, tc := range []struct {
		name string
		code int
		hang bool
	}{
		{"tool_call_http_408", http.StatusRequestTimeout, false},
		{"tool_call_http_429", http.StatusTooManyRequests, false},
		{"tool_call_http_500", http.StatusInternalServerError, false},
		{"tool_call_network_drop", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := runWithFault(AuditCatToolCall, tc.code, false, tc.hang)
			var toolItem *AuditItemResult
			for i := range rep.Items {
				if rep.Items[i].Category == AuditCatToolCall {
					toolItem = &rep.Items[i]
					break
				}
			}
			if toolItem == nil || toolItem.Status != ItemStatusError {
				t.Fatalf("%s expected ItemStatusError, got %+v", tc.name, toolItem)
			}
			if rep.ToolProtocolBroken || rep.Verdict == VerdictWateredDown {
				t.Fatalf("%s falsely marked watered_down: verdict=%s broken=%v", tc.name, rep.Verdict, rep.ToolProtocolBroken)
			}
		})
	}

	// 4. HTTP 529 (Anthropic overloaded) must trigger rate-limit backoff retry and recover on second attempt.
	t.Run("http_529_triggers_backoff_retry", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			prompt, _ := body["input"].(string)
			ans, tool, _ := solveMockPrompt(prompt)
			if tool != nil && attempts.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(529)
				_, _ = w.Write([]byte(`{"error":{"type":"overloaded_error","message":"Overloaded"}}`))
				return
			}
			writeMockOpenAIResp(w, ans, tool)
		}))
		defer srv.Close()

		rep, err := RunModelAudit(context.Background(), AuditRunOptions{
			Protocol:         provider.ProtocolOpenAIResponses,
			BaseURL:          srv.URL + "/v1",
			APIKey:           secret,
			Model:            "gpt-5.4-codex",
			Concurrency:      2,
			HTTPClient:       srv.Client(),
			Retry429BaseWait: 5 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("RunModelAudit(529 retry) failed: %v", err)
		}
		if attempts.Load() != 2 || rep.Verdict != VerdictPass || rep.Score != 100 {
			t.Fatalf("expected HTTP 529 to retry once and pass: attempts=%d verdict=%s score=%d", attempts.Load(), rep.Verdict, rep.Score)
		}
	})
}
