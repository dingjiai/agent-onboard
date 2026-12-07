package ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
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

func TestUserErrorDetailErrorAndRenderRedaction(t *testing.T) {
	customKey := "custom-provider-secret-98765"
	skKey := "sk-live-secret1234567890"
	bearerTok := "eyJhbGciOiJIUzI1NiJ9.secretpayload"

	underlying := errors.New(
		"npm ERR! code ECONNRESET\n" +
			"npm ERR! auth header Authorization: Bearer " + bearerTok + "\n" +
			"npm ERR! key=" + skKey + " custom=" + customKey + "\n",
	)
	ue := &UserError{
		Title: "安装 Codex CLI 失败",
		Cause: "执行 npm install 退出码 1",
		Fix:   []string{"稍后重试。"},
		Err:   underlying,
	}

	// 1. Detail() is compact, trimmed, and scrubs sk-... and Bearer tokens.
	detail := ue.Detail()
	if !strings.Contains(detail, "npm ERR! code ECONNRESET") {
		t.Fatalf("Detail() missing underlying npm error: %q", detail)
	}
	if strings.Contains(detail, "\n") {
		t.Fatalf("Detail() must be compact single-line: %q", detail)
	}
	for _, leaked := range []string{skKey, bearerTok} {
		if strings.Contains(detail, leaked) {
			t.Fatalf("Detail() leaked secret %q: %s", leaked, detail)
		}
	}

	// 2. UserError.Error() exposes underlying Err detail (for diaglog) and redacts secrets.
	errStr := ue.Error()
	if !strings.Contains(errStr, "npm ERR! code ECONNRESET") {
		t.Fatalf("UserError.Error() dropped ue.Err: %s", errStr)
	}
	for _, leaked := range []string{skKey, bearerTok} {
		if strings.Contains(errStr, leaked) {
			t.Fatalf("UserError.Error() leaked secret %q: %s", leaked, errStr)
		}
	}

	// 3. When Cause already contains ue.Err, Error() must not duplicate it.
	dupUE := &UserError{
		Title: "下载失败",
		Cause: "下载 https://mirror.example.com 失败：HTTP 503",
		Err:   errors.New("HTTP 503"),
	}
	if strings.Count(dupUE.Error(), "HTTP 503") != 1 {
		t.Fatalf("UserError.Error() duplicated detail already present in Cause: %s", dupUE.Error())
	}

	// 4. RenderError prints `  详情：` line and redacts explicit API key + sk-... + Bearer ...
	var buf bytes.Buffer
	RenderError(&buf, ue, customKey)
	rendered := buf.String()
	if !strings.Contains(rendered, "  详情：") || !strings.Contains(rendered, "npm ERR! code ECONNRESET") {
		t.Fatalf("RenderError missing detail line:\n%s", rendered)
	}
	for _, leaked := range []string{customKey, skKey, bearerTok} {
		if strings.Contains(rendered, leaked) {
			t.Fatalf("RenderError leaked secret %q:\n%s", leaked, rendered)
		}
	}

	// 5. RenderError caps overly long ue.Err detail cleanly at ~400 runes with valid UTF-8.
	longErr := &UserError{
		Title: "命令执行失败",
		Cause: "返回非零状态",
		Err:   errors.New(strings.Repeat("错误日志ABC", 120)),
	}
	var longBuf bytes.Buffer
	RenderError(&longBuf, longErr)
	longOut := longBuf.String()
	if !utf8.ValidString(longOut) {
		t.Fatalf("RenderError produced invalid UTF-8 when truncating")
	}
	for _, line := range strings.Split(longOut, "\n") {
		if strings.HasPrefix(line, "  详情：") {
			val := strings.TrimPrefix(line, "  详情：")
			if rLen := utf8.RuneCountInString(val); rLen > maxRenderDetailRunes {
				t.Fatalf("detail line exceeded %d runes: got %d", maxRenderDetailRunes, rLen)
			}
			if !strings.HasSuffix(val, "...") {
				t.Fatalf("expected truncated detail line to end with '...', got: %q", val)
			}
		}
	}
}
