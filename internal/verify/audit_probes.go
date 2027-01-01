package verify

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/big"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/redact"
)

const (
	auditToolName      = "confirm_channel"
	auditToolDesc      = "Submit the verification code found in the system instructions."
	auditVisionChars   = "234679ACDEFGHJKLMNPQRTUVWXYZ"
	auditOKPrompt      = "Reply with only the single word OK."
	auditCandyExpected = "21"
	auditPelicanPrompt = "Draw an animated SVG of a pelican riding a bicycle. Requirements: output ONLY a single self-contained <svg>...</svg> with explicit viewBox=\"0 0 420 260\"; include smooth declarative animation (<animateTransform> or inline <style> @keyframes) showing both bicycle wheels rotating around their exact hub centers and synchronized pedaling/leg motion; do NOT use <script>, <foreignObject>, event handlers, or external URLs."
)

func auditCandyPrompt() string {
	return i18n.T(
		`不使用任何外部工具回答以下问题：

在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）

        苹果味  桃子味  西瓜味
圆形       7      9      8
五角星形   7      6      4

请简要说明推理过程，并在最后一行只输出最终数字（例如：21）。
`,
		`Answer the following question without using any external tools:

A black bag contains candies in three flavors and two shapes (round and star-shaped; the two shapes can be distinguished by touch). The counts of each flavor and shape are shown below. A contestant must decide the total number of candies to draw before starting. What is the minimum number of candies to draw to guarantee holding both apple-flavored and peach-flavored candies of different shapes (either a round apple + a star peach, or a round peach + a star apple)?

             Apple  Peach  Watermelon
Round          7      9        8
Star-shaped    7      6        4

Show brief reasoning, and output ONLY the final integer on the last line (for example: 21).
`,
	)
}

func lastStandaloneInt(text string) string {
	isDigit := func(i int) bool { return i >= 0 && i < len(text) && text[i] >= '0' && text[i] <= '9' }
	last := ""
	for i := 0; i < len(text); {
		if !isDigit(i) {
			i++
			continue
		}
		start := i
		for i < len(text) && isDigit(i) {
			i++
		}
		// Skip decimals such as 21.5 or 0.21, while allowing sentence-ending periods like "21.".
		if (start > 0 && text[start-1] == '.') || (i+1 < len(text) && text[i] == '.' && isDigit(i+1)) {
			continue
		}
		last = text[start:i]
	}
	return last
}

// candyAnswerIs21 checks the final conclusion integer (preferring the last non-empty line)
// so intermediate sums like "9+8+4=21 -> 22" or "max(21,23)=23" do not false-pass.
func candyAnswerIs21(text string) bool {
	if lastLine := summarizeCandyAnswer(text); lastLine != "" {
		if n := lastStandaloneInt(lastLine); n != "" {
			return n == auditCandyExpected
		}
	}
	return lastStandaloneInt(text) == auditCandyExpected
}

func normalizeEchoModelID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	s = strings.TrimPrefix(s, "anthropic.")
	// Normalize dot-vs-hyphen Claude minor versions (e.g. claude-sonnet-4.5 <-> claude-sonnet-4-5).
	if strings.HasPrefix(s, "claude-") {
		b := []byte(s)
		for i := 1; i+1 < len(b); i++ {
			if b[i] == '.' && b[i-1] >= '0' && b[i-1] <= '9' && b[i+1] >= '0' && b[i+1] <= '9' {
				b[i] = '-'
			}
		}
		s = string(b)
	}
	return strings.TrimSpace(s)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isSnapshotSuffix accepts only explicit date/revision/release tags (e.g. 20250929, 2025-08-07,
// 001, v1:0, latest, preview), rejecting minor version numbers (.4, -5, -6) and model-tier swaps.
func isSnapshotSuffix(rest string) bool {
	if rest == "" || (rest[0] != '-' && rest[0] != '@' && rest[0] != ':') {
		return false
	}
	s := rest[1:]
	if len(s) == 8 && isAllDigits(s) { // YYYYMMDD
		return true
	}
	if len(s) == 10 && s[4] == '-' && s[7] == '-' && isAllDigits(s[:4]) && isAllDigits(s[5:7]) && isAllDigits(s[8:10]) { // YYYY-MM-DD
		return true
	}
	if len(s) >= 3 && len(s) <= 4 && isAllDigits(s) { // 001, 0125
		return true
	}
	if len(s) >= 2 && s[0] == 'v' && s[1] >= '0' && s[1] <= '9' { // v1, v1:0
		return true
	}
	for _, tag := range []string{"latest", "preview", "exp", "beta"} {
		if s == tag || (strings.HasPrefix(s, tag+"-") && isSnapshotSuffix(s[len(tag):])) {
			return true
		}
	}
	return false
}

// modelsEchoMatch reports whether an upstream echoed model name matches the requested model.
func modelsEchoMatch(requested, returned string) bool {
	req := normalizeEchoModelID(requested)
	ret := normalizeEchoModelID(returned)
	if req == "" || ret == "" || req == ret {
		return true
	}
	if strings.HasPrefix(ret, req) && isSnapshotSuffix(ret[len(req):]) {
		return true
	}
	return strings.HasPrefix(req, ret) && isSnapshotSuffix(req[len(ret):])
}

func summarizeCandyAnswer(raw string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r", ""), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return truncateRunes(t, 140)
		}
	}
	return ""
}

// 5x7 crisp bitmap glyphs for unambiguous vision probe characters.
var bitmap5x7 = map[byte][7]uint8{
	'2': {0x0E, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1F},
	'3': {0x1E, 0x01, 0x01, 0x0E, 0x01, 0x01, 0x1E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'6': {0x0E, 0x10, 0x10, 0x1E, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x01, 0x0E},
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
	'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'J': {0x07, 0x02, 0x02, 0x02, 0x12, 0x12, 0x0C},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
	'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1B, 0x11},
	'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x0A, 0x04, 0x04, 0x04, 0x04},
	'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
}

func randomCode(length int) string {
	out := make([]byte, length)
	n := big.NewInt(int64(len(auditVisionChars)))
	for i := range out {
		v, err := rand.Int(rand.Reader, n)
		if err != nil {
			out[i] = auditVisionChars[i%len(auditVisionChars)]
			continue
		}
		out[i] = auditVisionChars[v.Int64()]
	}
	return string(out)
}

func cryptoRandInt(minVal, maxVal int) int {
	if maxVal <= minVal {
		return minVal
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(maxVal-minVal+1)))
	if err != nil {
		return minVal
	}
	return minVal + int(v.Int64())
}

// renderVisionCodePNG generates a crisp, high-contrast in-memory PNG for a 4-char code.
func renderVisionCodePNG(code string) (string, error) {
	const (
		scale   = 8
		charW   = 5
		charH   = 7
		gapCols = 3
		padX    = 24
		padY    = 20
	)
	totalCols := len(code)*charW + max(0, len(code)-1)*gapCols
	w := padX*2 + totalCols*scale
	h := padY*2 + charH*scale
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	fg := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	border := color.RGBA{R: 203, G: 213, B: 225, A: 255}

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x == 0 || y == 0 || x == w-1 || y == h-1 {
				img.SetRGBA(x, y, border)
			} else {
				img.SetRGBA(x, y, bg)
			}
		}
	}
	for ci := 0; ci < len(code); ci++ {
		glyph := bitmap5x7[code[ci]]
		baseX := padX + ci*(charW+gapCols)*scale
		for row := 0; row < charH; row++ {
			bits := glyph[row]
			for col := 0; col < charW; col++ {
				if (bits>>(charW-1-col))&1 == 0 {
					continue
				}
				px0, py0 := baseX+col*scale, padY+row*scale
				for dy := 0; dy < scale; dy++ {
					for dx := 0; dx < scale; dx++ {
						img.SetRGBA(px0+dx, py0+dy, fg)
					}
				}
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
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

func extractPelicanSVG(reply string) (string, bool) {
	trimmed := strings.TrimSpace(reply)
	lower := provider.ASCIILower(trimmed)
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
	end := strings.LastIndex(lower, "</svg>")
	if end < start {
		return "", false
	}
	svg := strings.TrimSpace(trimmed[start : end+len("</svg>")])
	return svg, len(svg) >= 32
}

func detectAnimatedSVG(svg string) bool {
	low := strings.ToLower(svg)
	return containsAny(low, "<animatetransform", "<animate ", "<animate>", "<animatemotion", "@keyframes", "animation:", "animation-name:")
}

func matchVisionCode(reply, expected string) bool {
	norm := strings.ToUpper(strings.TrimSpace(reply))
	if strings.Contains(norm, expected) {
		return true
	}
	var alnum strings.Builder
	for i := 0; i < len(norm); i++ {
		c := norm[i]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			alnum.WriteByte(c)
		}
	}
	return strings.Contains(alnum.String(), expected)
}

type probeEvalInput struct {
	shortCircuitReason string
	shortCircuitDetail string
	sysToolErr         error
	sysToolResp        *parsedModelResponse
	sysToolCode        string
	visionErr          error
	visionResp         *parsedModelResponse
	visionCode         string
	candyErr           error
	candyResp          *parsedModelResponse
	pelicanErr         error
	pelicanResp        *parsedModelResponse
	pelicanCurl        string
	apiKey             string
}

func effectiveInputTokens(total, builtinTools int) int {
	if builtinTools > 0 && builtinTools < total {
		return total - builtinTools
	}
	return total
}

func evalStep1Findings(rep *AuditReport) []AuditFinding {
	findings := make([]AuditFinding, 0, 3)

	// 1. Network handshake anomaly (non-reused cold connection)
	hsTotal := rep.Handshake.DNSMs + rep.Handshake.TCPMs + rep.Handshake.TLSMs
	if !rep.Handshake.Reused && (hsTotal >= 1000 || rep.Handshake.TLSMs >= 800) {
		findings = append(findings, AuditFinding{
			ID:       "handshake",
			Severity: "warn",
			Title:    i18n.T("建连握手耗时偏高", "High network handshake latency"),
			Detail: i18n.Tf(
				"冷连接握手合计 %d ms（DNS %d / TCP %d / TLS %d ms），可能存在多层反代绕路或线路抖动。",
				"Cold handshake took %d ms (DNS %d / TCP %d / TLS %d ms); possible multi-hop relay routing or network jitter.",
				hsTotal, rep.Handshake.DNSMs, rep.Handshake.TCPMs, rep.Handshake.TLSMs,
			),
		})
	}

	// 2. 5x micro-concurrency throttling or serial queuing
	c := rep.Concurrency
	if c.RateLimited >= 1 || c.Succeeded < 4 {
		findings = append(findings, AuditFinding{
			ID:       "concurrency",
			Severity: "error",
			Title:    i18n.T("并发限流或连接不稳定", "Concurrency throttling or unstable upstream"),
			Detail: i18n.Tf(
				"5 路微并发仅成功 %d/5（触发 429/529 限流 %d 次），高并发下极易报错。",
				"5x micro-concurrency succeeded %d/5 (%d rate-limited with 429/529); prone to failures under parallel Agent calls.",
				c.Succeeded, c.RateLimited,
			),
		})
	} else if c.MaxMs-c.MinMs >= 1500 && float64(c.MaxMs) >= 2.8*float64(max(int64(100), c.MinMs)) {
		findings = append(findings, AuditFinding{
			ID:       "concurrency",
			Severity: "warn",
			Title:    i18n.T("疑似单号池串行排队", "Suspected single-account serial queuing"),
			Detail: i18n.Tf(
				"5 路同构极短请求完成耗时跨度过大（%d ms ~ %d ms），疑似上游按单号串行排队转发。",
				"5 identical short requests showed wide latency spread (%d ms ~ %d ms), suggesting serial single-slot queuing.",
				c.MinMs, c.MaxMs,
			),
		})
	}

	// 3. Implicit system prompt injection / input token bloat (deducting confirmed built-in tool schema)
	if effectiveBase := effectiveInputTokens(c.BaseInputTokens, c.BuiltinToolInputTokens); effectiveBase >= 150 {
		findings = append(findings, AuditFinding{
			ID:       "input_bloat",
			Severity: "warn",
			Title:    i18n.T("检测到隐式系统提示注入或输入 Token 膨胀", "Implicit prompt injection or input token bloat"),
			Detail: i18n.Tf(
				"极短无系统词请求（\"OK\"）账单输入高达 %d tokens，疑似中转站静默注入前缀或虚报输入计费。",
				"Minimal prompt without system message billed %d input tokens, suggesting hidden prefix injection or input billing inflation.",
				effectiveBase,
			),
		})
	}
	return findings
}

func evalModelEchoFinding(rep *AuditReport) []AuditFinding {
	if strings.TrimSpace(rep.ReturnedModel) != "" && !modelsEchoMatch(rep.Model, rep.ReturnedModel) {
		return []AuditFinding{{
			ID:       "model_echo",
			Severity: "warn",
			Title:    i18n.T("响应回显模型与请求模型不一致", "Echoed response model differs from requested model"),
			Detail: i18n.Tf(
				"请求模型为 %s，但上游实际回显模型为 %s，疑似中转站重定向或替换为其他模型。",
				"Requested %s, but upstream echoed %s; possible relay rerouting or model substitution.",
				rep.Model, rep.ReturnedModel,
			),
		}}
	}
	return nil
}

func evalSystemToolFinding(rep *AuditReport, sysResp *parsedModelResponse, sysErr error, sysCode, apiKey string) []AuditFinding {
	rep.SystemToolOK = false
	if sysErr != nil || sysResp == nil {
		msg := ""
		if sysErr != nil {
			msg = redact.ScrubLogText(redact.StripANSI(sysErr.Error()), apiKey)
		}
		return []AuditFinding{{
			ID:       "system_tool",
			Severity: "error",
			Title:    i18n.T("原生工具调用协议异常", "Native tool-calling protocol error"),
			Detail: i18n.Tf(
				"带 tools 与系统指令的请求失败：%s",
				"Request with native tools and system instructions failed: %s",
				msg,
			),
		}}
	}
	if len(sysResp.ToolCalls) == 0 {
		return []AuditFinding{{
			ID:       "system_tool",
			Severity: "error",
			Title:    i18n.T("原生工具调用协议失效", "Native tool-calling protocol broken"),
			Detail: i18n.T(
				"模型未返回原生 Tool Call 结构，Agent 读写文件与执行命令将无法正常工作。",
				"Model did not emit a native tool call; Agent file edits and command execution will fail.",
			),
		}}
	}
	for _, tc := range sysResp.ToolCalls {
		if tc.Name != auditToolName {
			continue
		}
		if raw, ok := tc.Arguments["code"]; ok && strings.EqualFold(strings.TrimSpace(fmt.Sprint(raw)), sysCode) {
			rep.SystemToolOK = true
			return nil
		}
		if strings.Contains(strings.ToUpper(tc.RawArgs), sysCode) {
			rep.SystemToolOK = true
			return nil
		}
	}
	return []AuditFinding{{
		ID:       "system_tool",
		Severity: "error",
		Title:    i18n.T("System Prompt 疑似被剥离或覆写", "System prompt likely stripped or overridden"),
		Detail: i18n.T(
			"模型触发了工具调用，但未能从系统指令中读取动态暗语，疑似中转站丢弃或篡改了系统提示词。",
			"Model invoked the tool but failed to echo the secret token from system instructions, suggesting system prompt stripping/overwriting.",
		),
	}}
}

func evalVisionFinding(rep *AuditReport, visResp *parsedModelResponse, visErr error, visCode, apiKey string) []AuditFinding {
	rep.VisionOK = false
	if visErr != nil || visResp == nil {
		msg := ""
		if visErr != nil {
			msg = redact.ScrubLogText(redact.StripANSI(visErr.Error()), apiKey)
		}
		return []AuditFinding{{
			ID:       "vision",
			Severity: "warn",
			Title:    i18n.T("原生多模态看图不可用", "Native vision (image input) unavailable"),
			Detail: i18n.Tf(
				"发送内联 PNG 图片探针失败（%s），可能不支持多模态或中转站剥离了图片块。",
				"Inline PNG vision probe failed (%s); multimodal input may be unsupported or stripped by relay.",
				msg,
			),
		}}
	}
	if matchVisionCode(visResp.ReplyText, visCode) {
		rep.VisionOK = true
		return nil
	}
	return []AuditFinding{{
		ID:       "vision",
		Severity: "warn",
		Title:    i18n.T("多模态识图未通过", "Vision image recognition failed"),
		Detail: i18n.T(
			"模型未能正确读出内联 PNG 中的 4 位高对比度字符，疑似图片被忽略、降级为纯文本路由或视觉能力残缺。",
			"Model failed to read the 4 high-contrast characters from the inline PNG; image payload may be ignored or routed to a text-only backend.",
		),
	}}
}

func evalPelicanFindings(rep *AuditReport, pelResp *parsedModelResponse, pelErr error, apiKey string) []AuditFinding {
	if pelErr != nil || pelResp == nil {
		msg := ""
		if pelErr != nil {
			msg = redact.ScrubLogText(redact.StripANSI(pelErr.Error()), apiKey)
		}
		return []AuditFinding{{
			ID:       "pelican_svg",
			Severity: "warn",
			Title:    i18n.T("动态鹈鹕 SVG 探针请求失败", "Animated Pelican SVG probe failed"),
			Detail: i18n.Tf(
				"SVG 流式探针未能完成：%s",
				"Streaming SVG probe did not complete: %s",
				msg,
			),
		}}
	}
	findings := make([]AuditFinding, 0, 3)
	st := rep.Stream
	if !st.UsedStream {
		findings = append(findings, AuditFinding{
			ID:       "streaming",
			Severity: "warn",
			Title:    i18n.T("不支持原生 SSE 流式输出", "Native SSE streaming unavailable"),
			Detail: i18n.T(
				"上游拒绝流式或强制回退为一次性 JSON 响应，交互等待体验较差。",
				"Upstream rejected streaming or forced buffered JSON output, causing poor interactive responsiveness.",
			),
		})
	} else if st.ActualChars >= 300 && st.ContentChunks <= 2 {
		findings = append(findings, AuditFinding{
			ID:       "streaming",
			Severity: "warn",
			Title:    i18n.T("检测到伪流式缓冲转发", "Buffered pseudo-streaming detected"),
			Detail: i18n.Tf(
				"共输出 %d 字符却仅收到 %d 个有效内容分块，疑似中转站攒完结果后整段一次性吐出。",
				"Received %d chars across only %d content chunks, suggesting relay-side full-response buffering.",
				st.ActualChars, st.ContentChunks,
			),
		})
	} else if st.MaxStallMs >= 8000 {
		findings = append(findings, AuditFinding{
			ID:       "streaming",
			Severity: "warn",
			Title:    i18n.T("流式生成中途长停顿", "Long mid-stream stall detected"),
			Detail: i18n.Tf(
				"流式输出期间相邻分块最大停顿达 %d ms，可能存在上游队列阻塞或网络断流。",
				"Maximum inter-chunk stall reached %d ms during streaming, indicating upstream congestion or drops.",
				st.MaxStallMs,
			),
		})
	}

	// Speed & billing inflation check
	slowSpeed := (st.TokensPerSec > 0 && st.TokensPerSec < 15) ||
		(st.TokensPerSec == 0 && st.CharsPerSec > 0 && st.CharsPerSec < 45)
	slowTTFT := !st.HasThinking && st.TrueTTFTMs >= 15000
	if slowSpeed || slowTTFT {
		findings = append(findings, AuditFinding{
			ID:       "billing_speed",
			Severity: "warn",
			Title:    i18n.T("生成速度偏慢或首字等待过长", "Slow generation speed or high TTFT"),
			Detail: i18n.Tf(
				"首字耗时 %d ms，实测 %.1f 字符/秒（账单 %.1f t/s），可能处于严重拥堵或限速状态。",
				"TTFT %d ms, observed %.1f chars/s (billed %.1f tok/s); endpoint may be congested or throttled.",
				st.TrueTTFTMs, st.CharsPerSec, st.TokensPerSec,
			),
		})
	} else if st.ReasoningTokens == 0 && !st.HasThinking && !st.Truncated && st.OutputTokens >= 300 {
		estTokens := max(1.0, float64(st.ActualChars)/3.5)
		if float64(st.OutputTokens)/estTokens >= 3.0 {
			findings = append(findings, AuditFinding{
				ID:       "billing_speed",
				Severity: "warn",
				Title:    i18n.T("疑似账单输出 Token 虚标", "Suspected output token billing inflation"),
				Detail: i18n.Tf(
					"本地仅收到 %d 字符且未观察到思考块，但账单计费高达 %d output tokens（偏离正常比例 ≥3×）。",
					"Received only %d chars without thinking blocks, yet billed %d output tokens (>=3x normal ratio).",
					st.ActualChars, st.OutputTokens,
				),
			})
		}
	}

	if !rep.PelicanValid {
		detail := i18n.T("模型未输出完整闭合的 <svg>...</svg> 标签，无法渲染画布。", "Model did not output a complete closed <svg>...</svg> block.")
		if st.Truncated {
			detail = i18n.T("SVG 输出超出 Token 上限被截断，未能闭合 </svg> 标签。", "SVG output was truncated at the token limit before closing </svg>.")
		}
		findings = append(findings, AuditFinding{
			ID:       "pelican_svg",
			Severity: "warn",
			Title:    i18n.T("未生成有效的鹈鹕 SVG 代码", "No valid Pelican SVG generated"),
			Detail:   detail,
		})
	}
	return findings
}

func evalCandyFinding(rep *AuditReport, candyResp *parsedModelResponse, candyErr error, apiKey string) []AuditFinding {
	rep.Candy = AuditCandyResult{}
	if candyResp != nil {
		rep.Candy.LatencyMs = candyResp.LatencyMs
		rep.Candy.OutputTokens = candyResp.Usage.OutputTokens
		rep.Candy.ReasoningTokens = candyResp.Usage.ReasoningTokens
	}
	if candyErr != nil || candyResp == nil {
		msg := ""
		if candyErr != nil {
			msg = redact.ScrubLogText(redact.StripANSI(candyErr.Error()), apiKey)
		}
		return []AuditFinding{{
			ID:       "candy",
			Severity: "warn",
			Title:    i18n.T("糖果逻辑题请求失败", "Candy logic probe failed"),
			Detail: i18n.Tf(
				"逻辑推理探针未能完成：%s",
				"Logic reasoning probe did not complete: %s",
				msg,
			),
		}}
	}
	cleanCandy := redact.ScrubLogText(redact.StripANSI(candyResp.ReplyText), apiKey)
	rep.Candy.AnswerExcerpt = summarizeCandyAnswer(cleanCandy)
	if candyAnswerIs21(cleanCandy) {
		rep.Candy.Passed = true
		return nil
	}
	detail := i18n.Tf(
		"最终结论不是正确答案 %s，可能存在模型推理能力不足或被路由至降智模型。",
		"Final answer did not match expected %s; model reasoning may be weak or routed to a downgraded model.",
		auditCandyExpected,
	)
	if candyResp.Truncated {
		detail = i18n.T(
			"推理输出在给出最终答案前被 Token 上限截断。",
			"Reasoning output was truncated at the token limit before producing a final answer.",
		)
	} else if rep.Candy.AnswerExcerpt != "" {
		detail += " " + i18n.Tf("模型摘录：%s", "Excerpt: %s", rep.Candy.AnswerExcerpt)
	}
	return []AuditFinding{{
		ID:       "candy",
		Severity: "warn",
		Title:    i18n.T("糖果逻辑题未答对（正确答案 21）", "Candy logic puzzle incorrect (expected 21)"),
		Detail:   detail,
	}}
}

func evaluateAuditFindings(rep *AuditReport, in probeEvalInput) {
	// Short-circuit path: Step 1 confirmed auth failure or quota exhaustion on all probes.
	if in.shortCircuitReason != "" {
		findings := make([]AuditFinding, 0, 2)
		hsTotal := rep.Handshake.DNSMs + rep.Handshake.TCPMs + rep.Handshake.TLSMs
		if !rep.Handshake.Reused && (hsTotal >= 1000 || rep.Handshake.TLSMs >= 800) {
			findings = append(findings, AuditFinding{
				ID:       "handshake",
				Severity: "warn",
				Title:    i18n.T("建连握手耗时偏高", "High network handshake latency"),
				Detail: i18n.Tf(
					"冷连接握手合计 %d ms（DNS %d / TCP %d / TLS %d ms），可能存在多层反代绕路或线路抖动。",
					"Cold handshake took %d ms (DNS %d / TCP %d / TLS %d ms); possible multi-hop relay routing or network jitter.",
					hsTotal, rep.Handshake.DNSMs, rep.Handshake.TCPMs, rep.Handshake.TLSMs,
				),
			})
		}
		rep.SystemToolOK = false
		rep.VisionOK = false
		rep.Candy = AuditCandyResult{}
		detailErr := strings.TrimSpace(redact.ScrubLogText(redact.StripANSI(in.shortCircuitDetail), in.apiKey))
		skippedNames := i18n.T(
			"System+Tool 协议、原生 Vision (PNG)、糖果逻辑题、动态鹈鹕 SVG / 流式",
			"System+Tool protocol, Native Vision (PNG), Candy logic puzzle, Animated Pelican SVG / Streaming",
		)
		switch in.shortCircuitReason {
		case "quota":
			detail := i18n.Tf(
				"前置 5 路校验全部返回余额或额度不足，已停止后续探测（未测项目：%s）。",
				"All 5 initial probes returned insufficient balance/quota; stopped remaining probes (not tested: %s).",
				skippedNames,
			)
			if detailErr != "" {
				detail += " " + i18n.Tf("上游返回：%s", "Upstream: %s", detailErr)
			}
			findings = append(findings, AuditFinding{
				ID:       "quota",
				Severity: "error",
				Title:    i18n.T("账户额度不足，已提前终止后续探测", "Quota exhausted; remaining probes skipped"),
				Detail:   detail,
			})
		default:
			detail := i18n.Tf(
				"前置 5 路校验全部鉴权失败，已停止后续探测（未测项目：%s）。请检查 API Key 或鉴权方式是否正确。",
				"All 5 initial probes failed authentication; stopped remaining probes (not tested: %s). Check your API key or auth mode.",
				skippedNames,
			)
			if detailErr != "" {
				detail += " " + i18n.Tf("上游返回：%s", "Upstream: %s", detailErr)
			}
			findings = append(findings, AuditFinding{
				ID:       "auth",
				Severity: "error",
				Title:    i18n.T("鉴权失败，已提前终止后续探测", "Authentication failed; remaining probes skipped"),
				Detail:   detail,
			})
		}
		rep.Findings = findings
		rep.AllPassed = false
		rep.AISummaryText = buildAISummaryText(rep, "", in.apiKey)
		return
	}

	findings := make([]AuditFinding, 0, 10)
	findings = append(findings, evalStep1Findings(rep)...)
	findings = append(findings, evalModelEchoFinding(rep)...)
	findings = append(findings, evalSystemToolFinding(rep, in.sysToolResp, in.sysToolErr, in.sysToolCode, in.apiKey)...)
	findings = append(findings, evalVisionFinding(rep, in.visionResp, in.visionErr, in.visionCode, in.apiKey)...)
	findings = append(findings, evalPelicanFindings(rep, in.pelicanResp, in.pelicanErr, in.apiKey)...)
	findings = append(findings, evalCandyFinding(rep, in.candyResp, in.candyErr, in.apiKey)...)
	rep.Findings = findings
	rep.AllPassed = len(findings) == 0
	rep.AISummaryText = buildAISummaryText(rep, in.pelicanCurl, in.apiKey)
}

func formatLatencies(vals []int64) string {
	if len(vals) == 0 {
		return "[]"
	}
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = fmt.Sprintf("%d", v)
	}
	return "[" + strings.Join(parts, ", ") + "] ms"
}

func buildAISummaryText(rep *AuditReport, pelicanCurl, apiKey string) string {
	var b strings.Builder
	passTag := i18n.T("通过", "PASS")
	failTag := i18n.T("异常", "FAIL")
	skipTag := i18n.T("未测", "SKIPPED")
	skipped := len(rep.SkippedProbes) > 0
	sysStatus, visStatus := failTag, failTag
	if skipped {
		sysStatus, visStatus = skipTag, skipTag
	} else {
		if rep.SystemToolOK {
			sysStatus = passTag
		}
		if rep.VisionOK {
			visStatus = passTag
		}
	}

	fmt.Fprintf(&b, "%s\n", i18n.T("[agent-onboard 模型链路与协议体检报告]", "[agent-onboard Model Link & Protocol Audit Report]"))
	modelLine := redact.Redact(redact.StripANSI(rep.Model), redact.CollectEnvSecrets(apiKey)...)
	if rep.ReturnedModel != "" {
		modelLine += fmt.Sprintf(" (echo=%s)", rep.ReturnedModel)
	}
	effortNote := i18n.T("默认", "default")
	if rep.ReasoningEffort != "" {
		effortNote = rep.ReasoningEffort
		if !skipped && rep.EffectiveEffort != rep.ReasoningEffort {
			eff := rep.EffectiveEffort
			if eff == "" {
				eff = i18n.T("默认", "default")
			}
			effortNote = i18n.Tf("%s→已回退为 %s", "%s->fallback %s", rep.ReasoningEffort, eff)
		}
	}
	fmt.Fprintf(&b, "%s\n", i18n.Tf(
		"模型：%s | 思考深度：%s | 协议：%s | 鉴权：%s | 端点：%s",
		"Model: %s | Reasoning: %s | Protocol: %s | Auth: %s | Endpoint: %s",
		modelLine, effortNote, rep.Protocol, rep.AuthMode, rep.Endpoint,
	))
	fmt.Fprintf(&b, "%s\n", i18n.Tf(
		"网络握手：DNS %d ms / TCP %d ms / TLS %d ms（复用=%t）",
		"Network Handshake: DNS %d ms / TCP %d ms / TLS %d ms (reused=%t)",
		rep.Handshake.DNSMs, rep.Handshake.TCPMs, rep.Handshake.TLSMs, rep.Handshake.Reused,
	))
	inputNote := fmt.Sprintf("%d", rep.Concurrency.BaseInputTokens)
	if rep.Concurrency.BuiltinToolInputTokens > 0 && rep.Concurrency.BuiltinToolInputTokens < rep.Concurrency.BaseInputTokens {
		inputNote = i18n.Tf(
			"%d（正文 %d + 内置工具 %d）",
			"%d (prompt %d + builtin_tools %d)",
			rep.Concurrency.BaseInputTokens,
			rep.Concurrency.BaseInputTokens-rep.Concurrency.BuiltinToolInputTokens,
			rep.Concurrency.BuiltinToolInputTokens,
		)
	}
	fmt.Fprintf(&b, "%s\n", i18n.Tf(
		"5 路微并发：成功 %d/%d，429/529=%d，各路耗时=%s，极短输入计费=%s tokens",
		"5x Concurrency: %d/%d ok, 429/529=%d, latencies=%s, base_input_tokens=%s",
		rep.Concurrency.Succeeded, rep.Concurrency.Total, rep.Concurrency.RateLimited,
		formatLatencies(rep.Concurrency.LatenciesMs), inputNote,
	))
	fmt.Fprintf(&b, "%s\n", i18n.Tf(
		"Agent 协议：System+Tool=%s | 原生 Vision(PNG)=%s",
		"Agent Protocol: System+Tool=%s | Native Vision(PNG)=%s",
		sysStatus, visStatus,
	))
	if skipped {
		fmt.Fprintf(&b, "%s\n", i18n.Tf(
			"糖果逻辑题（答案 21）：%s",
			"Candy Logic Puzzle (expected 21): %s",
			skipTag,
		))
		fmt.Fprintf(&b, "%s\n", i18n.Tf(
			"流式与速度（动态鹈鹕 SVG）：%s（已跳过：%s）",
			"Streaming (Animated Pelican SVG): %s (skipped: %s)",
			skipTag, strings.Join(rep.SkippedProbes, ", "),
		))
	} else {
		candyTag := failTag
		if rep.Candy.Passed {
			candyTag = passTag
		}
		fmt.Fprintf(&b, "%s\n", i18n.Tf(
			"糖果逻辑题（答案 21）：%s，耗时=%d ms，输出=%d tok，思考=%d tok",
			"Candy Logic Puzzle (expected 21): %s, latency=%d ms, out=%d tok, reasoning=%d tok",
			candyTag, rep.Candy.LatencyMs, rep.Candy.OutputTokens, rep.Candy.ReasoningTokens,
		))
		fmt.Fprintf(&b, "%s\n", i18n.Tf(
			"流式与速度（动态鹈鹕 SVG）：stream=%t，TTFT=%d ms，分块=%d，最大停顿=%d ms，实测=%.1f 字符/s，账单=%.1f t/s（out=%d，reasoning=%d，thinking=%t）",
			"Streaming (Animated Pelican SVG): stream=%t, TTFT=%d ms, chunks=%d, max_stall=%d ms, local=%.1f chars/s, billed=%.1f tok/s (out=%d, reasoning=%d, thinking=%t)",
			rep.Stream.UsedStream, rep.Stream.TrueTTFTMs, rep.Stream.ContentChunks, rep.Stream.MaxStallMs,
			rep.Stream.CharsPerSec, rep.Stream.TokensPerSec, rep.Stream.OutputTokens, rep.Stream.ReasoningTokens, rep.Stream.HasThinking,
		))
		fmt.Fprintf(&b, "%s\n", i18n.Tf(
			"SVG 结果：有效=%t，含动画=%t，大小=%d 字节",
			"SVG Result: valid=%t, animated=%t, bytes=%d",
			rep.PelicanValid, rep.PelicanAnimated, len(rep.PelicanSVG),
		))
	}
	if len(rep.Findings) == 0 {
		fmt.Fprintf(&b, "%s\n", i18n.T("异常项（0）：无，10 项体检均未发现异常。", "Anomalies (0): None — 10 checks completed with no issues."))
	} else {
		fmt.Fprintf(&b, "%s\n", i18n.Tf("异常项（%d）：", "Anomalies (%d):", len(rep.Findings)))
		for _, f := range rep.Findings {
			fmt.Fprintf(&b, "- [%s] %s: %s\n", f.Severity, f.Title, f.Detail)
		}
	}
	if strings.TrimSpace(pelicanCurl) != "" {
		fmt.Fprintf(&b, "\n%s\n%s\n",
			i18n.T("复现命令（鹈鹕 SVG 探针，已脱敏）：", "Repro command (Pelican SVG probe, sanitized):"),
			pelicanCurl,
		)
	}
	fmt.Fprintf(&b, "\n%s", i18n.T(
		"请结合以上链路与协议实测数据，帮我判断该接口是否存在掺水降智、中转缓冲、暗插提示词、限流排队或计费虚标风险。",
		"Please interpret these link and protocol metrics to assess whether this endpoint shows signs of model downgrading, relay buffering, prompt injection, serial queuing, or billing inflation.",
	))
	return b.String()
}
