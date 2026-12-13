package ui

import (
	"bytes"
	"strings"
	"testing"
)

func boolPtr(v bool) *bool { return &v }

func assertNoBoxDrawing(t *testing.T, rendered string) {
	t.Helper()
	for _, ch := range []string{"╭", "╮", "│", "╰", "╯", "├", "┤", "======", "------"} {
		if strings.Contains(rendered, ch) {
			t.Fatalf("borderless UI must not emit %q, got:\n%s", ch, rendered)
		}
	}
}

func TestPrinterRichStyleBorderlessAndFallback(t *testing.T) {
	t.Run("rich mode renders ANSI colors, status icons, and borderless layout", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader(""), &out, &errOut)
		p.ForceRichStyle = boolPtr(true)
		p.RegisterSecret("sk-secret-value-999999")

		p.Banner("agent-onboard", "v0.2.0")
		p.Step(1, 2, "检查运行环境")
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
		assertNoBoxDrawing(t, got)
		for _, want := range []string{"✓", "⚠", "✗", "\x1b[", "设备检测摘要", "[1/2] 检查运行环境", "[已脱敏]"} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected rich output to contain %q, got:\n%s", want, got)
			}
		}
		if strings.Contains(got, "sk-secret-value-999999") {
			t.Fatalf("rich output leaked registered secret:\n%s", got)
		}
	})

	t.Run("plain fallback mode keeps ASCII tags without ANSI escape sequences or box lines", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader(""), &out, &errOut)
		p.ForceRichStyle = boolPtr(false)

		p.Banner("agent-onboard", "v0.2.0")
		p.Step(1, 1, "检查环境")
		p.OK("Node.js v22.14.0")
		p.Warn("未检测到 Codex App")
		p.Fail("连接失败")
		p.Menu("agent-onboard", "v0.2.0  ·  尚未安装 AI 助手", []MenuItem{
			{Key: "1", Title: "安装组件", Desc: "Codex / Claude / Antigravity", Badge: "推荐", BadgeStatus: StatusOK},
		})

		got := out.String()
		if strings.Contains(got, "\x1b[") {
			t.Fatalf("plain fallback must not emit ANSI escapes, got:\n%s", got)
		}
		assertNoBoxDrawing(t, got)
		for _, want := range []string{"agent-onboard", "[通过]", "[提示]", "[不通过]", "[1]", "安装组件", "[推荐]"} {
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
	if got := displayWidth(ansiBoldCyn + "✓ ⚠ ✗ ○ ● ↑ — · • “hi”" + ansiReset); got != 22 {
		t.Fatalf("displayWidth(1-col symbols with ANSI) = %d, want 22", got)
	}
	if got := displayWidth("🚀测试"); got != 6 {
		t.Fatalf("displayWidth(emoji+CJK) = %d, want 6", got)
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

func TestBorderlessMenuTiersSpacingAndRenderError(t *testing.T) {
	items := []MenuItem{
		{Key: "1", Title: "安装组件", Desc: "Codex / Claude / Antigravity", Tier: MenuTierPrimary},
		{Key: "2", Title: "检查升级", Desc: "已装助手、运行依赖与工具本体"},
		{Key: "3", Title: "辅助检查", Desc: "二级青色", Tier: MenuTierSecondary},
		{Key: "4", Title: "账号配置", Desc: "API Key / 官方登录 / 测连通", Badge: "可选", BadgeStatus: StatusOK, SpaceBefore: true, Tier: MenuTierMuted},
		{Key: "0", Title: "退出"},
	}

	var out, errOut bytes.Buffer
	p := NewPrinter(strings.NewReader(""), &out, &errOut)
	p.ForceRichStyle = boolPtr(true)
	p.Menu("agent-onboard", "v1.0.0  ·  尚未安装 AI 助手", items)
	got := out.String()
	assertNoBoxDrawing(t, got)

	// Header + subtitle on one line followed by a blank line.
	if !strings.Contains(got, ansiBoldCyn+"agent-onboard"+ansiReset+"  "+ansiDim+"v1.0.0  ·  尚未安装 AI 助手"+ansiReset+"\n\n") {
		t.Fatalf("expected single-line header+subtitle with trailing blank line:\n%q", got)
	}
	// Primary: bold green key & title.
	if !strings.Contains(got, ansiBoldGrn+"[1]"+ansiReset+" "+ansiBoldGrn+"安装组件") {
		t.Fatalf("expected MenuTierPrimary bold green key and title:\n%q", got)
	}
	// Default: bold cyan key & bold white title.
	if !strings.Contains(got, ansiBoldCyn+"[2]"+ansiReset+" "+ansiBoldWht+"检查升级") {
		t.Fatalf("expected MenuTierDefault bold cyan key and bold white title:\n%q", got)
	}
	// Secondary: non-bold cyan key & unstyled title.
	if !strings.Contains(got, ansiCyan+"[3]"+ansiReset+" 辅助检查") {
		t.Fatalf("expected MenuTierSecondary non-bold cyan key and default-fg title:\n%q", got)
	}
	// SpaceBefore inserts a blank line before [4] and Muted styles key/title/badge without nesting ansiDim.
	if !strings.Contains(got, "\n\n  "+ansiDim+"[4]"+ansiReset+" "+ansiDim+"账号配置") {
		t.Fatalf("expected SpaceBefore blank line and MenuTierMuted styling on [4]:\n%q", got)
	}
	if !strings.Contains(got, ansiDim+"[可选]"+ansiReset) || strings.Contains(got, ansiDim+ansiDim) {
		t.Fatalf("expected muted badge without nested ansiDim:\n%q", got)
	}
	// Key "0" with empty Tier auto-mutes.
	if !strings.Contains(got, ansiDim+"[0]"+ansiReset+" "+ansiDim+"退出") {
		t.Fatalf("expected key 0 with empty Tier to auto-mute:\n%q", got)
	}

	// RenderError in rich mode is borderless with red title and 4-space indented details.
	p.RenderError(&UserError{
		Title:  "请求失败",
		Cause:  "接口返回 402 余额不足",
		Fix:    []string{"检查服务商账户余额", "切换其他可用接口地址"},
		DocURL: "https://docs.example.com/billing",
	})
	errRendered := errOut.String()
	assertNoBoxDrawing(t, errRendered)
	if !strings.Contains(errRendered, ansiBoldRed+"✗ 请求失败"+ansiReset) {
		t.Fatalf("expected red borderless error title in:\n%q", errRendered)
	}
	if !strings.Contains(errRendered, "    "+ansiDim+"原因："+ansiReset+"接口返回 402 余额不足") {
		t.Fatalf("expected 4-space indented cause in:\n%q", errRendered)
	}
}

func TestClearScreenGuardAndJustClearedReset(t *testing.T) {
	var out, errOut bytes.Buffer
	p := NewPrinter(strings.NewReader(""), &out, &errOut)
	p.ForceRichStyle = boolPtr(true)

	if p.CanClearScreen() {
		t.Fatalf("expected CanClearScreen() == false on bytes.Buffer without ForceClearScreen")
	}
	p.ClearScreen()
	if out.Len() != 0 {
		t.Fatalf("ClearScreen must be no-op when CanClearScreen() is false, got %q", out.String())
	}

	t.Setenv("AGENT_ONBOARD_NO_CLEAR", "1")
	p.IsOutTTYFunc = func() bool { return true }
	if p.CanClearScreen() {
		t.Fatalf("expected AGENT_ONBOARD_NO_CLEAR=1 to disable CanClearScreen()")
	}

	p.ForceClearScreen = boolPtr(true)
	if !p.CanClearScreen() {
		t.Fatalf("expected ForceClearScreen=true to enable CanClearScreen()")
	}

	// ClearScreen followed by CardStart suppresses leading newline so title starts flush at top.
	p.ClearScreen()
	p.CardStart("顶格卡片")
	p.CardLine("内容")
	p.CardEnd()
	afterSeq := strings.TrimPrefix(out.String(), clearScreenSeq)
	if strings.HasPrefix(afterSeq, "\n") {
		t.Fatalf("expected no leading newline immediately after ClearScreen(), got %q", afterSeq)
	}
	if !strings.HasPrefix(stripANSICSI(afterSeq), "  顶格卡片") {
		t.Fatalf("expected borderless indented card title immediately after ClearScreen(), got %q", stripANSICSI(afterSeq))
	}

	// Second card without ClearScreen keeps separator newline.
	out.Reset()
	p.CardStart("第二张卡片")
	p.CardLine("内容")
	p.CardEnd()
	if !strings.HasPrefix(out.String(), "\n") {
		t.Fatalf("expected separator newline before second card, got %q", out.String())
	}

	// ClearScreen followed by Println strips leading newline and resets justCleared.
	out.Reset()
	p.ClearScreen()
	p.Println("\n请选择助手：")
	afterPrintln := strings.TrimPrefix(out.String(), clearScreenSeq)
	if strings.HasPrefix(afterPrintln, "\n") {
		t.Fatalf("expected Println after ClearScreen to strip leading newline, got %q", afterPrintln)
	}
	out.Reset()
	p.CardStart("后续卡片")
	p.CardLine("内容")
	p.CardEnd()
	if !strings.HasPrefix(out.String(), "\n") {
		t.Fatalf("expected justCleared to be reset by Println, got %q", out.String())
	}
}
