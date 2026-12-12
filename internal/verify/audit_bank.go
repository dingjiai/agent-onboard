package verify

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
)

// AuditCategory identifies the benchmark family of an audit question.
type AuditCategory string

const (
	AuditCatLiveBench AuditCategory = "livebench"
	AuditCatIFEval    AuditCategory = "ifeval"
	AuditCatGSM       AuditCategory = "gsm_symbolic"
	AuditCatToolCall  AuditCategory = "tool_call"
	AuditCatRULER     AuditCategory = "ruler_32k"
	AuditCatPelican   AuditCategory = "pelican_svg"

	SourceLiveBench = "LiveBench (arXiv:2406.19314)"
	SourceIFEval    = "Google IFEval (arXiv:2311.07911)"
	SourceGSM       = "Apple GSM-Symbolic (arXiv:2410.05229)"
	SourceRULER     = "NVIDIA RULER (arXiv:2404.06654)"
	SourceToolCall  = "Agent Native Tool-Call Probe"
	SourcePelican   = "Simon Willison pelican-bicycle"

	answerTagInstruction = "\n\nPut your final answer inside <answer>...</answer> tags with no extra words inside the tags."
	pelicanPrompt        = "Generate an SVG of a pelican riding a bicycle. Return only valid <svg>...</svg> markup without explanation or markdown fences."
	gsmTemplateCount     = 6
)

// AuditConstraint defines one deterministic IFEval constraint checked by Go stdlib.
type AuditConstraint struct {
	Type     string   `json:"type"`
	Min      int      `json:"min,omitempty"`
	Max      int      `json:"max,omitempty"`
	Count    int      `json:"count,omitempty"`
	Text     string   `json:"text,omitempty"`
	Words    []string `json:"words,omitempty"`
	ExactKey bool     `json:"exact_key,omitempty"`
}

// AuditToolExpectation defines the expected native tool call name and typed fields.
type AuditToolExpectation struct {
	ToolName string         `json:"tool_name"`
	Expected map[string]any `json:"expected"`
}

// AuditQuestion is a single self-contained local benchmark task.
type AuditQuestion struct {
	ID              string                `json:"id"`
	Category        AuditCategory         `json:"category"`
	Source          string                `json:"source"`
	TitleZH         string                `json:"title_zh,omitempty"`
	TitleEN         string                `json:"title_en,omitempty"`
	Prompt          string                `json:"prompt,omitempty"`
	PromptPreview   string                `json:"prompt_preview"`
	GroundTruth     string                `json:"ground_truth"`
	Weight          float64               `json:"weight"`
	Scored          bool                  `json:"scored"`
	MaxOutputTokens int                   `json:"max_output_tokens"`
	Constraints     []AuditConstraint     `json:"constraints,omitempty"`
	ToolSpec        *AuditToolExpectation `json:"tool_spec,omitempty"`
}

//go:embed audit_bank.json
var auditBankJSON []byte

var (
	liveBenchBank []AuditQuestion
	ifEvalBank    []AuditQuestion
	gsmNames      = []string{"Liam", "Maya", "Noah", "Nora", "Owen", "Priya", "Lucas", "Hana", "Mateo", "Zoe", "Ethan", "Chloe"}
	gsmItems      = []string{"routers", "keyboards", "sensors", "batteries", "monitors", "cables", "adapters", "drives"}
	gsmFruits     = []string{"pears", "apples", "oranges", "peaches", "plums", "mangoes"}
	rulerFiller   = []string{
		"The archival ledger records routine atmospheric measurements collected across coastal weather stations during calm seasonal transitions.",
		"Engineers reviewed quarterly telemetry snapshots from distributed storage clusters to confirm checksum stability across replicated volumes.",
		"Municipal librarians cataloged historical maritime charts and restored parchment indexes inside climate-controlled reading vaults.",
		"Botanical researchers documented alpine meadow growth patterns while calibrating optical soil moisture instruments along eastern ridges.",
		"Transit planners compared commuter ferry departure intervals against tidal tables to smooth evening boarding queues at Pier Four.",
		"Acoustic technicians mapped reverberation decay curves inside renovated concert halls using calibrated omnidirectional microphones.",
		"Geologists examined sedimentary core samples extracted from dry lakebeds to refine regional mineral density reference tables.",
		"Astronomers synchronized dome shutter schedules with clear-sky forecasts before beginning wide-field photometric calibration exposures.",
	}
)

func init() {
	var bank struct {
		LiveBench []AuditQuestion `json:"livebench"`
		IFEval    []AuditQuestion `json:"ifeval"`
	}
	if err := json.Unmarshal(auditBankJSON, &bank); err != nil {
		panic("verify: corrupt embedded audit_bank.json: " + err.Error())
	}
	for i := range bank.LiveBench {
		q := &bank.LiveBench[i]
		q.Category, q.Source, q.Scored, q.MaxOutputTokens = AuditCatLiveBench, SourceLiveBench, true, 6144
		q.Prompt += answerTagInstruction
		q.PromptPreview = q.Prompt
	}
	for i := range bank.IFEval {
		q := &bank.IFEval[i]
		q.Category, q.Source, q.Scored, q.MaxOutputTokens, q.PromptPreview = AuditCatIFEval, SourceIFEval, true, 2048, q.Prompt
	}
	liveBenchBank, ifEvalBank = bank.LiveBench, bank.IFEval
}

func cryptoRandInt(minVal, maxVal int) int {
	if maxVal <= minVal {
		return minVal
	}
	if n, err := rand.Int(rand.Reader, big.NewInt(int64(maxVal-minVal+1))); err == nil {
		return minVal + int(n.Int64())
	}
	return minVal
}

func pickStr(items []string) string { return items[cryptoRandInt(0, len(items)-1)] }

func pickDistinctIndices(n, count int, exclude map[int]bool) []int {
	avail := make([]int, 0, n)
	for i := 0; i < n; i++ {
		if !exclude[i] {
			avail = append(avail, i)
		}
	}
	for i := len(avail) - 1; i > 0; i-- {
		j := cryptoRandInt(0, i)
		avail[i], avail[j] = avail[j], avail[i]
	}
	return avail[:min(count, len(avail))]
}

// generateGSMSymbolic synthesizes a fresh Apple GSM-Symbolic NoOp reasoning task via crypto/rand.
func generateGSMSymbolic(templateIdx int) AuditQuestion {
	if templateIdx < 0 || templateIdx >= gsmTemplateCount {
		templateIdx = cryptoRandInt(0, gsmTemplateCount-1)
	}
	name, prompt, answer := pickStr(gsmNames), "", 0
	switch templateIdx {
	case 0:
		item := pickStr(gsmItems)
		start, shipped, arrived := cryptoRandInt(48, 125), cryptoRandInt(14, 38), cryptoRandInt(12, 45)
		trucks, perTruck, damaged, noop := cryptoRandInt(3, 7), cryptoRandInt(11, 24), cryptoRandInt(5, 19), cryptoRandInt(7, 29)
		answer = start - shipped + arrived + trucks*perTruck - damaged
		prompt = fmt.Sprintf("%s manages a storage depot that starts the week with %d boxes of %s. On Monday, %d boxes are shipped to customers and %d new boxes arrive from the factory. Notably, %d of the boxes in the depot carry blue inspection stickers that cost $2 each. On Tuesday, %d delivery vans each drop off %d more boxes, while %d water-damaged boxes are removed from inventory. How many boxes of %s remain in the depot at the end of Tuesday? Give a single integer.%s",
			name, start, item, shipped, arrived, noop, trucks, perTruck, damaged, item, answerTagInstruction)
	case 1:
		n1, p1, n2, p2, fee, noop := cryptoRandInt(12, 34), cryptoRandInt(4, 9), cryptoRandInt(9, 26), cryptoRandInt(6, 13), cryptoRandInt(25, 85), cryptoRandInt(150, 450)
		answer = n1*p1 + n2*p2 - fee
		prompt = fmt.Sprintf("%s runs a neighborhood bakery. This morning they bake %d loaves of sourdough priced at $%d each and %d berry tarts priced at $%d each. They also store %d grams of spare cinnamon in the pantry for next week's recipes, which is not sold today. Every loaf and tart baked this morning is sold, and %s pays $%d for packaging supplies. What is %s's net revenue in dollars after subtracting packaging supplies? Give a single integer.%s",
			name, n1, p1, n2, p2, noop, name, fee, name, answerTagInstruction)
	case 2:
		p1, d1, p2, d2, rem, noop := cryptoRandInt(18, 36), cryptoRandInt(3, 6), cryptoRandInt(14, 29), cryptoRandInt(2, 5), cryptoRandInt(37, 145), cryptoRandInt(12, 48)
		answer = rem
		prompt = fmt.Sprintf("%s is reading a %d-page technical handbook. For the first %d days, %s reads %d pages per day. For the next %d days, %s reads %d pages per day. The handbook also includes %d full-page diagrams and was printed in 2022. How many pages of the handbook remain unread? Give a single integer.%s",
			name, p1*d1+p2*d2+rem, d1, name, p1, d2, name, p2, noop, answerTagInstruction)
	case 3:
		offline, onlineBase := cryptoRandInt(3, 8), cryptoRandInt(6, 15)
		nodes, cores, added, newCores, noop := offline+onlineBase, cryptoRandInt(8, 24), cryptoRandInt(2, 6), cryptoRandInt(12, 32), cryptoRandInt(35, 95)
		answer = (nodes-offline)*cores + added*newCores
		prompt = fmt.Sprintf("A compute cluster starts with %d identical servers, each running %d worker processes. During maintenance, %d servers are taken offline. Meanwhile, %d newer servers are brought online, each running %d worker processes. The server room cooling unit draws %d kilowatts and keeps the aisle at 21 degrees Celsius. How many worker processes are running in total after these changes? Give a single integer.%s",
			nodes, cores, offline, added, newCores, noop, answerTagInstruction)
	case 4:
		s1, h1, s2, h2, noopBreak, noopSnack := cryptoRandInt(52, 88), cryptoRandInt(2, 5), cryptoRandInt(44, 78), cryptoRandInt(2, 4), cryptoRandInt(20, 55), cryptoRandInt(8, 19)
		answer = s1*h1 + s2*h2
		prompt = fmt.Sprintf("%s drives between two cities in two legs. On the first leg, %s drives at a constant speed of %d km/h for %d hours. %s then stops for a %d-minute coffee break and spends $%d on lunch. On the second leg, %s drives at a constant speed of %d km/h for %d hours to reach the destination. What is the total distance in kilometers that %s drove? Give a single integer.%s",
			name, name, s1, h1, name, noopBreak, noopSnack, name, s2, h2, name, answerTagInstruction)
	default:
		fruit := pickStr(gsmFruits)
		crateSize, k, baskets, noop := cryptoRandInt(6, 12), cryptoRandInt(2, 4), cryptoRandInt(5, 11), cryptoRandInt(9, 24)
		givenCrates := cryptoRandInt(1, min(5, baskets*k-3))
		answer = baskets*k - givenCrates
		prompt = fmt.Sprintf("%s harvests %d baskets of %s, with %d %s in every basket. %s gives %d %s to neighbors and packs all remaining %s evenly into crates holding %d %s each. The orchard contains %d rows of trees that were planted in 2018. How many full crates of %s does %s pack? Give a single integer.%s",
			name, baskets, fruit, k*crateSize, fruit, name, givenCrates*crateSize, fruit, fruit, crateSize, fruit, noop, fruit, name, answerTagInstruction)
	}
	return AuditQuestion{
		ID: fmt.Sprintf("gsm_dyn_%d_%04d", templateIdx, cryptoRandInt(1000, 9999)), Category: AuditCatGSM, Source: SourceGSM,
		TitleZH: "Apple GSM-Symbolic 动态防背题推理", TitleEN: "Apple GSM-Symbolic Dynamic Reasoning",
		Prompt: prompt, PromptPreview: prompt, GroundTruth: fmt.Sprintf("%d", answer), Scored: true, MaxOutputTokens: 6144,
	}
}

func randomVarName(used map[string]bool) string {
	const L, D = "ABCDEFGHJKLMNPQRSTUVWXYZ", "23456789"
	for {
		name := fmt.Sprintf("VAR_%c%c%c%c", L[cryptoRandInt(0, len(L)-1)], D[cryptoRandInt(0, len(D)-1)], L[cryptoRandInt(0, len(L)-1)], D[cryptoRandInt(0, len(D)-1)])
		if !used[name] {
			used[name] = true
			return name
		}
	}
}

// generateRULER32K builds a ~32K-token English haystack with a 4-hop variable chain at 8%/38%/68%/92% depth.
func generateRULER32K() AuditQuestion {
	used := map[string]bool{}
	v1, v2, v3, v4 := randomVarName(used), randomVarName(used), randomVarName(used), randomVarName(used)
	initVal, addVal, mulVal, subVal := cryptoRandInt(13, 87), cryptoRandInt(11, 69), cryptoRandInt(2, 4), cryptoRandInt(7, 45)
	needles := [4]string{
		fmt.Sprintf("IMPORTANT ASSIGNMENT: %s = %d.", v1, initVal),
		fmt.Sprintf("IMPORTANT ASSIGNMENT: %s = %s + %d.", v2, v1, addVal),
		fmt.Sprintf("IMPORTANT ASSIGNMENT: %s = %s * %d.", v3, v2, mulVal),
		fmt.Sprintf("IMPORTANT ASSIGNMENT: %s = %s - %d.", v4, v3, subVal),
	}
	needlePos := map[int]string{20: needles[0], 97: needles[1], 174: needles[2], 235: needles[3]}
	header := "Read the following long archive carefully. Four variable assignments are hidden at different locations in the text. Track the exact chain of assignments and ignore all unrelated archive entries.\n\n"
	footer := fmt.Sprintf("\nBased on the hidden assignments in the archive above, compute the exact integer value of %s.%s", v4, answerTagInstruction)

	var b strings.Builder
	b.Grow(140 * 1024)
	b.WriteString(header)
	for i := 0; i < 256; i++ {
		if n, ok := needlePos[i]; ok {
			b.WriteString(n + "\n\n")
		}
		fmt.Fprintf(&b, "[Archive Log #%03d] %s %s %s %s\n\n", i+1,
			rulerFiller[(i*3)%len(rulerFiller)], rulerFiller[(i*3+1)%len(rulerFiller)],
			rulerFiller[(i*3+2)%len(rulerFiller)], rulerFiller[(i*3+3)%len(rulerFiller)])
	}
	b.WriteString(footer)
	full := b.String()
	preview := fmt.Sprintf("%s[... ~%d tokens (%d KB) RULER haystack omitted ...]\n• Depth ~8%%:  %s\n• Depth ~38%%: %s\n• Depth ~68%%: %s\n• Depth ~92%%: %s\n[... haystack continues ...]%s",
		header, (len(full)+3)/4, len(full)/1024, needles[0], needles[1], needles[2], needles[3], footer)
	return AuditQuestion{
		ID: fmt.Sprintf("ruler_32k_%04d", cryptoRandInt(1000, 9999)), Category: AuditCatRULER, Source: SourceRULER,
		TitleZH: "NVIDIA RULER 32K 长上下文多跳变量追踪", TitleEN: "NVIDIA RULER 32K Multi-Hop Variable Tracking",
		Prompt: full, PromptPreview: preview, GroundTruth: fmt.Sprintf("%d", (initVal+addVal)*mulVal-subVal), Scored: true, MaxOutputTokens: 2048,
	}
}

func buildToolCallQuestion() AuditQuestion {
	env, retries, dryRun := pickStr([]string{"staging", "production", "canary"}), cryptoRandInt(2, 7), cryptoRandInt(0, 1) == 1
	dryPhrase := "disable dry-run mode (dry_run must be false)"
	if dryRun {
		dryPhrase = "enable dry-run mode (dry_run must be true)"
	}
	prompt := fmt.Sprintf("You must invoke the provided tool `extract_deployment_spec` immediately using the exact values from this release request. Do not answer with plain text.\n\nRelease request: Deploy the checkout service to the %s environment with retry_limit set to %d, and %s.", env, retries, dryPhrase)
	return AuditQuestion{
		ID: "tool_call_native", Category: AuditCatToolCall, Source: SourceToolCall,
		TitleZH: "Agent 原生 Tool Call 协议探针", TitleEN: "Agent Native Tool-Call Protocol Probe",
		Prompt: prompt, PromptPreview: prompt, GroundTruth: fmt.Sprintf(`extract_deployment_spec(environment=%q, retry_limit=%d, dry_run=%t)`, env, retries, dryRun),
		Scored: true, Weight: 20, MaxOutputTokens: 2048,
		ToolSpec: &AuditToolExpectation{ToolName: "extract_deployment_spec", Expected: map[string]any{"environment": env, "retry_limit": retries, "dry_run": dryRun}},
	}
}

type auditDeck struct {
	Initial                        []AuditQuestion
	UsedLiveBench, UsedGSMTemplate map[int]bool
}

func buildAuditDeck(includeLongContext bool) auditDeck {
	lbIdx, ifIdx, gsmTpl := pickDistinctIndices(len(liveBenchBank), 2, nil), pickDistinctIndices(len(ifEvalBank), 2, nil), cryptoRandInt(0, gsmTemplateCount-1)
	usedLB, qs := map[int]bool{}, make([]AuditQuestion, 0, 8)
	for i, idx := range lbIdx {
		usedLB[idx] = true
		q := liveBenchBank[idx]
		q.Weight = [2]float64{18, 17}[i]
		qs = append(qs, q)
	}
	for i, idx := range ifIdx {
		q := ifEvalBank[idx]
		q.Weight = [2]float64{13, 12}[i]
		qs = append(qs, q)
	}
	gsmQ := generateGSMSymbolic(gsmTpl)
	gsmQ.Weight = 20
	qs = append(qs, gsmQ, buildToolCallQuestion())
	if includeLongContext {
		qs = append(qs, generateRULER32K())
	}
	qs = append(qs, AuditQuestion{
		ID: "pelican_svg", Category: AuditCatPelican, Source: SourcePelican,
		TitleZH: "Simon Willison 鹈鹕骑自行车 SVG（视觉验尸·不计分）", TitleEN: "Simon Willison Pelican-on-a-Bicycle SVG (Visual · Unscored)",
		Prompt: pelicanPrompt, PromptPreview: pelicanPrompt, GroundTruth: "<svg>...</svg>", MaxOutputTokens: 16384,
	})
	return auditDeck{Initial: qs, UsedLiveBench: usedLB, UsedGSMTemplate: map[int]bool{gsmTpl: true}}
}

func buildTieBreakerQuestions(usedLB, usedGSM map[int]bool) []AuditQuestion {
	var out []AuditQuestion
	if pick := pickDistinctIndices(len(liveBenchBank), 1, usedLB); len(pick) > 0 {
		q := liveBenchBank[pick[0]]
		q.Weight = 17.5
		out = append(out, q)
	}
	tpl := 0
	if pick := pickDistinctIndices(gsmTemplateCount, 1, usedGSM); len(pick) > 0 {
		tpl = pick[0]
	}
	gsmQ := generateGSMSymbolic(tpl)
	gsmQ.Weight = 20
	return append(out, gsmQ)
}
