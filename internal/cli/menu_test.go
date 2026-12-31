package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/antigravity"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestModularMenuSelfConfigureSkipPrintsPathWithoutWriting(t *testing.T) {
	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	// Citizen account submenu -> [2] Third-Party API Key -> [2] Manual skip -> [0] Back
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("2\n2\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if readErr, err := runCitizenAccountMenu(context.Background(), eng, catalog.ComponentCodexCLI, "Codex CLI"); readErr != nil || err != nil {
		t.Fatalf("runCitizenAccountMenu manual skip failed: readErr=%v err=%v", readErr, err)
	}

	if _, err := os.Stat(codexHome); !os.IsNotExist(err) {
		t.Fatalf("self-configure skip must not create codexHome: %v", err)
	}
	got := out.String()
	for _, want := range []string{"自行配置（跳过）", "已跳过自动配置", "离线原样安全写入", "登录认证", "verify --target codex-cli", filepath.Join(codexHome, "config.toml")} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in output:\n%s", want, got)
		}
	}
	if strings.Contains(got, "[4] 账号配置") {
		t.Fatalf("PrintManualConfigPaths must not reference retired [4] 账号配置:\n%s", got)
	}
}

func TestWorkspaceSubcommandRemovedAndPostInstallConfigureHints(t *testing.T) {
	// 1. Removed `workspace` subcommand and its help topic must be rejected.
	if _, err := Parse([]string{"workspace", "--target", "codex-cli"}); err == nil {
		t.Fatal("expected `workspace` subcommand to be rejected")
	}
	if _, err := Parse([]string{"help", "workspace"}); err == nil {
		t.Fatal("expected `help workspace` to be rejected")
	}

	// 2. Post-install PATH / Start-menu hints across Windows, macOS, and Linux.
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	macOS := detect.OSInfo{GOOS: "darwin", GOARCH: "arm64"}
	linuxOS := detect.OSInfo{GOOS: "linux", GOARCH: "amd64"}

	checkInstallHint := func(name string, osInfo detect.OSInfo, env map[string]string, targetID string, setupFn func(*engine.Engine), wantParts []string, forbidParts []string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
				e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
				e.DetectOpts = &detect.Options{OSOverride: &osInfo}
				e.LookupEnvFn = func(k string) string { return env[k] }
				if setupFn != nil {
					setupFn(e)
				}
			})
			printPostInstallHint(eng, targetID)
			got := out.String()
			for _, w := range wantParts {
				if !strings.Contains(got, w) {
					t.Fatalf("expected %q in output:\n%s", w, got)
				}
			}
			for _, f := range forbidParts {
				if strings.Contains(got, f) {
					t.Fatalf("unexpected %q in output:\n%s", f, got)
				}
			}
		})
	}

	checkInstallHint("windows codex-cli", win11, nil, catalog.ComponentCodexCLI, nil, []string{"PATH", "codex"}, []string{"source"})
	checkInstallHint("windows codex-app", win11, nil, catalog.ComponentCodexApp, nil, []string{"开始菜单", "Codex App"}, []string{"PATH", "source"})
	checkInstallHint("darwin codex-app", macOS, nil, catalog.ComponentCodexApp, nil, []string{"Spotlight", "Codex App"}, []string{"开始菜单", "PATH", "source"})
	checkInstallHint("darwin claude-cli", macOS, nil, catalog.ComponentClaudeCLI, nil, []string{"source ~/.zshrc", "claude"}, []string{"CLAUDE_CODE_GIT_BASH_PATH"})
	checkInstallHint("linux bash agy", linuxOS, map[string]string{"SHELL": "/bin/bash"}, catalog.ComponentAntigravityCLI, nil, []string{"source ~/.bashrc", "agy"}, nil)
	checkInstallHint("linux zsh agy", linuxOS, map[string]string{"SHELL": "/usr/bin/zsh"}, catalog.ComponentAntigravityCLI, nil, []string{"source ~/.zshrc", "agy"}, nil)

	// 3. Windows Claude + managed PortableGit-only emits CLAUDE_CODE_GIT_BASH_PATH hint;
	//    suppressed when CLAUDE_CODE_GIT_BASH_PATH is set or standard system Git exists.
	checkInstallHint("windows claude managed portable git hint", win11, map[string]string{}, catalog.ComponentClaudeCLI, func(e *engine.Engine) {
		bash := install.GitBashPath(e.AppHome)
		if err := os.MkdirAll(filepath.Dir(bash), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bash, []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}, []string{"CLAUDE_CODE_GIT_BASH_PATH", "agent-onboard gui"}, nil)

	checkInstallHint("windows claude suppresses git bash hint when env set", win11, map[string]string{
		"CLAUDE_CODE_GIT_BASH_PATH": `C:\Custom\bash.exe`,
	}, catalog.ComponentClaudeCLI, func(e *engine.Engine) {
		bash := install.GitBashPath(e.AppHome)
		_ = os.MkdirAll(filepath.Dir(bash), 0o755)
		_ = os.WriteFile(bash, []byte("fake"), 0o644)
	}, []string{"claude"}, []string{"CLAUDE_CODE_GIT_BASH_PATH"})

	sysRoot := t.TempDir()
	sysBash := filepath.Join(sysRoot, "Git", "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(sysBash), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sysBash, []byte("sys"), 0o644); err != nil {
		t.Fatal(err)
	}
	checkInstallHint("windows claude suppresses git bash hint when system git exists", win11, map[string]string{
		"ProgramFiles": sysRoot,
	}, catalog.ComponentClaudeCLI, func(e *engine.Engine) {
		bash := install.GitBashPath(e.AppHome)
		_ = os.MkdirAll(filepath.Dir(bash), 0o755)
		_ = os.WriteFile(bash, []byte("fake"), 0o644)
	}, []string{"claude"}, []string{"CLAUDE_CODE_GIT_BASH_PATH"})

	aposAppHome := filepath.Join(t.TempDir(), "O\u2019'Brien", "agent-onboard")
	aposBash := install.GitBashPath(aposAppHome)
	wantBashEsc := strings.ReplaceAll(strings.ReplaceAll(aposBash, "\u2019", "\u2019\u2019"), "'", "''")
	checkInstallHint("windows claude escapes single quotes in PowerShell git bash hint", win11, map[string]string{}, catalog.ComponentClaudeCLI, func(e *engine.Engine) {
		e.AppHome = aposAppHome
		if err := os.MkdirAll(filepath.Dir(aposBash), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(aposBash, []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}, []string{"$env:CLAUDE_CODE_GIT_BASH_PATH = '" + wantBashEsc + "'"}, nil)

	// 4. Antigravity CLI third-party API Key post-configure hint confirms native config.json
	//    on both Windows and Unix, and stays silent when unconfigured.
	for _, tc := range []struct {
		name     string
		osInfo   detect.OSInfo
		writeKey bool
		want     []string
		forbid   []string
	}{
		{
			name:     "windows agy api key hint",
			osInfo:   win11,
			writeKey: true,
			want:     []string{"~/.gemini/config/config.json", "agy", "1.2.15"},
			forbid:   []string{"GEMINI_API_KEY", ".agent-onboard.env", "source ~/.gemini"},
		},
		{
			name:     "linux agy api key hint",
			osInfo:   linuxOS,
			writeKey: true,
			want:     []string{"~/.gemini/config/config.json", "agy", "1.2.15"},
			forbid:   []string{"GEMINI_API_KEY", ".agent-onboard.env", "source ~/.gemini"},
		},
		{
			name:     "linux agy unconfigured stays silent",
			osInfo:   linuxOS,
			writeKey: false,
			forbid:   []string{"config.json", "GEMINI_API_KEY", ".agent-onboard.env"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			agyHome := filepath.Join(t.TempDir(), "agy")
			eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
				e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
				e.Registry = agent.NewRegistry(antigravity.NewCLI())
				e.SetAgentHome(catalog.ComponentAntigravityCLI, agyHome)
				e.DetectOpts = &detect.Options{OSOverride: &tc.osInfo}
				e.LookupEnvFn = func(string) string { return "" }
			})
			if tc.writeKey {
				if _, err := antigravity.NewWriter(agyHome).Write(config.WriteOptions{
					BaseURL: "https://generativelanguage.googleapis.com",
					APIKey:  "AIzaSyTestHintKey123456789",
				}); err != nil {
					t.Fatal(err)
				}
			}
			printPostConfigureHintIfNeeded(eng, catalog.ComponentAntigravityCLI)
			got := out.String()
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Fatalf("expected %q in output:\n%s", w, got)
				}
			}
			for _, f := range tc.forbid {
				if strings.Contains(got, f) {
					t.Fatalf("unexpected %q in output:\n%s", f, got)
				}
			}
		})
	}
}

func TestBatch3MenuQuitSupportsQ(t *testing.T) {
	for _, input := range []string{"q\n", "Q\n", "quit\n"} {
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(input), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "0.2.0-test"
			e.UI = p
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := runModularMenu(context.Background(), eng); err != nil {
			t.Fatalf("runModularMenu(%q) returned error: %v", input, err)
		}
	}
}

func TestQuickMenuReturnZeroDoesNotConsumeInvalidAttemptsAndPrintsHint(t *testing.T) {
	homeRoot := t.TempDir()
	codexHome := filepath.Join(homeRoot, "codex")
	claudeHome := filepath.Join(homeRoot, "claude")
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: "https://api.example.com/v1",
		APIKey:  "sk-menu-return-codex-123456",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := claude.NewClaudeWriter(claudeHome).Write(config.WriteOptions{
		BaseURL: "https://api.anthropic.example.com",
		APIKey:  "sk-menu-return-claude-123456",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatal(err)
	}

	// Return from citizen [1] 4 times, trigger one invalid input ('8'), then exit via '0'.
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("1\n0\n1\n0\n1\n0\n1\n0\n8\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }
	eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.3.0-test"
		e.UI = p
		e.Registry = agent.NewRegistry(codex.NewCLI(), claude.NewCLI())
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if err := RunInteractiveMenu(context.Background(), eng); err != nil {
		t.Fatalf("RunInteractiveMenu failed: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "多次输入无效") {
		t.Fatalf("returning [0] from submenu must NOT consume invalidAttempts:\n%s", got)
	}
	if !strings.Contains(got, "无效选项") {
		t.Fatalf("expected invalid option warning on '8':\n%s", got)
	}
	if !strings.Contains(got, "已返回主菜单（1 Codex CLI · 2 Claude Code CLI · 0 退出）。") {
		t.Fatalf("expected concise return reminder line:\n%s", got)
	}
	if !strings.Contains(got, "已退出。") {
		t.Fatalf("expected clean exit after [0]:\n%s", got)
	}
}

func TestModularMenuMultiAgentVerifyClaude(t *testing.T) {
	codexSecret := "sk-multi-codex-secret-99998888"
	claudeSecret := "sk-ant-multi-claude-secret-77776666"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_menu","type":"message","content":[{"type":"text","text":"Claude快捷验活成功"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  codexSecret,
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := claude.NewClaudeWriter(claudeHome).Write(config.WriteOptions{
		BaseURL: srv.URL,
		APIKey:  claudeSecret,
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatal(err)
	}

	// Citizen account submenu for Claude -> [3] Test Connection -> [1] Test Saved Config -> [0] Back
	var outMenu, errMenu bytes.Buffer
	pMenu := ui.NewPrinter(strings.NewReader("3\n1\n0\n"), &outMenu, &errMenu)
	pMenu.IsTTYFunc = func() bool { return true }
	engMenu := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.3.0-test"
		e.UI = pMenu
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "codex" || name == "claude" {
					return "/bin/" + name, "1.0.0", true
				}
				return "", "", false
			},
		}
	})
	if readErr, err := runCitizenAccountMenu(context.Background(), engMenu, catalog.ComponentClaudeCLI, "Claude Code"); readErr != nil || err != nil {
		t.Fatalf("multi-agent citizen account menu verify claude failed: readErr=%v err=%v", readErr, err)
	}
	menuOut := outMenu.String()
	for _, want := range []string{
		"← Claude Code CLI · 登录认证",
		"检测当前已保存配置",
		"Claude快捷验活成功",
	} {
		if !strings.Contains(menuOut, want) {
			t.Fatalf("expected %q in account menu output:\n%s", want, menuOut)
		}
	}
}

func TestRunInteractiveMenuVerifyUpdateAndExit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_menu","object":"response","output_text":"菜单验活通过"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	codexHome := t.TempDir()
	w := codex.NewCodexWriter(codexHome)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-menu-secret-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	// Citizen account submenu -> [3] Test Connection -> [1] Test Saved Config -> [0] Back
	var out1, errOut1 bytes.Buffer
	p1 := ui.NewPrinter(strings.NewReader("3\n1\n0\n"), &out1, &errOut1)
	p1.IsTTYFunc = func() bool { return true }
	eng1 := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p1
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if readErr, err := runCitizenAccountMenu(context.Background(), eng1, catalog.ComponentCodexCLI, "Codex CLI"); readErr != nil || err != nil {
		t.Fatalf("runCitizenAccountMenu [3] (verify) failed: readErr=%v err=%v", readErr, err)
	}
	if !strings.Contains(out1.String(), "菜单验活通过") {
		t.Fatalf("unexpected account menu [3] output:\n%s", out1.String())
	}

	// [0] Exit cleanly
	var out0, errOut0 bytes.Buffer
	p0 := ui.NewPrinter(strings.NewReader("0\n"), &out0, &errOut0)
	p0.IsTTYFunc = func() bool { return true }
	eng0 := newIsolatedCLIEngine(t, func(e *engine.Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p0
		e.SetAgentHome("codex", codexHome)
		e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
			return detect.AppxPackageInfo{}, false
		}
		e.DetectOpts = &detect.Options{
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})
	if err := RunInteractiveMenu(context.Background(), eng0); err != nil {
		t.Fatalf("quick menu choice 0 failed: %v", err)
	}
	if !strings.Contains(out0.String(), "已退出") {
		t.Fatalf("unexpected menu choice 0 output:\n%s", out0.String())
	}
}

type menuTransport func(*http.Request) (*http.Response, error)

func (transport menuTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestCitizenUpgradeManualTakeoverAndStore(t *testing.T) {
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	t.Run("external non-npm updates warn manual upgrade without offering auto-update", func(t *testing.T) {
		summary := &engine.DeviceSummary{
			Components: map[string]inspect.ComponentStatus{
				catalog.ComponentAntigravityCLI: {ID: catalog.ComponentAntigravityCLI, Name: "Antigravity CLI", Driver: string(catalog.DriverAntigravity), Installed: true, Managed: false, Version: "1.0.0", LatestVersion: "2.0.0", UpdateAvailable: true},
				catalog.ComponentGit:            {ID: catalog.ComponentGit, Name: "Git", Driver: string(catalog.DriverPortableZip), Installed: true, Managed: false, Version: "2.30.0", LatestVersion: catalog.PinnedGitVersion, UpdateAvailable: true},
				catalog.ComponentPwsh:           {ID: catalog.ComponentPwsh, Name: "PowerShell 7", Driver: string(catalog.DriverPortableZip), Installed: true, Managed: false, Version: "7.0.0", LatestVersion: catalog.PinnedPwshVersion, UpdateAvailable: true},
			},
		}
		tg := engine.TargetStatus{
			TargetID:        catalog.ComponentAntigravityCLI,
			DisplayName:     "Antigravity CLI",
			Installed:       true,
			Managed:         false,
			CanLaunch:       true,
			Version:         "1.0.0",
			LatestVersion:   "2.0.0",
			UpdateAvailable: true,
			RecommendedDeps: []inspect.ComponentDepStatus{
				{ID: catalog.ComponentGit, Name: "Git", Installed: true, Managed: false, Version: "2.30.0", LatestVersion: catalog.PinnedGitVersion, UpdateAvailable: true},
				{ID: catalog.ComponentPwsh, Name: "PowerShell 7", Installed: true, Managed: false, Version: "7.0.0", LatestVersion: catalog.PinnedPwshVersion, UpdateAvailable: true},
			},
		}
		primary := evaluateCitizenPrimary(summary, tg)
		if primary.mode != primaryManualOnly || len(primary.autoUpdateIDs) != 0 || len(primary.manualNotices) != 1 || !strings.Contains(primary.manualNotices[0], "原安装方式") {
			t.Fatalf("expected primaryManualOnly for external Antigravity CLI, got %+v", primary)
		}
		rec := evaluateCitizenRec(summary, tg)
		if rec.mode != recManualOnly || len(rec.targetIDs) != 0 || len(rec.manualNotices) != 2 {
			t.Fatalf("expected recManualOnly for external Git/Pwsh, got %+v", rec)
		}
	})

	t.Run("external npm takeover labels switchable and confirms against displayed copy", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/@openai/codex/latest" {
				_, _ = w.Write([]byte(`{"version":"0.200.0"}`))
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		summary := &engine.DeviceSummary{
			Components: map[string]inspect.ComponentStatus{
				catalog.ComponentCodexCLI: {ID: catalog.ComponentCodexCLI, Name: "Codex CLI", Driver: string(catalog.DriverNpm), Installed: true, Managed: false, Location: "A/codex.cmd", Version: "0.100.0", LatestVersion: "0.200.0", UpdateAvailable: true},
				catalog.ComponentNode:     {ID: catalog.ComponentNode, Name: "Node.js", Driver: string(catalog.DriverPortableZip), Installed: true, Managed: true, Version: "26.15.0", ConfirmedLatest: true},
			},
		}
		tg := engine.TargetStatus{
			TargetID:        catalog.ComponentCodexCLI,
			DisplayName:     "Codex CLI",
			Installed:       true,
			Managed:         false,
			CanLaunch:       true,
			Version:         "0.100.0",
			LatestVersion:   "0.200.0",
			UpdateAvailable: true,
			RequiredDeps: []inspect.ComponentDepStatus{
				{ID: catalog.ComponentNode, Name: "Node.js", Installed: true, Managed: true, MeetsMin: true, Version: "26.15.0", ConfirmedLatest: true},
			},
		}
		act := evaluateCitizenPrimary(summary, tg)
		if act.mode != primaryUpdate || act.item.Title != "另装托管版并切换" || act.item.Badge != "可切换托管版" {
			t.Fatalf("external-only npm takeover must be labeled switchable, got %+v", act)
		}

		for _, answer := range []string{"n", "y"} {
			var output bytes.Buffer
			var preflight atomic.Int32
			eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
				e.Version = "0.2.0-dev"
				e.Registry = agent.NewRegistry(codex.NewCLI())
				e.UI = ui.NewPrinter(strings.NewReader(answer+"\n"), &output, &output)
				e.UI.IsTTYFunc = func() bool { return true }
				e.HTTPClient, e.NpmRegistry = srv.Client(), srv.URL
				e.DetectOpts = &detect.Options{
					OSOverride: &win11, MirrorCheckURL: srv.URL, HTTPClient: srv.Client(),
					FreeDiskFn: func(string) (uint64, error) { return 20 << 30, nil },
					LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
						if name == "codex" {
							preflight.Add(1)
							return "B/codex.cmd", "0.100.0", true
						}
						return "", "", false
					},
				}
			})
			readErr, err := execCitizenPrimary(context.Background(), eng, summary, tg, act)
			if readErr != nil || !strings.Contains(output.String(), "另装托管版") {
				t.Fatalf("confirmation not reached: %v %v %s", readErr, err, output.String())
			}
			if answer == "n" && (err != nil || preflight.Load() != 0) {
				t.Fatalf("cancelled takeover entered preflight: %v", err)
			}
			if answer == "y" && (err == nil || !strings.Contains(err.Error(), "组件状态已变化")) {
				t.Fatalf("expected copy change before dependency processing, got %v", err)
			}
		}
	})

	t.Run("codex-app store update executes StoreAppInstallerFn via citizen primary", func(t *testing.T) {
		var order []string
		var out bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.1.0"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &out)
			e.Registry = agent.NewRegistry(codex.NewApp())
			e.DetectOpts = &detect.Options{OSOverride: &win11}
			e.StoreAppInstallerFn = func(_ context.Context, id string) (string, string, error) {
				order = append(order, "store:"+id)
				return "msstore", "updated", nil
			}
		})
		summary := &engine.DeviceSummary{
			Components: map[string]inspect.ComponentStatus{
				catalog.ComponentCodexApp: {ID: catalog.ComponentCodexApp, Name: "Codex App", Driver: string(catalog.DriverMSStore), Installed: true, Version: "1.0.0.0", LatestVersion: "26.1209.2770.0", UpdateAvailable: true},
			},
		}
		tg := engine.TargetStatus{
			TargetID:        catalog.ComponentCodexApp,
			DisplayName:     "Codex App",
			Installed:       true,
			CanLaunch:       true,
			Version:         "1.0.0.0",
			LatestVersion:   "26.1209.2770.0",
			UpdateAvailable: true,
		}
		act := evaluateCitizenPrimary(summary, tg)
		if act.mode != primaryUpdate || !reflect.DeepEqual(act.autoUpdateIDs, []string{catalog.ComponentCodexApp}) {
			t.Fatalf("expected primaryUpdate for codex-app, got %+v", act)
		}
		if readErr, err := execCitizenPrimary(context.Background(), eng, summary, tg, act); readErr != nil || err != nil || !reflect.DeepEqual(order, []string{"store:codex-app"}) {
			t.Fatalf("store update failed: readErr=%v err=%v order=%v out:\n%s", readErr, err, order, out.String())
		}
	})
}

func TestCitizenHomeOverviewOrderingAndAuthBadges(t *testing.T) {
	boolPtr := func(v bool) *bool { return &v }
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	t.Run("zero installed hides overview body and lists 4 citizens in GUI order", func(t *testing.T) {
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(false)
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "0.2.20"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI(), antigravity.NewCLI())
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu failed: %v", err)
		}
		got := out.String()
		if strings.Contains(got, "尚未安装") {
			t.Fatalf("empty home overview must not show redundant empty text:\n%s", got)
		}
		for _, want := range []string{
			"agent-onboard v0.2.20",
			"[1] Codex App",
			"[2] Codex CLI",
			"[3] Claude Code",
			"[4] Antigravity CLI",
			"[未安装]",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected %q in zero-installed home output:\n%s", want, got)
			}
		}
		// GUI order: Codex App before Codex CLI before Claude Code before Antigravity CLI.
		iApp := strings.Index(got, "[1] Codex App")
		iCLI := strings.Index(got, "[2] Codex CLI")
		iClaude := strings.Index(got, "[3] Claude Code")
		iAgy := strings.Index(got, "[4] Antigravity CLI")
		if !(iApp >= 0 && iApp < iCLI && iCLI < iClaude && iClaude < iAgy) {
			t.Fatalf("unexpected citizen ordering:\n%s", got)
		}
	})

	t.Run("missing required dep counts as uninstalled; ready citizens show green checks and auth badges without trailing dot", func(t *testing.T) {
		root := t.TempDir()
		codexHome := filepath.Join(root, "codex")
		claudeHome := filepath.Join(root, "claude")
		agyHome := filepath.Join(root, "agy")

		// Seed Codex API Key + Official OAuth token (both ready).
		if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
			BaseURL: "https://api.example.com/v1",
			APIKey:  "sk-home-codex-secret-123456",
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"sk-home-codex-secret-123456","tokens":{"access_token":"tok-123"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.2.20"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI(), codex.NewApp(), claude.NewCLI(), antigravity.NewCLI())
			e.SetAgentHome("codex", codexHome)
			e.SetAgentHome("claude", claudeHome)
			e.SetAgentHome("antigravity-cli", agyHome)
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			// Node is 20.0.0: satisfies Codex CLI (>=18) but FAILS Claude Code (>=22)!
			// Antigravity CLI requires no Node and has no auth configured.
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					switch name {
					case "node":
						return `C:\node\node.exe`, "20.0.0", true
					case "codex":
						return `C:\npm\codex.cmd`, "0.114.0", true
					case "claude":
						return `C:\npm\claude.cmd`, "2.1.76", true
					case "agy":
						return `C:\agy\agy.exe`, "0.1.0", true
					}
					return "", "", false
				},
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu failed: %v", err)
		}
		got := out.String()
		// Codex CLI is ready (Node 20 >= 18) with both API Key and Official Login, rendered uniformly in dim with left bar.
		for _, want := range []string{"\x1b[2m| ✓ Codex CLI", "✓ API Key  ✓ 官方登录", "v0.114.0", "\x1b[2m| ✓ Antigravity CLI", "v0.1.0"} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected %q in home output:\n%q", want, got)
			}
		}
		// Claude Code lacks Node >= 22 -> must NOT appear in overview (no v2.1.76) and must show [未安装].
		if strings.Contains(got, "v2.1.76") {
			t.Fatalf("citizen missing required dep min version must not appear in overview:\n%s", got)
		}
		// Antigravity CLI has no auth -> its overview line must not end with "·".
		for _, line := range strings.Split(got, "\n") {
			if strings.Contains(line, "Antigravity CLI") && strings.Contains(line, "v0.1.0") {
				if strings.Contains(line, "·") {
					t.Fatalf("unconfigured overview line must not contain separator dot: %q", line)
				}
			}
			if strings.Contains(line, "[3]") && strings.Contains(line, "Claude Code") {
				if !strings.Contains(line, "[未安装]") {
					t.Fatalf("Claude Code missing Node >=22 must show [未安装]: %q", line)
				}
			}
		}
	})
}

func TestCitizenLevel2MenuStatesAndRecommendedDepDelta(t *testing.T) {
	const clearSeq = "\x1b[3J\x1b[2J\x1b[H"
	const dim = "\x1b[2m"
	const green = "\x1b[1;32m"
	boolPtr := func(v bool) *bool { return &v }
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("level-2 shows arrow header, [1] switches install/update/muted, [2] installs only missing recs or mutes when latest", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/@openai/codex/latest":
				_, _ = w.Write([]byte(`{"version":"0.200.0"}`))
			case "/node/index.json":
				_, _ = w.Write([]byte(`[{"version":"v26.15.0","lts":"Krypton","files":["win-x64-zip","win-arm64-zip","osx-arm64-tar","osx-x64-tar","linux-x64","linux-arm64"]}]`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		mockClient := &http.Client{Transport: menuTransport(func(req *http.Request) (*http.Response, error) {
			if strings.HasPrefix(req.URL.String(), srv.URL) {
				return srv.Client().Transport.RoundTrip(req)
			}
			if strings.Contains(req.URL.Host, "displaycatalog") {
				body := `{"Products":[{"DisplaySkuAvailabilities":[{"Sku":{"Properties":{"Packages":[{"PackageFullName":"Microsoft.WindowsTerminal_1.22.0.0_x64__8wekyb3d8bbwe"}]}}}]}]}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			}
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: req}, nil
		})}

		// 1) Ready & outdated (codex 0.100.0 -> 0.200.0), 1 of 3 rec deps installed (git installed, pwsh & wt missing).
		// Flow: Home [1] Codex CLI -> Level-2 [0] Back -> Home [0] Exit.
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("1\n0\n0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)
		p.ForceClearScreen = boolPtr(true)

		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.2.20"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.HTTPClient = mockClient
			e.NpmRegistry = srv.URL
			e.NodeMirrorBase = srv.URL + "/node"
			e.ProxyOverride = &direct
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				switch id {
				case catalog.ComponentCodexCLI:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "0.100.0", Location: `C:\managed\codex.cmd`}, true
				case catalog.ComponentNode:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "26.15.0", Location: `C:\managed\node.exe`}, true
				case catalog.ComponentGit:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: catalog.PinnedGitVersion, Location: `C:\managed\git.exe`}, true
				default:
					return engine.ComponentProbeResult{ID: id, Installed: false}, true
				}
			}
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu level-2 outdated flow failed: %v", err)
		}
		got := out.String()
		if !strings.HasPrefix(got, clearSeq) {
			t.Fatalf("expected output to start with clear screen sequence")
		}
		if strings.HasPrefix(strings.TrimPrefix(got, clearSeq), "\n") {
			t.Fatalf("expected flush top render after clear")
		}
		for _, want := range []string{
			"← Codex CLI",
			dim + "| 主程序",
			"⚠ v0.100.0 → v0.200.0",
			green + "[1]",
			"一键更新",
			"安装推荐依赖",
			"补装 PowerShell 7、Windows Terminal",
			"返回主菜单",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected %q in level-2 menu output:\n%q", want, got)
			}
		}
		// Must not re-suggest already-installed Git in the install description.
		if strings.Contains(got, "补装 Git") {
			t.Fatalf("must only install missing recommended deps, not already-installed Git:\n%s", got)
		}
		// Returning [0] from level-2 must go straight back to main menu without extra pause prompt.
		if strings.Contains(got, "返回主菜单...") {
			t.Fatalf("returning [0] from level-2 must not pause:\n%s", got)
		}

		// 2) All installed & latest -> both [1] and [2] rendered in dim/muted tier with [已最新].
		var outLatest, errLatest bytes.Buffer
		pLatest := ui.NewPrinter(strings.NewReader("1\n0\n0\n"), &outLatest, &errLatest)
		pLatest.IsTTYFunc = func() bool { return true }
		pLatest.ForceRichStyle = boolPtr(true)
		engLatest := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.2.20"
			e.UI = pLatest
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.HTTPClient = mockClient
			e.NpmRegistry = srv.URL
			e.NodeMirrorBase = srv.URL + "/node"
			e.ProxyOverride = &direct
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				switch id {
				case catalog.ComponentCodexCLI:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "0.200.0", Location: `C:\managed\codex.cmd`}, true
				case catalog.ComponentNode:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "26.15.0", Location: `C:\managed\node.exe`}, true
				case catalog.ComponentGit:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: catalog.PinnedGitVersion, Location: `C:\managed\git.exe`}, true
				case catalog.ComponentPwsh:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: catalog.PinnedPwshVersion, Location: `C:\managed\pwsh.exe`}, true
				case catalog.ComponentWT:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: false, Version: "1.22.0", Location: `Microsoft Store`}, true
				default:
					return engine.ComponentProbeResult{ID: id, Installed: false}, true
				}
			}
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := RunInteractiveMenu(context.Background(), engLatest); err != nil {
			t.Fatalf("RunInteractiveMenu latest flow failed: %v", err)
		}
		gotLatest := outLatest.String()
		if !strings.Contains(gotLatest, dim+"[1]") || !strings.Contains(gotLatest, dim+"[2]") {
			t.Fatalf("expected both [1] and [2] muted when all installed and up to date:\n%q", gotLatest)
		}
		if strings.Count(gotLatest, "[已最新]") < 2 {
			t.Fatalf("expected [已最新] badge on both [1] and [2]:\n%s", gotLatest)
		}

		// 3) All 3 rec deps installed, Git is outdated -> [2] becomes 更新推荐依赖 (only Git).
		summary := &engine.DeviceSummary{
			Components: map[string]inspect.ComponentStatus{
				catalog.ComponentGit:  {ID: catalog.ComponentGit, Name: "Git", Installed: true, Managed: true, Version: "2.40.0", LatestVersion: catalog.PinnedGitVersion, UpdateAvailable: true},
				catalog.ComponentPwsh: {ID: catalog.ComponentPwsh, Name: "PowerShell 7", Installed: true, Managed: true, Version: catalog.PinnedPwshVersion},
				catalog.ComponentWT:   {ID: catalog.ComponentWT, Name: "Windows Terminal", Installed: true, Driver: string(catalog.DriverMSStore), Version: "1.22.0"},
			},
		}
		tg := engine.TargetStatus{
			TargetID: catalog.ComponentCodexCLI,
			RecommendedDeps: []inspect.ComponentDepStatus{
				{ID: catalog.ComponentGit, Name: "Git", Installed: true, Managed: true, Version: "2.40.0", LatestVersion: catalog.PinnedGitVersion, UpdateAvailable: true},
				{ID: catalog.ComponentPwsh, Name: "PowerShell 7", Installed: true, Managed: true, Version: catalog.PinnedPwshVersion},
				{ID: catalog.ComponentWT, Name: "Windows Terminal", Installed: true, Version: "1.22.0"},
			},
		}
		rec := evaluateCitizenRec(summary, tg)
		if !rec.visible || rec.mode != recUpdate || !reflect.DeepEqual(rec.targetIDs, []string{catalog.ComponentGit}) || rec.item.Title != "更新推荐依赖" {
			t.Fatalf("unexpected evaluateCitizenRec for outdated Git: %+v", rec)
		}
	})

	t.Run("update check failures surface warning badge, overview subtext, and warn message instead of up-to-date", func(t *testing.T) {
		// A) Main client UpdateFailed == true
		mainSummary := &engine.DeviceSummary{
			Components: map[string]inspect.ComponentStatus{
				catalog.ComponentCodexCLI: {ID: catalog.ComponentCodexCLI, Name: "Codex CLI", Installed: true, Managed: true, Version: "0.200.0", UpdateFailed: true},
				catalog.ComponentNode:     {ID: catalog.ComponentNode, Name: "Node.js", Installed: true, Managed: true, Version: "26.15.0", ConfirmedLatest: true},
			},
		}
		mainTg := engine.TargetStatus{
			TargetID:    catalog.ComponentCodexCLI,
			DisplayName: "Codex CLI",
			Installed:   true,
			Managed:     true,
			CanLaunch:   true,
			Version:     "0.200.0",
			RequiredDeps: []inspect.ComponentDepStatus{
				{ID: catalog.ComponentNode, Name: "Node.js", Installed: true, Managed: true, MeetsMin: true, Version: "26.15.0", ConfirmedLatest: true},
			},
		}
		mainAct := evaluateCitizenPrimary(mainSummary, mainTg)
		if mainAct.mode != primaryCheckFailed || mainAct.item.Badge != "未能检查更新" || mainAct.item.BadgeStatus != ui.StatusWarn {
			t.Fatalf("expected primaryCheckFailed with warn badge for main UpdateFailed, got %+v", mainAct)
		}
		mainOverview := strings.Join(formatCitizenOverviewLines(nil, mainSummary, mainTg), "\n")
		if !strings.Contains(mainOverview, "未能检查更新") || strings.Contains(mainOverview, "已是最新") {
			t.Fatalf("expected main overview to surface check failure:\n%s", mainOverview)
		}
		var out, errOut bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		})
		if readErr, opErr := execCitizenPrimary(context.Background(), eng, mainSummary, mainTg, mainAct); readErr != nil || opErr != nil {
			t.Fatalf("execCitizenPrimary check-failed returned unexpected err: read=%v op=%v", readErr, opErr)
		}
		if !strings.Contains(out.String(), "未能检查更新") || strings.Contains(out.String(), "均已是最新版本") {
			t.Fatalf("execCitizenPrimary must warn on check failure instead of claiming up-to-date:\n%s", out.String())
		}

		// B) Required dep (Node.js) UpdateFailed == true while main is ConfirmedLatest
		depSummary := &engine.DeviceSummary{
			Components: map[string]inspect.ComponentStatus{
				catalog.ComponentCodexCLI: {ID: catalog.ComponentCodexCLI, Name: "Codex CLI", Installed: true, Managed: true, Version: "0.200.0", ConfirmedLatest: true},
				catalog.ComponentNode:     {ID: catalog.ComponentNode, Name: "Node.js", Installed: true, Managed: true, Version: "26.15.0", UpdateFailed: true},
			},
		}
		depTg := mainTg
		depTg.ConfirmedLatest = true
		depTg.RequiredDeps = []inspect.ComponentDepStatus{
			{ID: catalog.ComponentNode, Name: "Node.js", Installed: true, Managed: true, MeetsMin: true, Version: "26.15.0"},
		}
		depAct := evaluateCitizenPrimary(depSummary, depTg)
		if depAct.mode != primaryCheckFailed || depAct.item.Badge != "未能检查更新" {
			t.Fatalf("expected primaryCheckFailed when required dep UpdateFailed, got %+v", depAct)
		}
		depOverview := strings.Join(formatCitizenOverviewLines(nil, depSummary, depTg), "\n")
		if !strings.Contains(depOverview, "Node.js v26.15.0（未能检查更新）") {
			t.Fatalf("expected required dep overview to surface check failure:\n%s", depOverview)
		}

		// C) Recommended dep (Windows Terminal) UpdateFailed == true
		recSummary := &engine.DeviceSummary{
			Components: map[string]inspect.ComponentStatus{
				catalog.ComponentGit:  {ID: catalog.ComponentGit, Name: "Git", Installed: true, Managed: true, Version: catalog.PinnedGitVersion},
				catalog.ComponentPwsh: {ID: catalog.ComponentPwsh, Name: "PowerShell 7", Installed: true, Managed: true, Version: catalog.PinnedPwshVersion},
				catalog.ComponentWT:   {ID: catalog.ComponentWT, Name: "Windows Terminal", Installed: true, Driver: string(catalog.DriverMSStore), Version: "1.22.0", UpdateFailed: true},
			},
		}
		recTg := engine.TargetStatus{
			TargetID: catalog.ComponentCodexCLI,
			RecommendedDeps: []inspect.ComponentDepStatus{
				{ID: catalog.ComponentGit, Name: "Git", Installed: true, Managed: true, Version: catalog.PinnedGitVersion},
				{ID: catalog.ComponentPwsh, Name: "PowerShell 7", Installed: true, Managed: true, Version: catalog.PinnedPwshVersion},
				{ID: catalog.ComponentWT, Name: "Windows Terminal", Installed: true, Version: "1.22.0"},
			},
		}
		recAct := evaluateCitizenRec(recSummary, recTg)
		if !recAct.visible || recAct.mode != recCheckFailed || recAct.item.Badge != "未能检查更新" || recAct.item.BadgeStatus != ui.StatusWarn {
			t.Fatalf("expected recCheckFailed with warn badge for wt UpdateFailed, got %+v", recAct)
		}
		recOverview := strings.Join(formatCitizenOverviewLines(nil, recSummary, recTg), "\n")
		if !strings.Contains(recOverview, "⚠ Windows Terminal（未能检查更新）") {
			t.Fatalf("expected recommended dep overview to surface check failure:\n%s", recOverview)
		}
		out.Reset()
		if err := execCitizenRec(context.Background(), eng, recTg, recAct); err != nil {
			t.Fatalf("execCitizenRec check-failed returned unexpected err: %v", err)
		}
		if !strings.Contains(out.String(), "未能检查更新") || strings.Contains(out.String(), "均为最新版本") || strings.Contains(out.String(), "均已安装且为最新版本") {
			t.Fatalf("execCitizenRec must warn on check failure instead of claiming up-to-date:\n%s", out.String())
		}
	})

	t.Run("level-2 includes uninstall and account level-3 without launch item", func(t *testing.T) {
		root := t.TempDir()
		codexHome := filepath.Join(root, "codex")

		// Flow:
		//   Home [1] Codex CLI
		//   -> Level-2 [4] Account & Config -> Level-3 [2] API Key -> [2] Manual Skip (prints path without writing) -> Level-3 [0] Back
		//   -> Level-2 [0] Back -> Home [0] Exit
		input := "1\n4\n2\n2\n0\n0\n0\n"
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(input), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ForceRichStyle = boolPtr(true)

		mock404 := &http.Client{Transport: menuTransport(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: req}, nil
		})}
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.Version = "v0.2.20"
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.SetAgentHome("codex", codexHome)
			e.HTTPClient = mock404
			e.ProxyOverride = &direct
			e.DetectAppxFn = func(context.Context, detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				return detect.AppxPackageInfo{}, false
			}
			e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				switch id {
				case catalog.ComponentCodexCLI:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "0.200.0", Location: `C:\managed\codex.cmd`}, true
				case catalog.ComponentNode:
					return engine.ComponentProbeResult{ID: id, Installed: true, Managed: true, Version: "26.15.0", Location: `C:\managed\node.exe`}, true
				default:
					return engine.ComponentProbeResult{ID: id, Installed: false}, true
				}
			}
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu scheme-1 full flow failed: %v", err)
		}
		if _, err := os.Stat(codexHome); !os.IsNotExist(err) {
			t.Fatalf("manual path view must not create codexHome: %v", err)
		}
		got := out.String()
		for _, want := range []string{
			"← Codex CLI",
			"登录认证",
			"[3]", "卸载",
			"[4]", "登录认证",
			"← Codex CLI · 登录认证",
			dim + "| 当前生效",
			"官方账号",
			"第三方 API Key",
			"检测连通",
			filepath.Join(codexHome, "config.toml"),
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("expected %q in scheme-1 flow output:\n%s", want, got)
			}
		}
		if strings.Contains(got, "[5]") || strings.Contains(got, "启动") {
			t.Fatalf("CLI level-2 menu must not show a Launch item:\n%s", got)
		}

		// Verify API key prefix masking & official account display in level-2 overview (never leaks full secret).
		const fullSecret = "sk-proj-ab9876543210secret"
		if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
			BaseURL: "https://api.example.com/v1",
			APIKey:  fullSecret,
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"`+fullSecret+`","tokens":{"access_token":"tok-123"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		eng.UI = ui.NewPrinter(strings.NewReader("1\n0\n0\n"), &out, &errOut)
		eng.UI.IsTTYFunc = func() bool { return true }
		eng.UI.ForceRichStyle = boolPtr(true)
		if err := RunInteractiveMenu(context.Background(), eng); err != nil {
			t.Fatalf("RunInteractiveMenu auth prefix flow failed: %v", err)
		}
		authOut := out.String()
		if strings.Contains(authOut, fullSecret) {
			t.Fatalf("level-2 overview leaked full API key!")
		}
		for _, want := range []string{"| 登录认证", "✓ 官方账号", "✓ API Key (sk-proj-ab...)"} {
			if !strings.Contains(authOut, want) {
				t.Fatalf("expected %q in level-2 overview:\n%s", want, authOut)
			}
		}
	})
}

func TestCLIUninstallDriftBetweenSelectionConfirmationAndExecution(t *testing.T) {
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	setupEnv := func(t *testing.T, input string, probeAt func(call int32, copyA, copyB string) engine.ComponentProbeResult) (*engine.Engine, *bytes.Buffer, string, string) {
		t.Helper()
		root := t.TempDir()
		copyA, copyB := filepath.Join(root, "ext-a", "codex.cmd"), filepath.Join(root, "ext-b", "codex.cmd")
		for _, p := range []string{copyA, copyB} {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("@echo off\r\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		var calls atomic.Int32
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(input), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.Runner = func(context.Context, string, []string, []string) (string, error) { return "", nil }
			e.DetectOpts = &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
			e.ProbeComponentFn = func(_ context.Context, id string) (engine.ComponentProbeResult, bool) {
				if id != catalog.ComponentCodexCLI {
					return engine.ComponentProbeResult{ID: id}, true
				}
				return probeAt(calls.Add(1), copyA, copyB), true
			}
		})
		return eng, &out, copyA, copyB
	}

	// 1. Citizen level-2 uninstall captures copy A in summary, then PATH swaps to copy B before RunUninstall executes.
	engMenu, outMenu, menuA, menuB := setupEnv(t, "y\n", func(n int32, copyA, copyB string) engine.ComponentProbeResult {
		return engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: copyB}
	})
	summaryMenu := &engine.DeviceSummary{
		Components: map[string]inspect.ComponentStatus{
			catalog.ComponentCodexCLI: {ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: menuA},
		},
	}
	tgMenu := engine.TargetStatus{TargetID: catalog.ComponentCodexCLI, DisplayName: "Codex CLI", Installed: true}
	if err := execCitizenUninstall(context.Background(), engMenu, summaryMenu, tgMenu); err == nil {
		t.Fatalf("expected error on citizen uninstall drift, got nil\n%s", outMenu.String())
	}
	for _, p := range []string{menuA, menuB} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s preserved after menu drift: %v\n%s", p, err, outMenu.String())
		}
	}
	if strings.Contains(outMenu.String(), "已卸载") {
		t.Fatalf("must not report uninstall success after menu drift:\n%s", outMenu.String())
	}

	// 2. Direct interactive uninstall sees copy A at (y/N) prompt (call 1), then swaps to B or disappears before deletion (call 2).
	for _, disappear := range []bool{false, true} {
		eng, out, copyA, copyB := setupEnv(t, "y\n", func(n int32, copyA, copyB string) engine.ComponentProbeResult {
			if n == 1 {
				return engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: copyA}
			}
			if disappear {
				return engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI}
			}
			return engine.ComponentProbeResult{ID: catalog.ComponentCodexCLI, Installed: true, Version: "0.25.0", Location: copyB}
		})
		if err := eng.RunUninstall(context.Background(), engine.UninstallOptions{Target: "codex-cli"}); err == nil {
			t.Fatalf("expected error on drift (disappear=%v), got nil\n%s", disappear, out.String())
		}
		if !strings.Contains(out.String(), copyA) || strings.Contains(out.String(), "已卸载") {
			t.Fatalf("unexpected confirmation/output (disappear=%v):\n%s", disappear, out.String())
		}
		for _, p := range []string{copyA, copyB} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("expected %s untouched (disappear=%v): %v", p, disappear, err)
			}
		}
	}
}

func TestCitizenMenuEdgeCasesAndI18nPlaceholderOrder(t *testing.T) {
	t.Run("X-22 external below-min dep notice preserves arg order in zh-CN and en", func(t *testing.T) {
		prev := i18n.Current()
		t.Cleanup(func() { i18n.Set(prev) })
		summary := &engine.DeviceSummary{Components: map[string]inspect.ComponentStatus{}}
		tg := engine.TargetStatus{
			TargetID:    catalog.ComponentClaudeCLI,
			DisplayName: "Claude Code",
			Installed:   true,
			CanLaunch:   false,
			RequiredDeps: []inspect.ComponentDepStatus{
				{ID: catalog.ComponentNode, Name: "Node.js", Installed: true, Managed: false, MeetsMin: false, Version: "20.0.0", MinVersion: "22"},
			},
		}
		i18n.Set(i18n.LocaleZHCN)
		zhAct := evaluateCitizenPrimary(summary, tg)
		if len(zhAct.manualNotices) != 1 || !strings.Contains(zhAct.manualNotices[0], "低于 Claude Code 要求的最低版本 22") {
			t.Fatalf("unexpected ZH below-min notice: %+v", zhAct.manualNotices)
		}
		i18n.Set(i18n.LocaleEN)
		enAct := evaluateCitizenPrimary(summary, tg)
		if len(enAct.manualNotices) != 1 || !strings.Contains(enAct.manualNotices[0], "below the minimum 22 required by Claude Code") {
			t.Fatalf("unexpected EN below-min notice: %+v", enAct.manualNotices)
		}
	})

	t.Run("X-23 primaryInstall emits manualNotices via Warn", func(t *testing.T) {
		var out bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &out)
		})
		act := citizenPrimaryAction{
			mode:          primaryInstall,
			manualNotices: []string{"External Node.js v20.0.0 is below minimum 22"},
		}
		if readErr, err := execCitizenPrimary(context.Background(), eng, &engine.DeviceSummary{}, engine.TargetStatus{}, act); readErr != nil || err != nil {
			t.Fatalf("execCitizenPrimary primaryInstall returned err: read=%v op=%v", readErr, err)
		}
		if !strings.Contains(out.String(), "External Node.js v20.0.0 is below minimum 22") {
			t.Fatalf("expected manualNotices warning in output:\n%s", out.String())
		}
	})

	t.Run("X-23 pure OAuth skips saved-config verify menu and enters temp verify directly", func(t *testing.T) {
		var out bytes.Buffer
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = ui.NewPrinter(strings.NewReader("\n"), &out, &out)
			e.UI.IsTTYFunc = func() bool { return true }
		})
		tg := engine.TargetStatus{
			TargetID:        catalog.ComponentCodexCLI,
			DisplayName:     "Codex CLI",
			Configured:      true,
			KeyConfigured:   false,
			OAuthConfigured: true,
			CredentialState: config.CredOfficialOAuth,
		}
		acted, readErr, err := runCitizenVerifyAction(context.Background(), eng, tg)
		if acted || readErr != nil || err != nil {
			t.Fatalf("unexpected runCitizenVerifyAction result: acted=%v readErr=%v err=%v", acted, readErr, err)
		}
		if strings.Contains(out.String(), "检测当前已保存配置") {
			t.Fatalf("pure OAuth must not offer saved-config verify:\n%s", out.String())
		}
		if !strings.Contains(out.String(), "BaseURL") {
			t.Fatalf("expected direct temp verify prompt:\n%s", out.String())
		}
	})

	t.Run("X-23 CredConflict is surfaced in home and level-2 overview instead of checkmarks", func(t *testing.T) {
		tg := engine.TargetStatus{
			TargetID:        catalog.ComponentCodexCLI,
			DisplayName:     "Codex CLI",
			Installed:       true,
			CanLaunch:       true,
			Version:         "0.114.0",
			KeyConfigured:   true,
			OAuthConfigured: true,
			CredentialState: config.CredConflict,
			ConflictReason:  "stale openai_base_url conflict",
		}
		homeTags := formatAuthCheckTags(tg)
		if !strings.Contains(homeTags, "⚠ 认证冲突") || strings.Contains(homeTags, "✓") {
			t.Fatalf("home overview must surface CredConflict without checkmarks, got %q", homeTags)
		}
		overview := strings.Join(formatCitizenOverviewLines(nil, &engine.DeviceSummary{Components: map[string]inspect.ComponentStatus{}}, tg), "\n")
		if !strings.Contains(overview, "⚠ 认证冲突") || !strings.Contains(overview, "stale openai_base_url conflict") {
			t.Fatalf("level-2 overview must surface CredConflict and reason:\n%s", overview)
		}
	})

	t.Run("X-23 EOF during submenu configure or uninstall exits cleanly without rendering EOF error", func(t *testing.T) {
		var out, errOut bytes.Buffer
		// Account menu: [2] API Key -> [1] Guided Setup -> immediate EOF on BaseURL prompt
		p := ui.NewPrinter(strings.NewReader("2\n1\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.DetectOpts = &detect.Options{
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			}
		})
		readErr, opErr := runCitizenAccountMenu(context.Background(), eng, catalog.ComponentCodexCLI, "Codex CLI")
		if !errors.Is(readErr, io.EOF) || opErr != nil {
			t.Fatalf("expected clean io.EOF readErr and nil opErr, got readErr=%v opErr=%v", readErr, opErr)
		}
		if strings.Contains(out.String()+errOut.String(), "EOF") {
			t.Fatalf("must not render EOF error to terminal:\n%s\n%s", out.String(), errOut.String())
		}
	})

	t.Run("X-23 homepage inspect error is returned rather than swallowed into empty [0-0] menu", func(t *testing.T) {
		for _, k := range []string{"LOCALAPPDATA", "APPDATA", "USERPROFILE", "HOME", "XDG_CONFIG_HOME"} {
			t.Setenv(k, "")
		}
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("0\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.AppHome = ""
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
		})
		if err := runModularMenu(context.Background(), eng); err == nil {
			t.Fatalf("expected inspect error from runModularMenu, got nil; out:\n%s", out.String())
		}
		if strings.Contains(out.String(), "[0-0]") {
			t.Fatalf("must not enter empty [0-0] prompt when homepage inspect fails:\n%s", out.String())
		}
	})
}

func TestAntigravitySharedAuthNoteAndHelpCopy(t *testing.T) {
	eng := newIsolatedCLIEngine(t, nil)

	codexLines := strings.Join(formatAccountOverviewLines(eng, engine.TargetStatus{
		TargetID:       catalog.ComponentCodexCLI,
		AuthScope:      catalog.AuthScopeCodex,
		SharedAuthNote: true,
	}), "\n")
	if !strings.Contains(codexLines, "~/.codex") || strings.Contains(codexLines, "config.json") {
		t.Fatalf("expected Codex shared note, got:\n%s", codexLines)
	}

	agyLines := strings.Join(formatAccountOverviewLines(eng, engine.TargetStatus{
		TargetID:       catalog.ComponentAntigravityCLI,
		AuthScope:      catalog.AuthScopeAntigravityCLI,
		SharedAuthNote: true,
	}), "\n")
	if !strings.Contains(agyLines, "~/.gemini/config/config.json") || !strings.Contains(agyLines, "1.2.15") || strings.Contains(agyLines, "~/.codex") {
		t.Fatalf("expected Antigravity shared note, got:\n%s", agyLines)
	}

	var cfgHelp, verifyHelp bytes.Buffer
	printConfigureHelp(&cfgHelp)
	printVerifyHelp(&verifyHelp)
	for name, out := range map[string]string{"configure": cfgHelp.String(), "verify": verifyHelp.String()} {
		if !strings.Contains(out, "Claude / Antigravity") {
			t.Fatalf("%s help must document --auth-mode for both Claude and Antigravity:\n%s", name, out)
		}
		if !strings.Contains(out, "codex-app") {
			t.Fatalf("%s help must document codex-app:\n%s", name, out)
		}
	}
}

func TestRunCitizenAPIKeyActionQuickSwitchMenuMapping(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_BASE_URL", "")
	t.Setenv("AGENT_ONBOARD_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CODEX_API_KEY", "")

	newCase := func(t *testing.T, input string) (*engine.Engine, *bytes.Buffer, string, engine.TargetStatus) {
		t.Helper()
		var out bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(input), &out, &out)
		p.IsTTYFunc = func() bool { return true }
		codexHome := filepath.Join(t.TempDir(), "codex")
		eng := newIsolatedCLIEngine(t, func(e *engine.Engine) {
			e.UI = p
			e.Registry = agent.NewRegistry(codex.NewCLI())
			e.AgentHomes = map[string]string{catalog.ComponentCodexCLI: codexHome}
		})
		if err := profile.Save(eng.AppHome, profile.SavedProfile{
			AgentID: catalog.AuthScopeCodex,
			BaseURL: "https://vault.example.com/v1",
			APIKey:  "sk-vault-quick-switch-1234",
			Model:   "gpt-5.4",
		}); err != nil {
			t.Fatalf("profile.Save: %v", err)
		}
		tg := engine.TargetStatus{
			TargetID:        catalog.ComponentCodexCLI,
			DisplayName:     "Codex CLI",
			CredentialState: config.CredOfficialOAuth,
			SavedProfile:    &profile.Summary{HasKey: true},
		}
		return eng, &out, codexHome, tg
	}

	// [0] Back -> no action, no config write.
	eng0, _, home0, tg0 := newCase(t, "0\n")
	if acted, rErr, err := runCitizenAPIKeyAction(context.Background(), eng0, codex.NewCLI(), tg0); acted || rErr != nil || err != nil {
		t.Fatalf("choice 0 = (acted=%v rErr=%v err=%v), want (false, nil, nil)", acted, rErr, err)
	}
	if _, err := os.Stat(filepath.Join(home0, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("choice 0 must not write config.toml, stat err=%v", err)
	}

	// [1] Quick switch back to vaulted API key.
	eng1, _, home1, tg1 := newCase(t, "1\n")
	if acted, rErr, err := runCitizenAPIKeyAction(context.Background(), eng1, codex.NewCLI(), tg1); !acted || rErr != nil || err != nil {
		t.Fatalf("choice 1 = (acted=%v rErr=%v err=%v), want (true, nil, nil)", acted, rErr, err)
	}
	if raw, err := os.ReadFile(filepath.Join(home1, "config.toml")); err != nil || !strings.Contains(string(raw), "https://vault.example.com/v1") {
		t.Fatalf("choice 1 did not restore vaulted config: err=%v raw=%s", err, string(raw))
	}

	// [2] Shifted to RunConfigure -> writes new BaseURL & API Key.
	eng2, _, home2, tg2 := newCase(t, "2\nhttps://new-relay.example.com/v1\nsk-new-relay-key-5678\ngpt-5.4\ny\n")
	if acted, rErr, err := runCitizenAPIKeyAction(context.Background(), eng2, codex.NewCLI(), tg2); !acted || rErr != nil || err != nil {
		t.Fatalf("choice 2 = (acted=%v rErr=%v err=%v), want (true, nil, nil)", acted, rErr, err)
	}
	if raw, err := os.ReadFile(filepath.Join(home2, "config.toml")); err != nil || !strings.Contains(string(raw), "https://new-relay.example.com/v1") {
		t.Fatalf("choice 2 did not write new config: err=%v raw=%s", err, string(raw))
	}

	// [3] Shifted to PrintManualConfigPaths -> prints path without writing config.toml.
	eng3, out3, home3, tg3 := newCase(t, "3\n")
	if acted, rErr, err := runCitizenAPIKeyAction(context.Background(), eng3, codex.NewCLI(), tg3); !acted || rErr != nil || err != nil {
		t.Fatalf("choice 3 = (acted=%v rErr=%v err=%v), want (true, nil, nil)", acted, rErr, err)
	}
	if !strings.Contains(out3.String(), filepath.Join(home3, "config.toml")) {
		t.Fatalf("choice 3 missing manual config path in output:\n%s", out3.String())
	}
	if _, err := os.Stat(filepath.Join(home3, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("choice 3 must not write config.toml, stat err=%v", err)
	}
}
