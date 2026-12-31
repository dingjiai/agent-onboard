package launch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type spySkipConfigAdapter struct {
	agent.Adapter
	t           *testing.T
	detectCalls int
}

func (s *spySkipConfigAdapter) Detect(ctx context.Context, deps agent.RuntimeDeps, rep *detect.Report) (*agent.DetectResult, error) {
	s.detectCalls++
	if !deps.SkipConfigRead {
		s.t.Errorf("%s Detect called during launch with SkipConfigRead=false", s.Meta().ID)
	}
	if deps.ConfigHomeOverride != "" || deps.ConfigWriterOverride != nil {
		s.t.Errorf("%s Detect called during launch with config override attached", s.Meta().ID)
	}
	return s.Adapter.Detect(ctx, deps, rep)
}

type memPathStore struct{ val string }

func (m *memPathStore) Get() (string, error) { return m.val, nil }
func (m *memPathStore) Set(v string) error   { m.val = v; return nil }

func makeUnreadableConfigDir(t *testing.T, dir string, fileNames ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range fileNames {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLaunchWorkspaceSkipsConfigReadsAcrossAllAdapters(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_AGENT", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("OPENAI_BASE_URL", "")
	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")
	agyHome := filepath.Join(root, "antigravity")
	// Replace every assistant's config files with directories so any accidental read fails/misbehaves.
	makeUnreadableConfigDir(t, codexHome, "config.toml", "auth.json")
	makeUnreadableConfigDir(t, claudeHome, "settings.json", ".claude.json", ".credentials.json")
	makeUnreadableConfigDir(t, agyHome, "settings.json", ".agent-onboard.env")

	spyCodex := &spySkipConfigAdapter{Adapter: codex.NewCLI(), t: t}
	spyCodexApp := &spySkipConfigAdapter{Adapter: codex.NewApp(), t: t}
	spyClaude := &spySkipConfigAdapter{Adapter: claude.NewCLI(), t: t}
	spyAgy := &spySkipConfigAdapter{Adapter: antigravity.NewCLI(), t: t}

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	var launched []WorkspaceLaunchRequest
	r := &Runner{
		AppHome:  filepath.Join(root, "app"),
		TargetOS: "windows",
		Registry: agent.NewRegistry(spyCodex, spyCodexApp, spyClaude, spyAgy),
		AgentHomes: map[string]string{
			catalog.ComponentCodexCLI:       codexHome,
			catalog.ComponentCodexApp:       codexHome,
			catalog.ComponentClaudeCLI:      claudeHome,
			catalog.ComponentAntigravityCLI: agyHome,
		},
		ProxyOverride:    &direct,
		PathStore:        &memPathStore{},
		MachinePathStore: &memPathStore{},
		DesktopDirFn:     func() (string, error) { return filepath.Join(root, "Desktop"), nil },
		DetectOpts: &detect.Options{
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "codex" {
					return `C:\managed\codex.cmd`, "0.157.0", true
				}
				return "", "", false
			},
		},
		ProbeComponentFn: func(_ context.Context, id string) TargetProbe {
			if id == catalog.ComponentNode {
				return TargetProbe{Installed: true, Version: "v22.14.0", Location: `C:\managed\node.exe`}
			}
			return TargetProbe{}
		},
		LaunchWorkspaceFn: func(req WorkspaceLaunchRequest) error {
			launched = append(launched, req)
			return nil
		},
	}

	// 1. Explicit target launch (offline, all configs unreadable).
	if _, err := r.LaunchWorkspace(context.Background(), catalog.ComponentCodexCLI); err != nil {
		t.Fatalf("explicit LaunchWorkspace(codex-cli) failed: %v", err)
	}
	// 2. Auto-resolved target launch scans all 4 adapters (including codex-app) with SkipConfigRead=true.
	if _, err := r.LaunchWorkspace(context.Background(), ""); err != nil {
		t.Fatalf("auto LaunchWorkspace('') failed: %v", err)
	}
	if len(launched) != 2 {
		t.Fatalf("expected 2 workspace launches, got %d", len(launched))
	}
	for _, s := range []*spySkipConfigAdapter{spyCodex, spyCodexApp, spyClaude, spyAgy} {
		if s.detectCalls == 0 {
			t.Fatalf("expected %s Detect to be exercised", s.Meta().ID)
		}
	}

	// 3. Direct check that codex.AppAdapter.Detect respects SkipConfigRead=true against a valid configured home.
	validCodexHome := filepath.Join(root, "codex-valid")
	if err := os.MkdirAll(validCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(validCodexHome, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"tok"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	appCtrl, err := codex.NewApp().Detect(context.Background(), agent.RuntimeDeps{
		ConfigHomeOverride: validCodexHome,
		SkipConfigRead:     false,
	}, nil)
	if err != nil || appCtrl == nil || !appCtrl.Configured {
		t.Fatalf("control: expected codex AppAdapter.Detect(SkipConfigRead=false) Configured=true, got det=%+v err=%v", appCtrl, err)
	}
	appDet, err := codex.NewApp().Detect(context.Background(), agent.RuntimeDeps{
		ConfigHomeOverride: validCodexHome,
		SkipConfigRead:     true,
	}, nil)
	if err != nil || appDet == nil || appDet.Configured {
		t.Fatalf("expected codex AppAdapter.Detect(SkipConfigRead=true) to skip config, got det=%+v err=%v", appDet, err)
	}
}

func TestLaunchWorkspaceMissingOrOldRequiredDepReportsErrorWithoutAutoResume(t *testing.T) {
	root := t.TempDir()
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	nodeProbe := TargetProbe{}
	launchCount := 0

	r := &Runner{
		AppHome:          filepath.Join(root, "app"),
		TargetOS:         "windows",
		Registry:         agent.NewRegistry(codex.NewCLI()),
		ProxyOverride:    &direct,
		PathStore:        &memPathStore{},
		MachinePathStore: &memPathStore{},
		DesktopDirFn:     func() (string, error) { return filepath.Join(root, "Desktop"), nil },
		DetectOpts: &detect.Options{
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "codex" {
					return `C:\managed\codex.cmd`, "0.157.0", true
				}
				return "", "", false
			},
		},
		ProbeComponentFn: func(_ context.Context, id string) TargetProbe {
			if id == catalog.ComponentNode {
				return nodeProbe
			}
			return TargetProbe{}
		},
		LaunchWorkspaceFn: func(WorkspaceLaunchRequest) error {
			launchCount++
			return nil
		},
	}

	// 1. Missing required Node.js -> honest UserError, zero launch.
	_, err := r.LaunchWorkspace(context.Background(), catalog.ComponentCodexCLI)
	var ue *ui.UserError
	if !errors.As(err, &ue) || !strings.Contains(ue.Title+ue.Cause, "Node") {
		t.Fatalf("expected missing Node UserError, got %v", err)
	}
	if launchCount != 0 {
		t.Fatalf("expected 0 launches when Node is missing, got %d", launchCount)
	}

	// 2. Node.js below minimum version (codex-cli requires >= 18.0.0) -> honest UserError in both zh-CN and en, zero launch.
	prevLocale := i18n.Current()
	t.Cleanup(func() { i18n.Set(prevLocale) })
	nodeProbe = TargetProbe{Installed: true, Version: "v16.20.0", Location: `C:\old\node.exe`}
	i18n.Set(i18n.LocaleZHCN)
	_, err = r.LaunchWorkspace(context.Background(), catalog.ComponentCodexCLI)
	if !errors.As(err, &ue) || !strings.Contains(ue.Cause, "16.20.0") || !strings.Contains(ue.Cause, "低于 Codex CLI 要求的最低版本 18.0.0") {
		t.Fatalf("expected properly ordered ZH below-min Node UserError, got %v", err)
	}
	i18n.Set(i18n.LocaleEN)
	_, err = r.LaunchWorkspace(context.Background(), catalog.ComponentCodexCLI)
	if !errors.As(err, &ue) || !strings.Contains(ue.Cause, "16.20.0") || !strings.Contains(ue.Cause, "below the minimum 18.0.0 required by Codex CLI") {
		t.Fatalf("expected properly ordered EN below-min Node UserError, got %v", err)
	}
	i18n.Set(prevLocale)
	if launchCount != 0 {
		t.Fatalf("expected 0 launches when Node is too old, got %d", launchCount)
	}

	// 3. After dependency is satisfied, explicit user re-launch succeeds cleanly.
	nodeProbe = TargetProbe{Installed: true, Version: "v22.14.0", Location: `C:\new\node.exe`}
	if _, err := r.LaunchWorkspace(context.Background(), catalog.ComponentCodexCLI); err != nil {
		t.Fatalf("expected explicit re-launch to succeed after Node upgrade, got %v", err)
	}
	if launchCount != 1 {
		t.Fatalf("expected 1 launch after explicit retry, got %d", launchCount)
	}
}

func TestLaunchAntigravityInjectsRuntimeEnvWithoutLeakingToArgsOrGlobalEnv(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "")

	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")
	agyHome := filepath.Join(root, "antigravity")
	makeUnreadableConfigDir(t, codexHome, "config.toml")
	makeUnreadableConfigDir(t, claudeHome, "settings.json")
	if err := os.MkdirAll(agyHome, 0o700); err != nil {
		t.Fatal(err)
	}

	const secretKey = "fake-gemini-key-5c-isolated"
	const customURL = "https://relay.example.com/gemini-custom"
	if err := os.WriteFile(filepath.Join(agyHome, "settings.json"), []byte(`{"modelProvider":"gemini"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	envText := "export GEMINI_API_KEY=\"" + secretKey + "\"\nexport GOOGLE_GEMINI_BASE_URL=\"" + customURL + "\"\n"
	if err := os.WriteFile(filepath.Join(agyHome, ".agent-onboard.env"), []byte(envText), 0o600); err != nil {
		t.Fatal(err)
	}

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}
	var gotReq WorkspaceLaunchRequest
	r := &Runner{
		AppHome:  filepath.Join(root, "app"),
		TargetOS: "windows",
		Registry: agent.NewRegistry(codex.NewCLI(), claude.NewCLI(), antigravity.NewCLI()),
		AgentHomes: map[string]string{
			catalog.ComponentCodexCLI:       codexHome,
			catalog.ComponentClaudeCLI:      claudeHome,
			catalog.ComponentAntigravityCLI: agyHome,
		},
		ProxyOverride:    &direct,
		PathStore:        &memPathStore{},
		MachinePathStore: &memPathStore{},
		DesktopDirFn:     func() (string, error) { return filepath.Join(root, "Desktop"), nil },
		DetectOpts: &detect.Options{
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "agy" {
					return `C:\managed\agy.exe`, "1.0.0", true
				}
				return "", "", false
			},
		},
		LaunchWorkspaceFn: func(req WorkspaceLaunchRequest) error {
			gotReq = req
			return nil
		},
	}

	if _, err := r.LaunchWorkspace(context.Background(), catalog.ComponentAntigravityCLI); err != nil {
		t.Fatalf("LaunchWorkspace(antigravity-cli) failed: %v", err)
	}
	if gotReq.ExtraEnv["GEMINI_API_KEY"] != secretKey || gotReq.ExtraEnv["GOOGLE_GEMINI_BASE_URL"] != customURL {
		t.Fatalf("expected Antigravity child ExtraEnv populated, got %+v", gotReq.ExtraEnv)
	}
	if gotKey, ok := cmdutil.LookupEnv(gotReq.MergedEnv, "GEMINI_API_KEY"); !ok || gotKey != secretKey {
		t.Fatalf("expected GEMINI_API_KEY in MergedEnv, got (%q, %v)", gotKey, ok)
	}
	if strings.Contains(strings.Join(gotReq.Args, " "), secretKey) {
		t.Fatalf("secret leaked into launch Args: %v", gotReq.Args)
	}
	if os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("GOOGLE_GEMINI_BASE_URL") != "" {
		t.Fatal("launch mutated global process environment")
	}

	// Official login for Antigravity must NOT inject GEMINI_API_KEY / GOOGLE_GEMINI_BASE_URL.
	var loginEnv []string
	r.LoginExecFn = func(_ context.Context, _ string, _ []string, env []string) error {
		loginEnv = env
		return nil
	}
	if _, _, err := r.ExecOfficialLogin(context.Background(), antigravity.NewCLI(), &agent.DetectResult{Installed: true, Location: `C:\managed\agy.exe`}, []string{"login"}, false); err != nil {
		t.Fatalf("ExecOfficialLogin(antigravity-cli) failed: %v", err)
	}
	if _, exists := cmdutil.LookupEnv(loginEnv, "GEMINI_API_KEY"); exists {
		t.Fatal("ExecOfficialLogin must not inject GEMINI_API_KEY into login env")
	}
	if _, exists := cmdutil.LookupEnv(loginEnv, "GOOGLE_GEMINI_BASE_URL"); exists {
		t.Fatal("ExecOfficialLogin must not inject GOOGLE_GEMINI_BASE_URL into login env")
	}
}

func TestBuildWorkspaceEnvStripsInternalGUIWorkerVars(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_GUI_WORKER", "1")
	t.Setenv("AGENT_ONBOARD_GUI_POS", "100,200")
	t.Setenv("AGENT_ONBOARD_ORIG_EXE", `C:\bin\agent-onboard.exe`)

	r := &Runner{
		TargetOS:         "windows",
		PathStore:        &memPathStore{},
		MachinePathStore: &memPathStore{},
	}
	merged := r.BuildWorkspaceEnv(WorkspaceLaunchRequest{TargetOS: "windows"})
	for _, key := range []string{"AGENT_ONBOARD_GUI_WORKER", "AGENT_ONBOARD_GUI_POS", "AGENT_ONBOARD_ORIG_EXE"} {
		if val, ok := cmdutil.LookupEnv(merged, key); ok {
			t.Fatalf("BuildWorkspaceEnv leaked internal env %s=%q into child terminal", key, val)
		}
	}
}

func TestResolveExplicitAgentAndUnifiedAppLaunchDispatch(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_AGENT", "claude")
	if got := ResolveExplicitAgent("codex"); got != catalog.ComponentCodexCLI {
		t.Fatalf("ResolveExplicitAgent(flag) = %q, want %q", got, catalog.ComponentCodexCLI)
	}
	if got := ResolveExplicitAgent(""); got != catalog.ComponentClaudeCLI {
		t.Fatalf("ResolveExplicitAgent(env) = %q, want %q", got, catalog.ComponentClaudeCLI)
	}

	// Both explicit arg and AGENT_ONBOARD_AGENT for codex-app use ProbeComponentFn first.
	const storeLoc = "Microsoft Store (OpenAI.Codex_1.0.0.0_x64__abc)"
	var launched []string
	r := &Runner{
		AppHome:  t.TempDir(),
		TargetOS: "windows",
		Registry: agent.NewRegistry(codex.NewApp()),
		ProbeComponentFn: func(_ context.Context, id string) TargetProbe {
			if id == catalog.ComponentCodexApp {
				return TargetProbe{Installed: true, Location: storeLoc}
			}
			return TargetProbe{}
		},
		LaunchAppFn: func(_ context.Context, loc string) error {
			launched = append(launched, loc)
			return nil
		},
	}
	if target, err := r.LaunchWorkspace(context.Background(), catalog.ComponentCodexApp); err != nil || target != storeLoc {
		t.Fatalf("LaunchWorkspace(codex-app) = (%q, %v), want (%q, nil)", target, err, storeLoc)
	}
	t.Setenv("AGENT_ONBOARD_AGENT", catalog.ComponentCodexApp)
	if target, err := r.LaunchWorkspace(context.Background(), ""); err != nil || target != storeLoc {
		t.Fatalf("LaunchWorkspace(env=codex-app) = (%q, %v), want (%q, nil)", target, err, storeLoc)
	}
	if len(launched) != 2 {
		t.Fatalf("expected 2 app launches, got %d", len(launched))
	}
}
