package ui

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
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

func TestDiagLoggerRedactsSecretsAndPrunesOldFiles(t *testing.T) {
	restore := DisableQuickEdit()
	defer restore()

	logDir := t.TempDir()
	// Pre-seed 6 older run logs so creating a 7th prunes down to maxFiles=5.
	for i := 1; i <= 6; i++ {
		name := filepath.Join(logDir, "run-20260101-00000"+string(rune('0'+i))+"-1.jsonl")
		if err := os.WriteFile(name, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	logger, err := NewDiagLogger(logDir, 5)
	if err != nil {
		t.Fatalf("NewDiagLogger: %v", err)
	}
	secret := "my-custom-secret-token-xyz"
	logger.Log("info", "failed with "+secret+" and Authorization: Bearer tok-leak-999 and sk-live-abcdef123456", secret)
	if err := logger.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	entries, err := os.ReadDir(logDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 5 {
		t.Fatalf("expected pruned <= 5 log files, got %d", len(entries))
	}

	raw, err := os.ReadFile(logger.Path())
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	for _, forbidden := range []string{secret, "tok-leak-999", "sk-live-abcdef123456"} {
		if strings.Contains(content, forbidden) {
			t.Fatalf("diagnostic log leaked secret %q:\n%s", forbidden, content)
		}
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(content)), &parsed); err != nil {
		t.Fatalf("log line is not valid JSONL: %v\n%s", err, content)
	}
	if parsed["level"] != "info" || !strings.Contains(parsed["msg"], "[已脱敏]") {
		t.Fatalf("unexpected parsed log entry: %+v", parsed)
	}
}
