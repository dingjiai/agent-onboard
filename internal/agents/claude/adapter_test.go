package claude

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
)

type memPathStore struct {
	val string
}

func (m *memPathStore) Get() (string, error)   { return m.val, nil }
func (m *memPathStore) Set(value string) error { m.val = value; return nil }
func (m *memPathStore) BroadcastChange() error { return nil }

func TestClaudeAdapterMetaAndConfigHome(t *testing.T) {
	a := New()
	meta := a.Meta()

	if meta.ID != "claude-cli" {
		t.Fatalf("Meta.ID = %q, want claude-cli", meta.ID)
	}
	if meta.DisplayName != "Claude Code" {
		t.Fatalf("Meta.DisplayName = %q, want Claude Code", meta.DisplayName)
	}
	if meta.BinaryName != "claude" {
		t.Fatalf("Meta.BinaryName = %q, want claude", meta.BinaryName)
	}
	if meta.AuthScope != "claude-cli" {
		t.Fatalf("Meta.AuthScope = %q, want claude-cli", meta.AuthScope)
	}
	if meta.Protocol != provider.ProtocolAnthropicMessages {
		t.Fatalf("Meta.Protocol = %q, want %q", meta.Protocol, provider.ProtocolAnthropicMessages)
	}
	if !meta.SupportsLiveVerify {
		t.Fatalf("Meta.SupportsLiveVerify = false, want true")
	}

	sensitive := map[string]bool{}
	for _, f := range meta.SensitiveFileNames {
		sensitive[f] = true
	}
	for _, req := range []string{"settings.json", "settings.local.json", ".claude.json", ".credentials.json"} {
		if !sensitive[req] {
			t.Fatalf("SensitiveFileNames missing %q: %v", req, meta.SensitiveFileNames)
		}
	}

	appHome := t.TempDir()
	wantInstallDir := filepath.Join(appHome, "agents", "claude-cli", "npm")
	if got := agent.ManagedInstallDir(appHome, ManagedSubdir); got != wantInstallDir {
		t.Fatalf("InstallDir = %q, want %q", got, wantInstallDir)
	}

	overrideDir := t.TempDir()
	gotHome, err := a.ConfigHome(agent.RuntimeDeps{ConfigHomeOverride: overrideDir})
	if err != nil {
		t.Fatalf("ConfigHome override: %v", err)
	}
	if gotHome != overrideDir {
		t.Fatalf("ConfigHome = %q, want %q", gotHome, overrideDir)
	}
}

func TestSelectDefaultClaudeModelAndAdapterSelectModel(t *testing.T) {
	tests := []struct {
		name         string
		models       []string
		wantModel    string
		wantFallback bool
	}{
		{
			name:         "prefers sonnet-4 over opus-4 and 3.7/3.5 and haiku",
			models:       []string{"claude-3-5-haiku-20241022", "claude-3-5-sonnet-20241022", "claude-3-7-sonnet-20250219", "claude-opus-4-1-20250805", "claude-sonnet-4-20250514", "claude-sonnet-4-5-20250929"},
			wantModel:    "claude-sonnet-4-5-20250929",
			wantFallback: false,
		},
		{
			name:         "prefers opus-4 over 3.7 sonnet",
			models:       []string{"claude-3-7-sonnet-20250219", "claude-opus-4-20250514", "claude-opus-4-1-20250805"},
			wantModel:    "claude-opus-4-1-20250805",
			wantFallback: false,
		},
		{
			name:         "prefers 3.7 sonnet over 3.5 sonnet",
			models:       []string{"claude-3-5-sonnet-20241022", "claude-3-7-sonnet-20250219"},
			wantModel:    "claude-3-7-sonnet-20250219",
			wantFallback: false,
		},
		{
			name:         "prefers 3.5 sonnet latest over older snapshots",
			models:       []string{"claude-3-5-sonnet-20240620", "claude-3-5-sonnet-20241022", "claude-3-5-sonnet-latest"},
			wantModel:    "claude-3-5-sonnet-latest",
			wantFallback: false,
		},
		{
			name:         "supports provider prefix",
			models:       []string{"openai/gpt-5-codex", "anthropic/claude-sonnet-4-5"},
			wantModel:    "anthropic/claude-sonnet-4-5",
			wantFallback: false,
		},
		{
			name:         "prefers other non-haiku claude over haiku and non-claude",
			models:       []string{"gpt-4o", "claude-3-5-haiku-20241022", "claude-3-opus-20240229"},
			wantModel:    "claude-3-opus-20240229",
			wantFallback: false,
		},
		{
			name:         "prefers future sonnet 4.6 and 5 over 4.5 and 3.7",
			models:       []string{"claude-3-7-sonnet-20250219", "claude-sonnet-4-5-20250929", "claude-4.6-sonnet", "claude-sonnet-5"},
			wantModel:    "claude-sonnet-5",
			wantFallback: false,
		},
		{
			name:         "rejects haiku and audio/image models and falls back",
			models:       []string{"claude-3-5-haiku-20241022", "claude-audio-preview", "gpt-4o", "text-embedding-3-large"},
			wantModel:    FallbackModel,
			wantFallback: true,
		},
		{
			name:         "empty list falls back",
			models:       nil,
			wantModel:    FallbackModel,
			wantFallback: true,
		},
	}

	a := New()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, isFallback := a.SelectModel(tc.models)
			if got != tc.wantModel || isFallback != tc.wantFallback {
				t.Fatalf("SelectModel(%v) = (%q, %v), want (%q, %v)", tc.models, got, isFallback, tc.wantModel, tc.wantFallback)
			}
		})
	}
}

func TestDetectGitBashProbeOrder(t *testing.T) {
	root := t.TempDir()
	mkFile := func(rel string) string {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("stub"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	envBash := mkFile("custom/bash.exe")
	gitExe := mkFile("path-git/cmd/git.exe")
	pathBash := mkFile("path-git/bin/bash.exe")
	pfRoot := filepath.Join(root, "pf")
	pfBash := mkFile("pf/Git/bin/bash.exe")
	localRoot := filepath.Join(root, "local")
	localBash := mkFile("local/Programs/Git/bin/bash.exe")

	got, ok := detectGitBashWith(
		func(k string) string {
			if k == "CLAUDE_CODE_GIT_BASH_PATH" {
				return `  "` + envBash + `"  `
			}
			if k == "ProgramFiles" {
				return pfRoot
			}
			return ""
		},
		func(bin string) (string, error) { return gitExe, nil },
		os.Stat,
	)
	if !ok || got != envBash {
		t.Fatalf("step 1 env override = (%q, %v), want (%q, true)", got, ok, envBash)
	}

	got, ok = detectGitBashWith(
		func(k string) string {
			if k == "ProgramFiles" {
				return pfRoot
			}
			return ""
		},
		func(bin string) (string, error) {
			if bin == "git.exe" {
				return gitExe, nil
			}
			return "", errors.New("not found")
		},
		os.Stat,
	)
	if !ok || got != pathBash {
		t.Fatalf("step 2 PATH git.exe = (%q, %v), want (%q, true)", got, ok, pathBash)
	}

	usrGitExe := mkFile("usr-git/cmd/git.exe")
	usrBash := mkFile("usr-git/usr/bin/bash.exe")
	got, ok = detectGitBashWith(
		func(string) string { return "" },
		func(bin string) (string, error) { return usrGitExe, nil },
		os.Stat,
	)
	if !ok || got != usrBash {
		t.Fatalf("step 2b PATH usr/bin/bash.exe = (%q, %v), want (%q, true)", got, ok, usrBash)
	}

	got, ok = detectGitBashWith(
		func(k string) string {
			if k == "ProgramFiles" {
				return pfRoot
			}
			if k == "LOCALAPPDATA" {
				return localRoot
			}
			return ""
		},
		func(string) (string, error) { return "", errors.New("not found") },
		os.Stat,
	)
	if !ok || got != pfBash {
		t.Fatalf("step 3 ProgramFiles = (%q, %v), want (%q, true)", got, ok, pfBash)
	}

	got, ok = detectGitBashWith(
		func(k string) string {
			if k == "LOCALAPPDATA" {
				return localRoot
			}
			return ""
		},
		func(string) (string, error) { return "", errors.New("not found") },
		os.Stat,
	)
	if !ok || got != localBash {
		t.Fatalf("step 3 LOCALAPPDATA = (%q, %v), want (%q, true)", got, ok, localBash)
	}

	got, ok = detectGitBashWith(
		func(string) string { return "" },
		func(string) (string, error) { return "", errors.New("not found") },
		os.Stat,
	)
	if ok || got != "" {
		t.Fatalf("step 4 missing = (%q, %v), want (\"\", false)", got, ok)
	}
}

func TestClaudeAdapterDetectAndWrapUpHints(t *testing.T) {
	ctx := context.Background()
	appHome := t.TempDir()
	cfgHome := t.TempDir()

	a := NewCLI()
	deps := agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
			return "", "", false
		},
	}
	winHost := &detect.Report{OS: detect.OSInfo{GOOS: "windows"}}
	det, err := a.Detect(ctx, deps, winHost)
	if err != nil {
		t.Fatalf("Detect (windows missing): %v", err)
	}
	if det.Installed || !det.NeedsInstall || det.Configured {
		t.Fatalf("unexpected DetectResult: %+v", det)
	}

	hintsApplied := a.WrapUpHints(det, &config.WriteResult{AppliedDefaults: []string{DefaultKeyOnboarding}})
	if hintsApplied.LaunchCommand != "claude" {
		t.Fatalf("LaunchCommand = %q, want claude", hintsApplied.LaunchCommand)
	}
	if len(hintsApplied.ExtraLaunchNotes) != 1 || !strings.Contains(hintsApplied.ExtraLaunchNotes[0], "跳过首次英文登录引导") {
		t.Fatalf("ExtraLaunchNotes = %v", hintsApplied.ExtraLaunchNotes)
	}
	hintsSkipped := a.WrapUpHints(det, &config.WriteResult{})
	if len(hintsSkipped.ExtraLaunchNotes) != 0 {
		t.Fatalf("expected empty ExtraLaunchNotes when default not applied, got %v", hintsSkipped.ExtraLaunchNotes)
	}

	if _, err := NewClaudeWriter(cfgHome).Write(config.WriteOptions{
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-ant-detect-1234",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatal(err)
	}
	depsInstalled := deps
	depsInstalled.LookToolFn = func(context.Context, string, []string, string) (string, string, bool) {
		return filepath.Join(agent.ManagedInstallDir(appHome, ManagedSubdir), "claude.cmd"), "1.0.51", true
	}
	detOK, err := a.Detect(ctx, depsInstalled, winHost)
	if err != nil {
		t.Fatalf("Detect (windows present): %v", err)
	}
	if !detOK.Installed || !detOK.Managed || detOK.NeedsInstall || !detOK.Configured {
		t.Fatalf("unexpected DetectResult when present: %+v", detOK)
	}
}

func TestClaudeAdapterInstallDelegatesToNpmPackageInstaller(t *testing.T) {
	ctx := context.Background()
	a := New()

	ran := false
	err := a.Install(ctx, agent.RuntimeDeps{
		Runner: func(context.Context, string, []string, []string) (string, error) {
			ran = true
			return "", nil
		},
	}, &agent.DetectResult{Installed: true}, state.New("test"))
	if err != nil || ran {
		t.Fatalf("expected Install no-op when already installed, err=%v ran=%v", err, ran)
	}

	appHome := t.TempDir()
	managedNodeDir := filepath.Join(appHome, "runtimes", "node")
	if err := os.MkdirAll(filepath.Join(managedNodeDir, "node_modules", "npm", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	nodeExe := filepath.Join(managedNodeDir, "node.exe")
	npmCliJS := filepath.Join(managedNodeDir, "node_modules", "npm", "bin", "npm-cli.js")
	if err := os.WriteFile(nodeExe, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(npmCliJS, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}

	st := state.New("test")
	rt := st.EnsureRuntime("node")
	rt.InstallDir = managedNodeDir
	pathStore := &memPathStore{}

	var calls [][]string
	runner := func(_ context.Context, name string, args []string, _ []string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		if len(args) > 0 && (args[0] == npmCliJS || args[0] == "install") {
			prefix := agent.ManagedInstallDir(appHome, ManagedSubdir)
			binDir := prefix
			if runtime.GOOS != "windows" {
				binDir = filepath.Join(prefix, "bin")
			}
			_ = os.MkdirAll(binDir, 0o755)
			if runtime.GOOS == "windows" {
				_ = os.WriteFile(filepath.Join(binDir, "claude.cmd"), []byte("@echo off\r\nSETLOCAL\r\nSET dp0=%~dp0\r\nIF EXIST \"%dp0%\\node.exe\" (\r\n  SET \"_prog=%dp0%\\node.exe\"\r\n) ELSE (\r\n  SET \"_prog=node\"\r\n)\r\nendLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\node_modules\\@anthropic-ai\\claude-code\\cli.js\" %*\r\n"), 0o755)
				_ = os.WriteFile(filepath.Join(binDir, "claude.ps1"), []byte("# ps1 shim"), 0o644)
			} else {
				_ = os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\necho 1.0.51\n"), 0o755)
			}
		}
		return "1.0.51 (Claude Code)\n", nil
	}

	deps := agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: t.TempDir(),
		NpmRegistry:        "https://registry.npmmirror.com",
		PathStore:          pathStore,
		Runner:             runner,
	}
	if err := a.Install(ctx, deps, &agent.DetectResult{Installed: false, NeedsInstall: true}, st); err != nil {
		t.Fatalf("Install: %v", err)
	}

	if len(calls) < 2 {
		t.Fatalf("expected at least 2 runner calls (install + --version), got %d: %v", len(calls), calls)
	}
	installCmd := strings.Join(calls[0], " ")
	if !strings.Contains(installCmd, NpmPackage) || !strings.Contains(installCmd, agent.ManagedInstallDir(appHome, ManagedSubdir)) {
		t.Fatalf("unexpected npm install command: %s", installCmd)
	}

	tg := st.Targets[TargetID]
	if tg == nil || !tg.ManagedInstall || tg.InstallDir != agent.ManagedInstallDir(appHome, ManagedSubdir) || tg.ConfigHome != deps.ConfigHomeOverride || tg.AuthScope != AuthScope {
		t.Fatalf("unexpected st.Targets[claude-cli]: %+v", tg)
	}
	if !slices.Contains(tg.CompletedSteps, "install") {
		t.Fatalf("expected claude-cli install step recorded")
	}
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(filepath.Join(agent.ManagedInstallDir(appHome, ManagedSubdir), "claude.ps1")); !os.IsNotExist(err) {
			t.Fatalf("expected claude.ps1 shim removed on Windows")
		}
	}
}

func TestClaudeAdapterVerifyAnthropicMessages(t *testing.T) {
	a := New()
	if _, err := a.Verify(context.Background(), agent.RuntimeDeps{}, nil); err == nil {
		t.Fatalf("expected error on nil CurrentConfig")
	}

	var gotPath, gotVersion, gotAuth, gotXAPIKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get("anthropic-version")
		gotAuth = r.Header.Get("Authorization")
		gotXAPIKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_verify_123",
			"content": []map[string]string{
				{"type": "text", "text": "你好"},
			},
		})
	}))
	defer srv.Close()

	res, err := a.Verify(context.Background(), agent.RuntimeDeps{HTTPClient: srv.Client()}, &config.CurrentConfig{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-ant-xkey-test",
		Model:   "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if gotPath != "/v1/messages" || gotVersion != provider.AnthropicVersion || gotXAPIKey != "sk-ant-xkey-test" || gotAuth != "" {
		t.Fatalf("unexpected request: path=%q ver=%q x-api-key=%q auth=%q", gotPath, gotVersion, gotXAPIKey, gotAuth)
	}
	if res.ResponseID != "msg_verify_123" || res.ReplyText != "你好" {
		t.Fatalf("unexpected ProbeResult: %+v", res)
	}
}
