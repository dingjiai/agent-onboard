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
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/provider"
	"github.com/dingjiai/agent-onboard/internal/state"
)

type memPathStore struct {
	val string
}

func (m *memPathStore) Get() (string, error)      { return m.val, nil }
func (m *memPathStore) Set(value string) error    { m.val = value; return nil }
func (m *memPathStore) BroadcastChange() error    { return nil }

func TestClaudeAdapterMetaAndConfigHome(t *testing.T) {
	a := New()
	meta := a.Meta()

	if meta.ID != "claude" {
		t.Fatalf("Meta.ID = %q, want claude", meta.ID)
	}
	if meta.DisplayName != "Claude Code" {
		t.Fatalf("Meta.DisplayName = %q, want Claude Code", meta.DisplayName)
	}
	if meta.BinaryName != "claude" {
		t.Fatalf("Meta.BinaryName = %q, want claude", meta.BinaryName)
	}
	if meta.MinNodeMajor != 18 {
		t.Fatalf("Meta.MinNodeMajor = %d, want 18", meta.MinNodeMajor)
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
	wantInstallDir := filepath.Join(appHome, "agents", "claude", "npm")
	if got := InstallDir(appHome); got != wantInstallDir {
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
			name:         "rejects haiku and audio/image models and falls back",
			models:       []string{"claude-3-5-haiku-20241022", "claude-audio-preview", "gpt-4o", "text-embedding-3-large"},
			wantModel:    provider.FallbackClaudeModel,
			wantFallback: true,
		},
		{
			name:         "empty list falls back",
			models:       nil,
			wantModel:    provider.FallbackClaudeModel,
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

	// 1. CLAUDE_CODE_GIT_BASH_PATH has highest priority.
	got, ok := detectGitBashWith(
		func(k string) string {
			if k == "CLAUDE_CODE_GIT_BASH_PATH" {
				return envBash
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

	// 2. PATH git.exe -> ..\bin\bash.exe beats ProgramFiles.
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

	// 2b. PATH git.exe -> ..\usr\bin\bash.exe when ..\bin\bash.exe absent.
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

	// 3. Common path fallback: ProgramFiles then LOCALAPPDATA.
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

	// 4. Not found anywhere.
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

	// Case 1: Windows, CLI missing, Git Bash missing -> non-blocking StatusWarn + WrapUp PrereqWarnings.
	aMissing := &Adapter{
		FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) {
			return "", false
		},
	}
	deps := agent.RuntimeDeps{
		AppHome:            appHome,
		ConfigHomeOverride: cfgHome,
		LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
			return "", "", false
		},
	}
	winHost := &detect.Report{OS: detect.OSInfo{GOOS: "windows"}}
	det, err := aMissing.Detect(ctx, deps, winHost)
	if err != nil {
		t.Fatalf("Detect (windows missing): %v", err)
	}
	if det.Installed || !det.NeedsInstall || det.Configured || det.CompanionFound {
		t.Fatalf("unexpected DetectResult: %+v", det)
	}
	var gitWarnFound bool
	for _, item := range det.CheckItems {
		if item.Name == gitBashCheckName {
			if item.Status != detect.StatusWarn || item.Blocking {
				t.Fatalf("Git Bash item must be non-blocking StatusWarn, got %+v", item)
			}
			gitWarnFound = true
		}
	}
	if !gitWarnFound {
		t.Fatalf("expected Git Bash StatusWarn CheckItem, got %+v", det.CheckItems)
	}
	if det.InstallNotice == nil || det.InstallNotice.Status != detect.StatusWarn || det.InstallNotice.Blocking ||
		!strings.Contains(det.InstallNotice.Fix, "https://git-scm.com/downloads/win") {
		t.Fatalf("expected non-blocking StatusWarn InstallNotice with Git Bash guidance, got %+v", det.InstallNotice)
	}

	hintsApplied := aMissing.WrapUpHints(det, &config.WriteResult{AppliedDefaults: []string{DefaultKeyOnboarding}})
	if hintsApplied.LaunchCommand != "claude" {
		t.Fatalf("LaunchCommand = %q, want claude", hintsApplied.LaunchCommand)
	}
	if !strings.Contains(hintsApplied.ExtraLaunchNote, "跳过首次英文登录引导") {
		t.Fatalf("ExtraLaunchNote = %q", hintsApplied.ExtraLaunchNote)
	}
	if len(hintsApplied.PrereqWarnings) == 0 || !strings.Contains(strings.Join(hintsApplied.PrereqWarnings, "\n"), "https://git-scm.com/downloads/win") {
		t.Fatalf("PrereqWarnings = %v", hintsApplied.PrereqWarnings)
	}

	// WrapUpHints must rely on stable ExtraNotes tag rather than CheckItems display name.
	hintsTagOnly := aMissing.WrapUpHints(&agent.DetectResult{ExtraNotes: []string{noteWindowsMissingGitBash}}, nil)
	if len(hintsTagOnly.PrereqWarnings) == 0 {
		t.Fatalf("expected PrereqWarnings from ExtraNotes tag alone")
	}
	hintsItemOnly := aMissing.WrapUpHints(&agent.DetectResult{
		CheckItems: []detect.CheckItem{{Name: gitBashCheckName, Status: detect.StatusWarn}},
	}, nil)
	if len(hintsItemOnly.PrereqWarnings) != 0 {
		t.Fatalf("expected WrapUpHints not to match CheckItems by Chinese name, got %v", hintsItemOnly.PrereqWarnings)
	}

	// ExtraLaunchNote MUST be omitted when hasCompletedOnboarding was not newly applied.
	hintsSkipped := aMissing.WrapUpHints(det, &config.WriteResult{})
	if hintsSkipped.ExtraLaunchNote != "" {
		t.Fatalf("expected empty ExtraLaunchNote when default not applied, got %q", hintsSkipped.ExtraLaunchNote)
	}

	// Case 2: Windows, CLI installed, configured, Git Bash found -> StatusPass, no PrereqWarnings.
	if _, err := NewClaudeWriter(cfgHome).Write(config.WriteOptions{
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-ant-detect-1234",
		Model:   "claude-sonnet-4-5",
	}); err != nil {
		t.Fatal(err)
	}
	aPresent := &Adapter{
		FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) {
			return `C:\Program Files\Git\bin\bash.exe`, true
		},
	}
	depsInstalled := deps
	depsInstalled.LookToolFn = func(context.Context, string, []string, string) (string, string, bool) {
		return filepath.Join(InstallDir(appHome), "claude.cmd"), "1.0.51", true
	}
	detOK, err := aPresent.Detect(ctx, depsInstalled, winHost)
	if err != nil {
		t.Fatalf("Detect (windows present): %v", err)
	}
	if !detOK.Installed || detOK.NeedsInstall || !detOK.Configured || !detOK.CompanionFound {
		t.Fatalf("unexpected DetectResult when present: %+v", detOK)
	}
	if detOK.InstallNotice != nil {
		t.Fatalf("expected nil InstallNotice when Git Bash found, got %+v", detOK.InstallNotice)
	}
	if hints := aPresent.WrapUpHints(detOK, &config.WriteResult{}); len(hints.PrereqWarnings) != 0 {
		t.Fatalf("expected no PrereqWarnings when Git Bash found, got %v", hints.PrereqWarnings)
	}

	// Case 3: Linux -> Git Bash check MUST NOT run and NO PrereqWarnings or InstallNotice.
	gitBashCalled := false
	aLinux := &Adapter{
		FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) {
			gitBashCalled = true
			return "", false
		},
	}
	detLinux, err := aLinux.Detect(ctx, deps, &detect.Report{OS: detect.OSInfo{GOOS: "linux"}})
	if err != nil {
		t.Fatalf("Detect (linux): %v", err)
	}
	if gitBashCalled {
		t.Fatalf("Git Bash probe must not run on non-Windows host")
	}
	if detLinux.InstallNotice != nil {
		t.Fatalf("expected nil InstallNotice on linux, got %+v", detLinux.InstallNotice)
	}
	if hints := aLinux.WrapUpHints(detLinux, &config.WriteResult{}); len(hints.PrereqWarnings) != 0 {
		t.Fatalf("expected no PrereqWarnings on linux, got %v", hints.PrereqWarnings)
	}
}

func TestClaudeAdapterInstallDelegatesToNpmPackageInstaller(t *testing.T) {
	ctx := context.Background()
	a := New()

	// Skip when already installed.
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

	// Full isolated install into <appHome>/agents/claude/npm with managed Node in state.
	appHome := t.TempDir()
	managedNodeDir := filepath.Join(appHome, "node")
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
	st.ManagedNodeDir = managedNodeDir
	rt := st.EnsureRuntime("node")
	rt.InstallDir = managedNodeDir
	pathStore := &memPathStore{}

	var calls [][]string
	runner := func(_ context.Context, name string, args []string, _ []string) (string, error) {
		calls = append(calls, append([]string{name}, args...))
		// Create stub installed claude shim on npm install call.
		if len(args) > 0 && (args[0] == npmCliJS || args[0] == "install") {
			prefix := InstallDir(appHome)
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
		AppHome:     appHome,
		NpmRegistry: "https://registry.npmmirror.com",
		PathStore:   pathStore,
		Runner:      runner,
	}
	if err := a.Install(ctx, deps, &agent.DetectResult{Installed: false, NeedsInstall: true}, st); err != nil {
		t.Fatalf("Install: %v", err)
	}

	// Verify npm install invoked with @anthropic-ai/claude-code and isolated prefix.
	if len(calls) < 2 {
		t.Fatalf("expected at least 2 runner calls (install + --version), got %d: %v", len(calls), calls)
	}
	installCmd := strings.Join(calls[0], " ")
	if !strings.Contains(installCmd, install.ClaudeNpmPackage) || !strings.Contains(installCmd, InstallDir(appHome)) {
		t.Fatalf("unexpected npm install command: %s", installCmd)
	}

	// Verify state.json v2 tracking for claude and shared node runtime.
	ag := st.Agents[AgentID]
	if ag == nil || !ag.ManagedInstall || ag.InstallDir != InstallDir(appHome) {
		t.Fatalf("unexpected st.Agents[claude]: %+v", ag)
	}
	foundNodeUser := false
	for _, u := range st.Runtimes["node"].UsedBy {
		if u == AgentID {
			foundNodeUser = true
		}
	}
	if !foundNodeUser {
		t.Fatalf("expected claude recorded in Runtimes[node].UsedBy, got %v", st.Runtimes["node"].UsedBy)
	}
	if runtime.GOOS == "windows" {
		if _, err := os.Stat(filepath.Join(InstallDir(appHome), "claude.ps1")); !os.IsNotExist(err) {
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

	// 1. x-api-key scheme (with trailing /v1 stripped automatically by ProbeAnthropicMessages).
	res, err := a.Verify(context.Background(), agent.RuntimeDeps{HTTPClient: srv.Client()}, &config.CurrentConfig{
		BaseURL:    srv.URL + "/v1",
		APIKey:     "sk-ant-xkey-test",
		Model:      "claude-sonnet-4-5",
		AuthScheme: provider.AuthSchemeXAPIKey,
	})
	if err != nil {
		t.Fatalf("Verify x-api-key: %v", err)
	}
	if gotPath != "/v1/messages" || gotVersion != provider.AnthropicVersion || gotXAPIKey != "sk-ant-xkey-test" || gotAuth != "" {
		t.Fatalf("unexpected request: path=%q ver=%q x-api-key=%q auth=%q", gotPath, gotVersion, gotXAPIKey, gotAuth)
	}
	if res.ResponseID != "msg_verify_123" || res.ReplyText != "你好" {
		t.Fatalf("unexpected ProbeResult: %+v", res)
	}

	// 2. Bearer scheme.
	res2, err := a.Verify(context.Background(), agent.RuntimeDeps{HTTPClient: srv.Client()}, &config.CurrentConfig{
		BaseURL:    srv.URL,
		APIKey:     "sk-bearer-test",
		Model:      "claude-sonnet-4-5",
		AuthScheme: provider.AuthSchemeBearer,
	})
	if err != nil {
		t.Fatalf("Verify bearer: %v", err)
	}
	if gotAuth != "Bearer sk-bearer-test" || gotXAPIKey != "" || res2.ResponseID != "msg_verify_123" {
		t.Fatalf("unexpected bearer verify: auth=%q x-api-key=%q res=%+v", gotAuth, gotXAPIKey, res2)
	}
}
