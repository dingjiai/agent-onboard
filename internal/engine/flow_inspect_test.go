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
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"github.com/dingjiai/agent-onboard/internal/verify"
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
		Version:  "0.2.0-test",
		UI:       printer,
		Registry: agent.NewRegistry(&codex.Adapter{DetectAppFn: func(_ context.Context) (bool, string) { return true, "Microsoft Store (OpenAI.Codex_1.0)" }}, claude.New()),
		AppHome:  appHome,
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
					return `C:\node\node.exe`, "v22.14.0", true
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

	// Render both collapsed and expanded views and assert zero secret leak.
	eng.RenderDeviceSummary(summary, false)
	eng.RenderDeviceSummary(summary, true)
	rendered := out.String()
	if strings.Contains(rendered, secretKey) {
		t.Fatalf("RenderDeviceSummary leaked plaintext secret!")
	}
	for _, want := range []string{"设备环境检测（纯只读）", "Windows 11", "v22.14.0", "Codex App", "高级检测详情"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered output missing %q:\n%s", want, rendered)
		}
	}
}

type fakeThirdAgentAdapter struct{}

func (fakeThirdAgentAdapter) Meta() agent.Meta {
	return agent.Meta{
		ID:          "aider",
		DisplayName: "Aider CLI",
		ShortDesc:   "第三方测试助手",
		BinaryName:  "aider",
		Companion: &agent.CompanionMeta{
			ID:          "aider-desk",
			Name:        "Aider Desk",
			DisplayName: "Aider Desk（桌面端）",
			Description: "Aider 桌面端伴侣应用",
		},
	}
}

func (fakeThirdAgentAdapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return deps.ConfigHomeOverride, nil
}

func (fakeThirdAgentAdapter) Detect(_ context.Context, _ agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	return &agent.DetectResult{
		AgentID:        "aider",
		Installed:      true,
		Version:        "0.99.0",
		BinaryPath:     `C:\tools\aider.exe`,
		CompanionFound: true,
		CompanionPath:  `C:\Apps\AiderDesk.exe`,
		CheckItems: []detect.CheckItem{
			{Name: "Aider CLI", Status: detect.StatusPass, Detail: "ok"},
			{Name: "Aider Desk（桌面端）", Status: detect.StatusPass, Detail: "ok"},
		},
	}, nil
}

func (fakeThirdAgentAdapter) DetectCompanion(_ context.Context) (bool, string) {
	return true, `C:\Apps\AiderDesk.exe`
}

func (fakeThirdAgentAdapter) Install(context.Context, agent.RuntimeDeps, *agent.DetectResult, *state.State) error {
	return nil
}

func (fakeThirdAgentAdapter) Config(agent.RuntimeDeps) (config.Writer, error) { return nil, nil }
func (fakeThirdAgentAdapter) SelectModel([]string) (string, bool)             { return "model-x", false }
func (fakeThirdAgentAdapter) Verify(context.Context, agent.RuntimeDeps, *config.CurrentConfig) (*verify.ProbeResult, error) {
	return nil, nil
}
func (fakeThirdAgentAdapter) WrapUpHints(*agent.DetectResult, *config.WriteResult) agent.WrapUpInfo {
	return agent.WrapUpInfo{}
}

func TestInspectAndComponentsSupportDynamicThirdAgentCompanion(t *testing.T) {
	root := t.TempDir()
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mirrorSrv.Close()

	var out, errOut bytes.Buffer
	ok := true
	eng := &Engine{
		Version:    "0.5.0-test",
		UI:         ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		Registry:   agent.NewRegistry(fakeThirdAgentAdapter{}),
		AppHome:    filepath.Join(root, "app"),
		AgentHomes: map[string]string{"aider": filepath.Join(root, "aider")},
		HTTPClient: mirrorSrv.Client(),
		DetectOpts: &detect.Options{
			AppHome:        filepath.Join(root, "app"),
			TargetHome:     filepath.Join(root, "aider"),
			MirrorCheckURL: mirrorSrv.URL,
			HTTPClient:     mirrorSrv.Client(),
			OSOverride:     &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
			ProxyOverride:  &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "aider" {
					return `C:\tools\aider.exe`, "0.99.0", true
				}
				return "", "", false
			},
			FreeDiskFn: func(string) (uint64, error) { return 50 << 30, nil },
			EnvAuditFn: func(_, _ string) detect.EnvAudit {
				return detect.EnvAudit{System32InPath: true, AppHomeWritable: &ok, TargetHomeWritable: &ok}
			},
		},
	}

	summary, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice failed: %v", err)
	}
	wantKeys := []string{"os", "node", "aider_cli", "aider_desk", "config_key"}
	if len(summary.CoreItems) != len(wantKeys) {
		t.Fatalf("CoreItems len = %d, want %d: %+v", len(summary.CoreItems), len(wantKeys), summary.CoreItems)
	}
	for i, wk := range wantKeys {
		if summary.CoreItems[i].Key != wk {
			t.Fatalf("CoreItems[%d].Key = %q, want %q", i, summary.CoreItems[i].Key, wk)
		}
	}
	for _, adv := range summary.AdvancedItems {
		if adv.Name == "Aider CLI" || adv.Name == "Aider Desk（桌面端）" {
			t.Fatalf("expected core item %q to be deduplicated from AdvancedItems", adv.Name)
		}
	}

	comps := eng.ListInstallableComponents(context.Background())
	if len(comps) != 2 || comps[0].ID != "aider" || comps[1].ID != "aider-desk" || !comps[1].Installed || comps[1].Location != `C:\Apps\AiderDesk.exe` {
		t.Fatalf("unexpected ListInstallableComponents: %+v", comps)
	}
}

func TestInspectDeviceEnvStateAndVersions(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")

	// Seed managed portable Git version in state.json so Git Bash version resolves with zero subprocesses.
	st := state.New("0.2.0-test")
	st.Runtimes["git"] = &state.ManagedRuntime{
		Version:    "git version 2.56.1.windows.2",
		InstallDir: filepath.Join(appHome, "runtimes", "git"),
	}
	if err := state.Save(appHome, st); err != nil {
		t.Fatalf("save state: %v", err)
	}
	managedCodexBin := filepath.Join(appHome, "agents", "codex", "npm", "codex.cmd")
	managedGitBash := filepath.Join(appHome, "runtimes", "git", "bin", "bash.exe")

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

	var out, errOut bytes.Buffer
	ok := true
	eng := &Engine{
		Version:     "0.2.0-test",
		UI:          ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:     appHome,
		NpmRegistry: npmSrv.URL,
		HTTPClient:  npmSrv.Client(),
		Registry: agent.NewRegistry(
			&codex.Adapter{
				DetectAppFn: func(context.Context) (bool, string) {
					return true, "Microsoft Store (OpenAI.Codex_1.2.3.0_x64__2p2nqsd0c76g0)"
				},
			},
			&claude.Adapter{
				FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) {
					return managedGitBash, true
				},
			},
		),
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
					return `C:\node\node.exe`, "v22.15.0", true
				case "codex":
					// Managed Codex CLI with older version -> EnvStateOutdated
					return managedCodexBin, "0.114.0", true
				case "claude":
					// External non-managed Claude CLI with older version -> UpdateAvailable=true but EnvStateLatest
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

	var codexCLI, codexApp, claudeCLI *AgentClientStatus
	for ai := range summary.Agents {
		for ci := range summary.Agents[ai].Clients {
			cl := &summary.Agents[ai].Clients[ci]
			switch cl.ID {
			case "codex":
				codexCLI = cl
			case ComponentIDCodexApp:
				codexApp = cl
			case "claude":
				claudeCLI = cl
			}
		}
	}
	if codexCLI == nil || !codexCLI.Managed || !codexCLI.UpdateAvailable || codexCLI.LatestVersion != "0.115.0" || codexCLI.EnvState != EnvStateOutdated {
		t.Fatalf("expected managed outdated codex CLI, got %+v", codexCLI)
	}
	if codexApp == nil || codexApp.Version != "1.2.3.0" || codexApp.EnvState != EnvStateLatest {
		t.Fatalf("expected Codex App version 1.2.3.0 & latest, got %+v", codexApp)
	}
	if claudeCLI == nil || claudeCLI.Managed || !claudeCLI.UpdateAvailable || claudeCLI.LatestVersion != "2.5.0" || claudeCLI.EnvState != EnvStateLatest {
		t.Fatalf("expected external claude CLI to flag UpdateAvailable without EnvStateOutdated, got %+v", claudeCLI)
	}
	var gitDep *ClientDepStatus
	for i := range claudeCLI.Dependencies {
		if claudeCLI.Dependencies[i].ID == "git-bash" {
			gitDep = &claudeCLI.Dependencies[i]
		}
	}
	if gitDep == nil || !gitDep.Ready || gitDep.Version != "2.56.1" || gitDep.Detail != "2.56.1" {
		t.Fatalf("expected Git Bash version 2.56.1 from managed state, got %+v", gitDep)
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
		Registry:    agent.NewRegistry(codex.New(), claude.New()),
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

	summary, err := eng.InspectDevice(context.Background())
	if err != nil {
		t.Fatalf("InspectDevice EN failed: %v", err)
	}
	if summary.Locale != i18n.LocaleEN {
		t.Fatalf("summary.Locale = %q, want %q", summary.Locale, i18n.LocaleEN)
	}
	for _, it := range summary.AdvancedItems {
		if it.ID == detect.CheckIDOS || it.ID == detect.CheckIDNode || strings.HasPrefix(it.ID, "agent_cli:") || strings.HasPrefix(it.ID, "agent_companion:") {
			t.Fatalf("core item %+v leaked into AdvancedItems in EN mode", it)
		}
	}
	if len(summary.CoreItems) == 0 || summary.CoreItems[0].Label != "OS" {
		t.Fatalf("expected English OS core item label, got %+v", summary.CoreItems)
	}
	if _, err := os.Stat(appHome); !os.IsNotExist(err) {
		t.Fatalf("InspectDevice in EN mode must be strictly read-only, found %s", appHome)
	}
}
