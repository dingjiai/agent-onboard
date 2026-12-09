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
