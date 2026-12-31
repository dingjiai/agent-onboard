package detect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
)

func writeMockMacAppBundle(t *testing.T, dir, appName, bundleID, ver, build, exeName string) string {
	t.Helper()
	appPath := filepath.Join(dir, appName)
	macosDir := filepath.Join(appPath, "Contents", "MacOS")
	if err := os.MkdirAll(macosDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>` + bundleID + `</string>
	<key>CFBundleName</key>
	<string>ChatGPT</string>
	<key>CFBundleDisplayName</key>
	<string>ChatGPT</string>
	<key>CFBundleExecutable</key>
	<string>` + exeName + `</string>
	<key>CFBundleShortVersionString</key>
	<string>` + ver + `</string>
	<key>CFBundleVersion</key>
	<string>` + build + `</string>
	<key>NSAppTransportSecurity</key>
	<dict>
		<key>CFBundleIdentifier</key>
		<string>nested.must.be.ignored</string>
	</dict>
</dict>
</plist>`
	if err := os.WriteFile(filepath.Join(appPath, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(macosDir, exeName), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return appPath
}

func TestProbeMacAppAcceptsCodexAndChatGPTNamesAndRejectsChatGPTClassic(t *testing.T) {
	root := t.TempDir()
	userApps := filepath.Join(root, "user-apps")
	sysApps := filepath.Join(root, "sys-apps")

	codexSpec, ok := catalog.GetComponent(catalog.ComponentCodexApp)
	if !ok {
		t.Fatal("missing ComponentCodexApp")
	}
	codexOpts := MacAppMatchOptionsFromSpec(codexSpec)

	// Negative case: ChatGPT Classic (com.openai.chat) in /Applications/ChatGPT.app must NEVER match.
	writeMockMacAppBundle(t, sysApps, catalog.MacAppCompatNameChatGPT, "com.openai.chat", "1.2026.100", "900", "ChatGPT")
	if info, ok := ProbeMacAppInDirs([]string{userApps, sysApps}, codexOpts); ok {
		t.Fatalf("ChatGPT Classic (com.openai.chat) must be rejected, got %+v", info)
	}

	// Positive case 1: OpenAI Codex App packaged as /Applications/ChatGPT.app with com.openai.codex.
	sysCodex := writeMockMacAppBundle(t, sysApps, catalog.MacAppCompatNameChatGPT, catalog.MacBundleIDCodexApp, "26.1215.22330", "43690", "ChatGPT")
	info, ok := ProbeMacAppInDirs([]string{userApps, sysApps}, codexOpts)
	if !ok {
		t.Fatal("expected ChatGPT.app with com.openai.codex to be detected")
	}
	if info.Path != sysCodex || info.BundleID != catalog.MacBundleIDCodexApp || info.Version != "26.1215.22330" || info.BuildVersion != "43690" || info.Executable != "ChatGPT" {
		t.Fatalf("unexpected bundle info: %+v", info)
	}

	// Positive case 2: Managed ~/Applications/Codex.app takes precedence over /Applications.
	userCodex := writeMockMacAppBundle(t, userApps, catalog.MacAppNameCodexApp, catalog.MacBundleIDCodexApp, "26.1220.10000", "44000", "ChatGPT")
	info, ok = ProbeMacAppInDirs([]string{userApps, sysApps}, codexOpts)
	if !ok || info.Path != userCodex || info.Version != "26.1220.10000" {
		t.Fatalf("expected user ~/Applications/Codex.app to win precedence, got ok=%v info=%+v", ok, info)
	}
}

func TestParseMacProductVersion(t *testing.T) {
	cases := map[string]int{
		"13.0":                  13,
		"15.2.1":                15,
		"14":                    14,
		"":                      0,
		"bogus":                 0,
		"9223372036854775808.0": 0,
		"18446744073709551615":  0,
	}
	for in, want := range cases {
		if got := ParseMacProductVersion(in); got != want {
			t.Fatalf("ParseMacProductVersion(%q)=%d, want %d", in, got, want)
		}
	}
}

func TestCompareDotVersion(t *testing.T) {
	cases := []struct {
		a, b   string
		want   int
		wantOK bool
	}{
		{"13.2", "13.10", -1, true},
		{"13.10", "13.2", 1, true},
		{"13", "13.0.0", 0, true},
		{"43690.1", "43690.2", -1, true},
		{"43690", "43690", 0, true},
		{"", "13.0", 0, false},
		{"13.x", "13.0", 0, false},
	}
	for _, tc := range cases {
		got, ok := CompareDotVersion(tc.a, tc.b)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("CompareDotVersion(%q, %q) = (%d, %v), want (%d, %v)", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestRunHostEmulatedArchEnglishArgOrder(t *testing.T) {
	origLang := i18n.Current()
	i18n.Set(i18n.LocaleEN)
	t.Cleanup(func() { i18n.Set(origLang) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	rep := RunHost(context.Background(), Options{
		AppHome:        t.TempDir(),
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		ProxyOverride:  &direct,
		OSOverride: &OSInfo{
			GOOS: "darwin", GOARCH: "amd64", HostArch: "arm64", Emulated: true,
			Display: "macOS 15.2 (amd64)", Major: 15, Supported: true,
		},
		FreeDiskFn: func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
		LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		EnvAuditFn: func(string, string) EnvAudit { return EnvAudit{} },
	})
	for _, it := range rep.Items {
		if it.ID == CheckIDArch {
			if !strings.Contains(it.Detail, "Running amd64 binary under emulation on a arm64 host; use the native darwin/arm64 build") {
				t.Fatalf("unexpected emulated arch English wording: %q", it.Detail)
			}
			return
		}
	}
	t.Fatal("expected CheckIDArch warning item")
}
