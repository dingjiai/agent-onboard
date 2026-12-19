package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/redact"
	"golang.org/x/term"
)

func TestMain(m *testing.M) {
	for _, k := range []string{
		"AGENT_ONBOARD_API_KEY",
		"OPENAI_API_KEY",
		"ANTHROPIC_API_KEY",
		"ANTHROPIC_AUTH_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN",
	} {
		_ = os.Setenv(k, "")
	}
	restoreConsole := stubConsoleHooksForTest()
	code := m.Run()
	restoreConsole()
	os.Exit(code)
}

func TestMaskSecret(t *testing.T) {
	if got := redact.MaskSecret(""); got != "(空)" {
		t.Fatalf("empty mask = %q", got)
	}
	if got := redact.MaskSecret("sk-short12345"); got != strings.Repeat("*", len("sk-short12345")) {
		t.Fatalf("short mask = %q", got)
	}
	if got := redact.MaskSecret("sk-1234567890abcdef1234"); got != "sk-123...1234" {
		t.Fatalf("long mask = %q", got)
	}
	cjkSecret := "密钥前缀测试1234567890尾部密钥"
	maskedCJK := redact.MaskSecret(cjkSecret)
	if !utf8.ValidString(maskedCJK) || strings.Contains(maskedCJK, "1234567890") {
		t.Fatalf("MaskSecret(CJK) produced invalid UTF-8 or leaked middle runes: %q", maskedCJK)
	}
}

func TestRedactAndRenderError(t *testing.T) {
	secret := "sk-super-secret-value-9999"
	ue := &UserError{
		Title:       "请求失败 " + secret,
		Cause:       "上游报错包含 " + secret,
		Fix:         []string{"请检查 Key " + secret},
		DocURL:      "https://docs.example.com/setup?api_key=url-qkey-999&ref=" + secret,
		FallbackURL: "https://user:urlpass123@mirror.example.com/download?token=fb-tok-777",
		ExitCode:    ExitEnvBlocked,
	}
	var buf bytes.Buffer
	RenderError(&buf, ue, secret)
	out := buf.String()
	for _, leaked := range []string{secret, "url-qkey-999", "urlpass123", "fb-tok-777"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("rendered error leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "[已脱敏]") {
		t.Fatalf("expected redaction token in output: %s", out)
	}
	if got := ErrorExitCode(ue); got != ExitEnvBlocked {
		t.Fatalf("exit code = %d, want %d", got, ExitEnvBlocked)
	}
}

func TestConfirmNonTTYRefusesAndTTYAccepts(t *testing.T) {
	var out, errOut bytes.Buffer
	p := NewPrinter(strings.NewReader("y\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }
	if ok, err := p.Confirm("确认写入？(y/N): "); err == nil || ok {
		t.Fatalf("expected non-TTY confirm refusal, got ok=%v err=%v", ok, err)
	}

	p2 := NewPrinter(strings.NewReader("y\n"), &out, &errOut)
	p2.IsTTYFunc = func() bool { return true }
	if ok, err := p2.Confirm("确认写入？(y/N): "); err != nil || !ok {
		t.Fatalf("expected TTY confirm true, got ok=%v err=%v", ok, err)
	}
}

func TestDiagLoggerRedactsSecretsPrunesAndSyncs(t *testing.T) {
	restoreMock := stubConsoleHooksForTest()
	defer restoreMock()

	restore := DisableQuickEdit()
	defer restore()

	var nilLogger *DiagLogger
	if err := nilLogger.Sync(); err != nil {
		t.Fatalf("nil Sync() returned error: %v", err)
	}

	logDir := t.TempDir()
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
	if err := logger.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if err := logger.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	entries, err := os.ReadDir(logDir)
	if err != nil || len(entries) > 5 {
		t.Fatalf("expected pruned <= 5 log files, got %d (err=%v)", len(entries), err)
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
	if err := json.Unmarshal([]byte(strings.TrimSpace(content)), &parsed); err != nil || parsed["level"] != "info" {
		t.Fatalf("invalid JSONL entry: err=%v parsed=%+v", err, parsed)
	}

	// Symlink log directory and symlink target file must be rejected.
	realDir := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "link-logs")
	if err := os.Symlink(realDir, linkDir); err == nil {
		if l, lErr := NewDiagLogger(linkDir, 5); lErr == nil {
			_ = l.Close()
			t.Fatalf("expected NewDiagLogger to reject symlink logDir")
		}
	}
	fixedNow := diagNowFn()
	origNow := diagNowFn
	diagNowFn = func() time.Time { return fixedNow }
	defer func() { diagNowFn = origNow }()
	symLogDir := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "outside.jsonl")
	if err := os.WriteFile(outsideFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	symName := filepath.Join(symLogDir, "run-"+fixedNow.Format("20060102-150405")+"-"+strconv.Itoa(os.Getpid())+".jsonl")
	if err := os.Symlink(outsideFile, symName); err == nil {
		if l, lErr := NewDiagLogger(symLogDir, 5); lErr == nil {
			_ = l.Close()
			t.Fatalf("expected NewDiagLogger to reject symlink log file")
		}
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

	detail := ue.Detail()
	if !strings.Contains(detail, "npm ERR! code ECONNRESET") || strings.Contains(detail, "\n") {
		t.Fatalf("unexpected Detail(): %q", detail)
	}
	for _, leaked := range []string{skKey, bearerTok} {
		if strings.Contains(detail, leaked) || strings.Contains(ue.Error(), leaked) {
			t.Fatalf("leaked secret %q", leaked)
		}
	}

	var buf bytes.Buffer
	RenderError(&buf, ue, customKey)
	rendered := buf.String()
	for _, leaked := range []string{customKey, skKey, bearerTok} {
		if strings.Contains(rendered, leaked) {
			t.Fatalf("RenderError leaked secret %q:\n%s", leaked, rendered)
		}
	}

	var dedupBuf bytes.Buffer
	ue.FixesPrinted = true
	RenderError(&dedupBuf, ue)
	if strings.Contains(dedupBuf.String(), "稍后重试") {
		t.Fatalf("RenderError should omit Fix list when FixesPrinted=true, got:\n%s", dedupBuf.String())
	}
}

func TestShouldPauseForConsole(t *testing.T) {
	tests := []struct {
		name      string
		procCount uint32
		parentExe string
		stdinTTY  bool
		stdoutTTY bool
		want      bool
	}{
		{name: "no console attached", procCount: 0, parentExe: "", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "classic conhost single process", procCount: 1, parentExe: "", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt double-click explorer.exe", procCount: 2, parentExe: "explorer.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver 7zFM.exe", procCount: 2, parentExe: `C:\Program Files\7-Zip\7zFM.exe`, stdinTTY: true, stdoutTTY: true, want: true},
		{name: "redirected stdout never pauses", procCount: 1, parentExe: "", stdinTTY: true, stdoutTTY: false, want: false},
		{name: "shared console from powershell.exe", procCount: 2, parentExe: "powershell.exe", stdinTTY: true, stdoutTTY: true, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldPauseForConsole(tc.procCount, tc.parentExe, tc.stdinTTY, tc.stdoutTTY); got != tc.want {
				t.Fatalf("shouldPauseForConsole(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestScrubLogTextAndJSONCoreContracts(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_API_KEY", "env-ao-secret-998877")
	t.Setenv("ANTHROPIC_API_KEY", "ak-env-anthropic-key-887766")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "cr-env-anthropic-tok-443322")

	t.Run("short env secret ignored", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", "abc")
		if got := redact.ScrubLogText("hello abc world"); got != "hello abc world" {
			t.Fatalf("short env var over-scrubbed: %q", got)
		}
	})

	t.Run("url proxy bearer sk query kv", func(t *testing.T) {
		raw := strings.Join([]string{
			"proxy=http://alice@corp.com:pass999@proxy:8080/u@v",
			`ad=http://CORP\alice:secret888@proxy:8080/path`,
			"已识别 Windows 系统代理（https://CORP\\bob:ad-secret-777@proxy.corp.local:8443），端口连通正常",
			"wininet=http=corpuser:corppass666@proxy.corp.local:8080;https=u2:pass555@proxy2.corp.local:8443",
			"Authorization: Bearer tok-abc-123 and Authorization: Basic dXNlcjpwYXNz==",
			"keys sk-test-secret-1234567890 and sk-proj-AbCdEf0123456789_xyz",
			"GET https://api.example.com/v1?has_token=1&is_secret=true&api_key=qsecret1&token=qtok2&safe=ok",
			`error: "api_key": "sec-nonshadow" password='toml-pass-2'`,
		}, "\n")
		got := redact.ScrubLogText(raw)
		for _, leaked := range []string{
			"pass999", "secret888", "ad-secret-777", "corppass666", "pass555",
			"tok-abc-123", "dXNlcjpwYXNz==", "sk-test-secret-1234567890", "sk-proj-AbCdEf0123456789_xyz",
			"qsecret1", "qtok2", "sec-nonshadow", "toml-pass-2",
		} {
			if strings.Contains(got, leaked) {
				t.Fatalf("leaked %q in:\n%s", leaked, got)
			}
		}
		if again := redact.ScrubLogText(got); again != got {
			t.Fatalf("ScrubLogText not idempotent:\nfirst: %s\nsecond: %s", got, again)
		}
	})

	t.Run("UI false-positive regression checks", func(t *testing.T) {
		safeStrings := []string{
			"Token 已过期，请重新登录",
			"--api-key 参数已禁用",
			"invalid token value",
			"ApiKey 未配置，请运行 configure",
			"当前 API Key：" + redact.MaskSecret("sk-1234567890abcdef1234"),
			"https://registry.npmmirror.com/@openai/codex",
			"has_token=1 is_secret=true has_api_key=false",
			"disk-1234567890 task-1234567890 max_output_tokens=16",
		}
		for _, s := range safeStrings {
			if got := redact.ScrubLogText(s); got != s {
				t.Errorf("ScrubLogText over-scrubbed legitimate UI text:\ninput: %q\ngot:   %q", s, got)
			}
		}
	})

	t.Run("ScrubJSONBytes preserves numbers booleans and scrubs sensitive keys", func(t *testing.T) {
		raw := []byte(`{
			"free_disk_bytes": 18446744073709551615,
			"node_path": "C:\\Users\\alice\\AppData\\Local\\agent-onboard\\node\\node.exe",
			"html_tag": "<HOME>",
			"has_token": true,
			"is_secret": false,
			"api_key": "raw-api-key",
			"Proxy-Authorization": "Basic dXNlcjpwYXNz",
			"Cookie": "sid=cookie123",
			"empty_secret": "",
			"null_token": null,
			"items": [{"detail": "dial via http://alice@corp.com:pw@proxy:8080?token=qsec and explicit-sec-123"}]
		}`)
		scrubbed, ok, err := redact.ScrubJSONBytes(raw, true, "explicit-sec-123")
		if err != nil || !ok {
			t.Fatalf("ScrubJSONBytes failed: ok=%v err=%v", ok, err)
		}
		out := string(scrubbed)
		for _, leaked := range []string{"raw-api-key", "dXNlcjpwYXNz", "cookie123", "alice@corp.com:pw@", "qsec", "explicit-sec-123"} {
			if strings.Contains(out, leaked) {
				t.Fatalf("ScrubJSONBytes leaked %q:\n%s", leaked, out)
			}
		}
		if !strings.Contains(out, "18446744073709551615") || !strings.Contains(out, `"<HOME>"`) {
			t.Fatalf("ScrubJSONBytes corrupted uint64 or HTML angle brackets:\n%s", out)
		}
	})
}

type rawTTYStream struct {
	buf *bytes.Buffer
}

func (s *rawTTYStream) Read(p []byte) (int, error) { return s.buf.Read(p) }

func (s *rawTTYStream) readPasswordLine() ([]byte, error) {
	var line []byte
	var one [1]byte
	for {
		n, err := s.buf.Read(one[:])
		if n > 0 {
			if one[0] == '\n' {
				return bytes.TrimSuffix(line, []byte("\r")), nil
			}
			line = append(line, one[0])
		}
		if err != nil {
			if len(line) > 0 {
				return bytes.TrimSuffix(line, []byte("\r")), nil
			}
			return nil, err
		}
	}
}

func TestPromptLineAndPromptSecretPasteDesyncTTY(t *testing.T) {
	stream := &rawTTYStream{
		buf: bytes.NewBufferString("first-choice\r\nsk-pasted-secret-123456\r\nthird-choice\r\n"),
	}
	var out, errOut bytes.Buffer
	p := NewPrinter(stream, &out, &errOut)
	p.IsTTYFunc = func() bool { return true }
	p.terminalFDFn = func() (int, bool) { return 99, true }
	p.readPasswordFn = func(int) ([]byte, error) { return stream.readPasswordLine() }

	first, err := p.PromptLine("1> ")
	if err != nil || first != "first-choice" {
		t.Fatalf("first PromptLine = (%q, %v)", first, err)
	}
	secret, err := p.PromptSecret("2> ")
	if err != nil || secret != "sk-pasted-secret-123456" {
		t.Fatalf("PromptSecret = (%q, %v)", secret, err)
	}
	third, err := p.PromptLine("3> ")
	if err != nil || third != "third-choice" {
		t.Fatalf("third PromptLine = (%q, %v)", third, err)
	}
}

func TestRestoreActiveTerminalStateRunsOnceAndClears(t *testing.T) {
	calls := 0
	clear := registerActiveTermRestore(func() { calls++ })
	defer clear()

	RestoreActiveTerminalState()
	RestoreActiveTerminalState()
	if calls != 1 {
		t.Fatalf("RestoreActiveTerminalState called restore %d times, want 1", calls)
	}
}

type chunkedRawReader struct {
	chunks [][]byte
	idx    int
}

func (r *chunkedRawReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	n := copy(p, r.chunks[r.idx])
	r.idx++
	return n, nil
}

func TestPromptKeyRawAndLineFallback(t *testing.T) {
	t.Run("raw mode ignores invalid keys and arrow escape sequence without triggering A", func(t *testing.T) {
		in := &chunkedRawReader{
			chunks: [][]byte{
				{'x'},            // invalid key -> ignored
				{0x1b, '[', 'A'}, // Up arrow VT sequence -> whole packet ignored, must NOT match 'a'
				{0x1b},           // standalone ESC -> ignored without blocking
				{'2'},            // valid key -> matches immediately
			},
		}
		var out, errOut bytes.Buffer
		var events []string
		p := NewPrinter(in, &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.terminalFDFn = func() (int, bool) { return 42, true }
		p.makeRawFn = func(fd int) (*term.State, error) {
			events = append(events, "makeRaw")
			return &term.State{}, nil
		}
		p.restoreTermFn = func(fd int, _ *term.State) error {
			events = append(events, "restore")
			return nil
		}

		ch, err := p.PromptKey("Select: ", "012a", false)
		if err != nil || ch != '2' {
			t.Fatalf("PromptKey = (%q, %v), want ('2', nil)", ch, err)
		}
		if len(events) != 2 || events[0] != "makeRaw" || events[1] != "restore" {
			t.Fatalf("raw lifecycle events = %v, want [makeRaw restore]", events)
		}
		if !strings.HasSuffix(out.String(), "2\n") {
			t.Fatalf("expected echoed '2\\n' in output, got %q", out.String())
		}
	})

	t.Run("raw mode Ctrl+C restores terminal before newline and returns context.Canceled", func(t *testing.T) {
		in := &chunkedRawReader{chunks: [][]byte{{0x03}}}
		var out, errOut bytes.Buffer
		restoredBeforeWrite := false
		restored := false
		p := NewPrinter(in, &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.terminalFDFn = func() (int, bool) { return 42, true }
		p.makeRawFn = func(int) (*term.State, error) { return &term.State{}, nil }
		p.restoreTermFn = func(int, *term.State) error {
			restored = true
			restoredBeforeWrite = !strings.HasSuffix(out.String(), "\n")
			return nil
		}

		_, err := p.PromptKey("Select: ", "012", false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Ctrl+C error = %v, want context.Canceled", err)
		}
		if !restored || !restoredBeforeWrite {
			t.Fatalf("expected terminal restored before newline write (restored=%v beforeWrite=%v)", restored, restoredBeforeWrite)
		}
	})

	t.Run("non-raw line fallback supports case-insensitive keys, quit alias, enter default, and 3-attempt cap", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := NewPrinter(strings.NewReader("A\nquit\n\n9\n9\n9\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }

		if ch, err := p.PromptKey("> ", "01a", false); err != nil || ch != 'a' {
			t.Fatalf("case-insensitive A = (%q, %v), want ('a', nil)", ch, err)
		}
		if ch, err := p.PromptKey("> ", "01q", false); err != nil || ch != 'q' {
			t.Fatalf("quit alias = (%q, %v), want ('q', nil)", ch, err)
		}
		if ch, err := p.PromptKey("> ", "0", true); err != nil || ch != '\r' {
			t.Fatalf("enter default = (%q, %v), want ('\\r', nil)", ch, err)
		}
		if ch, err := p.PromptKey("> ", "01", false); err != nil || ch != 0 {
			t.Fatalf("3 invalid attempts = (%q, %v), want (0, nil)", ch, err)
		}
	})
}

func TestPrinterStripsUntrustedANSIWhileKeepingRichStyling(t *testing.T) {
	var out, errOut bytes.Buffer
	rich := true
	p := NewPrinter(strings.NewReader(""), &out, &errOut)
	p.ForceRichStyle = &rich

	p.Info("\x1b[31mSPOOF\x1b[0m\x1b]52;c;YWJj\x07 sk-\x1b[0mproj-abcdef123456")
	p.CardRows([]CardRow{{
		Label:   "Reply",
		Value:   "\x1b[32mOK\x1b[0m\x1b]0;EvilTitle\x07",
		Status:  StatusOK,
		Subtext: "\x1b[33mmodel\x1b[0m",
	}})
	p.Println("raw\x1b[2J\x1b]52;c;ZZZ\x1b\\done")

	got := out.String()
	for _, leaked := range []string{"\x1b[31m", "\x1b[32m", "\x1b[33m", "\x1b[2J", "\x1b]", "YWJj", "EvilTitle", "ZZZ", "sk-proj-abcdef123456"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("Printer leaked untrusted escape/secret %q in:\n%q", leaked, got)
		}
	}
	for _, want := range []string{ansiCyan + "•" + ansiReset, ansiBoldGrn + "✓" + ansiReset, ansiBoldWht + "OK" + ansiReset, "SPOOF", "rawdone"} {
		if !strings.Contains(got, want) {
			t.Fatalf("Printer lost intentional styling or text %q in:\n%q", want, got)
		}
	}
}
