package cmdutil

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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

func TestIsCodexProbeBinaryAndRunVersionProbeIsolatesCodexHome(t *testing.T) {
	for _, wantTrue := range []string{"codex", "CODEX.EXE", `/usr/local/bin/codex`, `C:\tools\codex.cmd`} {
		if !isCodexProbeBinary(wantTrue) {
			t.Fatalf("isCodexProbeBinary(%q) = false, want true", wantTrue)
		}
	}
	for _, wantFalse := range []string{"", "claude", "codex-app", "node.exe"} {
		if isCodexProbeBinary(wantFalse) {
			t.Fatalf("isCodexProbeBinary(%q) = true, want false", wantFalse)
		}
	}

	dir := t.TempDir()
	fakeUserCodex := filepath.Join(dir, "real-codex-home")
	t.Setenv("CODEX_HOME", fakeUserCodex)

	var binPath string
	if runtime.GOOS == "windows" {
		binPath = filepath.Join(dir, "codex.cmd")
		script := "@echo off\r\nif defined CODEX_HOME echo %CODEX_HOME%\r\n"
		if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	} else {
		binPath = filepath.Join(dir, "codex")
		script := "#!/bin/sh\nprintf '%s\\n' \"$CODEX_HOME\"\n"
		if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got, err := RunVersionProbe(context.Background(), binPath, []string{"--version"}, nil)
	if err != nil {
		t.Fatalf("RunVersionProbe failed: %v", err)
	}
	if got == "" || got == fakeUserCodex {
		t.Fatalf("expected isolated temp CODEX_HOME, got %q (real=%q)", got, fakeUserCodex)
	}
	if _, statErr := os.Stat(got); !os.IsNotExist(statErr) {
		t.Fatalf("expected temp CODEX_HOME %q to be cleaned up after probe, statErr=%v", got, statErr)
	}
	if _, statErr := os.Stat(fakeUserCodex); !os.IsNotExist(statErr) {
		t.Fatalf("expected real CODEX_HOME %q untouched, statErr=%v", fakeUserCodex, statErr)
	}

	explicitDir := filepath.Join(dir, "explicit")
	gotExplicit, err := RunVersionProbe(context.Background(), binPath, []string{"--version"}, []string{"CODEX_HOME=" + explicitDir})
	if err != nil {
		t.Fatalf("RunVersionProbe explicit failed: %v", err)
	}
	if gotExplicit != explicitDir {
		t.Fatalf("expected explicit CODEX_HOME %q preserved, got %q", explicitDir, gotExplicit)
	}
}

func TestQuotePowerShellLiteral(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "''"},
		{`C:\Users\alice\bin`, `'C:\Users\alice\bin'`},
		{`C:\O'Brien\codex.cmd`, `'C:\O''Brien\codex.cmd'`},
		{"\u2018\u2019\u201a\u201b", "'\u2018\u2018\u2019\u2019\u201a\u201a\u201b\u201b'"},
		{"a\u2019'$(Write-Output PWNED)'\u2019b", "'a\u2019\u2019''$(Write-Output PWNED)''\u2019\u2019b'"},
	}
	for _, tc := range cases {
		if got := QuotePowerShellLiteral(tc.in); got != tc.want {
			t.Fatalf("QuotePowerShellLiteral(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
