package cmdutil

import (
	"strings"
	"testing"
)

func TestScrubEnvPrefixExcept(t *testing.T) {
	in := []string{
		"=C:=C:\\work",
		"PATH=/usr/bin",
		"HTTP_PROXY=http://127.0.0.1:7890",
		"NODE_EXTRA_CA_CERTS=/etc/ssl/corp.pem",
		"npm_config_registry=https://hijack.example",
		"NPM_CONFIG_PROXY=http://127.0.0.1:9999",
		"npm_config_https_proxy=http://127.0.0.1:9999",
		"npm_config_@openai:registry=https://scoped.example",
		"npm_config_omit=optional",
		"NPM_CONFIG_OFFLINE=true",
		"npm_config_cafile=/etc/ssl/npm-ca.pem",
		"NPM_CONFIG_CA=-----BEGIN CERTIFICATE-----",
		"OTHER_VAR=keep",
	}

	got := ScrubEnvPrefixExcept(in, "npm_config_", "npm_config_cafile", "npm_config_ca")

	hasKey := func(target string) (string, bool) {
		for _, entry := range got {
			k, v, ok := splitEnvEntry(entry)
			if ok && strings.EqualFold(k, target) {
				return v, true
			}
		}
		return "", false
	}

	for _, dropped := range []string{
		"npm_config_registry",
		"NPM_CONFIG_PROXY",
		"npm_config_https_proxy",
		"npm_config_@openai:registry",
		"npm_config_omit",
		"NPM_CONFIG_OFFLINE",
	} {
		if val, ok := hasKey(dropped); ok {
			t.Fatalf("expected %s to be scrubbed, still present with value %q", dropped, val)
		}
	}

	wantKept := map[string]string{
		"=C:":                 "C:\\work",
		"PATH":                "/usr/bin",
		"HTTP_PROXY":          "http://127.0.0.1:7890",
		"NODE_EXTRA_CA_CERTS": "/etc/ssl/corp.pem",
		"npm_config_cafile":   "/etc/ssl/npm-ca.pem",
		"NPM_CONFIG_CA":       "-----BEGIN CERTIFICATE-----",
		"OTHER_VAR":           "keep",
	}
	for k, want := range wantKept {
		val, ok := hasKey(k)
		if !ok || val != want {
			t.Fatalf("expected %s=%q to be preserved, got (%q, ok=%v)", k, want, val, ok)
		}
	}

	// Empty prefix returns a copy without dropping entries.
	copyAll := ScrubEnvPrefixExcept(in, "")
	if len(copyAll) != len(in) {
		t.Fatalf("empty prefix len = %d, want %d", len(copyAll), len(in))
	}
}

func TestMergeUnsetLookupAndFirstVersionLineBOM(t *testing.T) {
	base := []string{"=C:=C:\\work", "FOO=old", "KEEP=1", "MALFORMED_NO_EQUALS"}
	merged := MergeEnv(base, []string{"FOO=new", "ADDED=2"})
	if v, ok := LookupEnv(merged, "FOO"); !ok || v != "new" {
		t.Fatalf("LookupEnv(FOO) = (%q, %v), want (new, true)", v, ok)
	}
	if v, ok := LookupEnv(merged, "=C:"); !ok || v != `C:\work` {
		t.Fatalf("LookupEnv(=C:) = (%q, %v), want (C:\\work, true)", v, ok)
	}
	afterUnset := UnsetEnv(merged, "FOO")
	if _, ok := LookupEnv(afterUnset, "FOO"); ok {
		t.Fatalf("expected FOO removed by UnsetEnv")
	}
	if got := FirstVersionLine([]byte("\xef\xbb\xbf  v22.15.0 \r\n"), nil); got != "v22.15.0" {
		t.Fatalf("FirstVersionLine UTF-8 BOM = %q, want v22.15.0", got)
	}
}
