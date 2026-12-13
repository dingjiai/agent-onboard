package ui

import (
	"bytes"
	"strings"
	"testing"
)

func boolPtr(v bool) *bool { return &v }

func TestPrinterRichStyleRoundedCardsAndFallback(t *testing.T) {
	t.Run("rich mode renders ANSI colors, green checkmarks, and rounded cards", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader(""), &out, &errOut)
		p.ForceRichStyle = boolPtr(true)
		p.RegisterSecret("sk-secret-value-999999")

		p.Banner("agent-onboard", "v0.2.0")
		p.OK("Node.js v22.14.0")
		p.Warn("未检测到 Codex App")
		p.Fail("连接失败 sk-secret-value-999999")
		p.CardStart("设备检测摘要")
		p.CardRows([]CardRow{
			{Label: "操作系统", Value: "Windows 11 (amd64)", Status: StatusOK},
			{Label: "Codex CLI", Value: "未安装", Status: StatusWarn, Subtext: "可前往安装"},
		})
		p.CardEnd()

		got := out.String()
		for _, want := range []string{"╭", "│", "╰", "✓", "⚠", "✗", "\x1b[", "设备检测摘要", "[已脱敏]"} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected rich output to contain %q, got:\n%s", want, got)
			}
		}
		if strings.Contains(got, "sk-secret-value-999999") {
			t.Fatalf("rich output leaked registered secret:\n%s", got)
		}
	})

	t.Run("plain fallback mode keeps ASCII tags without ANSI escape sequences", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader(""), &out, &errOut)
		p.ForceRichStyle = boolPtr(false)

		p.Banner("agent-onboard", "v0.2.0")
		p.OK("Node.js v22.14.0")
		p.Warn("未检测到 Codex App")
		p.Fail("连接失败")
		p.Menu("主菜单", "自由选择模块", []MenuItem{
			{Key: "1", Title: "检测设备", Desc: "纯只读检测", Badge: "推荐", BadgeStatus: StatusOK},
		})

		got := out.String()
		if strings.Contains(got, "\x1b[") {
			t.Fatalf("plain fallback must not emit ANSI escapes, got:\n%s", got)
		}
		for _, want := range []string{"======", "[通过]", "[提示]", "[不通过]", "[1]", "检测设备", "[推荐]"} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected plain output to contain %q, got:\n%s", want, got)
			}
		}
	})

	t.Run("NO_COLOR disables rich style even on TTY output", func(t *testing.T) {
		t.Setenv("NO_COLOR", "1")
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader(""), &out, &errOut)
		p.IsOutTTYFunc = func() bool { return true }
		if p.RichStyle() {
			t.Fatalf("expected RichStyle() == false when NO_COLOR is set")
		}
	})
}

func TestDisplayWidthAndPadding(t *testing.T) {
	if got := displayWidth("Node.js"); got != 7 {
		t.Fatalf("displayWidth(Node.js) = %d, want 7", got)
	}
	if got := displayWidth("操作系统"); got != 8 {
		t.Fatalf("displayWidth(操作系统) = %d, want 8", got)
	}
	padded := padRightDisplay("操作系统", 12)
	if displayWidth(padded) != 12 {
		t.Fatalf("padded displayWidth = %d, want 12 (%q)", displayWidth(padded), padded)
	}
}

func TestEnableVirtualTerminalSafeUnderMockHooks(t *testing.T) {
	restoreMock := stubConsoleHooksForTest()
	defer restoreMock()

	restoreVT := EnableVirtualTerminal()
	defer restoreVT()
}

func stripANSICSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			if end, ok := skipANSICSI(s, i); ok {
				i = end
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func assertBoxLinesAligned(t *testing.T, rendered string, maxOuter int) {
	t.Helper()
	lines := strings.Split(strings.TrimRight(rendered, "\n"), "\n")
	var boxLines []string
	for _, ln := range lines {
		plain := stripANSICSI(ln)
		if strings.HasPrefix(plain, "╭") || strings.HasPrefix(plain, "│") || strings.HasPrefix(plain, "├") || strings.HasPrefix(plain, "╰") {
			boxLines = append(boxLines, plain)
		}
	}
	if len(boxLines) < 2 {
		t.Fatalf("expected at least 2 box lines, got %d:\n%s", len(boxLines), rendered)
	}
	wantW := displayWidth(boxLines[0])
	if maxOuter > 0 && wantW > maxOuter {
		t.Fatalf("box width %d exceeds maxOuter %d:\n%s", wantW, maxOuter, strings.Join(boxLines, "\n"))
	}
	if !strings.HasPrefix(boxLines[0], "╭") || !strings.HasSuffix(boxLines[0], "╮") {
		t.Fatalf("top border not closed: %q", boxLines[0])
	}
	last := boxLines[len(boxLines)-1]
	if !strings.HasPrefix(last, "╰") || !strings.HasSuffix(last, "╯") {
		t.Fatalf("bottom border not closed: %q", last)
	}
	for i, bl := range boxLines {
		if gotW := displayWidth(bl); gotW != wantW {
			t.Fatalf("box line %d width = %d, want %d: %q\nfull box:\n%s", i, gotW, wantW, bl, strings.Join(boxLines, "\n"))
		}
		if i > 0 && i < len(boxLines)-1 {
			if strings.HasPrefix(bl, "├") {
				if !strings.HasSuffix(bl, "┤") {
					t.Fatalf("divider line %d not closed with ┤: %q", i, bl)
				}
				inner := strings.TrimSuffix(strings.TrimPrefix(bl, "├"), "┤")
				if inner == "" || strings.Trim(inner, "─") != "" {
					t.Fatalf("divider line %d interior must be all ─: %q", i, bl)
				}
			} else if !strings.HasPrefix(bl, "│") || !strings.HasSuffix(bl, "│") {
				t.Fatalf("content line %d missing side borders: %q", i, bl)
			}
		}
	}
}

func TestFullBoxedCardsMenuBannerAndErrorAlignment(t *testing.T) {
	t.Run("menu, card, banner, and RenderError render four-sided equal-width boxes", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader(""), &out, &errOut)
		p.ForceRichStyle = boolPtr(true)

		p.Banner("agent-onboard 🚀", "v1.0.0 · 纯开源")
		assertBoxLinesAligned(t, out.String(), defaultBoxMaxOuter)
		out.Reset()

		p.Menu("agent-onboard — AI 编程助手工作台", "版本 v1.0.0 | 纯开源 · 免管理员", []MenuItem{
			{Key: "1", Title: "检测设备", Desc: "纯只读查看系统 / Node / Codex", Badge: "只读", BadgeStatus: StatusOK},
			{Key: "0", Title: "退出", Desc: "关闭工具"},
		})
		assertBoxLinesAligned(t, out.String(), defaultBoxMaxOuter)
		out.Reset()

		p.CardStart("设备检测摘要")
		p.CardRows([]CardRow{
			{Label: "模型回复", Value: "“你好，一切正常”", Status: StatusOK, Subtext: "耗时 120 ms · 鉴权 Bearer"},
			{Label: "多行测试", Value: "第一行\t缩进\n第二行", Status: StatusWarn},
		})
		p.CardLine("")
		p.CardMuted("底部说明")
		p.CardEnd()
		assertBoxLinesAligned(t, out.String(), defaultBoxMaxOuter)

		p.RenderError(&UserError{
			Title:  "请求失败",
			Cause:  "接口返回 402 余额不足",
			Fix:    []string{"检查服务商账户余额", "切换其他可用接口地址"},
			DocURL: "https://docs.example.com/billing",
		})
		assertBoxLinesAligned(t, errOut.String(), defaultBoxMaxOuter)
		if !strings.Contains(errOut.String(), "✗ 请求失败") {
			t.Fatalf("expected error title with icon in:\n%s", errOut.String())
		}
	})

	t.Run("narrow terminal wraps with hanging indent, truncates long title, and preserves ANSI color", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader(""), &out, &errOut)
		p.ForceRichStyle = boolPtr(true)
		p.TermWidthFunc = func() int { return 52 }

		p.Menu("连通性诊断结果（这是一个非常非常长的标题用于触发窄终端截断测试）", "副标题 · 自动折行", []MenuItem{
			{Key: "1", Title: "检测设备", Desc: "纯只读查看系统与运行依赖以及配置密钥状态是否就绪并且验证奇数列中文折行对齐", Badge: "只读", BadgeStatus: StatusOK},
		})
		got := out.String()
		assertBoxLinesAligned(t, got, 51)
		if !strings.Contains(got, "...") {
			t.Fatalf("expected truncated long title with ellipsis:\n%s", got)
		}
		// Verify continuation line re-applies dim ANSI color for wrapped description and closes before right border.
		rawLines := strings.Split(strings.TrimSpace(got), "\n")
		foundWrappedDim := false
		for _, rl := range rawLines {
			if strings.Contains(rl, "│") && strings.Contains(rl, ansiDim) && strings.Contains(rl, ansiReset) {
				if strings.Count(rl, ansiDim) >= 1 && strings.HasSuffix(rl, ansiCyan+"│"+ansiReset) {
					foundWrappedDim = true
				}
			}
		}
		if !foundWrappedDim {
			t.Fatalf("expected wrapped lines to preserve ANSI dim color and cleanly close right border:\n%q", got)
		}
	})

	t.Run("displayWidth skips ANSI CSI and preserves 1-col symbols vs 2-col emoji/CJK", func(t *testing.T) {
		if got := displayWidth(ansiBoldCyn + "✓ ⚠ ✗ ○ ● ↑ — · • “hi”" + ansiReset); got != 22 {
			t.Fatalf("displayWidth(1-col symbols with ANSI) = %d, want 22", got)
		}
		if got := displayWidth("🚀测试"); got != 6 {
			t.Fatalf("displayWidth(emoji+CJK) = %d, want 6", got)
		}
	})

	t.Run("MenuTier hierarchy, auto-muted key 0, SpaceBefore/DividerBefore, and narrow wrap SGR isolation", func(t *testing.T) {
		items := []MenuItem{
			{Key: "1", Title: "检测设备", Desc: "辅助诊断层级描述", Tier: MenuTierSecondary},
			{Key: "2", Title: "安装组件", Desc: "默认核心层级描述"},
			{Key: "6", Title: "打开终端", Desc: "高频主出口绿色焦点并且补充一段超长描述用于验证窄终端悬挂折行时的颜色隔离", SpaceBefore: true, Tier: MenuTierPrimary},
			{Key: "7", Title: "维护工具", Desc: "低频系统退隐描述同样补充一段较长文字用于验证暗灰折行", Badge: "系统", BadgeStatus: StatusOK, DividerBefore: true, Tier: MenuTierMuted},
			{Key: "0", Title: "返回主菜单", Desc: "零值 Tier 自动退隐"},
		}

		// Standard width
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader(""), &out, &errOut)
		p.ForceRichStyle = boolPtr(true)
		p.TermWidthFunc = func() int { return 120 }
		p.Menu("四段工作台", "版本 v1.0.0 | 纯开源", items)
		got := out.String()
		assertBoxLinesAligned(t, got, 119)

		// Verify 2 dividers: subtitle divider + DividerBefore on [7]
		if strings.Count(got, ansiCyan+"├"+ansiReset) != 2 || strings.Count(got, ansiCyan+"┤"+ansiReset) != 2 {
			t.Fatalf("expected 2 cyan-edged inner dividers, got:\n%q", got)
		}
		// Primary: bold green key & title
		if !strings.Contains(got, ansiBoldGrn+"[6]"+ansiReset) || !strings.Contains(got, ansiBoldGrn+"打开终端") {
			t.Fatalf("expected MenuTierPrimary bold green key and title:\n%q", got)
		}
		// Secondary: non-bold cyan key and unstyled title
		if !strings.Contains(got, ansiCyan+"[1]"+ansiReset+" 检测设备") {
			t.Fatalf("expected MenuTierSecondary non-bold cyan key and default-fg title:\n%q", got)
		}
		// Muted: dim key/title/badge, no double-nested dim
		if !strings.Contains(got, ansiDim+"[7]"+ansiReset+" "+ansiDim+"维护工具") || !strings.Contains(got, ansiDim+"[系统]"+ansiReset) {
			t.Fatalf("expected MenuTierMuted dim key, title, and muted badge:\n%q", got)
		}
		if strings.Contains(got, ansiDim+ansiDim) {
			t.Fatalf("MenuTierMuted must not nest ansiDim:\n%q", got)
		}
		// Key "0" with empty Tier auto-mutes
		if !strings.Contains(got, ansiDim+"[0]"+ansiReset+" "+ansiDim+"返回主菜单") {
			t.Fatalf("expected key 0 with empty Tier to auto-mute:\n%q", got)
		}

		// Narrow width wrap & SGR isolation
		out.Reset()
		p.TermWidthFunc = func() int { return 54 }
		p.Menu("四段工作台", "版本 v1.0.0 | 纯开源", items)
		narrow := out.String()
		assertBoxLinesAligned(t, narrow, 53)
		for _, ln := range strings.Split(strings.TrimSpace(narrow), "\n") {
			if strings.HasPrefix(stripANSICSI(ln), "│") && !strings.HasSuffix(ln, ansiCyan+"│"+ansiReset) {
				t.Fatalf("wrapped line right border missing clean cyan styling: %q", ln)
			}
		}

		// Plain fallback must emit zero ANSI and zero box characters
		out.Reset()
		p.ForceRichStyle = boolPtr(false)
		p.Menu("四段工作台", "版本 v1.0.0", items)
		plain := out.String()
		if strings.Contains(plain, "\x1b[") || strings.Contains(plain, "├") || strings.Contains(plain, "╭") {
			t.Fatalf("plain fallback must not emit ANSI or box chars:\n%q", plain)
		}
	})
}

func TestClearScreenGuardAndJustClearedReset(t *testing.T) {
	var out, errOut bytes.Buffer
	p := NewPrinter(strings.NewReader(""), &out, &errOut)
	p.ForceRichStyle = boolPtr(true)

	// Non-TTY buffer cannot clear screen by default.
	if p.CanClearScreen() {
		t.Fatalf("expected CanClearScreen() == false on bytes.Buffer without ForceClearScreen")
	}
	p.ClearScreen()
	if out.Len() != 0 {
		t.Fatalf("ClearScreen must be no-op when CanClearScreen() is false, got %q", out.String())
	}

	// AGENT_ONBOARD_NO_CLEAR=1 disables clear screen even when IsOutTTYFunc returns true.
	t.Setenv("AGENT_ONBOARD_NO_CLEAR", "1")
	p.IsOutTTYFunc = func() bool { return true }
	if p.CanClearScreen() {
		t.Fatalf("expected AGENT_ONBOARD_NO_CLEAR=1 to disable CanClearScreen()")
	}

	// ForceClearScreen short-circuits for deterministic tests.
	p.ForceClearScreen = boolPtr(true)
	if !p.CanClearScreen() {
		t.Fatalf("expected ForceClearScreen=true to enable CanClearScreen()")
	}

	// ClearScreen followed by CardStart..CardEnd suppresses leading newline so box starts flush at top-left.
	p.ClearScreen()
	p.CardStart("顶格卡片")
	p.CardLine("内容")
	p.CardEnd()
	afterSeq := strings.TrimPrefix(out.String(), clearScreenSeq)
	if strings.HasPrefix(afterSeq, "\n") {
		t.Fatalf("expected no leading newline immediately after ClearScreen(), got %q", afterSeq)
	}
	if !strings.HasPrefix(stripANSICSI(afterSeq), "╭─ 顶格卡片") {
		t.Fatalf("expected box top border immediately after ClearScreen(), got %q", stripANSICSI(afterSeq))
	}

	// Second card without ClearScreen keeps separator newline.
	out.Reset()
	p.CardStart("第二张卡片")
	p.CardLine("内容")
	p.CardEnd()
	if !strings.HasPrefix(out.String(), "\n") {
		t.Fatalf("expected separator newline before second card, got %q", out.String())
	}

	// ClearScreen followed by Println("\n请选择...") strips leading newline and resets justCleared.
	out.Reset()
	p.ClearScreen()
	p.Println("\n请选择助手：")
	afterPrintln := strings.TrimPrefix(out.String(), clearScreenSeq)
	if strings.HasPrefix(afterPrintln, "\n") {
		t.Fatalf("expected Println after ClearScreen to strip leading newline, got %q", afterPrintln)
	}
	// Subsequent card must not have its separator newline eaten because Println already reset justCleared.
	out.Reset()
	p.CardStart("后续卡片")
	p.CardLine("内容")
	p.CardEnd()
	if !strings.HasPrefix(out.String(), "\n") {
		t.Fatalf("expected justCleared to be reset by Println, got %q", out.String())
	}
}
