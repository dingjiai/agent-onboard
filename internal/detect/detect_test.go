package detect

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/netutil"
)

func TestParseNodeMajor(t *testing.T) {
	if got := ParseNodeMajor("v22.14.0"); got != 22 {
		t.Fatalf("got %d, want 22", got)
	}
	if got := ParseNodeMajor("18.20.4"); got != 18 {
		t.Fatalf("got %d, want 18", got)
	}
	if got := ParseNodeMajor("invalid"); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestRunDoctorBlockingOSAndDisk(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	badOS := OSInfo{GOOS: "windows", GOARCH: "386", Display: "Windows 7", Supported: false, Reason: "系统过旧"}
	rep := Run(context.Background(), Options{
		AppHome:        appHome,
		CodexHome:      t.TempDir(),
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &badOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     func(string, string) EnvAudit { return EnvAudit{System32InPath: true} },
		ExePathFn:      func() (string, error) { return filepath.Join(appHome, "bin", "agent-onboard.exe"), nil },
		FreeDiskFn:     func(string) (uint64, error) { return 100 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
	})
	if !rep.HasBlockingFailure() {
		t.Fatalf("expected blocking failure for unsupported OS and low disk")
	}
}

func TestRunDoctorAllHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	goodOS := OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	rep := Run(context.Background(), Options{
		AppHome:        appHome,
		CodexHome:      t.TempDir(),
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &goodOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     func(string, string) EnvAudit { return EnvAudit{System32InPath: true} },
		ExePathFn:      func() (string, error) { return filepath.Join(appHome, "bin", "agent-onboard.exe"), nil },
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
			if name == "node" {
				return `C:\node\node.exe`, "v22.14.0", true
			}
			if name == "codex" {
				return `C:\npm\codex.cmd`, "0.174.0", true
			}
			return "", "", false
		},
		DetectAppFn: func(context.Context) (bool, string) { return true, `C:\ChatGPT\ChatGPT.exe` },
	})
	if rep.HasBlockingFailure() {
		t.Fatalf("expected no blocking failure, got items: %+v", rep.Items)
	}
	if !rep.NodeFound || rep.NodeMajor != 22 || !rep.CodexCLIFound || !rep.CodexAppFound {
		t.Fatalf("unexpected healthy report: %+v", rep)
	}
}

func TestEvaluateWindowsVersionFloor17763(t *testing.T) {
	cases := []struct {
		name      string
		major     uint32
		minor     uint32
		build     uint32
		arch      string
		supported bool
	}{
		{"win7", 6, 1, 7601, "amd64", false},
		{"win10_1709_too_old", 10, 0, 16299, "amd64", false},
		{"win10_1809_exact_floor", 10, 0, 17763, "amd64", true},
		{"win10_ltsc_19044", 10, 0, 19044, "amd64", true},
		{"win11_22631_amd64", 10, 0, 22631, "amd64", true},
		{"win11_22631_arm64", 10, 0, 22631, "arm64", true},
		{"win11_32bit_unsupported", 10, 0, 22631, "386", false},
	}
	for _, tc := range cases {
		got := EvaluateWindowsVersion(tc.major, tc.minor, tc.build, tc.arch)
		if got.Supported != tc.supported {
			t.Fatalf("%s: Supported=%v, want %v (reason=%q)", tc.name, got.Supported, tc.supported, got.Reason)
		}
	}
}

func TestEvaluateWindowsOSDisplayNamesAndEmulation(t *testing.T) {
	win11 := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	if !win11.Supported || win11.Emulated || win11.HostArch != "amd64" {
		t.Fatalf("unexpected win11 native: %+v", win11)
	}
	if win11.Display != "Windows 11 (Build 22631, amd64)" {
		t.Fatalf("win11 display = %q, want Windows 11 (Build 22631, amd64)", win11.Display)
	}

	win10 := EvaluateWindowsOS(10, 0, 19044, "amd64", "amd64")
	if !win10.Supported || win10.Emulated {
		t.Fatalf("unexpected win10 native: %+v", win10)
	}
	if win10.Display != "Windows 10 (Build 19044, amd64)" {
		t.Fatalf("win10 display = %q, want Windows 10 (Build 19044, amd64)", win10.Display)
	}

	emulated := EvaluateWindowsOS(10, 0, 22631, "amd64", "arm64")
	if !emulated.Supported || !emulated.Emulated || emulated.HostArch != "arm64" {
		t.Fatalf("expected emulated arm64 host: %+v", emulated)
	}
	if !strings.Contains(emulated.Display, "Windows 11 (Build 22631, amd64)") || !strings.Contains(emulated.Display, "arm64") {
		t.Fatalf("expected emulation note in display, got %q", emulated.Display)
	}

	if got := mapWindowsMachineArch(winMachineARM64); got != "arm64" {
		t.Fatalf("0xAA64 -> %q, want arm64", got)
	}
	if got := mapWindowsMachineArch(winMachineAMD64); got != "amd64" {
		t.Fatalf("0x8664 -> %q, want amd64", got)
	}
	if got := mapWindowsMachineArch(winMachineI386); got != "386" {
		t.Fatalf("0x014C -> %q, want 386", got)
	}
	if got := mapWindowsMachineArch(0xFFFF); got != "" {
		t.Fatalf("unknown machine -> %q, want empty", got)
	}
}

func TestRunDoctorARM64EmulationWarning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	emulatedOS := EvaluateWindowsOS(10, 0, 22631, "amd64", "arm64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	rep := Run(context.Background(), Options{
		AppHome:        t.TempDir(),
		CodexHome:      t.TempDir(),
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &emulatedOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     func(string, string) EnvAudit { return EnvAudit{System32InPath: true} },
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
	})

	found := false
	for _, it := range rep.Items {
		if it.Status == StatusWarn && strings.Contains(it.Detail, "windows/arm64") && strings.Contains(it.Fix, "windows/arm64") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected StatusWarn recommending native windows/arm64 binary, items: %+v", rep.Items)
	}
}

func TestRunDoctorEnvAuditChecks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	winOS := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	falseVal := false
	trueVal := true

	rep := Run(context.Background(), Options{
		AppHome:        appHome,
		CodexHome:      codexHome,
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &winOS,
		ProxyOverride:  &direct,
		EnvAuditFn: func(string, string) EnvAudit {
			return EnvAudit{
				SmartAppControl:   "enabled",
				CmdAutoRun:        []string{"HKCU: chcp 65001", "HKLM: @echo hi"},
				System32InPath:    false,
				AppHomeWritable:   &falseVal,
				CodexHomeWritable: &trueVal,
			}
		},
		FreeDiskFn:  func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:  func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn: func(context.Context) (bool, string) { return true, "mock" },
	})

	findItem := func(name string) *CheckItem {
		for i := range rep.Items {
			if rep.Items[i].Name == name {
				return &rep.Items[i]
			}
		}
		return nil
	}

	sac := findItem("智能应用控制 (SAC)")
	if sac == nil || sac.Status != StatusWarn {
		t.Fatalf("expected SAC StatusWarn, got %+v", sac)
	}

	ar := findItem("CMD AutoRun")
	if ar == nil || ar.Status != StatusWarn {
		t.Fatalf("expected CMD AutoRun StatusWarn, got %+v", ar)
	}
	if !strings.Contains(ar.Detail, "HKCU") || !strings.Contains(ar.Detail, "HKLM") || !strings.Contains(ar.Detail, "cmd.exe") {
		t.Fatalf("unexpected CMD AutoRun detail: %q", ar.Detail)
	}
	if !strings.Contains(ar.Fix, `reg delete "HKCU\Software\Microsoft\Command Processor" /v AutoRun /f`) ||
		!strings.Contains(ar.Fix, `reg delete "HKLM\Software\Microsoft\Command Processor" /v AutoRun /f`) {
		t.Fatalf("unexpected CMD AutoRun fix: %q", ar.Fix)
	}

	sys32 := findItem("系统目录 PATH")
	if sys32 == nil || sys32.Status != StatusWarn || !strings.Contains(sys32.Detail, "System32") {
		t.Fatalf("expected missing System32 StatusWarn, got %+v", sys32)
	}

	perm := findItem("目录写入权限")
	if perm == nil || perm.Status != StatusFail || !perm.Blocking || !strings.Contains(perm.Detail, appHome) {
		t.Fatalf("expected blocking StatusFail for unwritable AppHome, got %+v", perm)
	}
	if !rep.HasBlockingFailure() {
		t.Fatalf("expected report HasBlockingFailure() == true")
	}

	// Evaluation SAC should emit StatusPass; "off" should omit SAC item.
	repEval := Run(context.Background(), Options{
		AppHome:        appHome,
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &winOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     func(string, string) EnvAudit { return EnvAudit{SmartAppControl: "evaluation", System32InPath: true} },
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
	})
	var evalSAC *CheckItem
	for i := range repEval.Items {
		if repEval.Items[i].Name == "智能应用控制 (SAC)" {
			evalSAC = &repEval.Items[i]
		}
	}
	if evalSAC == nil || evalSAC.Status != StatusPass {
		t.Fatalf("expected evaluation SAC StatusPass, got %+v", evalSAC)
	}

	// Controlled Folder Access (CFA) checks:
	// - enabled -> non-blocking StatusWarn with allowlist Fix + preserved in JSON
	// - audit   -> StatusPass with empty Fix
	// - off / block_disk_mod / audit_disk_mod / unknown -> omitted from Items, raw value in JSON
	cfaStates := []struct {
		state      string
		wantItem   bool
		wantStatus Status
		wantFix    bool
	}{
		{state: "enabled", wantItem: true, wantStatus: StatusWarn, wantFix: true},
		{state: "audit", wantItem: true, wantStatus: StatusPass, wantFix: false},
		{state: "off", wantItem: false},
		{state: "block_disk_mod", wantItem: false},
		{state: "audit_disk_mod", wantItem: false},
		{state: "unknown", wantItem: false},
	}
	for _, tc := range cfaStates {
		t.Run("cfa_"+tc.state, func(t *testing.T) {
			repCFA := Run(context.Background(), Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				ProxyOverride:  &direct,
				EnvAuditFn:     func(string, string) EnvAudit { return EnvAudit{ControlledFolderAccess: tc.state, System32InPath: true} },
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
				DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
			})
			if repCFA.HasBlockingFailure() {
				t.Fatalf("CFA %q must not be blocking", tc.state)
			}
			var cfaItem *CheckItem
			for i := range repCFA.Items {
				if repCFA.Items[i].Name == "受控文件夹访问 (CFA)" {
					cfaItem = &repCFA.Items[i]
				}
			}
			if !tc.wantItem {
				if cfaItem != nil {
					t.Fatalf("CFA %q should be omitted from Items, got %+v", tc.state, cfaItem)
				}
			} else {
				if cfaItem == nil || cfaItem.Status != tc.wantStatus || cfaItem.Blocking {
					t.Fatalf("CFA %q item = %+v, want non-blocking %s", tc.state, cfaItem, tc.wantStatus)
				}
				if tc.wantFix && !strings.Contains(cfaItem.Fix, "允许应用通过受控文件夹访问") {
					t.Fatalf("CFA %q expected allowlist Fix, got %q", tc.state, cfaItem.Fix)
				}
				if !tc.wantFix && cfaItem.Fix != "" {
					t.Fatalf("CFA %q expected empty Fix, got %q", tc.state, cfaItem.Fix)
				}
			}
			rawJSON, err := json.Marshal(repCFA)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			wantJSONField := `"controlled_folder_access":"` + tc.state + `"`
			if !strings.Contains(string(rawJSON), wantJSONField) {
				t.Fatalf("expected JSON to contain %s, got %s", wantJSONField, string(rawJSON))
			}
		})
	}
}

func TestClassifyControlledFolderAccessState(t *testing.T) {
	cases := []struct {
		val    uint32
		exists bool
		want   string
	}{
		{0, false, "off"},
		{0, true, "off"},
		{1, true, "enabled"},
		{2, true, "audit"},
		{3, true, "block_disk_mod"},
		{4, true, "audit_disk_mod"},
		{99, true, "unknown"},
	}
	for _, tc := range cases {
		if got := classifyControlledFolderAccessState(tc.val, tc.exists); got != tc.want {
			t.Fatalf("classifyControlledFolderAccessState(%d, %v) = %q, want %q", tc.val, tc.exists, got, tc.want)
		}
	}
}

func TestEnvAuditHelpers(t *testing.T) {
	if !hasSystem32InPath(`C:\Windows\System32;C:\Tools`, `C:\Windows`) {
		t.Fatalf("expected concrete System32 match")
	}
	if !hasSystem32InPath(`"c:/windows/system32/";C:\Tools`, `C:\Windows\`) {
		t.Fatalf("expected case-insensitive trailing-slash match")
	}
	if !hasSystem32InPath(`%SystemRoot%\System32\;C:\Tools`, `D:\Win`) {
		t.Fatalf("expected %%SystemRoot%%\\System32 match")
	}
	if !hasSystem32InPath(`%windir%\System32;C:\Tools`, `D:\Win`) {
		t.Fatalf("expected %%windir%%\\System32 match")
	}
	if hasSystem32InPath(`C:\Windows\System32\Wbem;C:\Tools`, `C:\Windows`) {
		t.Fatalf("subdirectory Wbem must not satisfy System32 check")
	}

	// probeDirWritable leaves zero residual files and detects file-as-parent failure.
	tmpDir := t.TempDir()
	nested := filepath.Join(tmpDir, "does-not-exist-yet", "sub")
	w := probeDirWritable(nested)
	if w == nil || !*w {
		t.Fatalf("expected writable temp parent dir, got %v", w)
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("probeDirWritable must leave zero leftover files, found %d", len(entries))
	}

	blockerFile := filepath.Join(tmpDir, "file-not-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	wBad := probeDirWritable(filepath.Join(blockerFile, "child"))
	if wBad == nil || *wBad {
		t.Fatalf("expected unwritable when parent is a regular file, got %v", wBad)
	}
	if probeDirWritable("") != nil {
		t.Fatalf("expected nil for empty path")
	}

	// probeDirWritable must NOT climb to a writable parent on os.ErrPermission.
	permTarget := filepath.Join(tmpDir, "denied-dir")
	parentQueried := false
	wPerm := probeDirWritableWith(permTarget, func(p string) (os.FileInfo, error) {
		if p == tmpDir {
			parentQueried = true
		}
		return nil, os.ErrPermission
	})
	if wPerm == nil || *wPerm {
		t.Fatalf("expected unwritable on os.ErrPermission, got %v", wPerm)
	}
	if parentQueried {
		t.Fatalf("probeDirWritable must not climb to parent directory on os.ErrPermission")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRunDoctorProxyModesAndClassifiedMirrorErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	winOS := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	cleanAudit := func(string, string) EnvAudit { return EnvAudit{System32InPath: true} }

	// 1. Alive WinINET proxy
	aliveProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINET,
		Source:      "wininet",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		Alive:       true,
		ProbeTarget: "127.0.0.1:7890",
	}
	repAlive := Run(context.Background(), Options{
		AppHome:        t.TempDir(),
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &winOS,
		ProxyOverride:  &aliveProxy,
		EnvAuditFn:     cleanAudit,
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
	})
	var proxyItem *CheckItem
	for i := range repAlive.Items {
		if repAlive.Items[i].Name == "网络代理" {
			proxyItem = &repAlive.Items[i]
		}
	}
	if proxyItem == nil || proxyItem.Status != StatusPass || !strings.Contains(proxyItem.Detail, "127.0.0.1:7890") {
		t.Fatalf("expected alive WinINET StatusPass, got %+v", proxyItem)
	}

	// 2. Dead zombie WinINET proxy + classified errors (DNS, TLS, dead proxy)
	deadProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINETDead,
		Source:      "direct",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		Alive:       false,
		ProbeTarget: "127.0.0.1:7890",
		Warning:     "检测到 Windows 系统代理（127.0.0.1:7890）但端口无响应（可能代理软件已关闭），已自动回退直连。",
	}

	errCases := []struct {
		name    string
		proxy   netutil.ProxyConfig
		err     error
		wantCat string
	}{
		{
			name:    "dns_failure",
			proxy:   netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true},
			err:     &net.DNSError{Err: "no such host", Name: "registry.npmmirror.com"},
			wantCat: "[dns]",
		},
		{
			name:    "tls_failure",
			proxy:   netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true},
			err:     x509.CertificateInvalidError{Reason: x509.Expired},
			wantCat: "[tls]",
		},
		{
			name:    "dead_proxy_fallback_failure",
			proxy:   deadProxy,
			err:     errors.New("dial tcp 1.2.3.4:443: connectex: connection refused"),
			wantCat: "[proxy]",
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.proxy
			failClient := &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, tc.err
				}),
			}
			rep := Run(context.Background(), Options{
				AppHome:        t.TempDir(),
				MirrorCheckURL: "https://registry.npmmirror.com",
				HTTPClient:     failClient,
				OSOverride:     &winOS,
				ProxyOverride:  &p,
				EnvAuditFn:     cleanAudit,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
				DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
			})
			var mirrorItem, pItem *CheckItem
			for i := range rep.Items {
				if rep.Items[i].Name == "国内镜像网络" {
					mirrorItem = &rep.Items[i]
				}
				if rep.Items[i].Name == "网络代理" {
					pItem = &rep.Items[i]
				}
			}
			if mirrorItem == nil || mirrorItem.Status != StatusFail || !mirrorItem.Blocking {
				t.Fatalf("expected blocking mirror failure, got %+v", mirrorItem)
			}
			if !strings.Contains(mirrorItem.Detail, tc.wantCat) || mirrorItem.Fix == "" {
				t.Fatalf("expected classified category %s and actionable fix, got detail=%q fix=%q", tc.wantCat, mirrorItem.Detail, mirrorItem.Fix)
			}
			if tc.proxy.Mode == netutil.ProxyModeWinINETDead {
				if pItem == nil || pItem.Status != StatusWarn || !strings.Contains(pItem.Fix, "使用代理服务器") {
					t.Fatalf("expected dead proxy StatusWarn with fix, got %+v", pItem)
				}
			}
		})
	}

	// 3. JSON serialization verifies clean JSON tags.
	raw, err := json.Marshal(repAlive)
	if err != nil {
		t.Fatalf("json.Marshal(report): %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	for _, key := range []string{"os", "proxy", "env_audit", "clock_skew", "free_disk_bytes", "mirror_reachable", "items"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("missing expected JSON key %q in %s", key, string(raw))
		}
	}
}

func TestRunDoctorClockSkewHTTPDateAndAgeGuards(t *testing.T) {
	winOS := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	cleanAudit := func(string, string) EnvAudit { return EnvAudit{System32InPath: true} }
	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	runWithServer := func(t *testing.T, status int, dateHdr, ageHdr string, localTimes []time.Time) *Report {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if dateHdr != "" {
				w.Header().Set("Date", dateHdr)
			}
			if ageHdr != "" {
				w.Header().Set("Age", ageHdr)
			}
			w.WriteHeader(status)
		}))
		defer srv.Close()

		idx := 0
		nowFn := func() time.Time {
			if idx < len(localTimes) {
				ts := localTimes[idx]
				idx++
				return ts
			}
			return localTimes[len(localTimes)-1]
		}

		return Run(context.Background(), Options{
			AppHome:        t.TempDir(),
			CodexHome:      t.TempDir(),
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			ProxyOverride:  &direct,
			EnvAuditFn:     cleanAudit,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
			DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
			NowFn:          nowFn,
		})
	}

	findItem := func(rep *Report, name string) *CheckItem {
		for i := range rep.Items {
			if rep.Items[i].Name == name {
				return &rep.Items[i]
			}
		}
		return nil
	}

	t.Run("local_clock_fast_by_12m_emits_warn", func(t *testing.T) {
		// Server Date = 12:00:00Z; local midpoint = 12:12:02Z (start 12:12:00, end 12:12:04).
		rep := runWithServer(
			t,
			http.StatusOK,
			baseTime.Format(http.TimeFormat),
			"",
			[]time.Time{baseTime.Add(12 * time.Minute), baseTime.Add(12*time.Minute + 4*time.Second)},
		)
		if !rep.ClockSkew.Checked || !rep.ClockSkew.Skewed || rep.ClockSkew.Source != "http_date" {
			t.Fatalf("unexpected ClockSkew: %+v", rep.ClockSkew)
		}
		if rep.ClockSkew.OffsetSeconds != 722 {
			t.Fatalf("OffsetSeconds = %d, want 722 (midpoint)", rep.ClockSkew.OffsetSeconds)
		}
		if rep.ClockSkew.ServerTime != baseTime.Format(time.RFC3339) {
			t.Fatalf("ServerTime = %q, want %q", rep.ClockSkew.ServerTime, baseTime.Format(time.RFC3339))
		}
		item := findItem(rep, "系统时间")
		if item == nil || item.Status != StatusWarn {
			t.Fatalf("expected 系统时间 StatusWarn, got %+v", item)
		}
		if !strings.Contains(item.Detail, "快") || !strings.Contains(item.Fix, "设置 → 时间和语言 → 日期和时间 → 立即同步") {
			t.Fatalf("unexpected 系统时间 item: %+v", item)
		}
		if rep.HasBlockingFailure() {
			t.Fatalf("HTTP Date clock skew should be StatusWarn, not blocking")
		}
	})

	t.Run("local_clock_slow_by_2h15m_emits_warn", func(t *testing.T) {
		rep := runWithServer(
			t,
			http.StatusOK,
			baseTime.Format(http.TimeFormat),
			"",
			[]time.Time{baseTime.Add(-2*time.Hour - 15*time.Minute), baseTime.Add(-2*time.Hour - 15*time.Minute)},
		)
		if !rep.ClockSkew.Checked || !rep.ClockSkew.Skewed || rep.ClockSkew.OffsetSeconds != -8100 {
			t.Fatalf("unexpected ClockSkew: %+v", rep.ClockSkew)
		}
		item := findItem(rep, "系统时间")
		if item == nil || item.Status != StatusWarn || !strings.Contains(item.Detail, "慢") || !strings.Contains(item.Detail, "2 小时 15 分钟") {
			t.Fatalf("unexpected slow clock item: %+v", item)
		}
	})

	t.Run("rfc9111_age_adjustment_prevents_false_positive", func(t *testing.T) {
		// Origin Date is 10m ago, but CDN Age is 600s -> serverNow == baseTime -> 0s skew.
		rep := runWithServer(
			t,
			http.StatusOK,
			baseTime.Add(-10*time.Minute).Format(http.TimeFormat),
			"600",
			[]time.Time{baseTime, baseTime},
		)
		if !rep.ClockSkew.Checked || rep.ClockSkew.Skewed || rep.ClockSkew.OffsetSeconds != 0 {
			t.Fatalf("expected Age-adjusted zero skew, got %+v", rep.ClockSkew)
		}
		if item := findItem(rep, "系统时间"); item != nil {
			t.Fatalf("did not expect 系统时间 warn item when Age adjusts skew to 0, got %+v", item)
		}
	})

	t.Run("rfc9111_age_3600_boundary_checked_and_3601_skipped", func(t *testing.T) {
		// Age == 3600 is still trusted.
		repOK := runWithServer(
			t,
			http.StatusOK,
			baseTime.Add(-1*time.Hour).Format(http.TimeFormat),
			"3600",
			[]time.Time{baseTime, baseTime},
		)
		if !repOK.ClockSkew.Checked || repOK.ClockSkew.Skewed || repOK.ClockSkew.OffsetSeconds != 0 {
			t.Fatalf("expected Age=3600 boundary to be checked, got %+v", repOK.ClockSkew)
		}

		// Age == 3601 (stale cache) must be skipped to avoid false positives.
		repSkip := runWithServer(
			t,
			http.StatusOK,
			baseTime.Add(-3*time.Hour).Format(http.TimeFormat),
			"3601",
			[]time.Time{baseTime, baseTime},
		)
		if repSkip.ClockSkew.Checked || repSkip.ClockSkew.Skewed {
			t.Fatalf("expected Age>3600 to skip clock skew check, got %+v", repSkip.ClockSkew)
		}
		if item := findItem(repSkip, "系统时间"); item != nil {
			t.Fatalf("did not expect 系统时间 item for stale Age>3600, got %+v", item)
		}
	})

	t.Run("status_403_and_500_ignore_date_header", func(t *testing.T) {
		skewedDate := baseTime.Add(-2 * time.Hour).Format(http.TimeFormat)

		rep403 := runWithServer(t, http.StatusForbidden, skewedDate, "", []time.Time{baseTime, baseTime})
		if rep403.MirrorReachable {
			t.Fatalf("expected HTTP 403 WAF/firewall block to be MirrorReachable=false")
		}
		if rep403.ClockSkew.Checked || rep403.ClockSkew.Skewed {
			t.Fatalf("HTTP 403 Date header must not be trusted, got %+v", rep403.ClockSkew)
		}
		if item := findItem(rep403, "系统时间"); item != nil {
			t.Fatalf("did not expect 系统时间 item on HTTP 403, got %+v", item)
		}

		rep500 := runWithServer(t, http.StatusInternalServerError, skewedDate, "", []time.Time{baseTime, baseTime})
		if rep500.MirrorReachable {
			t.Fatalf("expected HTTP 500 to be MirrorReachable=false")
		}
		if rep500.ClockSkew.Checked || rep500.ClockSkew.Skewed {
			t.Fatalf("HTTP 500 Date header must not be trusted, got %+v", rep500.ClockSkew)
		}
		if item := findItem(rep500, "系统时间"); item != nil {
			t.Fatalf("did not expect 系统时间 item on HTTP 500, got %+v", item)
		}
	})
}

func TestRunDoctorTLSCertClockSkewOrderingBeforeMirror(t *testing.T) {
	winOS := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	cleanAudit := func(string, string) EnvAudit { return EnvAudit{System32InPath: true} }

	tlsClient := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, x509.CertificateInvalidError{Reason: x509.Expired}
		}),
	}

	// Case 1: Tools missing (needsInstall=true) -> both 系统时间 and 国内镜像网络 are Blocking,
	// and 系统时间 appears strictly BEFORE 国内镜像网络 so selectDoctorFixes picks clock sync first.
	repNeedsInstall := Run(context.Background(), Options{
		AppHome:        t.TempDir(),
		CodexHome:      t.TempDir(),
		MirrorCheckURL: "https://registry.npmmirror.com",
		HTTPClient:     tlsClient,
		OSOverride:     &winOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     cleanAudit,
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
	})

	if !repNeedsInstall.ClockSkew.Checked || !repNeedsInstall.ClockSkew.Skewed || repNeedsInstall.ClockSkew.Source != "tls_cert" {
		t.Fatalf("unexpected tls_cert ClockSkew: %+v", repNeedsInstall.ClockSkew)
	}
	clockIdx, mirrorIdx := -1, -1
	for i, it := range repNeedsInstall.Items {
		if it.Name == "系统时间" {
			clockIdx = i
		}
		if it.Name == "国内镜像网络" {
			mirrorIdx = i
		}
	}
	if clockIdx < 0 || mirrorIdx < 0 {
		t.Fatalf("expected both 系统时间 and 国内镜像网络 items, got %+v", repNeedsInstall.Items)
	}
	if clockIdx >= mirrorIdx {
		t.Fatalf("系统时间 (idx=%d) must appear BEFORE 国内镜像网络 (idx=%d)", clockIdx, mirrorIdx)
	}
	clockItem := repNeedsInstall.Items[clockIdx]
	if clockItem.Status != StatusFail || !clockItem.Blocking {
		t.Fatalf("expected blocking StatusFail for 系统时间 when needsInstall=true, got %+v", clockItem)
	}
	if !strings.Contains(clockItem.Fix, "设置 → 时间和语言 → 日期和时间 → 立即同步") {
		t.Fatalf("expected Windows time-sync fix in 系统时间 item, got %q", clockItem.Fix)
	}

	// Case 2: Tools already installed (needsInstall=false) -> neither is blocking, order still preserved.
	repAlreadyInstalled := Run(context.Background(), Options{
		AppHome:        t.TempDir(),
		CodexHome:      t.TempDir(),
		MirrorCheckURL: "https://registry.npmmirror.com",
		HTTPClient:     tlsClient,
		OSOverride:     &winOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     cleanAudit,
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
	})
	if repAlreadyInstalled.HasBlockingFailure() {
		t.Fatalf("expected HasBlockingFailure=false when Node & Codex already installed")
	}
	clockIdx2, mirrorIdx2 := -1, -1
	for i, it := range repAlreadyInstalled.Items {
		if it.Name == "系统时间" {
			clockIdx2 = i
		}
		if it.Name == "国内镜像网络" {
			mirrorIdx2 = i
		}
	}
	if clockIdx2 < 0 || mirrorIdx2 < 0 || clockIdx2 >= mirrorIdx2 {
		t.Fatalf("expected 系统时间 before 国内镜像网络 when tools installed, got clock=%d mirror=%d", clockIdx2, mirrorIdx2)
	}
}

func TestRunDoctorZipPreviewAndHomePathFlags(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	winOS := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	cleanAudit := func(string, string) EnvAudit { return EnvAudit{System32InPath: true} }

	// 1. ZIP-preview launch via ExePathFn + non-ASCII and space paths.
	base := t.TempDir()
	appHome := filepath.Join(base, "张三", "agent-onboard")
	codexHome := filepath.Join(base, "John Doe", ".codex")
	rep := Run(context.Background(), Options{
		AppHome:        appHome,
		CodexHome:      codexHome,
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &winOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     cleanAudit,
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
		ExePathFn: func() (string, error) {
			return `C:\Users\Alice\AppData\Local\Temp\Temp1_agent-onboard.zip\agent-onboard.exe`, nil
		},
	})

	if !rep.EnvAudit.ZipPreview.Detected || rep.EnvAudit.ZipPreview.Archiver != "Windows Explorer" {
		t.Fatalf("expected ZipPreview detected for Windows Explorer, got %+v", rep.EnvAudit.ZipPreview)
	}
	if !rep.EnvAudit.HomeHasNonASCII || !rep.EnvAudit.HomeHasSpaces {
		t.Fatalf("expected HomeHasNonASCII=true and HomeHasSpaces=true, got %+v", rep.EnvAudit)
	}
	var locItem *CheckItem
	for i := range rep.Items {
		if rep.Items[i].Name == "运行位置" {
			locItem = &rep.Items[i]
		}
	}
	if locItem == nil || locItem.Status != StatusWarn {
		t.Fatalf("expected 运行位置 StatusWarn, got %+v", locItem)
	}
	if !strings.Contains(locItem.Detail, "Windows Explorer") || !strings.Contains(locItem.Detail, `%LOCALAPPDATA%\agent-onboard\bin`) {
		t.Fatalf("unexpected 运行位置 detail: %q", locItem.Detail)
	}
	if !strings.Contains(locItem.Fix, "解压") {
		t.Fatalf("expected extract recommendation in 运行位置 fix: %q", locItem.Fix)
	}

	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	jsonStr := string(raw)
	for _, want := range []string{`"zip_preview"`, `"home_has_non_ascii":true`, `"home_has_spaces":true`, `"clock_skew"`} {
		if !strings.Contains(jsonStr, want) {
			t.Fatalf("expected JSON to contain %s, got %s", want, jsonStr)
		}
	}

	// 2. Normal exe path + pure ASCII no-space paths -> no 运行位置 item, flags false and omitted.
	repClean := Run(context.Background(), Options{
		AppHome:        `C:\ao-test\app`,
		CodexHome:      `C:\ao-test\codex`,
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &winOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     cleanAudit,
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
		ExePathFn: func() (string, error) {
			return `C:\Tools\agent-onboard.exe`, nil
		},
	})
	if repClean.EnvAudit.ZipPreview.Detected {
		t.Fatalf("expected ZipPreview.Detected=false for normal path, got %+v", repClean.EnvAudit.ZipPreview)
	}
	if repClean.EnvAudit.HomeHasNonASCII || repClean.EnvAudit.HomeHasSpaces {
		t.Fatalf("expected HomeHasNonASCII=false and HomeHasSpaces=false for pure ASCII paths, got %+v", repClean.EnvAudit)
	}
	for _, it := range repClean.Items {
		if it.Name == "运行位置" {
			t.Fatalf("did not expect 运行位置 item for normal exe path: %+v", it)
		}
	}
	rawClean, _ := json.Marshal(repClean)
	if strings.Contains(string(rawClean), "home_has_non_ascii") || strings.Contains(string(rawClean), "home_has_spaces") {
		t.Fatalf("expected omitempty for false path flags, got %s", string(rawClean))
	}
}

func TestDefaultLookTool_StderrDoesNotCorruptVersion(t *testing.T) {
	dir := t.TempDir()
	const toolName = "ao_fake_node_stderr"
	t.Setenv("NODE_OPTIONS", "--inspect=127.0.0.1:9999")

	var scriptPath string
	if runtime.GOOS == "windows" {
		scriptPath = filepath.Join(dir, toolName+".cmd")
		body := strings.Join([]string{
			"@echo off",
			"if defined NODE_OPTIONS exit /b 1",
			"echo WARNING: noisy stderr 1>&2",
			"echo v22.14.0",
			"",
		}, "\r\n")
		if err := os.WriteFile(scriptPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		scriptPath = filepath.Join(dir, toolName)
		body := "#!/bin/sh\nif [ -n \"$NODE_OPTIONS\" ]; then exit 1; fi\necho 'WARNING: noisy stderr' >&2\necho 'v22.14.0'\n"
		if err := os.WriteFile(scriptPath, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	gotPath, gotVer, ok := defaultLookTool(context.Background(), toolName, []string{dir}, "-v")
	if !ok {
		t.Fatalf("expected defaultLookTool to detect stub at %s", scriptPath)
	}
	if !strings.EqualFold(filepath.Clean(gotPath), filepath.Clean(scriptPath)) {
		t.Fatalf("path = %q, want %q", gotPath, scriptPath)
	}
	if gotVer != "v22.14.0" {
		t.Fatalf("version = %q, want v22.14.0", gotVer)
	}
	if major := ParseNodeMajor(gotVer); major != 22 {
		t.Fatalf("ParseNodeMajor(%q) = %d, want 22", gotVer, major)
	}
}

func TestDefaultLookTool_CmdShimSpecialChars(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows .cmd shim test")
	}

	base := t.TempDir()
	const toolName = "ao_fake_codex_shim"
	for _, sub := range []string{"a&b", "测试 (1)"} {
		t.Run(sub, func(t *testing.T) {
			dir := filepath.Join(base, sub)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			scriptPath := filepath.Join(dir, toolName+".cmd")
			body := "@echo off\r\nif \"%~1\"==\"--version\" (\r\n  echo codex-cli 0.174.0\r\n  exit /b 0\r\n)\r\nexit /b 1\r\n"
			if err := os.WriteFile(scriptPath, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}

			gotPath, gotVer, ok := defaultLookTool(context.Background(), toolName, []string{dir}, "--version")
			if !ok {
				t.Fatalf("expected defaultLookTool to detect .cmd shim in %q", dir)
			}
			if !strings.EqualFold(filepath.Clean(gotPath), filepath.Clean(scriptPath)) {
				t.Fatalf("path = %q, want %q", gotPath, scriptPath)
			}
			if gotVer != "codex-cli 0.174.0" {
				t.Fatalf("version = %q, want %q", gotVer, "codex-cli 0.174.0")
			}
		})
	}
}

func TestRunHostIsAgentAgnosticAndPromotesMirrorBlocking(t *testing.T) {
	appHome := t.TempDir()
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	goodOS := OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	var looked []string
	rep := RunHost(context.Background(), Options{
		AppHome:        appHome,
		CodexHome:      t.TempDir(),
		MirrorCheckURL: "http://127.0.0.1:1",
		HTTPClient: &http.Client{
			Transport: &http.Transport{
				DialContext: func(context.Context, string, string) (net.Conn, error) {
					return nil, errors.New("offline")
				},
			},
		},
		OSOverride:    &goodOS,
		ProxyOverride: &direct,
		EnvAuditFn:    func(string, string) EnvAudit { return EnvAudit{System32InPath: true} },
		ExePathFn:     func() (string, error) { return filepath.Join(appHome, "bin", "agent-onboard.exe"), nil },
		FreeDiskFn:    func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
			looked = append(looked, name)
			if name == "node" {
				return `C:\node\node.exe`, "v22.14.0", true
			}
			return "", "", false
		},
	})
	if len(looked) != 1 || looked[0] != "node" {
		t.Fatalf("RunHost should only look up node, got %v", looked)
	}
	if rep.CodexCLIFound || rep.CodexAppFound {
		t.Fatalf("RunHost must not populate Codex-specific flags")
	}
	if rep.HasBlockingFailure() {
		t.Fatalf("RunHost must not prematurely mark mirror unreachable as blocking")
	}
	rep.PromoteMirrorFailureBlocking()
	if !rep.HasBlockingFailure() {
		t.Fatalf("expected PromoteMirrorFailureBlocking to mark mirror failure blocking")
	}
	if ProbeDirWritable("") != nil {
		t.Fatalf("expected ProbeDirWritable empty to return nil")
	}
	writable := ProbeDirWritable(filepath.Join(t.TempDir(), "nonexistent-sub"))
	if writable == nil || !*writable {
		t.Fatalf("expected ProbeDirWritable on temp subdir to be true, got %v", writable)
	}
}

func writeFakeToolShim(t *testing.T, dir, name, versionOut string, exitCode int) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		p := filepath.Join(dir, name+".cmd")
		lines := []string{"@echo off"}
		if versionOut != "" {
			lines = append(lines, "echo "+versionOut)
		}
		lines = append(lines, "exit /b "+strings.TrimSpace(strconvItoa(exitCode)), "")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\r\n")), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := filepath.Join(dir, name)
	lines := []string{"#!/bin/sh"}
	if versionOut != "" {
		lines = append(lines, "echo '"+versionOut+"'")
	}
	lines = append(lines, "exit "+strconvItoa(exitCode), "")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	return "1"
}

func TestDefaultLookTool_WalksPastBrokenShimToHealthyLaterPath(t *testing.T) {
	cases := []struct {
		name       string
		versionArg string
		wantVer    string
	}{
		{name: "node", versionArg: "-v", wantVer: "v22.14.0"},
		{name: "codex", versionArg: "--version", wantVer: "codex-cli 0.174.0"},
		{name: "claude", versionArg: "--version", wantVer: "2.1.0 (Claude Code)"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			brokenDir := t.TempDir()
			healthyDir := t.TempDir()
			_ = writeFakeToolShim(t, brokenDir, tc.name, "", 1)
			wantPath := writeFakeToolShim(t, healthyDir, tc.name, tc.wantVer, 0)

			// Quote one PATH entry and include empty segments to exercise pathDirsFromEnv.
			t.Setenv("PATH", strings.Join([]string{
				"",
				`"` + brokenDir + `"`,
				"  ",
				healthyDir,
			}, string(os.PathListSeparator)))

			// Verify defaultLookTool never mutates caller's extraDirs backing array.
			backing := []string{t.TempDir(), "SENTINEL_UNTOUCHED"}
			extraDirs := backing[:1]

			gotPath, gotVer, ok := defaultLookTool(context.Background(), tc.name, extraDirs, tc.versionArg)
			if !ok {
				t.Fatalf("expected defaultLookTool(%q) to walk past broken shim to %s", tc.name, wantPath)
			}
			if !strings.EqualFold(filepath.Clean(gotPath), filepath.Clean(wantPath)) {
				t.Fatalf("path = %q, want %q", gotPath, wantPath)
			}
			if gotVer != tc.wantVer {
				t.Fatalf("version = %q, want %q", gotVer, tc.wantVer)
			}
			if backing[1] != "SENTINEL_UNTOUCHED" {
				t.Fatalf("caller extraDirs backing array was mutated: %v", backing)
			}
		})
	}
}

func TestDefaultLookTool_SkipsZeroByteAndEmptyOutputShims(t *testing.T) {
	const toolName = "ao_fake_tool_skip"
	zeroByteDir := t.TempDir()
	emptyStdoutDir := t.TempDir()
	healthyDir := t.TempDir()

	// 1. 0-byte regular file (must be skipped without spawning).
	if runtime.GOOS == "windows" {
		if err := os.WriteFile(filepath.Join(zeroByteDir, toolName+".exe"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		// Also place an extensionless POSIX shim alongside a healthy dir to ensure bare name is dropped on Windows.
		if err := os.WriteFile(filepath.Join(zeroByteDir, toolName), []byte("#!/bin/sh\necho bad\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(filepath.Join(zeroByteDir, toolName), nil, 0o755); err != nil {
			t.Fatal(err)
		}
		// Non-executable file on Unix should also be skipped.
		nonExecDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(nonExecDir, toolName), []byte("#!/bin/sh\necho nope\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		zeroByteDir = zeroByteDir + string(os.PathListSeparator) + nonExecDir
	}

	// 2. Exit-0 shim producing empty stdout/stderr (must be treated as probe failure).
	_ = writeFakeToolShim(t, emptyStdoutDir, toolName, "", 0)

	// 3. Healthy shim later in PATH.
	wantPath := writeFakeToolShim(t, healthyDir, toolName, "1.2.3", 0)

	t.Setenv("PATH", strings.Join([]string{zeroByteDir, emptyStdoutDir, healthyDir}, string(os.PathListSeparator)))

	gotPath, gotVer, ok := defaultLookTool(context.Background(), toolName, nil, "--version")
	if !ok {
		t.Fatalf("expected defaultLookTool to skip 0-byte & empty-output shims and find %s", wantPath)
	}
	if !strings.EqualFold(filepath.Clean(gotPath), filepath.Clean(wantPath)) {
		t.Fatalf("path = %q, want %q", gotPath, wantPath)
	}
	if gotVer != "1.2.3" {
		t.Fatalf("version = %q, want 1.2.3", gotVer)
	}

	// Verify maxProbeAttempts cap (8): 9 broken shims before a healthy shim stops before reaching the 10th.
	var cappedDirs []string
	for i := 0; i < maxProbeAttempts+1; i++ {
		d := t.TempDir()
		_ = writeFakeToolShim(t, d, toolName, "", 1)
		cappedDirs = append(cappedDirs, d)
	}
	cappedDirs = append(cappedDirs, healthyDir)
	t.Setenv("PATH", strings.Join(cappedDirs, string(os.PathListSeparator)))
	if p, v, found := defaultLookTool(context.Background(), toolName, nil, "--version"); found {
		t.Fatalf("expected maxProbeAttempts=%d cap to stop before healthy dir, but got (%q, %q)", maxProbeAttempts, p, v)
	}
}

type fakeDetectFileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (f fakeDetectFileInfo) Name() string       { return f.name }
func (f fakeDetectFileInfo) Size() int64        { return f.size }
func (f fakeDetectFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeDetectFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeDetectFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeDetectFileInfo) Sys() any           { return nil }

func TestIsWindowsAppsReparseStub(t *testing.T) {
	stubInfo := fakeDetectFileInfo{name: "python.exe", size: 0, mode: os.ModeIrregular | 0o666}
	regZeroInfo := fakeDetectFileInfo{name: "python.exe", size: 0, mode: 0o666}
	nonZeroInfo := fakeDetectFileInfo{name: "python.exe", size: 1024, mode: 0o666}
	nonZeroIrregular := fakeDetectFileInfo{name: "python.exe", size: 1024, mode: os.ModeIrregular | 0o666}

	cases := []struct {
		name string
		goos string
		path string
		info os.FileInfo
		want bool
	}{
		{
			name: "windowsapps_zero_byte_irregular_stub",
			goos: "windows",
			path: `C:\Users\Alice\AppData\Local\Microsoft\WindowsApps\python.exe`,
			info: stubInfo,
			want: true,
		},
		{
			name: "windowsapps_forward_slash_case_insensitive",
			goos: "windows",
			path: `c:/users/alice/appdata/local/microsoft/windowsapps/node.exe`,
			info: stubInfo,
			want: true,
		},
		{
			name: "regular_zero_byte_not_reparse_stub",
			goos: "windows",
			path: `C:\Users\Alice\AppData\Local\Microsoft\WindowsApps\python.exe`,
			info: regZeroInfo,
			want: false,
		},
		{
			name: "nonzero_regular_file",
			goos: "windows",
			path: `C:\Users\Alice\AppData\Local\Microsoft\WindowsApps\python.exe`,
			info: nonZeroInfo,
			want: false,
		},
		{
			name: "nonzero_irregular_file",
			goos: "windows",
			path: `C:\Users\Alice\AppData\Local\Microsoft\WindowsApps\python.exe`,
			info: nonZeroIrregular,
			want: false,
		},
		{
			name: "non_windowsapps_path",
			goos: "windows",
			path: `C:\Tools\python.exe`,
			info: stubInfo,
			want: false,
		},
		{
			name: "substring_mywindowsapps_not_segment",
			goos: "windows",
			path: `C:\Users\Alice\MyWindowsApps\python.exe`,
			info: stubInfo,
			want: false,
		},
		{
			name: "non_windows_os_returns_false",
			goos: "linux",
			path: `/home/alice/Microsoft/WindowsApps/python.exe`,
			info: stubInfo,
			want: false,
		},
		{
			name: "nil_fileinfo_returns_false",
			goos: "windows",
			path: `C:\Users\Alice\AppData\Local\Microsoft\WindowsApps\python.exe`,
			info: nil,
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isWindowsAppsReparseStubForOS(tc.goos, tc.path, tc.info)
			if got != tc.want {
				t.Fatalf("isWindowsAppsReparseStubForOS(%q, %q, %+v) = %v, want %v", tc.goos, tc.path, tc.info, got, tc.want)
			}
		})
	}

	if runtime.GOOS == "windows" {
		if !isWindowsAppsReparseStub(`C:\Users\Alice\AppData\Local\Microsoft\WindowsApps\python.exe`, stubInfo) {
			t.Fatalf("expected isWindowsAppsReparseStub to return true on Windows for WindowsApps stub")
		}
		if isWindowsAppsReparseStub(`C:\Tools\node.exe`, nonZeroInfo) {
			t.Fatalf("expected isWindowsAppsReparseStub to return false for normal file")
		}
	}
}

func TestDefaultLookTool_ExtraDirsPrecedencePreserved(t *testing.T) {
	const toolName = "ao_fake_precedence_node"
	managedDir := t.TempDir()
	pathDir := t.TempDir()

	managedPath := writeFakeToolShim(t, managedDir, toolName, "v22.14.0", 0)
	_ = writeFakeToolShim(t, pathDir, toolName, "v16.20.0", 0)

	t.Setenv("PATH", pathDir)

	gotPath, gotVer, ok := defaultLookTool(context.Background(), toolName, []string{managedDir}, "-v")
	if !ok {
		t.Fatalf("expected defaultLookTool to detect managed binary in extraDirs")
	}
	if !strings.EqualFold(filepath.Clean(gotPath), filepath.Clean(managedPath)) {
		t.Fatalf("path = %q, want managed %q (extraDirs must precede PATH)", gotPath, managedPath)
	}
	if gotVer != "v22.14.0" {
		t.Fatalf("version = %q, want v22.14.0", gotVer)
	}

	// Verify candidateBinaries extension handling on Windows.
	if runtime.GOOS == "windows" {
		cands := candidateBinaries("codex", []string{managedDir})
		wantCands := []string{
			filepath.Join(managedDir, "codex.exe"),
			filepath.Join(managedDir, "codex.cmd"),
			filepath.Join(managedDir, "codex.bat"),
		}
		if len(cands) != len(wantCands) {
			t.Fatalf("candidateBinaries(codex) = %v, want %v", cands, wantCands)
		}
		for i := range wantCands {
			if cands[i] != wantCands[i] {
				t.Fatalf("candidateBinaries(codex)[%d] = %q, want %q", i, cands[i], wantCands[i])
			}
		}

		candsExt := candidateBinaries("node.exe", []string{managedDir})
		if len(candsExt) != 1 || candsExt[0] != filepath.Join(managedDir, "node.exe") {
			t.Fatalf("candidateBinaries(node.exe) = %v, want single node.exe", candsExt)
		}
	}
}

func TestCheckURLReachableFallbackFreshContextAnd407(t *testing.T) {
	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	// 1. HEAD fails with deadline exceeded -> GET fallback gets a fresh non-expired child context.
	var sawMethods []string
	var getCtxErr error
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			sawMethods = append(sawMethods, req.Method)
			if req.Method == http.MethodHead {
				return nil, context.DeadlineExceeded
			}
			getCtxErr = req.Context().Err()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Date": []string{baseTime.Format(http.TimeFormat)}},
				Body:       http.NoBody,
			}, nil
		}),
	}
	res, err := checkURLReachable(context.Background(), client, "https://registry.npmmirror.com", func() time.Time { return baseTime })
	if err != nil {
		t.Fatalf("expected GET fallback to succeed after HEAD timeout, got: %v", err)
	}
	if len(sawMethods) != 2 || sawMethods[0] != http.MethodHead || sawMethods[1] != http.MethodGet {
		t.Fatalf("methods = %v, want [HEAD GET]", sawMethods)
	}
	if getCtxErr != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("expected fresh context for GET fallback, getCtxErr=%v res=%+v", getCtxErr, res)
	}

	// 2. HEAD 405 and 501 fall back to GET so reachability and Date header clock skew work.
	for _, headStatus := range []int{http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		t.Run("head_"+http.StatusText(headStatus), func(t *testing.T) {
			skewedDate := baseTime.Add(-30 * time.Minute).Format(http.TimeFormat)
			var methods []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				methods = append(methods, r.Method)
				if r.Method == http.MethodHead {
					w.WriteHeader(headStatus)
					return
				}
				w.Header().Set("Date", skewedDate)
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			probeRes, probeErr := checkURLReachable(context.Background(), srv.Client(), srv.URL, func() time.Time { return baseTime })
			if probeErr != nil {
				t.Fatalf("expected GET fallback after HEAD %d to succeed, got: %v", headStatus, probeErr)
			}
			if len(methods) != 2 || methods[0] != http.MethodHead || methods[1] != http.MethodGet {
				t.Fatalf("methods = %v, want [HEAD GET]", methods)
			}
			skew := evaluateHTTPDateClockSkew(probeRes)
			if !skew.Checked || !skew.Skewed {
				t.Fatalf("expected clock skew evaluated from GET Date header, got %+v", skew)
			}
		})
	}

	// 3. HTTP 407 Proxy Authentication Required fails reachability and classifies as [proxy].
	srv407 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer srv407.Close()

	winOS := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	rep407 := Run(context.Background(), Options{
		AppHome:        t.TempDir(),
		MirrorCheckURL: srv407.URL,
		HTTPClient:     srv407.Client(),
		OSOverride:     &winOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     func(string, string) EnvAudit { return EnvAudit{System32InPath: true} },
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
	})
	if rep407.MirrorReachable {
		t.Fatalf("expected HTTP 407 to set MirrorReachable=false")
	}
	var mirrorItem *CheckItem
	for i := range rep407.Items {
		if rep407.Items[i].Name == "国内镜像网络" {
			mirrorItem = &rep407.Items[i]
		}
	}
	if mirrorItem == nil || mirrorItem.Status != StatusFail || !strings.Contains(mirrorItem.Detail, "[proxy]") {
		t.Fatalf("expected HTTP 407 to fail with [proxy] classification, got %+v", mirrorItem)
	}
}

func TestMirrorProbeRejectsWAF401And403And451AndRetriesHEADWithGET(t *testing.T) {
	winOS := EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	cleanAudit := func(string, string) EnvAudit { return EnvAudit{System32InPath: true} }

	// 1. Persistent WAF/Auth blocks (401, 403, 451) on both HEAD and GET must NOT be treated as healthy mirrors (DU-P1-7).
	for _, wafCode := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusUnavailableForLegalReasons} {
		var methods []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			methods = append(methods, r.Method)
			w.WriteHeader(wafCode)
		}))

		rep := Run(context.Background(), Options{
			AppHome:        t.TempDir(),
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			ProxyOverride:  &direct,
			EnvAuditFn:     cleanAudit,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
			DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
		})
		srv.Close()

		if rep.MirrorReachable {
			t.Fatalf("HTTP %d must NOT set MirrorReachable=true", wafCode)
		}
		if len(methods) != 2 || methods[0] != http.MethodHead || methods[1] != http.MethodGet {
			t.Fatalf("HTTP %d expected [HEAD GET] retry sequence, got %v", wafCode, methods)
		}
	}

	// 2. CDN that rejects HEAD with 403 but serves GET 200 succeeds cleanly.
	var headBlockedMethods []string
	srvHead403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headBlockedMethods = append(headBlockedMethods, r.Method)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srvHead403.Close()

	repOK := Run(context.Background(), Options{
		AppHome:        t.TempDir(),
		MirrorCheckURL: srvHead403.URL,
		HTTPClient:     srvHead403.Client(),
		OSOverride:     &winOS,
		ProxyOverride:  &direct,
		EnvAuditFn:     cleanAudit,
		FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
		DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
	})
	if !repOK.MirrorReachable || len(headBlockedMethods) != 2 {
		t.Fatalf("expected HEAD 403 -> GET 200 to succeed, MirrorReachable=%v methods=%v", repOK.MirrorReachable, headBlockedMethods)
	}

	// 3. Malformed Age header ("30, 60") conservatively skips clock-skew warning instead of emitting false skew.
	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	srvBadAge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", baseTime.Add(-20*time.Minute).Format(http.TimeFormat))
		w.Header().Set("Age", "1200, 1200")
		w.WriteHeader(http.StatusOK)
	}))
	defer srvBadAge.Close()

	probeRes, err := checkURLReachable(context.Background(), srvBadAge.Client(), srvBadAge.URL, func() time.Time { return baseTime })
	if err != nil {
		t.Fatalf("checkURLReachable: %v", err)
	}
	if skew := evaluateHTTPDateClockSkew(probeRes); skew.Checked || skew.Skewed {
		t.Fatalf("expected malformed Age header to conservatively skip clock-skew check, got %+v", skew)
	}
}
