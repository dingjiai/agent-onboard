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
