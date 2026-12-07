package ui

import (
	"bytes"
	"strings"
	"testing"
)

func TestMaskSecret(t *testing.T) {
	if got := MaskSecret(""); got != "(空)" {
		t.Fatalf("empty mask = %q", got)
	}
	if got := MaskSecret("sk-short12345"); got != strings.Repeat("*", len("sk-short12345")) {
		t.Fatalf("short mask = %q", got)
	}
	if got := MaskSecret("sk-1234567890abcdef1234"); got != "sk-123...1234" {
		t.Fatalf("long mask = %q", got)
	}
}

func TestRedactAndRenderError(t *testing.T) {
	secret := "sk-super-secret-value-9999"
	ue := &UserError{
		Title:    "请求失败 " + secret,
		Cause:    "上游报错包含 " + secret,
		Fix:      []string{"请检查 Key " + secret},
		ExitCode: ExitEnvBlocked,
	}
	var buf bytes.Buffer
	RenderError(&buf, ue, secret)
	out := buf.String()
	if strings.Contains(out, secret) {
		t.Fatalf("rendered error leaked secret: %s", out)
	}
	if !strings.Contains(out, "[已脱敏]") {
		t.Fatalf("expected redaction token in output: %s", out)
	}
	if got := ErrorExitCode(ue); got != ExitEnvBlocked {
		t.Fatalf("exit code = %d, want %d", got, ExitEnvBlocked)
	}
}

func TestConfirmNonTTYRefuses(t *testing.T) {
	var out, errOut bytes.Buffer
	p := NewPrinter(strings.NewReader("y\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }

	ok, err := p.Confirm("确认写入？(y/N): ")
	if err == nil || ok {
		t.Fatalf("expected non-TTY confirm refusal, got ok=%v err=%v", ok, err)
	}
}

func TestConfirmTTYAccepts(t *testing.T) {
	var out, errOut bytes.Buffer
	p := NewPrinter(strings.NewReader("y\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	ok, err := p.Confirm("确认写入？(y/N): ")
	if err != nil || !ok {
		t.Fatalf("expected TTY confirm true, got ok=%v err=%v", ok, err)
	}
}
