package verify

import (
	"crypto/rand"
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
	TitleZH         string                `json:"-"`
	TitleEN         string                `json:"-"`
	Prompt          string                `json:"-"`
	PromptPreview   string                `json:"prompt_preview"`
	GroundTruth     string                `json:"ground_truth"`
	Weight          float64               `json:"weight"`
	Scored          bool                  `json:"scored"`
	MaxOutputTokens int                   `json:"max_output_tokens"`
	Constraints     []AuditConstraint     `json:"constraints,omitempty"`
	ToolSpec        *AuditToolExpectation `json:"tool_spec,omitempty"`
}

const (
	answerTagInstruction = "\n\nPut your final answer inside <answer>...</answer> tags with no extra words inside the tags."
	pelicanPrompt        = "Generate an SVG of a pelican riding a bicycle. Return only valid <svg>...</svg> markup without explanation or markdown fences."
)

// liveBenchBank holds 15 mathematically/logically verified reasoning & math questions.
var liveBenchBank = []AuditQuestion{
	{
		ID:              "lb_lies_01",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 逻辑演绎（真假话链）",
		TitleEN:         "LiveBench Reasoning (Web of Lies Chain)",
		Prompt:          "Seven people make statements where each person either always tells the truth or always lies:\n1. Alice always tells the truth.\n2. Bob says Alice lies.\n3. Clara says Bob lies.\n4. David says Clara tells the truth.\n5. Elena says David lies.\n6. Frank says Elena lies.\n7. Grace says Frank lies.\n\nDetermine whether Clara, Elena, and Grace tell the truth. Give your answer as three comma-separated words (each 'yes' or 'no') in order Clara, Elena, Grace." + answerTagInstruction,
		GroundTruth:     "yes, no, no",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_lies_02",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 逻辑演绎（真假人数约束）",
		TitleEN:         "LiveBench Reasoning (Truth-Teller Constraint)",
		Prompt:          "Exactly two of the four people (A, B, C, D) always tell the truth, and the other two always lie.\n- A says: \"B tells the truth.\"\n- B says: \"C lies.\"\n- C says: \"A and D both lie.\"\n- D says: \"A lies.\"\n\nWhich two people tell the truth? Give their uppercase letters in alphabetical order separated by a comma (for example: A, C)." + answerTagInstruction,
		GroundTruth:     "A, B",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_spatial_01",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 空间推理（三维骰子翻滚）",
		TitleEN:         "LiveBench Spatial (3D Die Rolling)",
		Prompt:          "A standard six-sided die has opposite faces summing to 7 (1 opposite 6, 2 opposite 5, 3 opposite 4). Initially, the die rests on a flat table with 1 on the TOP face, 2 on the SOUTH (front) face, and 3 on the EAST (right) face.\nThe die is rolled 90 degrees four times in sequence:\n1. Roll EAST (the top face moves to the east face).\n2. Roll NORTH (the south face moves to the top face).\n3. Roll WEST (the top face moves to the west face).\n4. Roll SOUTH (the north face moves to the top face).\n\nWhat number is on the TOP face after all four rolls? Give a single integer." + answerTagInstruction,
		GroundTruth:     "4",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_spatial_02",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 空间推理（相对转向导航）",
		TitleEN:         "LiveBench Spatial (Relative Grid Navigation)",
		Prompt:          "A robot starts at coordinates (0, 0) on an infinite grid facing North (+y). Execute these steps in order:\n1. Move forward 5 units.\n2. Turn right 90 degrees and move forward 3 units.\n3. Turn right 90 degrees and move forward 2 units.\n4. Turn left 90 degrees and move forward 4 units.\n5. Turn left 90 degrees and move forward 6 units.\n6. Turn left 90 degrees and move forward 10 units.\n7. Turn left 90 degrees and move forward 5 units.\n\nWhat is the robot's Manhattan distance |x| + |y| from (0, 0) at the end? Give a single integer." + answerTagInstruction,
		GroundTruth:     "7",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_order_01",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 逻辑排序（座位约束）",
		TitleEN:         "LiveBench Logic (Seating Permutation)",
		Prompt:          "Five engineers (A, B, C, D, E) sit in a row of seats numbered 1 to 5 from left to right.\n- C sits immediately to the left of A.\n- B is not at either end (seat 1 or seat 5) and sits somewhere to the left of C.\n- D sits at seat 5.\n- E sits immediately to the left of B.\n\nWrite the seating order from seat 1 to seat 5 as five uppercase letters separated by commas." + answerTagInstruction,
		GroundTruth:     "E, B, C, A, D",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_order_02",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 逻辑排序（五日任务排期）",
		TitleEN:         "LiveBench Logic (Weekday Scheduling)",
		Prompt:          "Five tasks (P, Q, R, S, T) are scheduled one per day from Day 1 (Monday) to Day 5 (Friday).\n- P is scheduled on the day immediately after Q.\n- T is scheduled exactly two days after R.\n- S is scheduled strictly between R and T.\n- Q is scheduled earlier than S, and T is scheduled on a later day than P.\n\nList the tasks from Day 1 to Day 5 as five uppercase letters separated by commas." + answerTagInstruction,
		GroundTruth:     "Q, P, R, S, T",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_math_01",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 竞赛数学（同余方程组）",
		TitleEN:         "LiveBench Math (Chinese Remainder Theorem)",
		Prompt:          "Find the smallest positive integer n that satisfies all three congruences:\n- n mod 5 = 3\n- n mod 7 = 4\n- n mod 9 = 2\n\nGive the exact integer n." + answerTagInstruction,
		GroundTruth:     "263",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_math_02",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 组合数学（容斥计数）",
		TitleEN:         "LiveBench Math (Inclusion-Exclusion)",
		Prompt:          "How many integers from 1 to 500 (inclusive) are divisible by 3 or 5, but NOT divisible by 7? Give the exact integer." + answerTagInstruction,
		GroundTruth:     "200",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_math_03",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 数列递推（二阶非齐次）",
		TitleEN:         "LiveBench Math (Recurrence Sequence)",
		Prompt:          "A sequence is defined by a_1 = 2, a_2 = 5, and for every integer n >= 3:\n  a_n = 2 * a_{n-1} - a_{n-2} + 3\n\nCompute the exact value of a_10." + answerTagInstruction,
		GroundTruth:     "137",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_math_04",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 数论（阶乘末尾零）",
		TitleEN:         "LiveBench Math (Factorial Trailing Zeros)",
		Prompt:          "How many trailing zeros does 137! (the factorial of 137) have when written in base 10? Give the exact integer." + answerTagInstruction,
		GroundTruth:     "33",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_math_05",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 数论（约数个数）",
		TitleEN:         "LiveBench Math (Positive Divisor Count)",
		Prompt:          "How many positive integer divisors does N = 12^3 * 15^2 have? Give the exact integer." + answerTagInstruction,
		GroundTruth:     "126",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_math_06",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 组合路径（障碍网格计数）",
		TitleEN:         "LiveBench Math (Blocked Grid Paths)",
		Prompt:          "A robot walks along grid lines from (0, 0) to (5, 4), taking only steps Right (+1, 0) or Up (0, +1). How many distinct shortest paths do NOT pass through the blocked intersection (2, 2)? Give the exact integer." + answerTagInstruction,
		GroundTruth:     "66",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_logic_01",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 进制换算与求值",
		TitleEN:         "LiveBench Reasoning (Multi-Base Arithmetic)",
		Prompt:          "Convert the base-7 integer 354_7 and the base-5 integer 243_5 to base 10, then compute their sum in base 10. Give the exact integer." + answerTagInstruction,
		GroundTruth:     "259",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_logic_02",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 代码执行状态追踪",
		TitleEN:         "LiveBench Reasoning (Loop State Trace)",
		Prompt:          "Trace the following pseudocode carefully and compute the final integer value of acc:\n\nacc = 1\nfor i from 1 to 6:\n    if i is even:\n        acc = acc * 2 - i\n    else:\n        acc = acc + i * i\n\nGive the exact final value of acc." + answerTagInstruction,
		GroundTruth:     "80",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
	{
		ID:              "lb_logic_03",
		Category:        AuditCatLiveBench,
		Source:          SourceLiveBench,
		TitleZH:         "LiveBench 数论（高次模幂）",
		TitleEN:         "LiveBench Math (Modular Exponentiation)",
		Prompt:          "Compute the exact remainder when 5^43 is divided by 13. Give a single integer between 0 and 12." + answerTagInstruction,
		GroundTruth:     "8",
		Scored:          true,
		MaxOutputTokens: 6144,
	},
}

// ifEvalBank holds 12 multi-constraint IFEval tasks with 100% deterministic Go stdlib verification.
var ifEvalBank = []AuditQuestion{
	{
		ID:              "if_01",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（纯小写 JSON 严格键名）",
		TitleEN:         "IFEval Multi-Constraint (Lowercase Strict JSON)",
		Prompt:          "Return a single valid JSON object describing a healthy payment microservice. Follow ALL constraints strictly:\n1. Output ONLY raw JSON with no markdown code fences and no extra text.\n2. The JSON object must contain ONLY these exact 4 keys: service, region, healthy, latency_ms.\n3. Use strictly lowercase letters throughout the entire response (no uppercase A-Z letters anywhere).\n4. Do not include any of these forbidden words: error, failed, down.",
		GroundTruth:     "JSON{service,region,healthy,latency_ms} + lowercase + no(error,failed,down)",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "json_object"},
			{Type: "json_required_keys", Words: []string{"service", "region", "healthy", "latency_ms"}, ExactKey: true},
			{Type: "lowercase_only"},
			{Type: "forbidden_words", Words: []string{"error", "failed", "down"}},
		},
	},
	{
		ID:              "if_02",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（禁逗号 + 词数区间 + 尾句）",
		TitleEN:         "IFEval Multi-Constraint (No Comma + Word Range + Ending)",
		Prompt:          "Write a brief explanation of how version control helps software teams collaborate. Follow ALL constraints strictly:\n1. Do not use any commas anywhere in your response.\n2. Your response must contain between 45 and 70 words (inclusive).\n3. Do not use any of these forbidden words: cloud, server, network.\n4. End your response with the exact sentence: End of summary.",
		GroundTruth:     "no_comma + words[45..70] + no(cloud,server,network) + end('End of summary.')",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "no_comma"},
			{Type: "word_count_range", Min: 45, Max: 70},
			{Type: "forbidden_words", Words: []string{"cloud", "server", "network"}},
			{Type: "end_phrase", Text: "End of summary."},
		},
	},
	{
		ID:              "if_03",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（4 条无数字无逗号清单）",
		TitleEN:         "IFEval Multi-Constraint (4 Bullets + No Digits/Commas)",
		Prompt:          "Explain four backend performance optimization practices. Follow ALL constraints strictly:\n1. Output exactly 4 markdown bullet items (each line starting with '- ').\n2. Do not use any commas anywhere.\n3. Do not use any digits (0-9) anywhere.\n4. Include all three required words: cache, index, queue.",
		GroundTruth:     "bullets=4 + no_comma + no_digits + keywords(cache,index,queue)",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "bullet_count", Count: 4},
			{Type: "no_comma"},
			{Type: "no_digits"},
			{Type: "required_keywords", Words: []string{"cache", "index", "queue"}},
		},
	},
	{
		ID:              "if_04",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（全小写 + 无逗号 + 词数 + 尾词）",
		TitleEN:         "IFEval Multi-Constraint (Lowercase + No Comma + Word Range)",
		Prompt:          "Describe why automated unit tests save engineering time. Follow ALL constraints strictly:\n1. Use strictly lowercase letters (zero uppercase A-Z letters in the entire response).\n2. Do not use any commas.\n3. Keep the total word count between 35 and 60 words (inclusive).\n4. End the response with the exact word: done.",
		GroundTruth:     "lowercase + no_comma + words[35..60] + end('done.')",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "lowercase_only"},
			{Type: "no_comma"},
			{Type: "word_count_range", Min: 35, Max: 60},
			{Type: "end_phrase", Text: "done."},
		},
	},
	{
		ID:              "if_05",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（JSON 编程语言档案 + 禁词）",
		TitleEN:         "IFEval Multi-Constraint (JSON Language Profile)",
		Prompt:          "Return a single valid JSON object describing the Go programming language. Follow ALL constraints strictly:\n1. Output ONLY raw JSON with no markdown fences and no surrounding prose.\n2. Include ONLY these exact 4 keys: language, paradigm, year, strengths.\n3. Include the word 'concurrency' somewhere in the JSON values.\n4. Do not mention either of these forbidden words: python, java.",
		GroundTruth:     "JSON{language,paradigm,year,strengths} + keyword(concurrency) + no(python,java)",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "json_object"},
			{Type: "json_required_keys", Words: []string{"language", "paradigm", "year", "strengths"}, ExactKey: true},
			{Type: "required_keywords", Words: []string{"concurrency"}},
			{Type: "forbidden_words", Words: []string{"python", "java"}},
		},
	},
	{
		ID:              "if_06",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（精确 5 行 + 首尾句式 + 禁数字）",
		TitleEN:         "IFEval Multi-Constraint (Exact 5 Lines + Start/End)",
		Prompt:          "Write a short release readiness note for a desktop utility. Follow ALL constraints strictly:\n1. Output exactly 5 non-empty lines.\n2. Start the response with the exact text: Report:\n3. End the response with the exact text: Approved.\n4. Do not use any digits (0-9) anywhere in the response.",
		GroundTruth:     "lines=5 + start('Report:') + end('Approved.') + no_digits",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "exact_line_count", Count: 5},
			{Type: "start_phrase", Text: "Report:"},
			{Type: "end_phrase", Text: "Approved."},
			{Type: "no_digits"},
		},
	},
	{
		ID:              "if_07",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（三段分隔 + 大写词数 + 禁连接词）",
		TitleEN:         "IFEval Multi-Constraint (3 Sections + All-Caps + Forbidden)",
		Prompt:          "Explain how databases ensure reliability across three short sections. Follow ALL constraints strictly:\n1. Write exactly 3 sections separated by a line containing only '***'.\n2. Keep the total word count between 60 and 100 words (inclusive).\n3. Include at least 3 all-uppercase words of length 2 or more (for example: SQL, ACID, WAL, CPU).\n4. Do not use any of these forbidden words: however, therefore, moreover.",
		GroundTruth:     "sections(***)=3 + words[60..100] + allcaps>=3 + no(however,therefore,moreover)",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "section_divider_count", Count: 3, Text: "***"},
			{Type: "word_count_range", Min: 60, Max: 100},
			{Type: "uppercase_word_min", Count: 3},
			{Type: "forbidden_words", Words: []string{"however", "therefore", "moreover"}},
		},
	},
	{
		ID:              "if_08",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（全小写 3 条目 + 禁词 + 词数）",
		TitleEN:         "IFEval Multi-Constraint (3 Lowercase Bullets + Word Range)",
		Prompt:          "List three habits of disciplined code reviewers. Follow ALL constraints strictly:\n1. Output exactly 3 markdown bullet items (each line starting with '- ').\n2. Use strictly lowercase letters throughout (zero uppercase A-Z characters).\n3. Keep the total word count between 30 and 55 words (inclusive).\n4. Do not use any of these forbidden words: fast, easy, simple.",
		GroundTruth:     "bullets=3 + lowercase + words[30..55] + no(fast,easy,simple)",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "bullet_count", Count: 3},
			{Type: "lowercase_only"},
			{Type: "word_count_range", Min: 30, Max: 55},
			{Type: "forbidden_words", Words: []string{"fast", "easy", "simple"}},
		},
	},
	{
		ID:              "if_09",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（5 条部署核对清单 + 无逗号）",
		TitleEN:         "IFEval Multi-Constraint (5-Item Deployment Checklist)",
		Prompt:          "Create a pre-deployment safety checklist. Follow ALL constraints strictly:\n1. Start the response with the exact text: Checklist:\n2. Include exactly 5 markdown bullet lines (each starting with '- ').\n3. Do not use any commas anywhere.\n4. Include both required words: backup, rollback.",
		GroundTruth:     "start('Checklist:') + bullets=5 + no_comma + keywords(backup,rollback)",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "start_phrase", Text: "Checklist:"},
			{Type: "bullet_count", Count: 5},
			{Type: "no_comma"},
			{Type: "required_keywords", Words: []string{"backup", "rollback"}},
		},
	},
	{
		ID:              "if_10",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（无数字 JSON 指南 + 必含词）",
		TitleEN:         "IFEval Multi-Constraint (Digit-Free JSON Guide)",
		Prompt:          "Return a single valid JSON object describing a beginner guide to HTTPS encryption. Follow ALL constraints strictly:\n1. Output ONLY raw JSON with no markdown code fences and no extra text.\n2. Include ONLY these exact 4 keys: title, category, summary, audience.\n3. Do not use any digits (0-9) anywhere in the response.\n4. Include the word 'security' and do not use the forbidden words: ai, model.",
		GroundTruth:     "JSON{title,category,summary,audience} + no_digits + keyword(security) + no(ai,model)",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "json_object"},
			{Type: "json_required_keys", Words: []string{"title", "category", "summary", "audience"}, ExactKey: true},
			{Type: "no_digits"},
			{Type: "required_keywords", Words: []string{"security"}},
			{Type: "forbidden_words", Words: []string{"ai", "model"}},
		},
	},
	{
		ID:              "if_11",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（4 行全小写无数字无逗号诗节）",
		TitleEN:         "IFEval Multi-Constraint (4-Line Lowercase No-Digit/Comma)",
		Prompt:          "Write a four-line poem about autumn rain over a quiet harbor. Follow ALL constraints strictly:\n1. Output exactly 4 non-empty lines.\n2. Use strictly lowercase letters (zero uppercase A-Z letters).\n3. Do not use any commas.\n4. Do not use any digits (0-9).",
		GroundTruth:     "lines=4 + lowercase + no_comma + no_digits",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "exact_line_count", Count: 4},
			{Type: "lowercase_only"},
			{Type: "no_comma"},
			{Type: "no_digits"},
		},
	},
	{
		ID:              "if_12",
		Category:        AuditCatIFEval,
		Source:          SourceIFEval,
		TitleZH:         "IFEval 复合指令（词数 + 4 个大写词 + 禁词 + 尾句）",
		TitleEN:         "IFEval Multi-Constraint (Word Range + 4 All-Caps + Ending)",
		Prompt:          "Summarize how modern browsers secure web requests. Follow ALL constraints strictly:\n1. Keep the total word count between 40 and 65 words (inclusive).\n2. Include at least 4 all-uppercase words of length 2 or more (for example: TLS, DNS, HTTP, CORS, CSP).\n3. Do not use any of these forbidden words: very, really, actually.\n4. End your response with the exact sentence: All checks complete.",
		GroundTruth:     "words[40..65] + allcaps>=4 + no(very,really,actually) + end('All checks complete.')",
		Scored:          true,
		MaxOutputTokens: 2048,
		Constraints: []AuditConstraint{
			{Type: "word_count_range", Min: 40, Max: 65},
			{Type: "uppercase_word_min", Count: 4},
			{Type: "forbidden_words", Words: []string{"very", "really", "actually"}},
			{Type: "end_phrase", Text: "All checks complete."},
		},
	},
}

func cryptoRandInt(minVal, maxVal int) int {
	if maxVal <= minVal {
		return minVal
	}
	span := int64(maxVal - minVal + 1)
	n, err := rand.Int(rand.Reader, big.NewInt(span))
	if err != nil {
		return minVal
	}
	return minVal + int(n.Int64())
}

func pickRandomString(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return items[cryptoRandInt(0, len(items)-1)]
}

// pickDistinctIndices selects count distinct indices in [0, n) using crypto/rand,
// excluding any index present in exclude.
func pickDistinctIndices(n, count int, exclude map[int]bool) []int {
	avail := make([]int, 0, n)
	for i := 0; i < n; i++ {
		if !exclude[i] {
			avail = append(avail, i)
		}
	}
	// Fisher-Yates shuffle with crypto/rand.
	for i := len(avail) - 1; i > 0; i-- {
		j := cryptoRandInt(0, i)
		avail[i], avail[j] = avail[j], avail[i]
	}
	if count > len(avail) {
		count = len(avail)
	}
	return avail[:count]
}

const gsmTemplateCount = 6

var (
	gsmNames  = []string{"Liam", "Maya", "Noah", "Nora", "Owen", "Priya", "Lucas", "Hana", "Mateo", "Zoe", "Ethan", "Chloe"}
	gsmItems  = []string{"routers", "keyboards", "sensors", "batteries", "monitors", "cables", "adapters", "drives"}
	gsmFruits = []string{"pears", "apples", "oranges", "peaches", "plums", "mangoes"}
)

// generateGSMSymbolic creates a fresh Apple GSM-Symbolic NoOp arithmetic reasoning question
// using crypto/rand so relay gateways cannot serve cached answers.
func generateGSMSymbolic(templateIdx int) AuditQuestion {
	if templateIdx < 0 || templateIdx >= gsmTemplateCount {
		templateIdx = cryptoRandInt(0, gsmTemplateCount-1)
	}
	name := pickRandomString(gsmNames)
	var (
		prompt string
		answer int
	)

	switch templateIdx {
	case 0:
		item := pickRandomString(gsmItems)
		start := cryptoRandInt(48, 125)
		shipped := cryptoRandInt(14, 38)
		arrived := cryptoRandInt(12, 45)
		noopBlue := cryptoRandInt(7, 29)
		trucks := cryptoRandInt(3, 7)
		perTruck := cryptoRandInt(11, 24)
		damaged := cryptoRandInt(5, 19)
		answer = start - shipped + arrived + trucks*perTruck - damaged
		prompt = fmt.Sprintf(
			"%s manages a storage depot that starts the week with %d boxes of %s. On Monday, %d boxes are shipped to customers and %d new boxes arrive from the factory. Notably, %d of the boxes in the depot carry blue inspection stickers that cost $2 each. On Tuesday, %d delivery vans each drop off %d more boxes, while %d water-damaged boxes are removed from inventory. How many boxes of %s remain in the depot at the end of Tuesday? Give a single integer.%s",
			name, start, item, shipped, arrived, noopBlue, trucks, perTruck, damaged, item, answerTagInstruction,
		)
	case 1:
		n1 := cryptoRandInt(12, 34)
		p1 := cryptoRandInt(4, 9)
		n2 := cryptoRandInt(9, 26)
		p2 := cryptoRandInt(6, 13)
		noopGrams := cryptoRandInt(150, 450)
		fee := cryptoRandInt(25, 85)
		answer = n1*p1 + n2*p2 - fee
		prompt = fmt.Sprintf(
			"%s runs a neighborhood bakery. This morning they bake %d loaves of sourdough priced at $%d each and %d berry tarts priced at $%d each. They also store %d grams of spare cinnamon in the pantry for next week's recipes, which is not sold today. Every loaf and tart baked this morning is sold, and %s pays $%d for packaging supplies. What is %s's net revenue in dollars after subtracting packaging supplies? Give a single integer.%s",
			name, n1, p1, n2, p2, noopGrams, name, fee, name, answerTagInstruction,
		)
	case 2:
		p1 := cryptoRandInt(18, 36)
		d1 := cryptoRandInt(3, 6)
		p2 := cryptoRandInt(14, 29)
		d2 := cryptoRandInt(2, 5)
		rem := cryptoRandInt(37, 145)
		total := p1*d1 + p2*d2 + rem
		noopIllus := cryptoRandInt(12, 48)
		answer = rem
		prompt = fmt.Sprintf(
			"%s is reading a %d-page technical handbook. For the first %d days, %s reads %d pages per day. For the next %d days, %s reads %d pages per day. The handbook also includes %d full-page diagrams and was printed in 2022. How many pages of the handbook remain unread? Give a single integer.%s",
			name, total, d1, name, p1, d2, name, p2, noopIllus, answerTagInstruction,
		)
	case 3:
		offline := cryptoRandInt(3, 8)
		onlineBase := cryptoRandInt(6, 15)
		nodes := offline + onlineBase
		cores := cryptoRandInt(8, 24)
		added := cryptoRandInt(2, 6)
		newCores := cryptoRandInt(12, 32)
		noopKW := cryptoRandInt(35, 95)
		answer = (nodes-offline)*cores + added*newCores
		prompt = fmt.Sprintf(
			"A compute cluster starts with %d identical servers, each running %d worker processes. During maintenance, %d servers are taken offline. Meanwhile, %d newer servers are brought online, each running %d worker processes. The server room cooling unit draws %d kilowatts and keeps the aisle at 21 degrees Celsius. How many worker processes are running in total after these changes? Give a single integer.%s",
			nodes, cores, offline, added, newCores, noopKW, answerTagInstruction,
		)
	case 4:
		s1 := cryptoRandInt(52, 88)
		h1 := cryptoRandInt(2, 5)
		s2 := cryptoRandInt(44, 78)
		h2 := cryptoRandInt(2, 4)
		noopBreak := cryptoRandInt(20, 55)
		noopSnack := cryptoRandInt(8, 19)
		answer = s1*h1 + s2*h2
		prompt = fmt.Sprintf(
			"%s drives between two cities in two legs. On the first leg, %s drives at a constant speed of %d km/h for %d hours. %s then stops for a %d-minute coffee break and spends $%d on lunch. On the second leg, %s drives at a constant speed of %d km/h for %d hours to reach the destination. What is the total distance in kilometers that %s drove? Give a single integer.%s",
			name, name, s1, h1, name, noopBreak, noopSnack, name, s2, h2, name, answerTagInstruction,
		)
	default:
		fruit := pickRandomString(gsmFruits)
		crateSize := cryptoRandInt(6, 12)
		k := cryptoRandInt(2, 4)
		perBasket := k * crateSize
		baskets := cryptoRandInt(5, 11)
		givenCrates := cryptoRandInt(1, baskets*k-3)
		if givenCrates > 5 {
			givenCrates = cryptoRandInt(1, 5)
		}
		given := givenCrates * crateSize
		noopRows := cryptoRandInt(9, 24)
		answer = baskets*k - givenCrates
		prompt = fmt.Sprintf(
			"%s harvests %d baskets of %s, with %d %s in every basket. %s gives %d %s to neighbors and packs all remaining %s evenly into crates holding %d %s each. The orchard contains %d rows of trees that were planted in 2018. How many full crates of %s does %s pack? Give a single integer.%s",
			name, baskets, fruit, perBasket, fruit, name, given, fruit, fruit, crateSize, fruit, noopRows, fruit, name, answerTagInstruction,
		)
	}

	return AuditQuestion{
		ID:              fmt.Sprintf("gsm_dyn_%d_%04d", templateIdx, cryptoRandInt(1000, 9999)),
		Category:        AuditCatGSM,
		Source:          SourceGSM,
		TitleZH:         "Apple GSM-Symbolic 动态防背题推理",
		TitleEN:         "Apple GSM-Symbolic Dynamic Reasoning",
		Prompt:          prompt,
		PromptPreview:   prompt,
		GroundTruth:     fmt.Sprintf("%d", answer),
		Scored:          true,
		MaxOutputTokens: 6144,
	}
}

var rulerFillerSentences = []string{
	"The archival ledger records routine atmospheric measurements collected across coastal weather stations during calm seasonal transitions.",
	"Engineers reviewed quarterly telemetry snapshots from distributed storage clusters to confirm checksum stability across replicated volumes.",
	"Municipal librarians cataloged historical maritime charts and restored parchment indexes inside climate-controlled reading vaults.",
	"Botanical researchers documented alpine meadow growth patterns while calibrating optical soil moisture instruments along eastern ridges.",
	"Transit planners compared commuter ferry departure intervals against tidal tables to smooth evening boarding queues at Pier Four.",
	"Acoustic technicians mapped reverberation decay curves inside renovated concert halls using calibrated omnidirectional microphones.",
	"Geologists examined sedimentary core samples extracted from dry lakebeds to refine regional mineral density reference tables.",
	"Astronomers synchronized dome shutter schedules with clear-sky forecasts before beginning wide-field photometric calibration exposures.",
}

func randomVarName(used map[string]bool) string {
	const letters = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	const digits = "23456789"
	for {
		name := fmt.Sprintf("VAR_%c%c%c%c",
			letters[cryptoRandInt(0, len(letters)-1)],
			digits[cryptoRandInt(0, len(digits)-1)],
			letters[cryptoRandInt(0, len(letters)-1)],
			digits[cryptoRandInt(0, len(digits)-1)],
		)
		if !used[name] {
			used[name] = true
			return name
		}
	}
}

// generateRULER32K builds a ~32,000-token (~132 KB) English haystack with a 4-hop algebraic
// variable chain buried at 8%, 38%, 68%, and 92% depth, plus a compact preview for reports.
func generateRULER32K() AuditQuestion {
	used := map[string]bool{}
	v1 := randomVarName(used)
	v2 := randomVarName(used)
	v3 := randomVarName(used)
	v4 := randomVarName(used)

	initVal := cryptoRandInt(13, 87)
	addVal := cryptoRandInt(11, 69)
	mulVal := cryptoRandInt(2, 4)
	subVal := cryptoRandInt(7, 45)
	finalVal := (initVal+addVal)*mulVal - subVal

	needles := [4]string{
		fmt.Sprintf("IMPORTANT ASSIGNMENT: %s = %d.", v1, initVal),
		fmt.Sprintf("IMPORTANT ASSIGNMENT: %s = %s + %d.", v2, v1, addVal),
		fmt.Sprintf("IMPORTANT ASSIGNMENT: %s = %s * %d.", v3, v2, mulVal),
		fmt.Sprintf("IMPORTANT ASSIGNMENT: %s = %s - %d.", v4, v3, subVal),
	}

	// Target ~132 KB of English filler (~32,000 tokens at ~4.1 chars/token).
	// Each paragraph is ~520 bytes -> 256 paragraphs ≈ 133 KB.
	const totalParagraphs = 256
	needlePos := map[int]string{
		20:  needles[0], // ~8%
		97:  needles[1], // ~38%
		174: needles[2], // ~68%
		235: needles[3], // ~92%
	}

	header := "Read the following long archive carefully. Four variable assignments are hidden at different locations in the text. Track the exact chain of assignments and ignore all unrelated archive entries.\n\n"
	footer := fmt.Sprintf("\nBased on the hidden assignments in the archive above, compute the exact integer value of %s.%s", v4, answerTagInstruction)

	var b strings.Builder
	b.Grow(140 * 1024)
	b.WriteString(header)
	for i := 0; i < totalParagraphs; i++ {
		if n, ok := needlePos[i]; ok {
			b.WriteString(n)
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "[Archive Log #%03d] ", i+1)
		for s := 0; s < 4; s++ {
			b.WriteString(rulerFillerSentences[(i*3+s)%len(rulerFillerSentences)])
			if s < 3 {
				b.WriteByte(' ')
			}
		}
		b.WriteString("\n\n")
	}
	b.WriteString(footer)

	fullPrompt := b.String()
	approxTokens := (len(fullPrompt) + 3) / 4
	preview := fmt.Sprintf(
		"%s[... ~%d tokens (%d KB) RULER haystack omitted ...]\n• Depth ~8%%:  %s\n• Depth ~38%%: %s\n• Depth ~68%%: %s\n• Depth ~92%%: %s\n[... haystack continues ...]%s",
		header,
		approxTokens,
		len(fullPrompt)/1024,
		needles[0], needles[1], needles[2], needles[3],
		footer,
	)

	return AuditQuestion{
		ID:              fmt.Sprintf("ruler_32k_%04d", cryptoRandInt(1000, 9999)),
		Category:        AuditCatRULER,
		Source:          SourceRULER,
		TitleZH:         "NVIDIA RULER 32K 长上下文多跳变量追踪",
		TitleEN:         "NVIDIA RULER 32K Multi-Hop Variable Tracking",
		Prompt:          fullPrompt,
		PromptPreview:   preview,
		GroundTruth:     fmt.Sprintf("%d", finalVal),
		Scored:          true,
		MaxOutputTokens: 2048,
	}
}

// buildToolCallQuestion returns the native tool-calling protocol verification task
// with randomized concrete parameter values so gateways cannot hardcode responses.
func buildToolCallQuestion() AuditQuestion {
	envs := []string{"staging", "production", "canary"}
	env := pickRandomString(envs)
	retries := cryptoRandInt(2, 7)
	dryRun := cryptoRandInt(0, 1) == 1

	dryRunPhrase := "disable dry-run mode (dry_run must be false)"
	if dryRun {
		dryRunPhrase = "enable dry-run mode (dry_run must be true)"
	}

	prompt := fmt.Sprintf(
		"You must invoke the provided tool `extract_deployment_spec` immediately using the exact values from this release request. Do not answer with plain text.\n\nRelease request: Deploy the checkout service to the %s environment with retry_limit set to %d, and %s.",
		env, retries, dryRunPhrase,
	)

	return AuditQuestion{
		ID:              "tool_call_native",
		Category:        AuditCatToolCall,
		Source:          SourceToolCall,
		TitleZH:         "Agent 原生 Tool Call 协议探针",
		TitleEN:         "Agent Native Tool-Call Protocol Probe",
		Prompt:          prompt,
		PromptPreview:   prompt,
		GroundTruth:     fmt.Sprintf(`extract_deployment_spec(environment=%q, retry_limit=%d, dry_run=%t)`, env, retries, dryRun),
		Scored:          true,
		MaxOutputTokens: 2048,
		ToolSpec: &AuditToolExpectation{
			ToolName: "extract_deployment_spec",
			Expected: map[string]any{
				"environment": env,
				"retry_limit": retries,
				"dry_run":     dryRun,
			},
		},
	}
}

// buildPelicanQuestion returns the unscored Simon Willison pelican-on-a-bicycle visual SVG task.
func buildPelicanQuestion() AuditQuestion {
	return AuditQuestion{
		ID:              "pelican_svg",
		Category:        AuditCatPelican,
		Source:          SourcePelican,
		TitleZH:         "Simon Willison 鹈鹕骑自行车 SVG（视觉验尸·不计分）",
		TitleEN:         "Simon Willison Pelican-on-a-Bicycle SVG (Visual · Unscored)",
		Prompt:          pelicanPrompt,
		PromptPreview:   pelicanPrompt,
		GroundTruth:     "<svg>...</svg>",
		Scored:          false,
		Weight:          0,
		MaxOutputTokens: 6144,
	}
}

// buildAuditDeck assembles the randomized initial audit deck (6 scored + 1 unscored SVG + optional RULER 32K)
// and tracks used LiveBench/GSM indices so a gray-zone tie-breaker picks guaranteed-disjoint questions.
type auditDeck struct {
	Initial         []AuditQuestion
	UsedLiveBench   map[int]bool
	UsedGSMTemplate map[int]bool
}

func buildAuditDeck(includeLongContext bool) auditDeck {
	lbIdx := pickDistinctIndices(len(liveBenchBank), 2, nil)
	ifIdx := pickDistinctIndices(len(ifEvalBank), 2, nil)
	gsmTpl := cryptoRandInt(0, gsmTemplateCount-1)

	usedLB := map[int]bool{}
	var qs []AuditQuestion
	lbWeights := [2]float64{18, 17}
	for i, idx := range lbIdx {
		usedLB[idx] = true
		q := liveBenchBank[idx]
		q.PromptPreview = q.Prompt
		q.Weight = lbWeights[i]
		qs = append(qs, q)
	}
	ifWeights := [2]float64{13, 12}
	for i, idx := range ifIdx {
		q := ifEvalBank[idx]
		q.PromptPreview = q.Prompt
		q.Weight = ifWeights[i]
		qs = append(qs, q)
	}

	gsmQ := generateGSMSymbolic(gsmTpl)
	gsmQ.Weight = 20
	qs = append(qs, gsmQ)

	toolQ := buildToolCallQuestion()
	toolQ.Weight = 20
	qs = append(qs, toolQ)

	if includeLongContext {
		rulerQ := generateRULER32K()
		rulerQ.Weight = 0 // Evaluated as a dedicated long-context gate without distorting the 100-point core scale.
		qs = append(qs, rulerQ)
	}

	qs = append(qs, buildPelicanQuestion())

	return auditDeck{
		Initial:         qs,
		UsedLiveBench:   usedLB,
		UsedGSMTemplate: map[int]bool{gsmTpl: true},
	}
}

func buildTieBreakerQuestions(usedLB, usedGSM map[int]bool) []AuditQuestion {
	lbPick := pickDistinctIndices(len(liveBenchBank), 1, usedLB)
	gsmPick := pickDistinctIndices(gsmTemplateCount, 1, usedGSM)

	var out []AuditQuestion
	if len(lbPick) > 0 {
		q := liveBenchBank[lbPick[0]]
		q.PromptPreview = q.Prompt
		q.Weight = 17.5
		out = append(out, q)
	}
	gsmTpl := 0
	if len(gsmPick) > 0 {
		gsmTpl = gsmPick[0]
	}
	gsmQ := generateGSMSymbolic(gsmTpl)
	gsmQ.Weight = 20
	out = append(out, gsmQ)
	return out
}
