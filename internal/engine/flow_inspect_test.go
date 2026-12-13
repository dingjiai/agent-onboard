package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestInspectDeviceReadOnlySixCoreItemsAndZeroSecretLeak(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	secretKey := "sk-inspect-super-secret-value-987654321"
	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   secretKey,
		Model:    "gpt-5-codex",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("seed codex config: %v", err)
	}

	var out, errOut bytes.Buffer
	printer := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	trueVal := true
	printer.ForceRichStyle = &trueVal

	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mirrorSrv.Close()

	eng := &Engine{
		Version: "0.2.0-test",
		UI:      printer,
		Registry: agent.NewRegistry(
			codex.NewCLI(),
			codex.NewApp(),
			claude.NewCLI(),
		),
		DetectAppxFn: func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			if opts.ExactName == catalog.AppxNameCodexApp {
				return detect.AppxPackageInfo{
					PackageFullName: "OpenAI.Codex_1.0.0.0_x64__abc",
					PackageName:     "OpenAI.Codex",
					ArchVersion:     "1.0.0.0",
				}, true
			}
			return detect.AppxPackageInfo{}, false
		},
		AppHome: appHome,
		AgentHomes: map[string]string{
			"codex":  codexHome,
			"claude": claudeHome,
		},
		HTTPClient: mirrorSrv.Client(),
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			TargetHome:     codexHome,
			MirrorCheckURL: mirrorSrv.URL,
			HTTPClient:     mirrorSrv.Client(),
			OSOverride: &detect.OSInfo{
				GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true,
			},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					return `C:\node\node.exe`, "v26.15.0", true
				case "codex":
					return `C:\npm\codex.cmd`, "0.25.0", true
				default:
					return "", "", false
				}
			},
			FreeDiskFn: func(_ string) (uint64, error) { return 50 << 30, nil },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				ok := true
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}

	summary, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice failed: %v", err)
	}

	// Strictly read-only: AppHome and ClaudeHome must NOT be created.
	if _, statErr := os.Stat(appHome); !os.IsNotExist(statErr) {
		t.Fatalf("InspectDevice mutated disk by creating AppHome: %v", statErr)
	}
	if _, statErr := os.Stat(claudeHome); !os.IsNotExist(statErr) {
		t.Fatalf("InspectDevice mutated disk by creating ClaudeHome: %v", statErr)
	}

	// Exactly 6 core items in deterministic order.
	wantKeys := []string{"os", "node", "codex_cli", "codex_app", "claude_cli", "config_key"}
	if len(summary.CoreItems) != len(wantKeys) {
		t.Fatalf("CoreItems len = %d, want %d: %+v", len(summary.CoreItems), len(wantKeys), summary.CoreItems)
	}
	for i, wk := range wantKeys {
		if summary.CoreItems[i].Key != wk {
			t.Fatalf("CoreItems[%d].Key = %q, want %q", i, summary.CoreItems[i].Key, wk)
		}
	}

	// Verify codex config & key presence, zero secret leak in JSON.
	rawJSON, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	if strings.Contains(string(rawJSON), secretKey) {
		t.Fatalf("DeviceSummary JSON leaked plaintext secret!")
	}
	if summary.CoreItems[5].Status != string(ui.StatusOK) || !strings.Contains(summary.CoreItems[5].Value, "Codex") {
		t.Fatalf("unexpected config_key item: %+v", summary.CoreItems[5])
	}

	appConfig := filepath.Join(root, "codex-app-only")
	eng.AgentHomes[catalog.ComponentCodexApp] = appConfig
	separate, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !separate.Targets[0].KeyConfigured || separate.Targets[1].KeyConfigured || separate.Targets[1].ConfigDir != appConfig {
		t.Fatal("a shared auth scope must not merge different configuration directories")
	}
	delete(eng.AgentHomes, catalog.ComponentCodexApp)

	summary, err = eng.InspectDeviceWithOptions(context.Background(), InspectOptions{Diagnostics: true})
	if err != nil || len(summary.AdvancedItems) == 0 {
		t.Fatalf("missing diagnostics: %v", err)
	}
	// Render both collapsed and expanded views and assert zero secret leak.
	eng.RenderDeviceSummary(summary, false)
	eng.RenderDeviceSummary(summary, true)
	rendered := out.String()
	if strings.Contains(rendered, secretKey) {
		t.Fatalf("RenderDeviceSummary leaked plaintext secret!")
	}
	for _, want := range []string{"设备环境检测（纯只读）", "Windows 11", "26.15.0", "Codex App", "高级检测详情"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered output missing %q:\n%s", want, rendered)
		}
	}
}

func TestInspectDeviceEnvStateAndFlatTargets(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")

	// Seed managed portable Git version in state.json so Git version resolves with zero subprocesses.
	st := state.New("0.2.0-test")
	st.Runtimes["git"] = &state.ManagedRuntime{
		ID:         "git",
		Version:    "2.56.1.2",
		InstallDir: filepath.Join(appHome, "runtimes", "git"),
	}
	if err := state.Save(appHome, st); err != nil {
		t.Fatalf("save state: %v", err)
	}
	managedCodexBin := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")
	managedGitBash := filepath.Join(appHome, "runtimes", "git", "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(managedGitBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedGitBash, []byte("fake-bash"), 0o755); err != nil {
		t.Fatal(err)
	}

	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/@openai/codex/latest":
			_, _ = w.Write([]byte(`{"version":"0.115.0"}`))
		case "/@anthropic-ai/claude-code/latest":
			_, _ = w.Write([]byte(`{"version":"2.5.0"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer npmSrv.Close()

	baseRT := npmSrv.Client().Transport
	isolatedClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != strings.TrimPrefix(npmSrv.URL, "http://") {
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       http.NoBody,
					Header:     make(http.Header),
					Request:    req,
				}, nil
			}
			return baseRT.RoundTrip(req)
		}),
	}

	var out, errOut bytes.Buffer
	ok := true
	eng := &Engine{
		Version:     "0.2.0-test",
		UI:          ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:     appHome,
		NpmRegistry: npmSrv.URL,
		HTTPClient:  isolatedClient,
		Registry: agent.NewRegistry(
			codex.NewCLI(),
			codex.NewApp(),
			claude.NewCLI(),
		),
		DetectAppxFn: func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			if opts.ExactName == catalog.AppxNameCodexApp {
				return detect.AppxPackageInfo{
					PackageFullName: "OpenAI.Codex_1.2.3.0_x64__2p2nqsd0c76g0",
					PackageName:     "OpenAI.Codex",
					ArchVersion:     "1.2.3.0",
				}, true
			}
			return detect.AppxPackageInfo{}, false
		},
		AgentHomes: map[string]string{
			"codex":  filepath.Join(root, "codex"),
			"claude": filepath.Join(root, "claude"),
		},
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			TargetHome:     filepath.Join(root, "codex"),
			MirrorCheckURL: npmSrv.URL,
			HTTPClient:     npmSrv.Client(),
			OSOverride:     &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
			ProxyOverride:  &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					return `C:\node\node.exe`, "v26.15.0", true
				case "codex":
					return managedCodexBin, "0.114.0", true
				case "claude":
					return `C:\global-npm\claude.cmd`, "2.1.0", true
				default:
					return "", "", false
				}
			},
			FreeDiskFn: func(string) (uint64, error) { return 50 << 30, nil },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}

	summary, err := eng.InspectDeviceWithOptions(context.Background(), InspectOptions{CheckUpdates: true})
	if err != nil {
		t.Fatalf("InspectDeviceWithOptions failed: %v", err)
	}

	byID := map[string]*TargetStatus{}
	for i := range summary.Targets {
		byID[summary.Targets[i].TargetID] = &summary.Targets[i]
	}

	codexCLI := byID[catalog.ComponentCodexCLI]
	codexApp := byID[catalog.ComponentCodexApp]
	claudeCLI := byID[catalog.ComponentClaudeCLI]

	if codexCLI == nil || !codexCLI.Managed || !codexCLI.UpdateAvailable || codexCLI.LatestVersion != "0.115.0" || codexCLI.EnvState != EnvStateOutdated || !codexCLI.CanLaunch {
		t.Fatalf("expected managed outdated codex-cli, got %+v", codexCLI)
	}
	if codexApp == nil || codexApp.Version != "1.2.3.0" || codexApp.EnvState != EnvStateLatest || !codexApp.CanLaunch {
		t.Fatalf("expected codex-app version 1.2.3.0 & latest, got %+v", codexApp)
	}
	if claudeCLI == nil || claudeCLI.Managed || !claudeCLI.UpdateAvailable || claudeCLI.LatestVersion != "2.5.0" || claudeCLI.EnvState != EnvStateOutdated || !claudeCLI.CanLaunch {
		t.Fatalf("expected outdated claude-cli with CanLaunch=true, got %+v", claudeCLI)
	}
	var gitRec *ComponentDepStatus
	for i := range claudeCLI.RecommendedDeps {
		if claudeCLI.RecommendedDeps[i].ID == catalog.ComponentGit {
			gitRec = &claudeCLI.RecommendedDeps[i]
		}
	}
	if gitRec == nil || !gitRec.Installed || !gitRec.Managed || gitRec.Version != "2.56.1.2" {
		t.Fatalf("expected managed Git in RecommendedDeps with version 2.56.1.2, got %+v", gitRec)
	}
}

func TestInspectDeviceEnglishLocaleDedupAndReadOnly(t *testing.T) {
	prev := i18n.Current()
	i18n.Set(i18n.LocaleEN)
	t.Cleanup(func() { i18n.Set(prev) })

	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mirrorSrv.Close()

	var out bytes.Buffer
	eng := &Engine{
		Version:     "0.2.0-test",
		AppHome:     appHome,
		NpmRegistry: mirrorSrv.URL,
		UI:          ui.NewPrinter(strings.NewReader(""), &out, &out),
		Registry: agent.NewRegistry(
			codex.NewCLI(),
			codex.NewApp(),
			claude.NewCLI(),
		),
		DetectAppxFn: func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		},
		AgentHomes: map[string]string{
			"codex":  codexHome,
			"claude": claudeHome,
		},
		DetectOpts: &detect.Options{
			OSOverride:    &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
			ProxyOverride: &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true},
			EnvAuditFn:    func(_, _ string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			FreeDiskFn:    func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return filepath.Join(root, "node.exe"), "v22.14.0", true
				}
				return "", "", false
			},
		},
	}

	summary, err := eng.InspectDeviceWithOptions(context.Background(), InspectOptions{Diagnostics: true})
	if err != nil {
		t.Fatalf("InspectDevice EN failed: %v", err)
	}
	if summary.Locale != i18n.LocaleEN {
		t.Fatalf("summary.Locale = %q, want %q", summary.Locale, i18n.LocaleEN)
	}
	for _, it := range summary.AdvancedItems {
		if it.ID == detect.CheckIDOS || it.ID == detect.CheckIDNode {
			t.Fatalf("core item %q leaked into AdvancedItems in EN mode", it.ID)
		}
	}
	if _, err := os.Stat(appHome); !os.IsNotExist(err) {
		t.Fatalf("expected zero disk writes during InspectDevice in EN mode")
	}
}
