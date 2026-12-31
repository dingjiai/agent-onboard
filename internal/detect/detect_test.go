package detect

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
)

func TestParseNodeMajorAndEvaluateWindowsOS(t *testing.T) {
	if ParseNodeMajor("v22.14.0") != 22 || ParseNodeMajor("18.19.1") != 18 || ParseNodeMajor("bad") != 0 {
		t.Fatalf("ParseNodeMajor unexpected results")
	}

	if got := EvaluateWindowsOS(10, 0, 17762, "amd64", "amd64"); got.Supported {
		t.Fatalf("Build 17762 must be unsupported")
	}
	if got := EvaluateWindowsOS(10, 0, 17763, "386", "386"); got.Supported {
		t.Fatalf("32-bit x86 must be unsupported")
	}
	emu := EvaluateWindowsOS(10, 0, 22631, "amd64", "arm64")
	if !emu.Supported || !emu.Emulated || !strings.Contains(emu.Display, "Windows 11") {
		t.Fatalf("expected supported emulated Win11 on arm64, got %+v", emu)
	}
}

func TestRunHostHealthyBlockingClockSkewAndEnvAudit(t *testing.T) {
	fixedServerTime := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && r.URL.Path == "/waf" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/denied" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Date", fixedServerTime.Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	win11 := EvaluateWindowsOS(10, 0, 22631, "amd64", "arm64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	trueVal, falseVal := true, false

	// 1. Healthy host with 10-minute clock skew warning, CMD AutoRun, and ARM64 emulation warning
	rep := RunHost(context.Background(), Options{
		AppHome:        t.TempDir(),
		MirrorCheckURL: srv.URL + "/waf",
		HTTPClient:     srv.Client(),
		OSOverride:     &win11,
		ProxyOverride:  &direct,
		NowFn:          func() time.Time { return fixedServerTime.Add(10 * time.Minute) },
		EnvAuditFn: func(string, string) EnvAudit {
			return EnvAudit{
				CmdAutoRun:      []string{"HKCU: cls"},
				System32InPath:  false,
				AppHomeWritable: &trueVal,
			}
		},
		FreeDiskFn: func(string) (uint64, error) { return 20 << 30, nil },
		LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
			return `C:\node\node.exe`, "v22.14.0", true
		},
		ExePathFn: func() (string, error) {
			return `C:\Users\Alice\AppData\Local\Temp\Rar$EXa1234.567\agent-onboard.exe`, nil
		},
	})
	if rep.HasBlockingFailure() || !rep.MirrorReachable || !rep.ClockSkew.Skewed || !rep.EnvAudit.ZipPreview.Detected {
		t.Fatalf("unexpected healthy/warn report: %+v", rep)
	}

	// 2. Blocking unwritable directory + low disk + mirror 403 promoted to blocking
	repBlock := RunHost(context.Background(), Options{
		AppHome:        t.TempDir(),
		MirrorCheckURL: srv.URL + "/denied",
		HTTPClient:     srv.Client(),
		OSOverride:     &win11,
		ProxyOverride:  &direct,
		EnvAuditFn: func(string, string) EnvAudit {
			return EnvAudit{System32InPath: true, AppHomeWritable: &falseVal}
		},
		FreeDiskFn: func(string) (uint64, error) { return 1 << 30, nil }, // 1 GB < 1.5 GB minimum
		LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
	})
	repBlock.PromoteMirrorFailureBlocking()
	if !repBlock.HasBlockingFailure() || repBlock.MirrorReachable {
		t.Fatalf("expected blocking failure when disk/writable/mirror fail: %+v", repBlock)
	}
	var diskItem *CheckItem
	for i := range repBlock.Items {
		if repBlock.Items[i].ID == CheckIDDisk {
			diskItem = &repBlock.Items[i]
			break
		}
	}
	if diskItem == nil || diskItem.Status != StatusFail || !diskItem.Blocking || !strings.Contains(diskItem.Detail, "1.5 GB") {
		t.Fatalf("expected 1 GB free disk to fail against 1.5 GB minimum, got %+v", diskItem)
	}

	// 3. TLS certificate clock skew places "系统时间" BEFORE "软件源网络"
	tlsErrClient := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, x509.CertificateInvalidError{Reason: x509.Expired}
		}),
	}
	repTLS := RunHost(context.Background(), Options{
		MirrorCheckURL: "https://registry.npmmirror.com",
		HTTPClient:     tlsErrClient,
		OSOverride:     &win11,
		ProxyOverride:  &direct,
		EnvAuditFn:     func(string, string) EnvAudit { return EnvAudit{System32InPath: true} },
		FreeDiskFn:     func(string) (uint64, error) { return 20 << 30, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
	})
	timeIdx, mirrorIdx := -1, -1
	for i, it := range repTLS.Items {
		if it.Name == "系统时间" {
			timeIdx = i
		}
		if it.Name == "软件源网络" {
			mirrorIdx = i
		}
	}
	if timeIdx < 0 || mirrorIdx < 0 || timeIdx >= mirrorIdx {
		t.Fatalf("expected 系统时间 item before 软件源网络 on TLS cert expiry: %+v", repTLS.Items)
	}
}

func TestEnvHelpersAndLookTool(t *testing.T) {
	if !hasSystem32InPath(`C:\Tools;C:\Windows\System32\`, `C:\Windows`) {
		t.Fatalf("expected concrete System32 match")
	}
	if !hasSystem32InPath(`%SystemRoot%\system32`, `C:\Windows`) {
		t.Fatalf("expected %%SystemRoot%%\\system32 match")
	}
	if InspectDirWritableReadOnly("") != nil {
		t.Fatalf("expected nil for empty dir")
	}
	if w := InspectDirWritableReadOnly(filepath.Join(t.TempDir(), "nested")); w == nil || !*w {
		t.Fatalf("expected temp dir ancestor writable, got %v", w)
	}

	if runtime.GOOS != "windows" {
		dir1 := t.TempDir()
		dir2 := t.TempDir()
		// Zero-byte shim in dir1 must be skipped in favor of healthy tool in dir2.
		if err := os.WriteFile(filepath.Join(dir1, "faketool"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
		healthy := filepath.Join(dir2, "faketool")
		if err := os.WriteFile(healthy, []byte("#!/bin/sh\necho v22.14.0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir1+string(os.PathListSeparator)+dir2)
		gotPath, gotVer, ok := LookTool(context.Background(), "faketool", nil, "-v")
		if !ok || gotPath != healthy || strings.TrimSpace(gotVer) != "v22.14.0" {
			t.Fatalf("LookTool unexpected: ok=%v path=%q ver=%q", ok, gotPath, gotVer)
		}
	}
}

func TestLookToolForAppHomePrependsManagedNodePath(t *testing.T) {
	appHome := t.TempDir()
	cliDir := filepath.Join(appHome, "agents", "codex-cli", "npm", "bin")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS == "windows" {
		nodeDir := filepath.Join(appHome, "runtimes", "node")
		if err := os.MkdirAll(nodeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "ao-test-node.cmd"), []byte("@echo off\r\necho codex-cli 0.179.0\r\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cliDir, "fakecodex.cmd"), []byte("@echo off\r\ncall ao-test-node.cmd\r\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	} else {
		nodeBinDir := filepath.Join(appHome, "runtimes", "node", "bin")
		if err := os.MkdirAll(nodeBinDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nodeBinDir, "ao-test-node"), []byte("#!/bin/sh\necho codex-cli 0.179.0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cliDir, "fakecodex"), []byte("#!/usr/bin/env ao-test-node\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Without managed node in PATH, plain LookTool cannot execute the shim.
	if _, _, ok := LookTool(context.Background(), "fakecodex", []string{cliDir}, "--version"); ok {
		t.Fatalf("expected plain LookTool to fail when managed node dir is absent from PATH")
	}

	// LookToolForAppHome injects <appHome>/runtimes/node(/bin) into probe PATH for managed CLIs.
	gotPath, gotVer, ok := LookToolForAppHome(appHome)(context.Background(), "fakecodex", []string{cliDir}, "--version")
	if !ok || gotPath == "" || !strings.Contains(gotVer, "0.179.0") {
		t.Fatalf("LookToolForAppHome unexpected: ok=%v path=%q ver=%q", ok, gotPath, gotVer)
	}

	// Non-managed global CLIs outside appHome must not receive the managed Node PATH override.
	globalDir := t.TempDir()
	if runtime.GOOS == "windows" {
		if err := os.WriteFile(filepath.Join(globalDir, "fakecodex.cmd"), []byte("@echo off\r\ncall ao-test-node.cmd\r\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(filepath.Join(globalDir, "fakecodex"), []byte("#!/usr/bin/env ao-test-node\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, ok := LookToolForAppHome(appHome)(context.Background(), "fakecodex", []string{globalDir}, "--version"); ok {
		t.Fatalf("expected LookToolForAppHome not to inject managed node PATH for global CLI outside appHome")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPromoteMirrorFailureBlockingInEnglishLocale(t *testing.T) {
	prev := i18n.Current()
	i18n.Set(i18n.LocaleEN)
	t.Cleanup(func() { i18n.Set(prev) })

	root := t.TempDir()
	failClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, x509.CertificateInvalidError{Reason: x509.Expired}
		}),
	}
	rep := RunHost(context.Background(), Options{
		AppHome:        root,
		TargetHome:     root,
		MirrorCheckURL: "https://mirror.example.test",
		HTTPClient:     failClient,
		OSOverride:     &OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
		ProxyOverride:  &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true},
		EnvAuditFn:     func(_, _ string) EnvAudit { return EnvAudit{System32InPath: true} },
		FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
	})
	if rep.MirrorReachable {
		t.Fatal("expected MirrorReachable=false")
	}
	if rep.HasBlockingFailure() {
		t.Fatal("expected no blocking failure before PromoteMirrorFailureBlocking")
	}
	rep.PromoteMirrorFailureBlocking()
	if !rep.HasBlockingFailure() {
		t.Fatal("expected PromoteMirrorFailureBlocking to mark mirror/clock items blocking in English locale")
	}
	var mirrorBlocked, clockBlocked bool
	for _, it := range rep.Items {
		if it.ID == CheckIDMirror {
			if it.Name != "Package Registry" {
				t.Errorf("mirror check Name = %q, want English 'Package Registry'", it.Name)
			}
			mirrorBlocked = it.Blocking
		}
		if it.ID == CheckIDClock {
			if it.Name != "System Clock" {
				t.Errorf("clock check Name = %q, want English 'System Clock'", it.Name)
			}
			clockBlocked = it.Blocking
		}
	}
	if !mirrorBlocked || !clockBlocked {
		t.Fatalf("expected both mirrorBlocked=%v and clockBlocked=%v to be true", mirrorBlocked, clockBlocked)
	}
}

func TestRunHostMultiMirrorRacingAndAllFailBlocking(t *testing.T) {
	netutil.ResetMirrorRankCache()
	t.Cleanup(netutil.ResetMirrorRankCache)

	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer deadSrv.Close()

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2500 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()

	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer fastSrv.Close()

	win11 := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	// 1. Multi-mirror mode succeeds quickly when 1 mirror is fast and others are dead/slow.
	start := time.Now()
	rep := RunHost(context.Background(), Options{
		AppHome:         t.TempDir(),
		MirrorCheckURLs: []string{deadSrv.URL, slowSrv.URL, fastSrv.URL},
		HTTPClient:      fastSrv.Client(),
		OSOverride:      &win11,
		ProxyOverride:   &direct,
		EnvAuditFn:      func(string, string) EnvAudit { return EnvAudit{System32InPath: true} },
		FreeDiskFn:      func(string) (uint64, error) { return 20 << 30, nil },
		LookToolFn:      func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
	})
	if elapsed := time.Since(start); elapsed >= 1500*time.Millisecond {
		t.Fatalf("expected fast multi-mirror race to finish well under 3s, took %v", elapsed)
	}
	if !rep.MirrorReachable {
		t.Fatalf("expected MirrorReachable=true, got report %+v", rep)
	}

	// 2. All mirrors failing sets MirrorReachable=false and promotes to blocking.
	repFail := RunHost(context.Background(), Options{
		AppHome:         t.TempDir(),
		MirrorCheckURLs: []string{deadSrv.URL, deadSrv.URL + "/404"},
		HTTPClient:      deadSrv.Client(),
		OSOverride:      &win11,
		ProxyOverride:   &direct,
		EnvAuditFn:      func(string, string) EnvAudit { return EnvAudit{System32InPath: true} },
		FreeDiskFn:      func(string) (uint64, error) { return 20 << 30, nil },
		LookToolFn:      func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
	})
	if repFail.MirrorReachable {
		t.Fatalf("expected MirrorReachable=false when all candidates fail")
	}
	var mirrorDetail string
	for _, it := range repFail.Items {
		if it.ID == CheckIDMirror {
			mirrorDetail = it.Detail
		}
	}
	if !strings.Contains(mirrorDetail, deadSrv.URL) || !strings.Contains(mirrorDetail, deadSrv.URL+"/404") {
		t.Fatalf("expected multi-mirror failure detail to list all probed URLs, got %q", mirrorDetail)
	}
	repFail.PromoteMirrorFailureBlocking()
	if !repFail.HasBlockingFailure() {
		t.Fatalf("expected PromoteMirrorFailureBlocking to block when all candidates fail")
	}
}

func TestEffectiveLookupEnv(t *testing.T) {
	custom := EffectiveLookupEnv(func(k string) string { return "custom:" + k })
	if got := custom("FOO"); got != "custom:FOO" {
		t.Fatalf("EffectiveLookupEnv(custom) = %q, want custom:FOO", got)
	}
	t.Setenv("AO_TEST_EFFECTIVE_LOOKUP_ENV", "  val-123  ")
	fallback := EffectiveLookupEnv(nil)
	if fallback == nil {
		t.Fatal("EffectiveLookupEnv(nil) returned nil")
	}
	if got := fallback("AO_TEST_EFFECTIVE_LOOKUP_ENV"); got != "val-123" {
		t.Fatalf("EffectiveLookupEnv(nil) lookup = %q, want val-123", got)
	}
}
