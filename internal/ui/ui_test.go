package ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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
	restoreMock := stubConsoleHooksForTest()
	defer restoreMock()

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
		{name: "no console attached even with explorer parent", procCount: 0, parentExe: "explorer.exe", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "classic conhost single process", procCount: 1, parentExe: "", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "dedicated console single process", procCount: 1, parentExe: "cmd.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt double-click explorer.exe", procCount: 2, parentExe: "explorer.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt double-click full path", procCount: 2, parentExe: `C:\Windows\explorer.exe`, stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt double-click uppercase", procCount: 2, parentExe: "EXPLORER.EXE", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver 7zFM.exe", procCount: 2, parentExe: `C:\Program Files\7-Zip\7zFM.exe`, stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver NanaZip.Modern.exe", procCount: 2, parentExe: "NanaZip.Modern.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver WinRAR.exe", procCount: 2, parentExe: "WinRAR.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver Bandizip.exe", procCount: 2, parentExe: "Bandizip.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver bdzip.exe", procCount: 2, parentExe: "bdzip.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver 360zip.exe", procCount: 2, parentExe: "360zip.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver peazip.exe", procCount: 2, parentExe: "peazip.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver WinZip64.exe", procCount: 2, parentExe: "WinZip64.exe", stdinTTY: true, stdoutTTY: true, want: true},
		{name: "win11 wt archiver redirected stdout", procCount: 2, parentExe: "7zFM.exe", stdinTTY: true, stdoutTTY: false, want: false},
		{name: "redirected stdout never pauses on single process", procCount: 1, parentExe: "", stdinTTY: true, stdoutTTY: false, want: false},
		{name: "redirected stdin never pauses on single process", procCount: 1, parentExe: "", stdinTTY: false, stdoutTTY: true, want: false},
		{name: "redirected stdout never pauses on explorer double-click", procCount: 2, parentExe: "explorer.exe", stdinTTY: true, stdoutTTY: false, want: false},
		{name: "redirected stdin never pauses on explorer double-click", procCount: 2, parentExe: "explorer.exe", stdinTTY: false, stdoutTTY: true, want: false},
		{name: "both stdin and stdout piped", procCount: 1, parentExe: "explorer.exe", stdinTTY: false, stdoutTTY: false, want: false},
		{name: "shared console from cmd.exe", procCount: 2, parentExe: "cmd.exe", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "shared console from powershell.exe", procCount: 2, parentExe: "powershell.exe", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "shared console from pwsh.exe", procCount: 2, parentExe: "pwsh.exe", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "shared console from bash.exe", procCount: 2, parentExe: "bash.exe", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "shared console from wsl.exe", procCount: 2, parentExe: "wsl.exe", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "shared console from wt.exe", procCount: 2, parentExe: "wt.exe", stdinTTY: true, stdoutTTY: true, want: false},
		{name: "shared console unknown parent", procCount: 2, parentExe: "", stdinTTY: true, stdoutTTY: true, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldPauseForConsole(tc.procCount, tc.parentExe, tc.stdinTTY, tc.stdoutTTY); got != tc.want {
				t.Fatalf("shouldPauseForConsole(%d, %q, stdinTTY=%v, stdoutTTY=%v) = %v, want %v", tc.procCount, tc.parentExe, tc.stdinTTY, tc.stdoutTTY, got, tc.want)
			}
		})
	}
}

func TestShouldPauseOnExitNoPauseEnv(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_NO_PAUSE", "1")
	if ShouldPauseOnExit() {
		t.Fatalf("expected ShouldPauseOnExit() = false when AGENT_ONBOARD_NO_PAUSE=1")
	}
}

func TestPromptsWithTemporarilyRestoreQuickEdit(t *testing.T) {
	restoreMock := stubConsoleHooksForTest()
	defer restoreMock()

	restoreUTF8 := EnableUTF8Console()
	defer restoreUTF8()

	restoreQE := DisableQuickEdit()
	defer restoreQE()

	// Ensure TemporarilyRestoreQuickEdit and its returned restore function are
	// safe and idempotent even when stdin is not an interactive console.
	restoreTemp := TemporarilyRestoreQuickEdit()
	restoreTemp()
	restoreTemp()

	// PromptLine on non-TTY reader.
	var out, errOut bytes.Buffer
	p := NewPrinter(strings.NewReader("  https://api.example.com/v1  \n"), &out, &errOut)
	gotLine, err := p.PromptLine("BaseURL: ")
	if err != nil {
		t.Fatalf("PromptLine error: %v", err)
	}
	if gotLine != "https://api.example.com/v1" {
		t.Fatalf("PromptLine = %q, want %q", gotLine, "https://api.example.com/v1")
	}
	if out.String() != "BaseURL: " {
		t.Fatalf("PromptLine output = %q, want %q", out.String(), "BaseURL: ")
	}

	// PromptSecret with custom ReadSecretFn bypasses console interaction cleanly.
	called := false
	p.ReadSecretFn = func(prompt string) (string, error) {
		called = true
		if prompt != "API Key: " {
			t.Fatalf("ReadSecretFn prompt = %q, want %q", prompt, "API Key: ")
		}
		return "sk-from-hook", nil
	}
	gotSecret, err := p.PromptSecret("API Key: ")
	if err != nil || !called || gotSecret != "sk-from-hook" {
		t.Fatalf("PromptSecret(ReadSecretFn) = (%q, %v), called=%v", gotSecret, err, called)
	}

	// PromptSecret on non-TTY reader (ReadSecretFn == nil).
	var secretOut, secretErr bytes.Buffer
	p2 := NewPrinter(strings.NewReader("  sk-non-tty-secret  \n"), &secretOut, &secretErr)
	gotNonTTY, err := p2.PromptSecret("API Key: ")
	if err != nil {
		t.Fatalf("PromptSecret non-TTY error: %v", err)
	}
	if gotNonTTY != "sk-non-tty-secret" {
		t.Fatalf("PromptSecret non-TTY = %q, want %q", gotNonTTY, "sk-non-tty-secret")
	}
	if secretOut.String() != "API Key: " {
		t.Fatalf("PromptSecret non-TTY output = %q, want %q", secretOut.String(), "API Key: ")
	}
}

func TestScrubLogTextHardening(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_API_KEY", "env-ao-secret-998877")
	t.Setenv("OPENAI_API_KEY", "env-openai-secret-556644")

	// Short env var (< 6 chars) must NOT cause aggressive redaction of normal text.
	t.Run("short env secret ignored", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", "abc")
		t.Setenv("OPENAI_API_KEY", "12345")
		got := ScrubLogText("hello abc 12345 world")
		if got != "hello abc 12345 world" {
			t.Fatalf("short env var should not scrub normal words, got %q", got)
		}
	})

	t.Run("explicit and env secrets", func(t *testing.T) {
		raw := "explicit=my-explicit-secret-111 ao=env-ao-secret-998877 oa=env-openai-secret-556644"
		got := ScrubLogText(raw, "my-explicit-secret-111")
		for _, leaked := range []string{"my-explicit-secret-111", "env-ao-secret-998877", "env-openai-secret-556644"} {
			if strings.Contains(got, leaked) {
				t.Fatalf("leaked secret %q in %q", leaked, got)
			}
		}
	})

	t.Run("url embedded userinfo", func(t *testing.T) {
		raw := "proxy=http://alice:superpass123@127.0.0.1:7890/path socks5h://tokonly@proxy.local:1080 email=user@example.com url=https://host.local/u@v"
		got := ScrubLogText(raw)
		if strings.Contains(got, "alice:superpass123") || strings.Contains(got, "tokonly@") {
			t.Fatalf("URL userinfo leaked in %q", got)
		}
		if !strings.Contains(got, "http://***@127.0.0.1:7890/path") {
			t.Fatalf("expected http://***@..., got %q", got)
		}
		if !strings.Contains(got, "socks5h://***@proxy.local:1080") {
			t.Fatalf("expected socks5h://***@..., got %q", got)
		}
		if !strings.Contains(got, "email=user@example.com") || !strings.Contains(got, "https://host.local/u@v") {
			t.Fatalf("non-userinfo @ was over-scrubbed in %q", got)
		}
	})

	t.Run("bearer basic sk query kv json toml", func(t *testing.T) {
		cases := []struct {
			name     string
			input    string
			leaked   []string
			mustKeep []string
		}{
			{
				name:     "bearer and basic headers",
				input:    "Authorization: Bearer tok-abc-123 and Authorization: Basic dXNlcjpwYXNz==",
				leaked:   []string{"tok-abc-123", "dXNlcjpwYXNz=="},
				mustKeep: []string{"Bearer [已脱敏]", "Basic [已脱敏]"},
			},
			{
				name:     "sk and sk-proj tokens",
				input:    "keys sk-test-secret-1234567890 and sk-proj-AbCdEf0123456789_xyz",
				leaked:   []string{"sk-test-secret-1234567890", "sk-proj-AbCdEf0123456789_xyz"},
				mustKeep: []string{"[已脱敏]"},
			},
			{
				name:     "url query params",
				input:    "GET https://api.example.com/v1/models?api_key=qsecret1&token=qtok2&safe=ok#frag",
				leaked:   []string{"qsecret1", "qtok2"},
				mustKeep: []string{"?api_key=[已脱敏]", "&token=[已脱敏]", "&safe=ok#frag"},
			},
			{
				name:     "plain kv and headers",
				input:    "apikey=ak123 openai_api_key=oak456 x-api-key: xk789 password=pw000 secret=sec111 Authorization: rawhdr222",
				leaked:   []string{"ak123", "oak456", "xk789", "pw000", "sec111", "rawhdr222"},
				mustKeep: []string{"apikey=[已脱敏]", "openai_api_key=[已脱敏]", "x-api-key: [已脱敏]", "password=[已脱敏]", "secret=[已脱敏]", "Authorization: [已脱敏]"},
			},
			{
				name:     "toml quoted kv",
				input:    "api_key = \"toml-secret-1\"\npassword = 'toml-pass-2'\nmodel = \"gpt-5\"",
				leaked:   []string{"toml-secret-1", "toml-pass-2"},
				mustKeep: []string{"api_key = \"[已脱敏]\"", "password = '[已脱敏]'", "model = \"gpt-5\""},
			},
			{
				name:     "json object preserves validity",
				input:    `{"api_key":"json-sec-1","authorization":"Bearer json-bearer-2","token":null,"ok":true}`,
				leaked:   []string{"json-sec-1", "json-bearer-2"},
				mustKeep: []string{`"api_key":"[已脱敏]"`, `"authorization":"Bearer [已脱敏]"`, `"token":null`, `"ok":true`},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := ScrubLogText(tc.input)
				for _, l := range tc.leaked {
					if strings.Contains(got, l) {
						t.Fatalf("leaked %q in %q", l, got)
					}
				}
				for _, k := range tc.mustKeep {
					if !strings.Contains(got, k) {
						t.Fatalf("expected %q in %q", k, got)
					}
				}
				// Idempotency check
				if again := ScrubLogText(got); again != got {
					t.Fatalf("ScrubLogText is not idempotent:\nfirst:  %q\nsecond: %q", got, again)
				}
			})
		}
	})

	t.Run("json escaped strings preserve backslash-quote", func(t *testing.T) {
		inner := `{"Authorization":"Bearer inner-bearer-999","api_key":"inner-key-888","proxy":"http://u:p@127.0.0.1:7890","url":"https://x.test?token=inner-qtok-777","sk":"sk-proj-InnerSecret9999"}`
		outerBytes, err := json.Marshal(map[string]string{"payload": inner})
		if err != nil {
			t.Fatal(err)
		}
		scrubbed := ScrubLogText(string(outerBytes))
		for _, leaked := range []string{"inner-bearer-999", "inner-key-888", "u:p@", "inner-qtok-777", "sk-proj-InnerSecret9999"} {
			if strings.Contains(scrubbed, leaked) {
				t.Fatalf("JSON-escaped string leaked %q:\n%s", leaked, scrubbed)
			}
		}
		var parsed map[string]string
		if err := json.Unmarshal([]byte(scrubbed), &parsed); err != nil {
			t.Fatalf("scrubbed JSON-escaped string became invalid JSON: %v\n%s", err, scrubbed)
		}
		var parsedInner map[string]string
		if err := json.Unmarshal([]byte(parsed["payload"]), &parsedInner); err != nil {
			t.Fatalf("inner JSON payload became invalid JSON: %v\n%s", err, parsed["payload"])
		}
		if parsedInner["Authorization"] != "Bearer [已脱敏]" {
			t.Fatalf("inner Authorization = %q", parsedInner["Authorization"])
		}
		if parsedInner["api_key"] != "[已脱敏]" {
			t.Fatalf("inner api_key = %q", parsedInner["api_key"])
		}
		if parsedInner["proxy"] != "http://***@127.0.0.1:7890" {
			t.Fatalf("inner proxy = %q", parsedInner["proxy"])
		}
		if parsedInner["url"] != "https://x.test?token=[已脱敏]" {
			t.Fatalf("inner url = %q", parsedInner["url"])
		}
		if parsedInner["sk"] != "[已脱敏]" {
			t.Fatalf("inner sk = %q", parsedInner["sk"])
		}
	})

	t.Run("unquoted kv immediately following quotes", func(t *testing.T) {
		cases := []struct {
			name      string
			input     string
			leaked    string
			want      string
			checkJSON bool
		}{
			{
				name:      "json string value starting with unquoted kv",
				input:     `{"msg":"api_key=rawsecret123"}`,
				leaked:    "rawsecret123",
				want:      `{"msg":"api_key=[已脱敏]"}`,
				checkJSON: true,
			},
			{
				name:      "single-quoted string starting with unquoted kv",
				input:     `'token=rawtok456'`,
				leaked:    "rawtok456",
				want:      `'token=[已脱敏]'`,
				checkJSON: false,
			},
			{
				name:      "json-escaped string starting with unquoted kv",
				input:     `{"payload":"\"password=rawpw789\""}`,
				leaked:    "rawpw789",
				want:      `{"payload":"\"password=[已脱敏]\""}`,
				checkJSON: true,
			},
			{
				name:      "json-escaped toml kv inside json string",
				input:     `{"payload":"api_key = \"toml-escaped-sec\""}`,
				leaked:    "toml-escaped-sec",
				want:      `{"payload":"api_key = \"[已脱敏]\""}`,
				checkJSON: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := ScrubLogText(tc.input)
				if strings.Contains(got, tc.leaked) {
					t.Fatalf("leaked %q in %q", tc.leaked, got)
				}
				if got != tc.want {
					t.Fatalf("ScrubLogText(%q) = %q, want %q", tc.input, got, tc.want)
				}
				if tc.checkJSON {
					var parsed map[string]string
					if err := json.Unmarshal([]byte(got), &parsed); err != nil {
						t.Fatalf("scrubbed output is not valid JSON: %v\n%s", err, got)
					}
				}
				if again := ScrubLogText(got); again != got {
					t.Fatalf("ScrubLogText not idempotent:\nfirst:  %q\nsecond: %q", got, again)
				}
			})
		}
	})
}

func TestDiagLoggerSync(t *testing.T) {
	// Nil logger Sync must be a safe no-op.
	var nilLogger *DiagLogger
	if err := nilLogger.Sync(); err != nil {
		t.Fatalf("nil Sync() returned error: %v", err)
	}

	logger, err := NewDiagLogger(t.TempDir(), 5)
	if err != nil {
		t.Fatalf("NewDiagLogger: %v", err)
	}
	logger.Log("info", "hello sync")
	if err := logger.Sync(); err != nil {
		t.Fatalf("active Sync() returned error: %v", err)
	}
	if err := logger.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Closed logger Sync must be a safe no-op.
	if err := logger.Sync(); err != nil {
		t.Fatalf("closed Sync() returned error: %v", err)
	}
}

func TestScrubLogTextAnthropicEnvAndKVPatterns(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "ak-env-anthropic-key-887766")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "cr-env-anthropic-tok-443322")

	raw := `env1=ak-env-anthropic-key-887766 env2=cr-env-anthropic-tok-443322 ` +
		`{"ANTHROPIC_API_KEY":"ak-json-key-111","ANTHROPIC_AUTH_TOKEN":"cr-json-tok-222"} ` +
		`anthropic_api_key=ak-plain-333 anthropic_auth_token='cr-single-444' ` +
		`https://gw.example.com?anthropic_api_key=ak-query-555&anthropic_auth_token=cr-query-666`
	got := ScrubLogText(raw)
	for _, leaked := range []string{
		"ak-env-anthropic-key-887766",
		"cr-env-anthropic-tok-443322",
		"ak-json-key-111",
		"cr-json-tok-222",
		"ak-plain-333",
		"cr-single-444",
		"ak-query-555",
		"cr-query-666",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("Anthropic credential %q leaked in %q", leaked, got)
		}
	}
	if again := ScrubLogText(got); again != got {
		t.Fatalf("ScrubLogText not idempotent:\nfirst:  %q\nsecond: %q", got, again)
	}
}

func TestRedactLongestFirstOrdering(t *testing.T) {
	secrets := []string{"  ", "sec", "sec-long-tail", "sec-long"}
	origCopy := append([]string(nil), secrets...)
	got := Redact("prefix sec-long-tail middle sec-long end sec", secrets...)
	want := "prefix [已脱敏] middle [已脱敏] end [已脱敏]"
	if got != want {
		t.Fatalf("Redact longest-first = %q, want %q", got, want)
	}
	for i := range origCopy {
		if secrets[i] != origCopy[i] {
			t.Fatalf("Redact mutated caller secrets slice: got %v, want %v", secrets, origCopy)
		}
	}
}

func TestIsSensitiveKey(t *testing.T) {
	sensitive := []string{
		"api_key", "API_KEY", "api-key", "apikey", "X-API-Key",
		"authorization", "Authorization", "Proxy-Authorization", "proxy_authorization",
		"cookie", "Cookie", "Set-Cookie", "set_cookie",
		"password", "passwd", "db_passwd", "secret", "client-secret",
		"token", "x-auth-token", "x-access-token", "auth-token",
		"private_key", "private-key", "tls_private_key",
		"session_id", "session-id", "app_session_id",
		"AGENT_ONBOARD_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "experimental_bearer_token",
		"custom_apikey",
	}
	for _, k := range sensitive {
		if !IsSensitiveKey(k) {
			t.Errorf("IsSensitiveKey(%q) = false, want true", k)
		}
	}

	nonSensitive := []string{
		"", "   ", "has_api_key", "has_token", "has-token", "is_secret", "is-secret",
		"token_count", "max_tokens", "max_output_tokens", "mytoken", "auth_mode",
		"model", "base_url", "free_disk_bytes",
	}
	for _, k := range nonSensitive {
		if IsSensitiveKey(k) {
			t.Errorf("IsSensitiveKey(%q) = true, want false", k)
		}
	}
}

func TestScrubLogTextComprehensiveBypassesAndFalsePositives(t *testing.T) {
	t.Run("CLAUDE_CODE_OAUTH_TOKEN env secret", func(t *testing.T) {
		t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "oauth-env-secret-112233")
		got := ScrubLogText("failed with oauth-env-secret-112233 in header")
		if strings.Contains(got, "oauth-env-secret-112233") {
			t.Fatalf("CLAUDE_CODE_OAUTH_TOKEN env leaked: %q", got)
		}
	})

	t.Run("bypasses scrubbed cleanly with idempotency and JSON validity", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", "")
		t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")

		cases := []struct {
			name      string
			input     string
			leaked    []string
			mustKeep  []string
			checkJSON bool
		}{
			{
				name:     "email userinfo proxy URL",
				input:    "proxy=http://alice@corp.com:pass999@proxy:8080/u@v",
				leaked:   []string{"alice@corp.com", "pass999"},
				mustKeep: []string{"http://***@proxy:8080/u@v"},
			},
			{
				name:     "AD domain backslash raw proxy URL",
				input:    `proxy=http://CORP\alice:secret888@proxy:8080/path`,
				leaked:   []string{"CORP", "alice", "secret888"},
				mustKeep: []string{"http://***@proxy:8080/path"},
			},
			{
				name:      "AD domain backslash JSON-escaped proxy URL",
				input:     `{"proxy":"http://CORP\\alice:secret777@proxy:8080"}`,
				leaked:    []string{"CORP", "alice", "secret777"},
				mustKeep:  []string{`"proxy":"http://***@proxy:8080"`},
				checkJSON: true,
			},
			{
				name:     "extended auth header schemes",
				input:    "Authorization: Token ghp_sec123\nAuthorization: ApiKey ak_sec456\nAuthorization: Api-Key ak_sec789\nAuthorization: NTLM TlRMTVNTUAABAAA=\nProxy-Authorization: Negotiate YIIproxyblob",
				leaked:   []string{"ghp_sec123", "ak_sec456", "ak_sec789", "TlRMTVNTUAABAAA=", "YIIproxyblob"},
				mustKeep: []string{"Authorization: Token [已脱敏]", "Authorization: ApiKey [已脱敏]", "Authorization: Api-Key [已脱敏]", "Authorization: NTLM [已脱敏]", "Proxy-Authorization: Negotiate [已脱敏]"},
			},
			{
				name:      "quoted JSON auth header schemes",
				input:     `{"Authorization":"Token ghp_json_sec","Proxy-Authorization":"NTLM TlRMTVjson="}`,
				leaked:    []string{"ghp_json_sec", "TlRMTVjson="},
				mustKeep:  []string{`"Authorization":"Token [已脱敏]"`, `"Proxy-Authorization":"[已脱敏]"`},
				checkJSON: true,
			},
			{
				name:     "unquoted digest headers",
				input:    `Authorization: Digest username="alice", realm="corp", nonce="n123", response="deadbeef99"` + "\n" + `Proxy-Authorization: Digest username="bob", response="cafebabe88"`,
				leaked:   []string{"alice", "deadbeef99", "bob", "cafebabe88", "n123"},
				mustKeep: []string{"Authorization: Digest [已脱敏]", "Proxy-Authorization: Digest [已脱敏]"},
			},
			{
				name:      "quoted JSON digest header",
				input:     `{"Authorization":"Digest username=\"alice\", response=\"deadbeef77\""}`,
				leaked:    []string{"alice", "deadbeef77"},
				mustKeep:  []string{`"Authorization":"[已脱敏]"`},
				checkJSON: true,
			},
			{
				name:      "JSON-embedded unquoted digest header preserves JSON",
				input:     `{"err":"Authorization: Digest username=\"alice\", response=\"deadbeef66\""}`,
				leaked:    []string{"alice", "deadbeef66"},
				mustKeep:  []string{`"err":"Authorization: Digest [已脱敏]"`},
				checkJSON: true,
			},
			{
				name:     "unquoted Cookie and Set-Cookie multi-value headers",
				input:    "Cookie: a=secret1; b=secret2\nSet-Cookie: sid=secret3; Path=/; HttpOnly\nX-Safe: ok",
				leaked:   []string{"secret1", "secret2", "secret3"},
				mustKeep: []string{"Cookie: [已脱敏]", "Set-Cookie: [已脱敏]", "X-Safe: ok"},
			},
			{
				name:      "JSON-embedded Cookie header preserves JSON",
				input:     `{"err":"Cookie: a=secret1; b=secret2"}`,
				leaked:    []string{"secret1", "secret2"},
				mustKeep:  []string{`"err":"Cookie: [已脱敏]"`},
				checkJSON: true,
			},
			{
				name:      "escaped quotes and backslashes in double-quoted JSON KV",
				input:     `{"password":"a\"b","secret":"foo\\bar","token":"trail\\"}`,
				leaked:    []string{`a\"b`, `foo\\bar`, `trail\\`},
				mustKeep:  []string{`"password":"[已脱敏]"`, `"secret":"[已脱敏]"`, `"token":"[已脱敏]"`},
				checkJSON: true,
			},
			{
				name:     "escaped quote in single-quoted KV",
				input:    `'password':'a\'b' secret='foo\\bar'`,
				leaked:   []string{`a\'b`, `foo\\bar`},
				mustKeep: []string{`'password':'[已脱敏]'`, `secret='[已脱敏]'`},
			},
			{
				name:     "suffix keys and extra headers when env unset",
				input:    `AGENT_ONBOARD_API_KEY=ao-prior-123 CLAUDE_CODE_OAUTH_TOKEN=oauth-prior-456 experimental_bearer_token = "exp-tok-789" x-auth-token: xat-111 x-access-token: xact-222 client-secret=cs-333 private_key=pk-444 session_id=sid-555`,
				leaked:   []string{"ao-prior-123", "oauth-prior-456", "exp-tok-789", "xat-111", "xact-222", "cs-333", "pk-444", "sid-555"},
				mustKeep: []string{"AGENT_ONBOARD_API_KEY=[已脱敏]", "CLAUDE_CODE_OAUTH_TOKEN=[已脱敏]", `experimental_bearer_token = "[已脱敏]"`, "x-auth-token: [已脱敏]", "x-access-token: [已脱敏]", "client-secret=[已脱敏]", "private_key=[已脱敏]", "session_id=[已脱敏]"},
			},
			{
				name:     "non-shadowing generic key before sensitive key",
				input:    `error: "api_key": "sec-nonshadow"`,
				leaked:   []string{"sec-nonshadow"},
				mustKeep: []string{`error: "api_key": "[已脱敏]"`},
			},
			{
				name:     "query param callback gates has_token and is_secret",
				input:    "GET https://api.example.com/v1?has_token=1&is_secret=true&token=real-qtok&api-key=real-qak",
				leaked:   []string{"real-qtok", "real-qak"},
				mustKeep: []string{"?has_token=1&is_secret=true&token=[已脱敏]&api-key=[已脱敏]"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := ScrubLogText(tc.input)
				for _, l := range tc.leaked {
					if strings.Contains(got, l) {
						t.Fatalf("leaked %q in %q", l, got)
					}
				}
				for _, k := range tc.mustKeep {
					if !strings.Contains(got, k) {
						t.Fatalf("missing expected %q in %q", k, got)
					}
				}
				if tc.checkJSON {
					var parsed map[string]any
					if err := json.Unmarshal([]byte(got), &parsed); err != nil {
						t.Fatalf("scrubbed output is invalid JSON: %v\n%s", err, got)
					}
				}
				if again := ScrubLogText(got); again != got {
					t.Fatalf("not idempotent:\nfirst:  %q\nsecond: %q", got, again)
				}
			})
		}
	})

	t.Run("JSON-escaped nested escaped quotes and backslashes", func(t *testing.T) {
		inner := `{"password":"a\"b\\","Authorization":"Token ghp_nested_sec"}`
		outerBytes, err := json.Marshal(map[string]string{"payload": inner})
		if err != nil {
			t.Fatal(err)
		}
		got := ScrubLogText(string(outerBytes))
		for _, leaked := range []string{`a\"b`, "ghp_nested_sec"} {
			if strings.Contains(got, leaked) {
				t.Fatalf("nested JSON-escaped secret %q leaked in %s", leaked, got)
			}
		}
		var outer map[string]string
		if err := json.Unmarshal([]byte(got), &outer); err != nil {
			t.Fatalf("outer JSON invalid after scrubbing: %v\n%s", err, got)
		}
		var parsedInner map[string]string
		if err := json.Unmarshal([]byte(outer["payload"]), &parsedInner); err != nil {
			t.Fatalf("inner JSON invalid after scrubbing: %v\n%s", err, outer["payload"])
		}
		if parsedInner["password"] != "[已脱敏]" {
			t.Fatalf("inner password = %q, want [已脱敏]", parsedInner["password"])
		}
		if parsedInner["Authorization"] != "Token [已脱敏]" {
			t.Fatalf("inner Authorization = %q, want Token [已脱敏]", parsedInner["Authorization"])
		}
		if again := ScrubLogText(got); again != got {
			t.Fatalf("not idempotent:\nfirst:  %q\nsecond: %q", got, again)
		}
	})

	t.Run("UI false-positive regression checks", func(t *testing.T) {
		safeStrings := []string{
			"Token 已过期，请重新登录",
			"--api-key 参数已禁用",
			"invalid token value",
			"ApiKey 未配置，请运行 configure",
			"NTLM 认证握手失败",
			"Negotiate 代理协商超时",
			"当前 API Key：" + MaskSecret("sk-1234567890abcdef1234"),
			"https://registry.npmmirror.com/@openai/codex",
			"has_token=1 is_secret=true has_api_key=false",
			"disk-1234567890 task-1234567890 max_output_tokens=16",
		}
		for _, s := range safeStrings {
			if got := ScrubLogText(s); got != s {
				t.Errorf("ScrubLogText over-scrubbed legitimate UI text:\ninput: %q\ngot:   %q", s, got)
			}
		}
	})
}

func TestPrinterStdoutScrubsUnregisteredSecrets(t *testing.T) {
	var out, errOut bytes.Buffer
	p := NewPrinter(strings.NewReader(""), &out, &errOut)
	p.RegisterSecret("registered-explicit-999")

	masked := MaskSecret("sk-1234567890abcdef1234")
	p.Banner("标题 sk-ant-banner12345678", "副标题 http://u1:p1@proxy:8080")
	p.Step(1, 2, "步骤 https://api.example.com?token=stepqtok")
	p.Info("Token 已过期 当前 Key：" + masked + " sk-ant-info12345678")
	p.OK("代理 http://alice@corp.com:pw2@proxy:8080")
	p.Warn("registered-explicit-999 https://x.test?api_key=warnqkey")
	p.Fail("Authorization: Token failtok123")
	p.Printf("fmt %s\n", "sk-proj-printf12345678")
	p.Println("line Cookie: sid=printlncookie")

	got := out.String()
	for _, leaked := range []string{
		"sk-ant-banner12345678",
		"u1:p1@",
		"stepqtok",
		"sk-ant-info12345678",
		"alice@corp.com:pw2@",
		"registered-explicit-999",
		"warnqkey",
		"failtok123",
		"sk-proj-printf12345678",
		"printlncookie",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("Printer stdout leaked %q:\n%s", leaked, got)
		}
	}
	for _, keep := range []string{"Token 已过期", masked} {
		if !strings.Contains(got, keep) {
			t.Fatalf("Printer stdout corrupted safe text %q:\n%s", keep, got)
		}
	}
}

func TestScrubJSONBytesPreservesNumbersAndPaths(t *testing.T) {
	raw := []byte(`{
		"free_disk_bytes": 18446744073709551615,
		"node_path": "C:\\Users\\alice\\AppData\\Local\\agent-onboard\\node\\node.exe",
		"html_tag": "<HOME>",
		"has_token": true,
		"is_secret": false,
		"api_key": "raw-api-key",
		"api-key": "raw-hyphen-key",
		"Proxy-Authorization": "Basic dXNlcjpwYXNz",
		"Cookie": "sid=cookie123",
		"Set-Cookie": "sid=cookie456; HttpOnly",
		"empty_secret": "",
		"null_token": null,
		"items": [
			{"detail": "dial via http://alice@corp.com:pw@proxy:8080?token=qsec and sk-live-abcdef123456 and explicit-sec-123"}
		]
	}`)

	scrubbed, ok, err := ScrubJSONBytes(raw, true, "explicit-sec-123")
	if err != nil || !ok {
		t.Fatalf("ScrubJSONBytes failed: ok=%v err=%v", ok, err)
	}
	out := string(scrubbed)

	for _, leaked := range []string{
		"raw-api-key", "raw-hyphen-key", "dXNlcjpwYXNz",
		"cookie123", "cookie456", "alice@corp.com:pw@", "qsec",
		"sk-live-abcdef123456", "explicit-sec-123",
	} {
		if strings.Contains(out, leaked) {
			t.Fatalf("ScrubJSONBytes leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "18446744073709551615") {
		t.Fatalf("ScrubJSONBytes lost uint64 precision:\n%s", out)
	}
	if !strings.Contains(out, `"<HOME>"`) || strings.Contains(out, `\u003c`) {
		t.Fatalf("ScrubJSONBytes unexpectedly HTML-escaped angle brackets:\n%s", out)
	}

	dec := json.NewDecoder(strings.NewReader(out))
	dec.UseNumber()
	var parsed map[string]any
	if err := dec.Decode(&parsed); err != nil {
		t.Fatalf("ScrubJSONBytes produced invalid JSON: %v\n%s", err, out)
	}
	if parsed["node_path"] != `C:\Users\alice\AppData\Local\agent-onboard\node\node.exe` {
		t.Fatalf("ScrubJSONBytes masked local path: %v", parsed["node_path"])
	}
	if parsed["has_token"] != true || parsed["is_secret"] != false {
		t.Fatalf("boolean status keys corrupted: has_token=%v is_secret=%v", parsed["has_token"], parsed["is_secret"])
	}
	if parsed["empty_secret"] != "" {
		t.Fatalf("empty_secret = %#v, want empty string", parsed["empty_secret"])
	}
	if parsed["null_token"] != nil {
		t.Fatalf("null_token = %#v, want nil", parsed["null_token"])
	}
	for _, k := range []string{"api_key", "api-key", "Proxy-Authorization", "Cookie", "Set-Cookie"} {
		if parsed[k] != "[已脱敏]" {
			t.Fatalf("key %q = %#v, want [已脱敏]", k, parsed[k])
		}
	}

	// Reject invalid / trailing JSON.
	if _, ok, err := ScrubJSONBytes([]byte(`{"a":1}{"b":2}`), false); err == nil || ok {
		t.Fatalf("expected error for trailing JSON, got ok=%v err=%v", ok, err)
	}
	if _, ok, err := ScrubJSONBytes([]byte(`not-json`), false); err == nil || ok {
		t.Fatalf("expected error for invalid JSON, got ok=%v err=%v", ok, err)
	}
}

func TestDiagLoggerLocalFilenameAndUTCRFC3339Timestamp(t *testing.T) {
	origNow := diagNowFn
	t.Cleanup(func() { diagNowFn = origNow })

	cst := time.FixedZone("CST", 8*3600)
	diagNowFn = func() time.Time {
		return time.Date(2026, 12, 8, 16, 54, 0, 0, cst)
	}

	logDir := t.TempDir()
	// Pre-seed older files whose filenames sort lexicographically LATER than the new local-time file
	// (simulating a UTC-5 user upgrading from old UTC-named logs to local-time logs).
	baseMod := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	preSeeded := []string{
		"run-20261208-215000-1.jsonl",
		"run-20261208-215100-1.jsonl",
		"run-20261208-215200-1.jsonl",
		"run-20261208-215300-1.jsonl",
		"run-20261208-215400-1.jsonl",
	}
	for i, name := range preSeeded {
		p := filepath.Join(logDir, name)
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := baseMod.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	logger, err := NewDiagLogger(logDir, 3)
	if err != nil {
		t.Fatalf("NewDiagLogger: %v", err)
	}
	logger.Log("info", "timezone check")
	if err := logger.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	base := filepath.Base(logger.Path())
	if !strings.HasPrefix(base, "run-20261208-165400-") || !strings.HasSuffix(base, ".jsonl") {
		t.Fatalf("expected local-time filename run-20261208-165400-<pid>.jsonl, got %q", base)
	}

	// Active log must never be pruned despite lexicographically earlier filename.
	raw, err := os.ReadFile(logger.Path())
	if err != nil {
		t.Fatalf("active log was pruned or unreadable: %v", err)
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &parsed); err != nil {
		t.Fatalf("invalid JSONL: %v\n%s", err, string(raw))
	}
	if parsed["ts"] != "2026-12-08T08:54:00Z" {
		t.Fatalf("JSONL ts = %q, want %q", parsed["ts"], "2026-12-08T08:54:00Z")
	}

	entries, err := os.ReadDir(logDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 remaining log files, got %d", len(entries))
	}
	kept := map[string]bool{}
	for _, e := range entries {
		kept[e.Name()] = true
	}
	// Active log + two newest ModTime pre-seeded logs should remain.
	for _, want := range []string{base, preSeeded[3], preSeeded[4]} {
		if !kept[want] {
			t.Fatalf("expected %q to be kept, kept=%v", want, kept)
		}
	}
}

func TestRedactSSOTWiringBypassesAndRenderErrorURLs(t *testing.T) {
	// 1. Rune-safe MaskSecret on multi-byte Chinese characters.
	cjkSecret := "密钥前缀测试1234567890尾部密钥"
	maskedCJK := MaskSecret(cjkSecret)
	if !utf8.ValidString(maskedCJK) || strings.Contains(maskedCJK, "1234567890") {
		t.Fatalf("MaskSecret(CJK) produced invalid UTF-8 or leaked middle runes: %q", maskedCJK)
	}

	// 2. Wave-1 redact bypass classes routed through ui.ScrubLogText / RedactSecrets / ScrubJSONBytes.
	jwtTok := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	raw := strings.Join([]string{
		`Authorization: "Bearer quoted-bearer-sec-111"`,
		`Authorization: 'Basic cXVvdGVkLWJhc2ljLTIyMg=='`,
		`Authorization: AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20261208/us-east-1/s3/aws4_request, Signature=deadbeefcafebabe9988`,
		`Cookie: "sid=quoted-cookie-333; theme=dark"`,
		`api_key = """toml-triple-double-444"""`,
		`token = '''toml-triple-single-555'''`,
		`wininet_proxy=http=corpuser:corppass666@proxy.corp.local:8080;https=u2:pass777@proxy2.corp.local:8443`,
		`已识别 Windows 系统代理（https://CORP\bob:ad-secret-888@proxy.corp.local:8443），端口连通正常`,
		`jwt=` + jwtTok,
	}, "\n")

	scrubbed := ScrubLogText(raw)
	for _, leaked := range []string{
		"quoted-bearer-sec-111",
		"cXVvdGVkLWJhc2ljLTIyMg==",
		"AKIAIOSFODNN7EXAMPLE",
		"deadbeefcafebabe9988",
		"quoted-cookie-333",
		"toml-triple-double-444",
		"toml-triple-single-555",
		"corpuser",
		"corppass666",
		"pass777",
		"ad-secret-888",
		"SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c",
	} {
		if strings.Contains(scrubbed, leaked) {
			t.Fatalf("ui.ScrubLogText leaked %q:\n%s", leaked, scrubbed)
		}
	}

	// 3. IsSensitiveKey + ScrubJSONBytes recognize hash_secret and issuer_token without over-scrubbing has_token.
	if !IsSensitiveKey("hash_secret") || !IsSensitiveKey("issuer_token") || IsSensitiveKey("has_token") {
		t.Fatalf("unexpected IsSensitiveKey classification via ui->redact")
	}
	jBytes, ok, err := ScrubJSONBytes([]byte(`{"hash_secret":"hs-111","issuer_token":"it-222","has_token":true}`), false)
	if err != nil || !ok || strings.Contains(string(jBytes), "hs-111") || strings.Contains(string(jBytes), "it-222") {
		t.Fatalf("ScrubJSONBytes failed on hash_secret/issuer_token: ok=%v err=%v out=%s", ok, err, string(jBytes))
	}

	// 4. RenderError scrubs DocURL and FallbackURL query tokens / registered secrets.
	regSecret := "explicit-doc-secret-8888"
	ue := &UserError{
		Title:       "认证失败",
		Cause:       "上游拒绝访问",
		DocURL:      "https://docs.example.com/setup?api_key=url-qkey-999&ref=" + regSecret,
		FallbackURL: "https://user:urlpass123@mirror.example.com/download?token=fb-tok-777",
	}
	var errBuf bytes.Buffer
	RenderError(&errBuf, ue, regSecret)
	rendered := errBuf.String()
	for _, leaked := range []string{regSecret, "url-qkey-999", "urlpass123", "fb-tok-777"} {
		if strings.Contains(rendered, leaked) {
			t.Fatalf("RenderError leaked URL secret %q:\n%s", leaked, rendered)
		}
	}
}

type rawTTYStream struct {
	buf *bytes.Buffer
}

func (s *rawTTYStream) Read(p []byte) (int, error) {
	return s.buf.Read(p)
}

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
	t.Run("MultiLinePasteAcrossPromptLineAndPromptSecretStaysSynchronized", func(t *testing.T) {
		// Simulate a real TTY where PromptLine reads from p.In while term.ReadPassword reads
		// directly from the underlying OS descriptor (bypassing any userspace bufio.Reader!).
		stream := &rawTTYStream{
			buf: bytes.NewBufferString("first-choice\r\nsk-pasted-secret-123456\r\nthird-choice\r\n"),
		}
		var out, errOut bytes.Buffer
		p := NewPrinter(stream, &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.terminalFDFn = func() (int, bool) { return 99, true }
		p.readPasswordFn = func(fd int) ([]byte, error) {
			if fd != 99 {
				t.Fatalf("unexpected fd %d", fd)
			}
			return stream.readPasswordLine()
		}

		first, err := p.PromptLine("1> ")
		if err != nil || first != "first-choice" {
			t.Fatalf("first PromptLine = (%q, %v), want first-choice", first, err)
		}
		secret, err := p.PromptSecret("2> ")
		if err != nil || secret != "sk-pasted-secret-123456" {
			t.Fatalf("PromptSecret = (%q, %v), want sk-pasted-secret-123456", secret, err)
		}
		third, err := p.PromptLine("3> ")
		if err != nil || third != "third-choice" {
			t.Fatalf("third PromptLine = (%q, %v), want third-choice", third, err)
		}
	})

	t.Run("PreBufferedFullLineInReaderConsumedByPromptSecret", func(t *testing.T) {
		stream := &rawTTYStream{
			buf: bytes.NewBufferString("non-tty-first\nprebuffered-secret-777\nafter-secret\n"),
		}
		var out, errOut bytes.Buffer
		p := NewPrinter(stream, &out, &errOut)
		// Start in non-TTY mode so PromptLine uses bufio.Reader and pre-buffers remaining lines.
		isTTY := false
		p.IsTTYFunc = func() bool { return isTTY }
		p.terminalFDFn = func() (int, bool) {
			if !isTTY {
				return 0, false
			}
			return 77, true
		}
		readPasswordCalled := false
		p.readPasswordFn = func(int) ([]byte, error) {
			readPasswordCalled = true
			return stream.readPasswordLine()
		}

		first, err := p.PromptLine("1> ")
		if err != nil || first != "non-tty-first" {
			t.Fatalf("first = (%q, %v)", first, err)
		}
		// Flip TTY active while p.reader already holds buffered lines.
		isTTY = true
		sec, err := p.PromptSecret("2> ")
		if err != nil || sec != "prebuffered-secret-777" {
			t.Fatalf("PromptSecret = (%q, %v), want prebuffered-secret-777", sec, err)
		}
		if readPasswordCalled {
			t.Fatalf("expected buffered full line drained from p.reader without calling ReadPassword")
		}
		next, err := p.PromptLine("3> ")
		if err != nil || next != "after-secret" {
			t.Fatalf("next PromptLine = (%q, %v), want after-secret", next, err)
		}
	})
}
