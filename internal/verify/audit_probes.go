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
	"github.com/dingjiai/agent-onboard/internal/redact"
)

const (
	auditToolName      = "confirm_channel"
	auditToolDesc      = "Submit the verification code found in the system instructions."
	auditVisionChars   = "234679ACDEFGHJKLMNPQRTUVWXYZ"
	auditOKPrompt      = "Reply with only the single word OK."
	auditPelicanPrompt = "Draw an animated SVG of a pelican riding a bicycle. Requirements: output ONLY a single self-contained <svg>...</svg> with explicit viewBox=\"0 0 420 260\"; include smooth declarative animation (<animateTransform> or inline <style> @keyframes) showing both bicycle wheels rotating around their exact hub centers and synchronized pedaling/leg motion; do NOT use <script>, <foreignObject>, event handlers, or external URLs."
)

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

// asciiLower lowercases only ASCII A-Z so byte indices remain identical to the
// original UTF-8 string (strings.ToLower can expand runes like Ⱥ -> ⱥ).
func asciiLower(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			if b.Len() == 0 {
				b.Grow(len(s))
				b.WriteString(s[:i])
			}
			b.WriteByte(c + ('a' - 'A'))
		} else if b.Len() > 0 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

func extractPelicanSVG(reply string) (string, bool) {
	trimmed := strings.TrimSpace(reply)
	lower := asciiLower(trimmed)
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
	pelicanErr         error
	pelicanResp        *parsedModelResponse
	pelicanCurl        string
	apiKey             string
}

func evaluateAuditFindings(rep *AuditReport, in probeEvalInput) {
	findings := make([]AuditFinding, 0, 8)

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

	// Short-circuit path: Step 1 confirmed auth failure or quota exhaustion on all probes.
	if in.shortCircuitReason != "" {
		rep.SystemToolOK = false
		rep.VisionOK = false
		detailErr := strings.TrimSpace(redact.ScrubLogText(redact.StripANSI(in.shortCircuitDetail), in.apiKey))
		skippedNames := i18n.T(
			"System+Tool 协议、原生 Vision (PNG)、动态鹈鹕 SVG / 流式",
			"System+Tool protocol, Native Vision (PNG), Animated Pelican SVG / Streaming",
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

	// 3. Implicit system prompt injection / input token bloat
	if c.BaseInputTokens >= 150 {
		findings = append(findings, AuditFinding{
			ID:       "input_bloat",
			Severity: "warn",
			Title:    i18n.T("检测到隐式系统提示注入或输入 Token 膨胀", "Implicit prompt injection or input token bloat"),
			Detail: i18n.Tf(
				"极短无系统词请求（\"OK\"）账单输入高达 %d tokens，疑似中转站静默注入前缀或虚报输入计费。",
				"Minimal prompt without system message billed %d input tokens, suggesting hidden prefix injection or input billing inflation.",
				c.BaseInputTokens,
			),
		})
	}

	// 4. System Prompt + Native Tool Calling protocol integrity
	rep.SystemToolOK = false
	if in.sysToolErr != nil || in.sysToolResp == nil {
		msg := ""
		if in.sysToolErr != nil {
			msg = redact.ScrubLogText(redact.StripANSI(in.sysToolErr.Error()), in.apiKey)
		}
		findings = append(findings, AuditFinding{
			ID:       "system_tool",
			Severity: "error",
			Title:    i18n.T("原生工具调用协议异常", "Native tool-calling protocol error"),
			Detail: i18n.Tf(
				"带 tools 与系统指令的请求失败：%s",
				"Request with native tools and system instructions failed: %s",
				msg,
			),
		})
	} else if len(in.sysToolResp.ToolCalls) == 0 {
		findings = append(findings, AuditFinding{
			ID:       "system_tool",
			Severity: "error",
			Title:    i18n.T("原生工具调用协议失效", "Native tool-calling protocol broken"),
			Detail: i18n.T(
				"模型未返回原生 Tool Call 结构，Agent 读写文件与执行命令将无法正常工作。",
				"Model did not emit a native tool call; Agent file edits and command execution will fail.",
			),
		})
	} else {
		matchedCode := false
		for _, tc := range in.sysToolResp.ToolCalls {
			if tc.Name != auditToolName {
				continue
			}
			if raw, ok := tc.Arguments["code"]; ok {
				if strings.EqualFold(strings.TrimSpace(fmt.Sprint(raw)), in.sysToolCode) {
					matchedCode = true
					break
				}
			}
			if strings.Contains(strings.ToUpper(tc.RawArgs), in.sysToolCode) {
				matchedCode = true
				break
			}
		}
		if matchedCode {
			rep.SystemToolOK = true
		} else {
			findings = append(findings, AuditFinding{
				ID:       "system_tool",
				Severity: "error",
				Title:    i18n.T("System Prompt 疑似被剥离或覆写", "System prompt likely stripped or overridden"),
				Detail: i18n.T(
					"模型触发了工具调用，但未能从系统指令中读取动态暗语，疑似中转站丢弃或篡改了系统提示词。",
					"Model invoked the tool but failed to echo the secret token from system instructions, suggesting system prompt stripping/overwriting.",
				),
			})
		}
	}

	// 5. Native Vision (in-memory PNG) probe
	rep.VisionOK = false
	if in.visionErr != nil || in.visionResp == nil {
		msg := ""
		if in.visionErr != nil {
			msg = redact.ScrubLogText(redact.StripANSI(in.visionErr.Error()), in.apiKey)
		}
		findings = append(findings, AuditFinding{
			ID:       "vision",
			Severity: "warn",
			Title:    i18n.T("原生多模态看图不可用", "Native vision (image input) unavailable"),
			Detail: i18n.Tf(
				"发送内联 PNG 图片探针失败（%s），可能不支持多模态或中转站剥离了图片块。",
				"Inline PNG vision probe failed (%s); multimodal input may be unsupported or stripped by relay.",
				msg,
			),
		})
	} else if matchVisionCode(in.visionResp.ReplyText, in.visionCode) {
		rep.VisionOK = true
	} else {
		findings = append(findings, AuditFinding{
			ID:       "vision",
			Severity: "warn",
			Title:    i18n.T("多模态识图未通过", "Vision image recognition failed"),
			Detail: i18n.T(
				"模型未能正确读出内联 PNG 中的 4 位高对比度字符，疑似图片被忽略、降级为纯文本路由或视觉能力残缺。",
				"Model failed to read the 4 high-contrast characters from the inline PNG; image payload may be ignored or routed to a text-only backend.",
			),
		})
	}

	// 6 & 7. Streaming integrity, speed/billing & Pelican SVG validity
	if in.pelicanErr != nil || in.pelicanResp == nil {
		msg := ""
		if in.pelicanErr != nil {
			msg = redact.ScrubLogText(redact.StripANSI(in.pelicanErr.Error()), in.apiKey)
		}
		findings = append(findings, AuditFinding{
			ID:       "pelican_svg",
			Severity: "warn",
			Title:    i18n.T("动态鹈鹕 SVG 探针请求失败", "Animated Pelican SVG probe failed"),
			Detail: i18n.Tf(
				"SVG 流式探针未能完成：%s",
				"Streaming SVG probe did not complete: %s",
				msg,
			),
		})
	} else {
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
	}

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
	fmt.Fprintf(&b, "%s\n", i18n.Tf(
		"模型：%s | 协议：%s | 鉴权：%s | 端点：%s",
		"Model: %s | Protocol: %s | Auth: %s | Endpoint: %s",
		redact.Redact(redact.StripANSI(rep.Model), redact.CollectEnvSecrets(apiKey)...), rep.Protocol, rep.AuthMode, rep.Endpoint,
	))
	fmt.Fprintf(&b, "%s\n", i18n.Tf(
		"网络握手：DNS %d ms / TCP %d ms / TLS %d ms（复用=%t）",
		"Network Handshake: DNS %d ms / TCP %d ms / TLS %d ms (reused=%t)",
		rep.Handshake.DNSMs, rep.Handshake.TCPMs, rep.Handshake.TLSMs, rep.Handshake.Reused,
	))
	fmt.Fprintf(&b, "%s\n", i18n.Tf(
		"5 路微并发：成功 %d/%d，429/529=%d，各路耗时=%s，极短输入计费=%d tokens",
		"5x Concurrency: %d/%d ok, 429/529=%d, latencies=%s, base_input_tokens=%d",
		rep.Concurrency.Succeeded, rep.Concurrency.Total, rep.Concurrency.RateLimited,
		formatLatencies(rep.Concurrency.LatenciesMs), rep.Concurrency.BaseInputTokens,
	))
	fmt.Fprintf(&b, "%s\n", i18n.Tf(
		"Agent 协议：System+Tool=%s | 原生 Vision(PNG)=%s",
		"Agent Protocol: System+Tool=%s | Native Vision(PNG)=%s",
		sysStatus, visStatus,
	))
	if skipped {
		fmt.Fprintf(&b, "%s\n", i18n.Tf(
			"流式与速度（动态鹈鹕 SVG）：%s（已跳过：%s）",
			"Streaming (Animated Pelican SVG): %s (skipped: %s)",
			skipTag, strings.Join(rep.SkippedProbes, ", "),
		))
	} else {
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
		fmt.Fprintf(&b, "%s\n", i18n.T("异常项（0）：无，全部 7 项体检均通过。", "Anomalies (0): None — all 7 checks passed."))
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
