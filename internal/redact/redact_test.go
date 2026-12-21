package redact

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func TestSecretRegistryAndScrubText(t *testing.T) {
	reg := NewSecretRegistry("custom-secret-key-999")
	reg.Register("env-registered-secret-888")

	raw := "err custom-secret-key-999 env-registered-secret-888 Bearer tok123 sk-proj-abcdef123456 https://alice:pass@proxy.local:8080/v1?api_key=qsec&ok=1"
	got := ScrubText(raw, reg.Secrets()...)

	for _, leaked := range []string{"custom-secret-key-999", "env-registered-secret-888", "tok123", "sk-proj-abcdef123456", "alice:pass", "qsec"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("ScrubText leaked %q in %q", leaked, got)
		}
	}
	if !strings.Contains(got, "https://***@proxy.local:8080/v1?api_key=[已脱敏]&ok=1") {
		t.Fatalf("unexpected scrubbed URL: %q", got)
	}
}

func TestIsSensitiveKey(t *testing.T) {
	for _, s := range []string{"api_key", "ANTHROPIC_AUTH_TOKEN", "password", "MYSQL_PWD", "issuer_token", "client-secret"} {
		if !IsSensitiveKey(s) {
			t.Fatalf("expected %q sensitive", s)
		}
	}
	for _, ns := range []string{"has_api_key", "is_secret", "max_tokens", "public_key", "backup_key"} {
		if IsSensitiveKey(ns) {
			t.Fatalf("expected %q non-sensitive", ns)
		}
	}
}

func TestStripURLCredentialsAndRequestID(t *testing.T) {
	if got := StripURLCredentials(`http://CORP\alice:p@ss@proxy:8080/proxy.pac`); got != "http://***@proxy:8080/proxy.pac" {
		t.Fatalf("StripURLCredentials = %q", got)
	}
	if got := StripURLCredentials(`http://u:123/sec88@127.0.0.1:18996`); got != "http://***@127.0.0.1:18996" {
		t.Fatalf("StripURLCredentials slash-in-password = %q", got)
	}
	if got := StripURLCredentials(`http://corp:p/a?s#s@127.0.0.1:18996`); got != "http://***@127.0.0.1:18996" {
		t.Fatalf("StripURLCredentials query-in-password = %q", got)
	}
	if got := StripURLCredentials(`https://example.com/npm/@openai/codex`); got != "https://example.com/npm/@openai/codex" {
		t.Fatalf("StripURLCredentials must preserve scoped npm URL, got %q", got)
	}
	headers := map[string][]string{"X-Request-Id": {"req-123\x1b[31m\r\n"}}
	if got := ExtractRequestID(headers); got != "req-123[31m" {
		t.Fatalf("ExtractRequestID = %q", got)
	}
}

func TestPathMaskerAndScrubJSON(t *testing.T) {
	m := NewPathMasker(PathMaskerOptions{
		UserHome:      `C:\Users\Alice`,
		AppHome:       `C:\Users\Alice\AppData\Local\agent-onboard`,
		CaseSensitive: false,
	})
	rawJSON := []byte(`{"api_key":"top-secret","C:\\Users\\Alice\\AppData\\Local\\agent-onboard":"C:\\Users\\Alice\\AppData\\Local\\agent-onboard\\bin","has_token":true}`)
	out, ok, err := ScrubJSONWithTransform(rawJSON, false, m.Mask)
	if err != nil || !ok {
		t.Fatalf("ScrubJSONWithTransform failed: ok=%v err=%v", ok, err)
	}
	s := string(out)
	if strings.Contains(s, "top-secret") || strings.Contains(strings.ToLower(s), "alice") || !strings.Contains(s, PlaceholderAppHome) {
		t.Fatalf("unexpected scrubbed JSON: %s", s)
	}
}

func TestScrubCJKDelimitedURLAndWinINETCredentials(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   `代理（https://CORP\bob:秘密@proxy.corp.local:8443），端口连通`,
			want: `代理（https://***@proxy.corp.local:8443），端口连通`,
		},
		{
			in:   `代理（http=user:pass@127.0.0.1:7890），端口`,
			want: `代理（http=***@127.0.0.1:7890），端口`,
		},
	}
	for _, tc := range cases {
		if got := ScrubText(tc.in); got != tc.want {
			t.Fatalf("ScrubText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if !IsSensitiveKey("my_token") {
		t.Fatal("expected IsSensitiveKey(\"my_token\") == true after removing mytoken allowlist entry")
	}
}

func TestScrubTextBearerUIProseAndEnglishLocale(t *testing.T) {
	// Normal ZH/EN UI prose containing "Bearer" must NEVER be over-scrubbed.
	prose := []string{
		"Validation uses the free /v1/messages/count_tokens endpoint (auto-detecting x-api-key and Bearer auth) without incurring chat charges.",
		"Validation supports Bearer auth.",
		"Key 验证通过（免费 /v1/messages/count_tokens 校验，鉴权方式：Bearer Token（中转兼容模式）），推荐模型：claude-sonnet-4-6（后续随时可改）。",
		"Key verified via /v1/messages/count_tokens (auth: Bearer Token (Relay compatibility mode)); recommended model: claude-sonnet-4-6.",
		"  • 鉴权方式：ANTHROPIC_AUTH_TOKEN（Bearer 中转兼容）",
		"Supports Bearer authentication and Bearer x-api-key modes.",
	}
	for _, s := range prose {
		if got := ScrubText(s); got != s {
			t.Fatalf("ScrubText over-scrubbed UI prose:\nin:  %q\ngot: %q", s, got)
		}
	}

	// Real Bearer/Basic tokens (including short alphanumeric tok123 and trailing punctuation) must still be scrubbed.
	if got := ScrubText("Authorization failed for Bearer tok123."); got != "Authorization failed for Bearer [已脱敏]." {
		t.Fatalf("unexpected Bearer tok123 scrub: %q", got)
	}
	if got := ScrubText("Bearer dXNlcjpwYXNz=="); got != "Bearer [已脱敏]" {
		t.Fatalf("unexpected Base64 Bearer scrub: %q", got)
	}

	// English locale must emit [REDACTED] and (empty) without leaking Chinese.
	prev := i18n.Current()
	i18n.Set(i18n.LocaleEN)
	t.Cleanup(func() { i18n.Set(prev) })

	if got := MaskSecret(""); got != "(empty)" {
		t.Fatalf("MaskSecret(\"\") in EN = %q, want (empty)", got)
	}
	enScrubbed := ScrubText("Bearer tok123 and sk-proj-abcdef1234567890")
	if strings.Contains(enScrubbed, "[已脱敏]") || !strings.Contains(enScrubbed, "[REDACTED]") {
		t.Fatalf("EN ScrubText leaked Chinese or missed [REDACTED]: %q", enScrubbed)
	}
	if !IsRedactedPlaceholder("[已脱敏]") || !IsRedactedPlaceholder("[REDACTED]") {
		t.Fatal("IsRedactedPlaceholder must recognize both ZH and EN markers")
	}
	if again := ScrubText(enScrubbed); again != enScrubbed {
		t.Fatalf("EN ScrubText not idempotent: %q vs %q", enScrubbed, again)
	}
}

func TestScrubCredentialBypassVectors(t *testing.T) {
	// 1. Query params ?key=, ?access_key=, ?auth_key=, ?client_key=
	q := ScrubText("GET https://api.example.com/v1?key=AIzaSySecret123&access_key=ak999&auth_key=auth888&client_key=ck777&ok=1")
	for _, leaked := range []string{"AIzaSySecret123", "ak999", "auth888", "ck777"} {
		if strings.Contains(q, leaked) {
			t.Fatalf("query param leaked %q in %q", leaked, q)
		}
	}
	if !strings.Contains(q, "&ok=1") {
		t.Fatalf("benign query param damaged: %q", q)
	}
	// Ordinary JSON/KV "key" or "backup_key" must remain non-sensitive.
	if IsSensitiveKey("key") || IsSensitiveKey("backup_key") {
		t.Fatal("bare key/backup_key must stay non-sensitive for JSON/KV")
	}

	// 2. Proxy URLs with ; , double-@ + /, single-label localhost + /, and scheme-less user:pass@host:port
	urlCases := []struct {
		in     string
		leaked string
		want   string
	}{
		{
			in:     "http://alice:s3cr;et@127.0.0.1:7897",
			leaked: "s3cr;et",
			want:   "http://***@127.0.0.1:7897",
		},
		{
			in:     "http://alice:s3cr,et@127.0.0.1:7897",
			leaked: "s3cr,et",
			want:   "http://***@127.0.0.1:7897",
		},
		{
			in:     "http://alice@corp.com:p/a/s/s@1.2.3.4:7890",
			leaked: "p/a/s/s",
			want:   "http://***@1.2.3.4:7890",
		},
		{
			in:     "http://user:p/a/s@localhost/pac",
			leaked: "p/a/s",
			want:   "http://***@localhost/pac",
		},
		{
			in:     "user:pass123@127.0.0.1:7890",
			leaked: "pass123",
			want:   "***@127.0.0.1:7890",
		},
	}
	for _, tc := range urlCases {
		gotStrip := StripURLCredentials(tc.in)
		if strings.Contains(gotStrip, tc.leaked) || gotStrip != tc.want {
			t.Fatalf("StripURLCredentials(%q) = %q, want %q", tc.in, gotStrip, tc.want)
		}
		gotScrub := ScrubText("proxy=" + tc.in)
		if strings.Contains(gotScrub, tc.leaked) {
			t.Fatalf("ScrubText leaked %q in %q", tc.leaked, gotScrub)
		}
	}

	// 3. TOML experimental_bearer_token without sk- prefix (double, single with backslash, triple-quoted, dotted key)
	tomlCases := []struct {
		in     string
		leaked string
	}{
		{`experimental_bearer_token = "custom-token-without-sk-prefix-123456"`, "custom-token-without-sk-prefix-123456"},
		{`experimental_bearer_token = 'custom-literal\token\999'`, `custom-literal\token\999`},
		{`model_providers.custom.experimental_bearer_token = "dotted-bearer-abc987"`, "dotted-bearer-abc987"},
		{"experimental_bearer_token = \"\"\"multi-line-custom-token-xyz\"\"\"", "multi-line-custom-token-xyz"},
		{"experimental_bearer_token = '''multi-single-custom-token-uvw'''", "multi-single-custom-token-uvw"},
	}
	for _, tc := range tomlCases {
		got := ScrubText(tc.in)
		if strings.Contains(got, tc.leaked) {
			t.Fatalf("ScrubText leaked TOML bearer token %q in %q", tc.leaked, got)
		}
	}
	// Preserve benign emails, git SSH URLs, and scoped npm packages.
	for _, benign := range []string{
		"contact alice@corp.com for help",
		"git@github.com:org/repo.git",
		"https://registry.npmjs.org/@openai/codex",
	} {
		if got := ScrubText(benign); got != benign {
			t.Fatalf("ScrubText over-scrubbed benign string:\nin:  %q\ngot: %q", benign, got)
		}
	}

	// 3. Authorization / Proxy-Authorization schemes: Key, NTLM, Negotiate, Digest
	headerCases := []struct {
		in     string
		leaked []string
	}{
		{"Authorization: Key my-raw-secret-key", []string{"my-raw-secret-key"}},
		{"Proxy-Authorization: NTLM TlRMTVNTUAABAAAAB4IIog==", []string{"TlRMTVNTUAABAAAAB4IIog=="}},
		{"Proxy-Authorization: Negotiate YIIFegYGKwYBBQUCoIIFbjCCBWqg", []string{"YIIFegYGKwYBBQUCoIIFbjCCBWqg"}},
		{`Proxy-Authorization: Digest username="alice", realm="corp", response="deadbeef123456"`, []string{"alice", "deadbeef123456"}},
	}
	for _, tc := range headerCases {
		got := ScrubText(tc.in)
		for _, l := range tc.leaked {
			if strings.Contains(got, l) {
				t.Fatalf("header scrub leaked %q:\nin:  %q\ngot: %q", l, tc.in, got)
			}
		}
		if again := ScrubText(got); again != got {
			t.Fatalf("header scrub not idempotent:\nfirst:  %q\nsecond: %q", got, again)
		}
	}
}

func TestShortSecretsIgnoredByRegistryAndRedact(t *testing.T) {
	cases := []struct {
		name     string
		secret   string
		input    string
		wantSame bool
	}{
		{"single_char", "e", "error: network timeout", true},
		{"single_digit", "1", "HTTP 401 unauthorized", true},
		{"short_word", "http", "https://api.example.com/v1", true},
		{"five_chars", "abcde", "prefix abcde suffix", true},
		{"six_chars_redacted", "sk-123", "token=sk-123 ok", false},
		{"long_key_redacted", "sk-real-secret-999", "key=sk-real-secret-999", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewSecretRegistry(tc.secret)
			if tc.wantSame {
				if len(reg.Secrets()) != 0 {
					t.Fatalf("expected short secret %q ignored by registry, got %v", tc.secret, reg.Secrets())
				}
				if got := Redact(tc.input, tc.secret); got != tc.input {
					t.Fatalf("Redact(%q, %q) = %q, want unchanged", tc.input, tc.secret, got)
				}
			} else {
				if len(reg.Secrets()) != 1 {
					t.Fatalf("expected secret %q registered, got %v", tc.secret, reg.Secrets())
				}
				if got := Redact(tc.input, reg.Secrets()...); strings.Contains(got, tc.secret) {
					t.Fatalf("Redact leaked secret %q in %q", tc.secret, got)
				}
			}
		})
	}
}

func TestScrubTextRedactsGoogleAPIKey(t *testing.T) {
	const googleKey = "AIzaSyAbCdEfGhIjKlMnOpQrStUvWxYz0123456"
	got := ScrubText("failed with key " + googleKey + " on endpoint")
	if strings.Contains(got, googleKey) {
		t.Fatalf("ScrubText leaked Google API key: %q", got)
	}
}

func TestPathMaskerUnicodeCaseFoldingNoPanic(t *testing.T) {
	m := NewPathMasker(PathMaskerOptions{
		UserHome:      `C:\Users\Alice`,
		AppHome:       `C:\Users\Alice\AppData\Local\agent-onboard`,
		CaseSensitive: false,
	})
	// Characters whose strings.ToLower byte length differs from the original UTF-8 length:
	// 'İ' (U+0130, 2->3 bytes), 'K' (U+212A, 3->1 bytes), 'Ⱥ' (U+023A, 2->3 bytes).
	inputs := []string{
		"prefix İİİ " + `C:\Users\Alice\AppData\Local\agent-onboard\bin` + " suffix",
		"prefix KKK " + `c:\users\alice\file.txt` + " suffix",
		"prefix ȺȺȺ " + `C:\USERS\ALICE\AppData\Local\agent-onboard` + " and " + `C:\Users\Alice\docs`,
		"İKȺ " + `C:/Users/Alice/project` + " ȺKİ",
	}
	for _, in := range inputs {
		got := m.Mask(in)
		if !utf8.ValidString(got) {
			t.Fatalf("Mask(%q) produced invalid UTF-8: %q", in, got)
		}
		if strings.Contains(strings.ToLower(got), "alice") {
			t.Fatalf("Mask(%q) leaked path: %q", in, got)
		}
	}
}

func TestSanitizeRequestIDUTF8TruncationZH(t *testing.T) {
	prev := i18n.Current()
	i18n.Set(i18n.LocaleZHCN)
	t.Cleanup(func() { i18n.Set(prev) })

	// Place a secret near byte 120 so the 11-byte "[已脱敏]" spans the 128-byte boundary.
	for padLen := 118; padLen <= 127; padLen++ {
		raw := strings.Repeat("a", padLen) + "sk-secret1234567890"
		got := SanitizeRequestID(raw)
		if len(got) > MaxSanitizedRequestIDLen {
			t.Fatalf("pad=%d: len(SanitizeRequestID) = %d > %d", padLen, len(got), MaxSanitizedRequestIDLen)
		}
		if !utf8.ValidString(got) {
			t.Fatalf("pad=%d: SanitizeRequestID split multi-byte UTF-8: %q", padLen, got)
		}
		if strings.Contains(got, "sk-secret1234567890") {
			t.Fatalf("pad=%d: SanitizeRequestID leaked secret: %q", padLen, got)
		}
	}
}

func TestCollectEnvSecretsIncludesGeminiFiltersShortAndDedupes(t *testing.T) {
	for _, k := range DefaultSecretEnvVars {
		t.Setenv(k, "")
	}
	t.Setenv("GEMINI_API_KEY", "custom-gemini-token-998877")
	t.Setenv("AGY_LLM_GATEWAY_API_KEY", "agy-gateway-secret-445566")
	t.Setenv("OPENAI_API_KEY", "short")
	t.Setenv("ANTHROPIC_API_KEY", "custom-gemini-token-998877")

	got := CollectEnvSecrets("explicit-secret-123456", "explicit-secret-123456", "tiny")
	if len(got) != 3 {
		t.Fatalf("CollectEnvSecrets = %v, want 3 deduped secrets", got)
	}
	scrubbed := ScrubLogText("leak custom-gemini-token-998877 agy-gateway-secret-445566 and explicit-secret-123456", "explicit-secret-123456")
	if strings.Contains(scrubbed, "custom-gemini-token-998877") || strings.Contains(scrubbed, "agy-gateway-secret-445566") || strings.Contains(scrubbed, "explicit-secret-123456") {
		t.Fatalf("ScrubLogText leaked secret: %q", scrubbed)
	}
}

func TestRedactT305BypassesAndStripANSI(t *testing.T) {
	// 1. CODEX_API_KEY in DefaultSecretEnvVars / CollectEnvSecrets / ScrubLogText.
	for _, k := range DefaultSecretEnvVars {
		t.Setenv(k, "")
	}
	const codexEnv = "custom-codex-env-secret-112233"
	t.Setenv("CODEX_API_KEY", codexEnv)
	if got := ScrubLogText("codex failed with " + codexEnv); strings.Contains(got, codexEnv) {
		t.Fatalf("ScrubLogText leaked CODEX_API_KEY: %q", got)
	}

	// 2. Tightened has/is prefix exemption must NOT exempt hash*/isolat*/issue*.
	for _, s := range []string{"hash_secret", "hashed_password", "hashed_api_key", "hash_token", "isolated_api_key", "issued_token", "issuer_token", "issue_token"} {
		if !IsSensitiveKey(s) {
			t.Fatalf("expected %q to be sensitive", s)
		}
	}
	for _, ns := range []string{"has_api_key", "has_token", "is_secret", "is_configured"} {
		if IsSensitiveKey(ns) {
			t.Fatalf("expected %q to stay non-sensitive", ns)
		}
	}

	// 3. Escaped newline/return/tab KV boundary.
	kvCases := []struct {
		in     string
		leaked string
	}{
		{`line1\n"api_key":"custom-non-sk-123"`, "custom-non-sk-123"},
		{`line1\n\"api_key\":\"custom-esc-456\"`, "custom-esc-456"},
		{`line1\rapi_key=custom-plain-789`, "custom-plain-789"},
		{`line1\t"token":"custom-tab-321"`, "custom-tab-321"},
		{`line1\n"hash_secret":"custom-hash-654"`, "custom-hash-654"},
	}
	for _, tc := range kvCases {
		got := ScrubText(tc.in)
		if strings.Contains(got, tc.leaked) {
			t.Fatalf("ScrubText(%q) leaked %q in %q", tc.in, tc.leaked, got)
		}
	}

	// 4. Expanded unambiguous standalone token prefixes.
	tokens := []string{
		"gsk_AbCdEfGh12345678",
		"xai-AbCdEfGh12345678",
		"hf_AbCdEfGh12345678",
		"ghp_AbCdEfGh12345678",
		"github_pat_11ABCDEFG_123456",
		"AKIAIOSFODNN7EXAMPLE",
		"ya29.a0AfH6SMBx123456.part2",
		"nvapi-AbCdEfGh12345678",
	}
	for _, tok := range tokens {
		got := ScrubText("echoed " + tok + " end.")
		if strings.Contains(got, tok) {
			t.Fatalf("ScrubText leaked standalone token %q in %q", tok, got)
		}
		if strings.HasSuffix(got, "end") {
			t.Fatalf("ScrubText ate trailing sentence punctuation for %q: %q", tok, got)
		}
		if again := ScrubText(got); again != got {
			t.Fatalf("ScrubText not idempotent for %q: %q vs %q", tok, got, again)
		}
	}

	// 5. StripANSI strips CSI, OSC (BEL/ST/unterminated), DCS/SOS/PM/APC, stray controls, preserves \n \r \t and UTF-8.
	rawANSI := "你好\x1b[1;31mRED\x1b[0m\x1b]0;title\x07\x1b]52;c;YWJj\x1b\\\x1bPdcs-secret\x1b\\\x1bXsos-secret\u009c\x1b^pm-secret\x1b\\\x1b_apc-secret\x1b\\\x00\x07\x7f\u009b\nline2\tcol\r\x1b]99;unterm"
	wantANSI := "你好RED\nline2\tcol\r"
	if got := StripANSI(rawANSI); got != wantANSI {
		t.Fatalf("StripANSI = %q, want %q", got, wantANSI)
	}
	if got := StripANSI("plain 你好\n\t\r"); got != "plain 你好\n\t\r" {
		t.Fatalf("StripANSI mutated clean text: %q", got)
	}
	if got := StripANSI("ok\x1b"); got != "ok" {
		t.Fatalf("StripANSI trailing ESC = %q, want %q", got, "ok")
	}
}
