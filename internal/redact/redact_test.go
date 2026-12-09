package redact

import (
	"strings"
	"testing"
)

func TestSecretRegistryAndScrubText(t *testing.T) {
	reg := NewSecretRegistry("custom-secret-key-999")
	reg.RegisterEnv(func(k string) string {
		if k == "API_KEY" {
			return "env-registered-secret-888"
		}
		return "short"
	}, "API_KEY", "SHORT_KEY")

	raw := "err custom-secret-key-999 env-registered-secret-888 Bearer tok123 sk-proj-abcdef123456 https://alice:pass@proxy.local:8080/v1?api_key=qsec&ok=1"
	got := reg.ScrubText(raw)

	for _, leaked := range []string{"custom-secret-key-999", "env-registered-secret-888", "tok123", "sk-proj-abcdef123456", "alice:pass", "qsec"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("ScrubText leaked %q in %q", leaked, got)
		}
	}
	if !strings.Contains(got, "https://***@proxy.local:8080/v1?api_key=[已脱敏]&ok=1") {
		t.Fatalf("unexpected scrubbed URL: %q", got)
	}
}

func TestIsSensitiveKeyAndEnvKey(t *testing.T) {
	for _, s := range []string{"api_key", "ANTHROPIC_AUTH_TOKEN", "password", "MYSQL_PWD", "issuer_token", "client-secret"} {
		if !IsSensitiveKey(s) || !IsSensitiveEnvKey(s) {
			t.Fatalf("expected %q sensitive", s)
		}
	}
	for _, ns := range []string{"has_api_key", "is_secret", "max_tokens", "public_key", "backup_key"} {
		if IsSensitiveKey(ns) {
			t.Fatalf("expected %q non-sensitive", ns)
		}
	}
	if IsSensitiveEnvKey("PWD") || IsSensitiveEnvKey("OLDPWD") {
		t.Fatal("PWD and OLDPWD must not be treated as sensitive env keys")
	}
}

func TestStripProxyEndpointCredentialsAndRequestID(t *testing.T) {
	if got := StripProxyEndpointCredentials(`http://CORP\alice:p@ss@proxy:8080/proxy.pac?token=sec`); got != "http://proxy:8080/proxy.pac" {
		t.Fatalf("StripProxyEndpointCredentials = %q", got)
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
}
