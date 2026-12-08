package redact

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestStripProxyEndpointCredentials(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "empty and whitespace",
			raw:  "   ",
			want: "",
		},
		{
			name: "combined slash query and hash in password",
			raw:  "http://user:p/a?s#s@127.0.0.1:7890",
			want: "http://127.0.0.1:7890",
		},
		{
			name: "slash in password with PAC path",
			raw:  "http://user:pa/ss@127.0.0.1:7890/pac",
			want: "http://127.0.0.1:7890/pac",
		},
		{
			name: "url.Parse happy-path trap numeric password prefix 123 with slash",
			raw:  "http://user:123/secret@proxy:8080",
			want: "http://proxy:8080",
		},
		{
			name: "url.Parse happy-path trap all-numeric user and password prefix",
			raw:  "http://12345:6789/secret@proxy:8080",
			want: "http://proxy:8080",
		},
		{
			name: "url.Parse happy-path trap numeric password prefix with query mark",
			raw:  "http://user:123?secret@proxy:8080",
			want: "http://proxy:8080",
		},
		{
			name: "url.Parse happy-path trap numeric password prefix with fragment hash",
			raw:  "http://user:123#secret@proxy:8080",
			want: "http://proxy:8080",
		},
		{
			name: "url.Parse happy-path trap AD domain forward slash with port",
			raw:  "http://DOMAIN/user:secret@proxy:8080",
			want: "http://proxy:8080",
		},
		{
			name: "url.Parse happy-path trap AD domain forward slash with portless FQDN",
			raw:  "http://DOMAIN/user:secret@proxy.corp",
			want: "http://proxy.corp",
		},
		{
			name: "schemeless proxy endpoint with slash in password",
			raw:  "user:pa/ss@10.0.0.1:8080",
			want: "10.0.0.1:8080",
		},
		{
			name: "IPv6 socks5h proxy with slash and hash in password",
			raw:  "socks5h://u:p/w#1@[::1]:1080",
			want: "socks5h://[::1]:1080",
		},
		{
			name: "IPv6 with zone ID and credentials",
			raw:  "socks5://u:p/w@[fe80::1%25eth0]:1080",
			want: "socks5://[fe80::1%25eth0]:1080",
		},
		{
			name: "AD backslash userinfo with @ in password and query token",
			raw:  `http://CORP\alice:p@ss@proxy:8080/proxy.pac?token=sec`,
			want: "http://proxy:8080/proxy.pac",
		},
		{
			name: "schemeless AD backslash userinfo with path and query",
			raw:  `CORP\alice:secret@proxy:8080/path?api_key=k`,
			want: "proxy:8080/path",
		},
		{
			name: "email username with @ in path and query stripped",
			raw:  "http://alice@corp.com:pass@proxy:8080/u@v?token=sec#top",
			want: "http://proxy:8080/u@v",
		},
		{
			name: "clean PAC URL with @ in query param preserved without query",
			raw:  "http://proxy:8080/pac?id=u@corp",
			want: "http://proxy:8080/pac",
		},
		{
			name: "clean PAC URL with FQDN email in query param preserved without query",
			raw:  "http://proxy:8080/pac?id=u@corp.com",
			want: "http://proxy:8080/pac",
		},
		{
			name: "credential-free HTTP proxy URL strips query tokens",
			raw:  "http://proxy.corp.local:8080?token=sec123&api_key=ak456",
			want: "http://proxy.corp.local:8080",
		},
		{
			name: "scoped npm package URL preserved",
			raw:  "https://registry.npmjs.org/@openai/codex",
			want: "https://registry.npmjs.org/@openai/codex",
		},
		{
			name: "port-qualified scoped npm package URL preserved",
			raw:  "https://nexus.corp.local:8443/@openai/codex",
			want: "https://nexus.corp.local:8443/@openai/codex",
		},
		{
			name: "port-qualified scoped npm package URL with underscores preserved",
			raw:  "https://nexus.corp.local:8443/@my_org/codex_cli",
			want: "https://nexus.corp.local:8443/@my_org/codex_cli",
		},
		{
			name: "fail-closed when url.Parse numeric prefix trap points to underscore host",
			raw:  "http://user:123/secret@bad_host",
			want: "http://[已脱敏]",
		},
		{
			name: "fail-closed when @ present and host has double dots and out-of-range port",
			raw:  "http://user:pass@invalid..host:99999",
			want: "http://[已脱敏]",
		},
		{
			name: "fail-closed when url.Parse numeric prefix trap points to invalid host",
			raw:  "http://user:123/secret@invalid..host",
			want: "http://[已脱敏]",
		},
		{
			name: "fail-closed when AD slash userinfo points to out-of-range port",
			raw:  "http://DOMAIN/user:secret@proxy:70000",
			want: "http://[已脱敏]",
		},
		{
			name: "fail-closed on schemeless invalid host with @",
			raw:  "user:pass@bad_host:99999",
			want: "[已脱敏]",
		},
		{
			name: "fail-closed on trailing @ without host",
			raw:  "http://user:secret@",
			want: "http://[已脱敏]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := StripProxyEndpointCredentials(tc.raw)
			if got != tc.want {
				t.Fatalf("StripProxyEndpointCredentials(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			// Full idempotency across all outputs (including fail-closed outputs)
			if again := StripProxyEndpointCredentials(got); again != got {
				t.Fatalf("StripProxyEndpointCredentials not idempotent: first=%q second=%q", got, again)
			}
		})
	}
}

func TestScrubTextURLAndProxyAdversarialVectors(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		want      string
		checkJSON bool
	}{
		{
			name:  "slash query and hash inside URL password",
			input: "dial via http://user:p/a?s#s@127.0.0.1:7890 failed",
			want:  "dial via http://***@127.0.0.1:7890 failed",
		},
		{
			name:  "slash in password with PAC path",
			input: "pac=http://user:pa/ss@127.0.0.1:7890/pac",
			want:  "pac=http://***@127.0.0.1:7890/pac",
		},
		{
			name:  "numeric port trap user:123/secret",
			input: "proxy http://user:123/secret@proxy:8080 error",
			want:  "proxy http://***@proxy:8080 error",
		},
		{
			name:  "all-numeric 12345:6789/secret",
			input: "proxy http://12345:6789/secret@proxy:8080 error",
			want:  "proxy http://***@proxy:8080 error",
		},
		{
			name:  "numeric password prefix with query mark before @",
			input: "proxy http://user:123?secret@proxy:8080 error",
			want:  "proxy http://***@proxy:8080 error",
		},
		{
			name:  "AD domain forward slash with portless FQDN",
			input: "proxy http://DOMAIN/user:secret@proxy.corp error",
			want:  "proxy http://***@proxy.corp error",
		},
		{
			name:  "slash in password with portless FQDN and path",
			input: "proxy http://user:pa/ss@proxy.corp/pac error",
			want:  "proxy http://***@proxy.corp/pac error",
		},
		{
			name:  "credentials scrubbed while preserving email in PAC query",
			input: "pac=http://alice:pw@proxy:8080/pac?id=u@corp.com",
			want:  "pac=http://***@proxy:8080/pac?id=u@corp.com",
		},
		{
			name:  "slash password scrubbed while preserving email in PAC query",
			input: "pac=http://user:pa/ss@proxy:8080/pac?id=u@corp.com",
			want:  "pac=http://***@proxy:8080/pac?id=u@corp.com",
		},
		{
			name:  "email userinfo with @ in path",
			input: "proxy=http://alice@corp.com:pass999@proxy:8080/u@v",
			want:  "proxy=http://***@proxy:8080/u@v",
		},
		{
			name:  "IPv6 socks5h with slash and hash in password",
			input: "dial socks5h://u:p/w#1@[::1]:1080 refused",
			want:  "dial socks5h://***@[::1]:1080 refused",
		},
		{
			name:  "env HTTP_PROXY schemeless with slash",
			input: "env HTTP_PROXY=user:pa/ss@10.0.0.1:8080 active",
			want:  "env HTTP_PROXY=***@10.0.0.1:8080 active",
		},
		{
			name:  "quoted HTTPS_PROXY and ALL_PROXY schemeless",
			input: `HTTPS_PROXY="user:123/secret@10.0.0.1:8080" all_proxy='admin:p?w#1@10.0.0.2:8080'`,
			want:  `HTTPS_PROXY="***@10.0.0.1:8080" all_proxy='***@10.0.0.2:8080'`,
		},
		{
			name:  "WinINET ProxyServer multi-scheme schemeless",
			input: "ProxyServer=http=user:pa/ss@10.0.0.1:8080;https=admin:p?w#1@10.0.0.2:8080;",
			want:  "ProxyServer=http=***@10.0.0.1:8080;https=***@10.0.0.2:8080;",
		},
		{
			name:  "bare WinINET multi-scheme without ProxyServer prefix",
			input: "http=alice:secret123@127.0.0.1:7890;https=alice:secret123@127.0.0.1:7890;socks=bob:pw@[::1]:1080",
			want:  "http=***@127.0.0.1:7890;https=***@127.0.0.1:7890;socks=***@[::1]:1080",
		},
		{
			name:      "JSON-escaped AD backslash and slash/query/hash password",
			input:     `{"proxy":"http://CORP\\alice:p/a?s#s@127.0.0.1:7890"}`,
			want:      `{"proxy":"http://***@127.0.0.1:7890"}`,
			checkJSON: true,
		},
		{
			name:  "benign port-qualified scoped npm URL untouched",
			input: "GET https://nexus.corp.local:8443/@openai/codex 200",
			want:  "GET https://nexus.corp.local:8443/@openai/codex 200",
		},
		{
			name:  "benign standard scoped npm URL untouched",
			input: "GET https://registry.npmjs.org/@openai/codex 200",
			want:  "GET https://registry.npmjs.org/@openai/codex 200",
		},
		{
			name:  "benign PAC URL with FQDN email in query untouched",
			input: "pac=http://proxy:8080/pac?id=u@corp.com",
			want:  "pac=http://proxy:8080/pac?id=u@corp.com",
		},
		{
			name:  "benign standalone email untouched",
			input: "contact email=user@example.com for support",
			want:  "contact email=user@example.com for support",
		},
		{
			name:  "benign CDN versioned URLs and query http=1 untouched",
			input: "GET https://cdn.jsdelivr.net/npm/react@18.2.0/index.js https://registry.npmmirror.com/pkg@1.2.3.tgz https://example.com/cb?http=1&user=a@b.com",
			want:  "GET https://cdn.jsdelivr.net/npm/react@18.2.0/index.js https://registry.npmmirror.com/pkg@1.2.3.tgz https://example.com/cb?http=1&user=a@b.com",
		},
		{
			name:  "combined line scrubs proxy credentials while preserving port-qualified npm, PAC email, and plain email",
			input: "npm=https://nexus.corp.local:8443/@openai/codex reg=https://registry.npmjs.org/@openai/codex pac=http://proxy:8080/pac?id=u@corp.com email=user@example.com gw=http://DOMAIN/user:secret@proxy.corp HTTP_PROXY=user:pa/ss@10.0.0.1:8080",
			want:  "npm=https://nexus.corp.local:8443/@openai/codex reg=https://registry.npmjs.org/@openai/codex pac=http://proxy:8080/pac?id=u@corp.com email=user@example.com gw=http://***@proxy.corp HTTP_PROXY=***@10.0.0.1:8080",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubText(tc.input)
			if got != tc.want {
				t.Fatalf("ScrubText(%q)\ngot:  %q\nwant: %q", tc.input, got, tc.want)
			}
			if tc.checkJSON {
				var parsed map[string]any
				if err := json.Unmarshal([]byte(got), &parsed); err != nil {
					t.Fatalf("output is not valid JSON: %v\n%s", err, got)
				}
			}
			if again := ScrubText(got); again != got {
				t.Fatalf("ScrubText not idempotent:\nfirst:  %q\nsecond: %q", got, again)
			}
		})
	}
}

func TestScrubTextDoublyEncodedJSONPreservesValidity(t *testing.T) {
	inner := `{"Authorization":"Token ghp_nested_sec","password":"a\"b\\","proxy":"http://CORP\\alice:p/a?s#s@127.0.0.1:7890","http_proxy":"user:pa/ss@10.0.0.1:8080","url":"https://x.test?token=inner-qtok-777","sk":"sk-proj-InnerSecret9999"}`
	outerBytes, err := json.Marshal(map[string]string{"payload": inner})
	if err != nil {
		t.Fatal(err)
	}
	got := ScrubText(string(outerBytes))
	for _, leaked := range []string{"ghp_nested_sec", `a\"b`, "CORP", "alice", "p/a?s#s", "user:pa/ss", "inner-qtok-777", "sk-proj-InnerSecret9999"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("nested JSON leaked %q in:\n%s", leaked, got)
		}
	}
	var outer map[string]string
	if err := json.Unmarshal([]byte(got), &outer); err != nil {
		t.Fatalf("outer JSON invalid: %v\n%s", err, got)
	}
	var parsedInner map[string]string
	if err := json.Unmarshal([]byte(outer["payload"]), &parsedInner); err != nil {
		t.Fatalf("inner JSON invalid: %v\n%s", err, outer["payload"])
	}
	if parsedInner["Authorization"] != "Token [已脱敏]" {
		t.Fatalf("Authorization = %q, want Token [已脱敏]", parsedInner["Authorization"])
	}
	if parsedInner["password"] != "[已脱敏]" {
		t.Fatalf("password = %q, want [已脱敏]", parsedInner["password"])
	}
	if parsedInner["proxy"] != "http://***@127.0.0.1:7890" {
		t.Fatalf("proxy = %q, want http://***@127.0.0.1:7890", parsedInner["proxy"])
	}
	if parsedInner["http_proxy"] != "***@10.0.0.1:8080" {
		t.Fatalf("http_proxy = %q, want ***@10.0.0.1:8080", parsedInner["http_proxy"])
	}
	if again := ScrubText(got); again != got {
		t.Fatalf("not idempotent:\nfirst:  %s\nsecond: %s", got, again)
	}
}

func TestDU_P0_1_AllHeaderSecretTOMLAndJWTBypasses(t *testing.T) {
	jwtSample := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"

	cases := []struct {
		name      string
		input     string
		leaked    []string
		mustKeep  []string
		checkJSON bool
	}{
		{
			name:     "quoted Bearer and Basic credentials",
			input:    `Authorization: Bearer "my-raw-secret-999" and Proxy-Authorization: Basic 'dXNlcjpwYXNz=='`,
			leaked:   []string{"my-raw-secret-999", "dXNlcjpwYXNz=="},
			mustKeep: []string{"Authorization: Bearer [已脱敏]", "Proxy-Authorization: Basic [已脱敏]"},
		},
		{
			name:      "JSON-embedded quoted Bearer preserves outer JSON",
			input:     `{"err":"Authorization: Bearer \"my-raw-secret-999\""}`,
			leaked:    []string{"my-raw-secret-999"},
			mustKeep:  []string{`"err":"Authorization: Bearer [已脱敏]"`},
			checkJSON: true,
		},
		{
			name:     "standalone quoted Bearer and Basic",
			input:    `header had Bearer "standalone-quoted-bearer-123" and Basic 'standalone-basic-456'`,
			leaked:   []string{"standalone-quoted-bearer-123", "standalone-basic-456"},
			mustKeep: []string{"Bearer [已脱敏]", "Basic [已脱敏]"},
		},
		{
			name:     "non-enumerated Custom and AWS4-HMAC-SHA256 Authorization schemes",
			input:    "Authorization: Custom mysecret999\nAuthorization: AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20261208/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-date, Signature=fe5f80f77d5fa3beca\nAuthorization: OAuth oauth_consumer_key=\"ck1\", oauth_signature=\"osig1\"",
			leaked:   []string{"mysecret999", "AKIAIOSFODNN7EXAMPLE", "fe5f80f77d5fa3beca", "ck1", "osig1"},
			mustKeep: []string{"Authorization: Custom [已脱敏]", "Authorization: AWS4-HMAC-SHA256 [已脱敏]", "Authorization: OAuth [已脱敏]"},
		},
		{
			name:      "quoted JSON non-enumerated Custom and Digest schemes",
			input:     `{"Authorization":"Custom jsoncustom999","Proxy-Authorization":"Digest username=\"alice\", response=\"deadbeef77\""}`,
			leaked:    []string{"jsoncustom999", "alice", "deadbeef77"},
			mustKeep:  []string{`"Authorization":"Custom [已脱敏]"`, `"Proxy-Authorization":"[已脱敏]"`},
			checkJSON: true,
		},
		{
			name:     "Go fmt map[Authorization:[...]] header slice dumps",
			input:    `headers=map[Accept:[application/json] Authorization:[Bearer go-map-bearer-111] Proxy-Authorization:[AWS4-HMAC-SHA256 Credential=AKIA123/s3, Signature=deadbeef] Cookie:[a="csec1"; b=csec2] X-Api-Key:[xkey-map-222] User-Agent:[ao/1.0]]`,
			leaked:   []string{"go-map-bearer-111", "AKIA123", "deadbeef", "csec1", "csec2", "xkey-map-222"},
			mustKeep: []string{"Accept:[application/json]", "Authorization:[Bearer [已脱敏]]", "Proxy-Authorization:[AWS4-HMAC-SHA256 [已脱敏]]", "Cookie:[[已脱敏]]", "X-Api-Key:[[已脱敏]]", "User-Agent:[ao/1.0]"},
		},
		{
			name:     "Cookie and Set-Cookie with quoted values",
			input:    "Cookie: a=\"sec1\"; b=sec2\nSet-Cookie: sid=\"topsecret\"; Path=/; HttpOnly\nX-Safe: ok",
			leaked:   []string{"sec1", "sec2", "topsecret"},
			mustKeep: []string{"Cookie: [已脱敏]", "Set-Cookie: [已脱敏]", "X-Safe: ok"},
		},
		{
			name:      "JSON-embedded Cookie with escaped quotes preserves valid JSON",
			input:     `{"err":"Cookie: a=\"sec1\"; b=sec2"}`,
			leaked:    []string{"sec1", "sec2"},
			mustKeep:  []string{`"err":"Cookie: [已脱敏]"`},
			checkJSON: true,
		},
		{
			name: "TOML triple-quoted single-line and multiline secrets",
			input: "api_key = \"\"\"my-custom-secret-123\"\"\"\n" +
				"secret_key = '''\nline1-\"quoted\"\nline2-raw-secret-456\n'''\n" +
				"private_key = \"\"\"\n-----BEGIN PRIVATE KEY-----\nMIIEvgIBADANBgkqhkiG9w0B\n-----END PRIVATE KEY-----\n\"\"\"\n" +
				"prompts = \"\"\"keep benign multiline prompt\"\"\"",
			leaked:   []string{"my-custom-secret-123", "line2-raw-secret-456", "MIIEvgIBADANBgkqhkiG9w0B"},
			mustKeep: []string{`api_key = """[已脱敏]"""`, `secret_key = '''[已脱敏]'''`, `private_key = """[已脱敏]"""`, `prompts = """keep benign multiline prompt"""`},
		},
		{
			name:     "sk-*, sk-ant-*, and rk-* tokens plus standalone 3-part JWT",
			input:    "keys sk-live-1234567890 sk-ant-api03-abcdef123456 rk-proj-restricted987654 and jwt=" + jwtSample,
			leaked:   []string{"sk-live-1234567890", "sk-ant-api03-abcdef123456", "rk-proj-restricted987654", jwtSample, "SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"},
			mustKeep: []string{"[已脱敏]"},
		},
		{
			name:     "newly tokenized keys in KV, headers, and query strings while preserving POSIX PWD",
			input:    `PWD=/home/alice/work OLDPWD=/tmp openaiapikey=oak-111 apiKey="camel-222" secret_key=sk-333 client_secret=cs-444 access_key=ak-555 credential=cred-666 pwd=cfgpwd-777 hash_secret=hs-888 hashed_password=hp-999 issue_token=it-000 issuer_token=ist-112 x-api-key: xak-223 api-key: ak-334 https://x.test?refresh_token=rt-445&id_token=idt-556&has_token=1&is_secret=true`,
			leaked:   []string{"oak-111", "camel-222", "sk-333", "cs-444", "ak-555", "cred-666", "cfgpwd-777", "hs-888", "hp-999", "it-000", "ist-112", "xak-223", "ak-334", "rt-445", "idt-556"},
			mustKeep: []string{"PWD=/home/alice/work", "OLDPWD=/tmp", "openaiapikey=[已脱敏]", `apiKey="[已脱敏]"`, "hash_secret=[已脱敏]", "hashed_password=[已脱敏]", "issue_token=[已脱敏]", "issuer_token=[已脱敏]", "?refresh_token=[已脱敏]&id_token=[已脱敏]&has_token=1&is_secret=true"},
		},
		{
			name:     "non-shadowing generic key before sensitive key and string-valued is_secret",
			input:    `error: "api_key": "sec-nonshadow" and "is_secret": "non-bool-secret-val"`,
			leaked:   []string{"sec-nonshadow", "non-bool-secret-val"},
			mustKeep: []string{`error: "api_key": "[已脱敏]"`, `"is_secret": "[已脱敏]"`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubText(tc.input)
			for _, l := range tc.leaked {
				if strings.Contains(got, l) {
					t.Fatalf("leaked %q in:\n%s", l, got)
				}
			}
			for _, k := range tc.mustKeep {
				if !strings.Contains(got, k) {
					t.Fatalf("missing expected %q in:\n%s", k, got)
				}
			}
			if tc.checkJSON {
				var parsed map[string]any
				if err := json.Unmarshal([]byte(got), &parsed); err != nil {
					t.Fatalf("scrubbed output is invalid JSON: %v\n%s", err, got)
				}
			}
			if again := ScrubText(got); again != got {
				t.Fatalf("ScrubText not idempotent:\nfirst:  %q\nsecond: %q", got, again)
			}
		})
	}

	t.Run("UI prose and benign tokens never over-scrubbed", func(t *testing.T) {
		safeStrings := []string{
			"Token 已过期，请重新登录",
			"--api-key 参数已禁用",
			"invalid token value",
			"ApiKey 未配置，请运行 configure",
			"NTLM 认证握手失败",
			"Negotiate 代理协商超时",
			"当前 API Key：" + MaskSecret("sk-1234567890abcdef1234"),
			"当前受限 Key：" + MaskSecret("rk-1234567890abcdef1234"),
			"https://registry.npmmirror.com/@openai/codex",
			"https://nexus.corp.local:8443/@openai/codex",
			"has_token=1 is_secret=true has_api_key=false",
			"disk-1234567890 task-1234567890 work-1234567890 max_output_tokens=16",
			"PWD=/workspace/agent-onboard",
		}
		for _, s := range safeStrings {
			if got := ScrubText(s); got != s {
				t.Errorf("ScrubText over-scrubbed safe string:\ninput: %q\ngot:   %q", s, got)
			}
		}
	})
}

func TestTokenizedIsSensitiveKeyAndEnvKey(t *testing.T) {
	sensitive := []string{
		"api_key", "API_KEY", "api-key", "apikey", "apiKey", "X-API-Key", "x-api-key",
		"openaiapikey", "OpenAIAPIKey", "anthropicApiKey", "custom_apikey",
		"secret", "secret_key", "secretKey", "api_secret_key", "aws_secret_access_key",
		"client_secret", "client-secret", "clientSecret", "mysecret",
		"access_key", "accessKey", "private_key", "private-key", "TLSPrivateKey", "signing_key",
		"credential", "credentials", "client_credentials", "userCredential",
		"password", "passwd", "db_passwd", "pwd", "db_pwd", "userPwd",
		"token", "auth_token", "auth-token", "x-auth-token", "x-access-token",
		"refresh_token", "refreshToken", "id_token", "idToken", "bearer_token", "bearerToken",
		"experimental_bearer_token", "AGENT_ONBOARD_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN",
		"authorization", "Authorization", "Proxy-Authorization", "proxy_authorization",
		"cookie", "Cookie", "Set-Cookie", "set_cookie",
		"session_id", "session-id", "app_session_id",
		// Must NEVER be exempted by naive "has"/"is" prefix stripping!
		"hash_secret", "hashed_password", "hashed_secret", "hashSecret", "hashedPassword",
		"issue_token", "issuer_token", "issueToken", "issuerToken", "issuetoken", "issuertoken",
	}
	for _, k := range sensitive {
		if !IsSensitiveKey(k) {
			t.Errorf("IsSensitiveKey(%q) = false, want true", k)
		}
	}

	nonSensitive := []string{
		"", "   ",
		"has_api_key", "hasApiKey", "hasAPIKey", "has_token", "has-token", "hasToken",
		"is_secret", "is-secret", "isSecret",
		"token_count", "max_tokens", "max_output_tokens", "input_tokens", "mytoken",
		"auth_mode", "requires_openai_auth",
		"public_key", "backup_key", "file_key", "sort_key", "primary_key", "hotkey",
		"Request-Id", "X-Request-Id", "request_id",
		"model", "base_url", "free_disk_bytes",
	}
	for _, k := range nonSensitive {
		if IsSensitiveKey(k) {
			t.Errorf("IsSensitiveKey(%q) = true, want false", k)
		}
	}

	// IsSensitiveEnvKey excludes POSIX PWD/OLDPWD while keeping MYSQL_PWD, DB_PWD, etc.
	for _, envNonSens := range []string{"PWD", "pwd", "OLDPWD", "oldpwd", "PATH", "HOME"} {
		if IsSensitiveEnvKey(envNonSens) {
			t.Errorf("IsSensitiveEnvKey(%q) = true, want false", envNonSens)
		}
	}
	for _, envSens := range []string{"MYSQL_PWD", "DB_PWD", "OPENAI_API_KEY", "ANTHROPIC_AUTH_TOKEN", "HASH_SECRET", "ISSUE_TOKEN"} {
		if !IsSensitiveEnvKey(envSens) {
			t.Errorf("IsSensitiveEnvKey(%q) = false, want true", envSens)
		}
	}
}

func TestScrubJSONBooleanVsStringStatusKeysAndPrecision(t *testing.T) {
	raw := []byte(`{
		"free_disk_bytes": 18446744073709551615,
		"html_tag": "<HOME>",
		"hasApiKey": true,
		"has_token": true,
		"is_secret": false,
		"has_secret_flag": 1,
		"is_secret_string_leak": "",
		"is_admin": "yes",
		"openaiapikey": "oak-json-leak-1",
		"hash_secret": "hash-sec-leak-2",
		"hashed_password": "hashed-pw-leak-3",
		"issue_token": "issue-tok-leak-4",
		"issuer_token": "issuer-tok-leak-5",
		"pwd": "config-pwd-leak-6",
		"credential": "cred-leak-7",
		"empty_secret": "",
		"null_token": null,
		"nested_string_status": {
			"is_secret": "my-secret",
			"hasApiKey": "raw-secret-in-has-field"
		},
		"items": [
			{"detail": "proxy=http://user:123/secret@proxy:8080 npm=https://nexus.corp.local:8443/@openai/codex explicit=custom-rt-sec-999"}
		]
	}`)

	scrubbed, ok, err := ScrubJSON(raw, true, "custom-rt-sec-999")
	if err != nil || !ok {
		t.Fatalf("ScrubJSON failed: ok=%v err=%v", ok, err)
	}
	out := string(scrubbed)

	for _, leaked := range []string{
		"oak-json-leak-1", "hash-sec-leak-2", "hashed-pw-leak-3",
		"issue-tok-leak-4", "issuer-tok-leak-5", "config-pwd-leak-6",
		"cred-leak-7", "my-secret", "raw-secret-in-has-field",
		"user:123/secret", "custom-rt-sec-999",
	} {
		if strings.Contains(out, leaked) {
			t.Fatalf("ScrubJSON leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "18446744073709551615") {
		t.Fatalf("lost uint64 precision:\n%s", out)
	}
	if !strings.Contains(out, `"<HOME>"`) || strings.Contains(out, `\u003c`) {
		t.Fatalf("unexpected HTML escaping:\n%s", out)
	}
	if !strings.Contains(out, "https://nexus.corp.local:8443/@openai/codex") {
		t.Fatalf("corrupted port-qualified scoped npm URL:\n%s", out)
	}

	dec := json.NewDecoder(strings.NewReader(out))
	dec.UseNumber()
	var parsed map[string]any
	if err := dec.Decode(&parsed); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out)
	}
	if parsed["hasApiKey"] != true || parsed["has_token"] != true || parsed["is_secret"] != false {
		t.Fatalf("boolean status keys altered: hasApiKey=%v has_token=%v is_secret=%v",
			parsed["hasApiKey"], parsed["has_token"], parsed["is_secret"])
	}
	if parsed["has_secret_flag"] != json.Number("1") {
		t.Fatalf("has_secret_flag = %#v, want json.Number(1)", parsed["has_secret_flag"])
	}
	if parsed["is_admin"] != "yes" {
		t.Fatalf("benign is_admin altered: %#v", parsed["is_admin"])
	}
	if parsed["empty_secret"] != "" || parsed["null_token"] != nil {
		t.Fatalf("empty/null secrets altered: empty=%#v null=%#v", parsed["empty_secret"], parsed["null_token"])
	}
	nested := parsed["nested_string_status"].(map[string]any)
	if nested["is_secret"] != RedactedPlaceholder || nested["hasApiKey"] != RedactedPlaceholder {
		t.Fatalf("string-valued is_*/has_* secrets were not scrubbed: %#v", nested)
	}

	// Idempotency
	scrubbed2, ok2, err2 := ScrubJSON(scrubbed, true, "custom-rt-sec-999")
	if err2 != nil || !ok2 || string(scrubbed2) != out {
		t.Fatalf("ScrubJSON not idempotent:\nfirst:\n%s\nsecond:\n%s", out, string(scrubbed2))
	}

	// Reject trailing or invalid JSON
	if _, ok, err := ScrubJSONBytes([]byte(`{"a":1}{"b":2}`), false); err == nil || ok {
		t.Fatalf("expected error on trailing JSON")
	}
	if _, ok, err := ScrubJSONBytes([]byte(`not-json`), false); err == nil || ok {
		t.Fatalf("expected error on invalid JSON")
	}
}

func TestMaskSecretUTF8RuneSafety(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: "(空)"},
		{name: "whitespace", in: "  \t\n ", want: "(空)"},
		{name: "short ASCII <=16", in: "sk-short12345", want: "*************"},
		{name: "exact 16 ASCII runes", in: "1234567890123456", want: "****************"},
		{name: "long ASCII >16", in: "sk-1234567890abcdef1234", want: "sk-123...1234"},
		{
			// 10 CJK runes = 30 UTF-8 bytes (> 16 bytes, <= 16 runes): must mask all 10 runes cleanly!
			name: "10 CJK runes (30 bytes) masked by rune count",
			in:   "我的密钥在这里请替换",
			want: "**********",
		},
		{
			// 20 CJK runes = 60 UTF-8 bytes: must slice exact first 6 and last 4 runes without corrupting UTF-8!
			name: "20 CJK runes (60 bytes) shows 6+4 valid runes",
			in:   "我的超长中文测试密钥在这里请立刻替换掉吧",
			want: "我的超长中文...替换掉吧",
		},
		{
			// 18 4-byte emojis = 72 UTF-8 bytes: never split a 4-byte surrogate/UTF-8 sequence!
			name: "18 4-byte emoji runes",
			in:   "🔑🔒🗝🔐🔏🛡🔑🔒🗝🔐🔏🛡🔑🔒🗝🔐🔏🛡",
			want: "🔑🔒🗝🔐🔏🛡...🗝🔐🔏🛡",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MaskSecret(tc.in)
			if !utf8.ValidString(got) {
				t.Fatalf("MaskSecret(%q) produced invalid UTF-8 bytes: %x", tc.in, []byte(got))
			}
			if got != tc.want {
				t.Fatalf("MaskSecret(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPathMaskerSlashesEscapes83CaseInsensitivityAndJSONL(t *testing.T) {
	// Simulate a classic Windows environment where UserHome is long ("C:\Users\ZhangSan"),
	// TempDir comes from %TEMP% in 8.3 short form ("C:\Users\ZHANGS~1\AppData\Local\Temp"),
	// and AppHome has both long and 8.3 short forms.
	masker := NewPathMasker(PathMaskerOptions{
		UserHome:     `C:\Users\ZhangSan`,
		AppHome:      `C:\Users\ZhangSan\AppData\Local\agent-onboard`,
		AppHomeShort: `C:\Users\ZHANGS~1\AppData\Local\AGENT-~1`,
		TempDir:      `C:\Users\ZHANGS~1\AppData\Local\Temp`,
		LocalAppData: `C:\Users\ZhangSan\AppData\Local`,
		AppData:      `C:\Users\ZhangSan\AppData\Roaming`,
		AgentHomes:   []string{`D:\CorpVault\custom-codex`},
	})

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "raw Windows backslashes across temp, apphome, localappdata, appdata, home, agent_home",
			in:   `bin=C:\Users\ZhangSan\AppData\Local\agent-onboard\bin\ao.exe tmp=C:\Users\ZhangSan\AppData\Local\Temp\dl.part git=C:\Users\ZhangSan\AppData\Local\Programs\Git npm=C:\Users\ZhangSan\AppData\Roaming\npm cfg=C:\Users\ZhangSan\.codex\config.toml ext=D:\CorpVault\custom-codex\auth.json`,
			want: `bin=<APPHOME>\bin\ao.exe tmp=<TEMP>\dl.part git=<LOCALAPPDATA>\Programs\Git npm=<APPDATA>\npm cfg=<HOME>\.codex\config.toml ext=<AGENT_HOME>\auth.json`,
		},
		{
			name: "forward slashes and case-insensitive drive and directory names",
			in:   `cfg=c:/users/zhangsan/.claude/settings.json app=c:\USERS\ZHANGSAN\appdata\local\agent-onboard\state.json file=file:///C:/Users/ZhangSan/Desktop/diag.zip`,
			want: `cfg=<HOME>/.claude/settings.json app=<APPHOME>\state.json file=file:///<HOME>/Desktop/diag.zip`,
		},
		{
			name: "JSON-escaped double backslashes and doubly-escaped quad backslashes",
			in:   `{"app":"C:\\Users\\ZhangSan\\AppData\\Local\\agent-onboard\\logs","nested":"{\"home\":\"C:\\\\Users\\\\ZhangSan\\\\.codex\",\"temp\":\"C:\\\\Users\\\\ZHANGS~1\\\\AppData\\\\Local\\\\Temp\\\\x.tmp\"}"}`,
			want: `{"app":"<APPHOME>\\logs","nested":"{\"home\":\"<HOME>\\\\.codex\",\"temp\":\"<TEMP>\\\\x.tmp\"}"}`,
		},
		{
			name: "8.3 short paths cross-pollinated between UserHome, AppHome, and TempDir",
			in:   `shortHome=C:\Users\ZHANGS~1\.codex shortApp=C:\Users\ZHANGS~1\AppData\Local\AGENT-~1\bin shortApp2=C:\Users\ZHANGS~1\AppData\Local\agent-onboard\logs longTemp=C:\Users\ZhangSan\AppData\Local\Temp\1.zip`,
			want: `shortHome=<HOME>\.codex shortApp=<APPHOME>\bin shortApp2=<APPHOME>\logs longTemp=<TEMP>\1.zip`,
		},
		{
			name: "WSL mount, UNC share, USERNAME env, and standalone 8.3 token masked to <USER>",
			in:   `wsl=/mnt/c/Users/ZhangSan/.codex unc=\\127.0.0.1\c$\Users\ZhangSan\Desktop env="USERNAME=ZhangSan" leak=ZHANGS~1`,
			want: `wsl=/mnt/c/Users/<USER>/.codex unc=\\127.0.0.1\c$\Users\<USER>\Desktop env="USERNAME=<USER>" leak=<USER>`,
		},
		{
			name: "extended-length Win32 prefix preserved around placeholder",
			in:   `ext=\\?\C:\Users\ZhangSan\AppData\Local\agent-onboard\bin`,
			want: `ext=\\?\<APPHOME>\bin`,
		},
		{
			name: "right-boundary guard prevents corrupting sibling user ZhangSan2",
			in:   `other=C:\Users\ZhangSan2\file.txt sentence=See C:\Users\ZhangSan. Done`,
			want: `other=C:\Users\ZhangSan2\file.txt sentence=See <HOME>. Done`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := masker.Mask(tc.in)
			if got != tc.want {
				t.Fatalf("PathMasker.Mask(%q)\ngot:  %q\nwant: %q", tc.in, got, tc.want)
			}
			if again := masker.Mask(got); again != got {
				t.Fatalf("PathMasker.Mask not idempotent:\nfirst:  %q\nsecond: %q", got, again)
			}
		})
	}

	t.Run("POSIX left-boundary guard and CJK username masking", func(t *testing.T) {
		posixAndCJK := NewPathMasker(PathMaskerOptions{
			UserHome: `C:\Users\张三`,
			AppHome:  `D:\自定义目录\张三专用\ao`,
			TempDir:  `/tmp`,
		})
		in := `rel=foo/tmp/bar url=https://example.com/tmp/a.zip real=/tmp/ao-123 cjk=C:\\Users\\张三\\.codex custom=d:/自定义目录/张三专用/ao/state.json wsl=/mnt/c/Users/张三/.claude USERNAME=张三`
		got := posixAndCJK.Mask(in)
		want := `rel=foo/tmp/bar url=https://example.com/tmp/a.zip real=<TEMP>/ao-123 cjk=<HOME>\\.codex custom=<APPHOME>/state.json wsl=/mnt/c/Users/<USER>/.claude USERNAME=<USER>`
		if got != want {
			t.Fatalf("POSIX/CJK Mask:\ngot:  %q\nwant: %q", got, want)
		}
	})

	t.Run("ScrubJSONLLine integrates ScrubJSON and PathMasker with fallback", func(t *testing.T) {
		validLine := []byte(`{"ts":"2026-12-08T00:00:00Z","msg":"failed at C:\\Users\\ZhangSan\\AppData\\Local\\agent-onboard\\bin with http://user:123/secret@proxy:8080","apiKey":"secret-val"}`)
		gotValid := string(ScrubJSONLLine(validLine, masker.Mask))
		if strings.Contains(gotValid, "ZhangSan") || strings.Contains(gotValid, "user:123/secret") || strings.Contains(gotValid, "secret-val") {
			t.Fatalf("ScrubJSONLLine leaked in valid JSONL: %s", gotValid)
		}
		if !strings.Contains(gotValid, `<APPHOME>\\bin`) || !strings.Contains(gotValid, `http://***@proxy:8080`) {
			t.Fatalf("unexpected ScrubJSONLLine valid output: %s", gotValid)
		}

		brokenLine := []byte(`truncated json {"api_key":"broken-sec-123", "path":"C:\\Users\\ZHANGS~1\\AppData\\Local\\Temp\\a.log"`)
		gotBroken := string(ScrubJSONLLine(brokenLine, masker.Mask))
		if strings.Contains(gotBroken, "broken-sec-123") || strings.Contains(gotBroken, "ZHANGS~1") {
			t.Fatalf("ScrubJSONLLine fallback leaked: %s", gotBroken)
		}
		if !strings.Contains(gotBroken, `<TEMP>\\a.log`) {
			t.Fatalf("expected <TEMP> in fallback output: %s", gotBroken)
		}
	})
}

func TestSanitizeRequestIDAndExtractRequestID(t *testing.T) {
	// 1. Benign IDs preserved cleanly
	if got := SanitizeRequestID("  req_ant_01J9Z9988  "); got != "req_ant_01J9Z9988" {
		t.Fatalf("benign Request-ID altered: %q", got)
	}

	// 2. ANSI CSI/OSC escapes, control chars, and bidi overrides stripped
	malicious := "req_123\x1b[31m\x1b]0;pwned\x07\u202e\r\ninjected_line\x00"
	gotMal := SanitizeRequestID(malicious)
	if strings.ContainsAny(gotMal, "\x1b\x07\r\n\x00") || strings.ContainsRune(gotMal, '\u202e') || strings.Contains(gotMal, "pwned") {
		t.Fatalf("ANSI/control/bidi chars survived SanitizeRequestID: %q", gotMal)
	}
	if gotMal != "req_123 injected_line" {
		t.Fatalf("SanitizeRequestID(%q) = %q, want %q", malicious, gotMal, "req_123 injected_line")
	}

	// 3. Secret straddling the 128-rune boundary is scrubbed BEFORE truncation (never leaking a partial prefix!)
	customSecret := "custom-relay-secret-token-9988776655"
	prefix := strings.Repeat("a", 115) + "-"
	echoed := prefix + customSecret
	gotStraddle := SanitizeRequestID(echoed, customSecret)
	if strings.Contains(gotStraddle, "custom-relay") {
		t.Fatalf("secret straddling 128-rune cap leaked partial prefix: %q", gotStraddle)
	}
	if !utf8.ValidString(gotStraddle) || len([]rune(gotStraddle)) > MaxSanitizedRequestIDRunes {
		t.Fatalf("invalid UTF-8 or rune length > %d: len=%d %q", MaxSanitizedRequestIDRunes, len([]rune(gotStraddle)), gotStraddle)
	}

	// 4. Long multi-byte CJK string truncated strictly on rune boundary
	longCJK := strings.Repeat("请求标识", 40) // 160 runes
	gotCJK := SanitizeRequestID(longCJK)
	if !utf8.ValidString(gotCJK) || len([]rune(gotCJK)) != MaxSanitizedRequestIDRunes || !strings.HasSuffix(gotCJK, "...") {
		t.Fatalf("unexpected CJK truncation: runes=%d valid=%v got=%q", len([]rune(gotCJK)), utf8.ValidString(gotCJK), gotCJK)
	}

	// 5. ExtractRequestID prefers Request-Id over X-Request-Id case-insensitively
	hdrs := map[string][]string{
		"x-request-id": {"req_fallback_2"},
		"request-id":   {"req_primary_1 sk-leak-1234567890"},
	}
	if got := ExtractRequestID(hdrs); got != "req_primary_1 [已脱敏]" {
		t.Fatalf("ExtractRequestID = %q, want %q", got, "req_primary_1 [已脱敏]")
	}
}

func TestSecretRegistryLongestFirstAndConcurrency(t *testing.T) {
	// Verify caller slice is never mutated by Redact.
	callerSlice := []string{"  ", "sec", "sec-long-tail", "sec-long"}
	origCopy := append([]string(nil), callerSlice...)
	if got := Redact("a sec-long-tail b sec-long c sec", callerSlice...); got != "a [已脱敏] b [已脱敏] c [已脱敏]" {
		t.Fatalf("Redact longest-first failed: %q", got)
	}
	for i := range origCopy {
		if callerSlice[i] != origCopy[i] {
			t.Fatalf("Redact mutated caller slice: %v vs %v", callerSlice, origCopy)
		}
	}

	// Verify RegisterEnv uses injected mock getenv without reading host OS env, ignoring <6-char values.
	mockEnv := map[string]string{
		"SHORT_KEY":  "abc12",
		"OPENAI_KEY": "env-long-secret-778899",
	}
	reg := NewSecretRegistry("init-sec", "init-sec-longer")
	reg.RegisterEnv(func(k string) string { return mockEnv[k] }, "SHORT_KEY", "OPENAI_KEY")

	got := reg.ScrubText("hello abc12 init-sec-longer init-sec env-long-secret-778899")
	want := "hello abc12 [已脱敏] [已脱敏] [已脱敏]"
	if got != want {
		t.Fatalf("SecretRegistry.ScrubText = %q, want %q", got, want)
	}

	// Concurrent Register + ScrubText + ScrubJSON + SanitizeRequestID stress test.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(2)
		secret := "concurrent-secret-value-" + strings.Repeat("x", g+4)
		go func(s string) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				reg.Register(s)
			}
		}(secret)
		go func(s string) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = reg.ScrubText("msg=" + s + " Authorization: Custom tok123")
				_, _, _ = reg.ScrubJSON([]byte(`{"apiKey":"k","msg":"`+s+`"}`), false)
				_ = reg.SanitizeRequestID("req_1 " + s)
			}
		}(secret)
	}
	wg.Wait()
}

func TestPublicAPISupersetHelpersAndEdgeBranches(t *testing.T) {
	// Nil receiver safety on SecretRegistry and PathMasker.
	var nilReg *SecretRegistry
	nilReg.Register("ignored")
	nilReg.RegisterEnv(nil, "IGNORED")
	if nilReg.Secrets() != nil {
		t.Fatalf("expected nil Secrets() on nil SecretRegistry")
	}
	if got := nilReg.Redact("plain"); got != "plain" {
		t.Fatalf("nilReg.Redact = %q", got)
	}

	var nilMasker *PathMasker
	if got := nilMasker.Mask("C:\\Users\\Alice"); got != "C:\\Users\\Alice" {
		t.Fatalf("nilMasker.Mask = %q", got)
	}

	// StripURLCredentials & ScrubLogText aliases.
	if StripURLCredentials("   ") != "" {
		t.Fatalf("expected empty StripURLCredentials on blank")
	}
	if got := StripURLCredentials("https://user:p/a?s#s@relay.example.com:8443/v1?x=1"); got != "https://***@relay.example.com:8443/v1?x=1" {
		t.Fatalf("StripURLCredentials = %q", got)
	}
	if got := ScrubLogText("Authorization: rawhdr222", "extra-sec"); got != "Authorization: [已脱敏]" {
		t.Fatalf("ScrubLogText = %q", got)
	}

	// Malformed percent-encoding without '@' in StripProxyEndpointCredentials strips query safely.
	if got := StripProxyEndpointCredentials("http://proxy.corp:8080/pac?bad=%zz"); got != "http://proxy.corp:8080/pac" {
		t.Fatalf("StripProxyEndpointCredentials malformed query = %q", got)
	}
	if got := StripProxyEndpointCredentials("http://invalid..host:99999"); got != "http://[已脱敏]" {
		t.Fatalf("StripProxyEndpointCredentials invalid host without @ = %q", got)
	}

	// ScrubJSONValue on in-memory top-level slice and float64 status keys.
	inMem := []any{
		map[string]any{
			"hasApiKey":    float64(1),
			"hasBadNumber": float64(42),
			"is_secret":    "",
			"nullFlag":     nil,
			"is_null_sec":  nil,
			"clientSecret": "in-mem-sec-123",
		},
	}
	scrubbedVal := ScrubJSONValue(inMem, strings.ToUpper)
	arr := scrubbedVal.([]any)
	m := arr[0].(map[string]any)
	if m["HASAPIKEY"] != float64(1) {
		t.Fatalf("expected HASAPIKEY=1 preserved, got %#v", m["HASAPIKEY"])
	}
	if m["HASBADNUMBER"] != float64(42) {
		t.Fatalf("expected benign HASBADNUMBER=42 preserved, got %#v", m["HASBADNUMBER"])
	}
	if m["CLIENTSECRET"] != RedactedPlaceholder {
		t.Fatalf("expected CLIENTSECRET redacted, got %#v", m["CLIENTSECRET"])
	}

	// SecretRegistry.ScrubJSONWithTransform + PathMasker ShortPaths / ExtraRules / UNC / bare drive root skip.
	masker := NewPathMasker(PathMaskerOptions{
		UserHome: `C:\`, // bare drive root must be skipped safely
		ShortPaths: []string{
			`C:\Users\ALICES~1\AppData\Local\Temp`,
			`C:\Users\ALICES~1\AppData\Local\AGENT-~1`,
			`C:\Users\ALICES~1\LOCALS~1`,
			`C:\Users\ALICES~1\AppData\Roaming`,
			`C:\Users\ALICES~1`,
		},
		ExtraRules: []PathRule{
			{Path: `\\filesrv\share\AliceProfile`, Placeholder: "<UNC_HOME>", Priority: 6},
		},
		Username: "AliceCustom",
	})
	reg := NewSecretRegistry("rt-reg-secret-888")
	outBytes, ok, err := reg.ScrubJSONWithTransform(
		[]byte(`{"unc":"\\\\filesrv\\share\\AliceProfile\\cfg","tmp":"C:\\Users\\ALICES~1\\AppData\\Local\\Temp\\1","app":"C:\\Users\\ALICES~1\\AppData\\Local\\AGENT-~1\\bin","roam":"C:\\Users\\ALICES~1\\AppData\\Roaming\\npm","msg":"rt-reg-secret-888 USER=AliceCustom"}`),
		false,
		masker.Mask,
	)
	if err != nil || !ok {
		t.Fatalf("reg.ScrubJSONWithTransform failed: ok=%v err=%v", ok, err)
	}
	outStr := string(outBytes)
	for _, leaked := range []string{"AliceProfile", "ALICES~1", "rt-reg-secret-888", "AliceCustom"} {
		if strings.Contains(outStr, leaked) {
			t.Fatalf("leaked %q in %s", leaked, outStr)
		}
	}
	for _, want := range []string{"<UNC_HOME>", "<TEMP>", "<APPHOME>", "<APPDATA>", "USER=<USER>"} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("missing %q in %s", want, outStr)
		}
	}
}
