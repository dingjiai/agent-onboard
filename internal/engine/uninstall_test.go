package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRunUninstallNonTTYRefusalAndCancelNoOp(t *testing.T) {
	appHome := t.TempDir()
	marker := filepath.Join(appHome, "keep.txt")
	if err := os.WriteFile(marker, []byte("stay"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = p
		e.AppHome = appHome
		e.PathStore = &memPathStore{}
	})
	for _, opts := range []UninstallOptions{{}, {Yes: true}, {All: true, Yes: true}, {All: true, Target: "self", Yes: true}} {
		if err := eng.RunUninstall(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "--target") {
			t.Fatalf("expected single-target guidance for %+v, got %v", opts, err)
		}
	}
	if entries, err := os.ReadDir(appHome); err != nil || len(entries) != 1 || entries[0].Name() != "keep.txt" {
		t.Fatalf("rejected requests touched disk: %v %v", entries, err)
	}

	p.IsTTYFunc = func() bool { return true }
	if err := eng.RunUninstall(context.Background(), UninstallOptions{}); err != nil {
		t.Fatalf("cancelled uninstall returned error: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("cancelled uninstall should not delete appHome: %v", err)
	}
}

func TestUninstallSelfPreservesLogs(t *testing.T) {
	codexHome := t.TempDir()
	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	logger, err := ui.NewDiagLogger(filepath.Join(appHome, "logs"), 5)
	if err != nil {
		t.Fatalf("NewDiagLogger: %v", err)
	}
	var outU, errOutU bytes.Buffer
	pU := ui.NewPrinter(strings.NewReader(""), &outU, &errOutU)
	pU.Logger = logger
	defer pU.CloseLogger()
	engU := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.1.0-test"
		e.UI = pU
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.PathStore = &memPathStore{}
	})
	if err := engU.RunUninstall(context.Background(), UninstallOptions{Target: "self", Yes: true}); err != nil {
		t.Fatalf("RunUninstall with open logger failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appHome, "logs")); err != nil {
		t.Fatal(err)
	}
}

func TestRunInstallSelfInstallAndDeferredUninstall(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	srcExe := filepath.Join(t.TempDir(), "downloaded-agent-onboard.exe")
	if err := os.WriteFile(srcExe, []byte("self-exe-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	existingUserPath := filepath.Join(t.TempDir(), "user-bin")
	userStore := &memPathStore{val: existingUserPath}
	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.PathStore = userStore
		e.MachinePathStore = &memPathStore{}
		e.ExePathFn = nil
		{
			exeVal := srcExe
			e.ExePathFn = func() (string, error) { return exeVal, nil }
		}
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return filepath.Join(existingUserPath, "node.exe"), "v22.14.0", true
				}
				return filepath.Join(existingUserPath, "codex.cmd"), "0.174.0", true
			},
		}
	})

	if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{}); err != nil {
		t.Fatalf("RunInstall: %v", err)
	}
	// RunInstall must NOT implicitly self-copy agent-onboard.exe into <appHome>/bin.
	installedExe := filepath.Join(appHome, "bin", "agent-onboard.exe")
	if _, err := os.Stat(installedExe); !os.IsNotExist(err) {
		t.Fatalf("RunInstall must not implicitly self-copy to %s", installedExe)
	}

	// Simulate install.ps1 having placed agent-onboard.exe in <appHome>/bin and added it to PATH,
	// then running uninstall FROM bin\agent-onboard.exe -> DeferredSelfDeleteFn must be called and bin PATH cleaned.
	if err := os.MkdirAll(filepath.Dir(installedExe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installedExe, []byte("self-exe-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	beforeSelf := userStore.val
	staleNode := install.RuntimeDir(appHome, "node") + ".old"
	if err := os.MkdirAll(staleNode, 0o755); err != nil {
		t.Fatal(err)
	}
	userStore.val = beforeSelf + string(os.PathListSeparator) + filepath.Dir(installedExe)
	var deferredExe, deferredBin, deferredHome string
	{
		exeVal := installedExe
		eng.ExePathFn = func() (string, error) { return exeVal, nil }
	}
	eng.DeferredSelfDeleteFn = func(exePath, binDir, aHome string) error {
		deferredExe, deferredBin, deferredHome = exePath, binDir, aHome
		return nil
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "self", Yes: true}); err != nil {
		t.Fatalf("RunUninstall (deferred): %v", err)
	}
	if deferredExe != installedExe || deferredBin != filepath.Join(appHome, "bin") || deferredHome != appHome {
		t.Fatalf("unexpected deferred delete args: exe=%q bin=%q home=%q", deferredExe, deferredBin, deferredHome)
	}
	if userStore.val != beforeSelf {
		t.Fatalf("expected user PATH restored to %q, got %q", beforeSelf, userStore.val)
	}
	if _, err := os.Stat(staleNode); err != nil {
		t.Fatalf("self uninstall swept unrelated runtime files: %v", err)
	}
}

func TestDualAgentUninstallPreservesSharedNodeAndConfig(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	codexSecret := "sk-codex-coexist-1122334455"
	claudeSecret := "sk-claude-coexist-9988776655"
	zipBytes, zipHash := makeFakeNodeZip(t)

	var (
		nodeDownloadHits atomic.Int32
		responsesHits    atomic.Int32
		messagesHits     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/node/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip","win-arm64-zip"]}]`))
		case "/node/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n" + zipHash + "  node-v22.14.0-win-arm64.zip\n"))
		case "/node/v22.14.0/node-v22.14.0-win-x64.zip", "/node/v22.14.0/node-v22.14.0-win-arm64.zip":
			nodeDownloadHits.Add(1)
			_, _ = w.Write(zipBytes)
		case "/openai/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+codexSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/openai/v1/responses":
			if r.Header.Get("Authorization") != "Bearer "+codexSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var reqObj map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqObj)
			if _, hasInput := reqObj["input"]; !hasInput {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
				return
			}
			responsesHits.Add(1)
			_, _ = w.Write([]byte(`{"id":"resp_coexist","object":"response","output_text":"Codex正常"}`))
		case "/anthropic/v1/models":
			if r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("x-api-key") != claudeSecret || r.Header.Get("Authorization") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"}]}`))
		case "/anthropic/v1/messages":
			messagesHits.Add(1)
			if r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("x-api-key") != claudeSecret || r.Header.Get("Authorization") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"msg_coexist","content":[{"type":"text","text":"Claude正常"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "sysbin")
	userStore := &memPathStore{val: existingPath}
	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.3.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.Registry = agent.NewRegistry(
			codex.NewCLI(),
			claude.NewCLI(),
		)
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.ProxyOverride = &direct
		e.PathStore = userStore
		e.MachinePathStore = &memPathStore{}
		e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					p := filepath.Join(install.RuntimeDir(appHome, "node"), "node.exe")
					if _, err := os.Stat(p); err == nil {
						return p, "v22.14.0", true
					}
				case "codex":
					p := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd")
					if _, err := os.Stat(p); err == nil {
						return p, "0.174.0", true
					}
				case "claude":
					p := filepath.Join(appHome, "agents", "claude-cli", "npm", "claude.cmd")
					if _, err := os.Stat(p); err == nil {
						return p, "1.0.20", true
					}
				}
				return "", "", false
			},
		}
		e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "@openai/codex") {
				dir := filepath.Join(appHome, "agents", "codex-cli", "npm")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "codex.cmd"), []byte("@ECHO off\r\nSET \"_prog=node\"\r\n"), 0o755)
				return "installed codex", nil
			}
			if strings.Contains(joined, "@anthropic-ai/claude-code") {
				dir := filepath.Join(appHome, "agents", "claude-cli", "npm")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "claude.cmd"), []byte("@ECHO off\r\nSET \"_prog=node\"\r\n"), 0o755)
				return "installed claude", nil
			}
			if strings.Contains(joined, "-v") {
				return "v22.14.0\n", nil
			}
			return "1.0.0\n", nil
		}
	})

	// 1. Install + Configure Codex (downloads portable Node once; install touches zero config files).
	t.Setenv("AGENT_ONBOARD_API_KEY", codexSecret)
	if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "codex"}); err != nil {
		t.Fatalf("Codex install failed: %v\nstdout:\n%s", err, out.String())
	}
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/openai/v1",
		Model:   "gpt-5.4-codex",
		Yes:     true,
	}); err != nil {
		t.Fatalf("Codex configure failed: %v\nstdout:\n%s", err, out.String())
	}
	if nodeDownloadHits.Load() != 1 {
		t.Fatalf("expected 1 portable Node download, got %d", nodeDownloadHits.Load())
	}

	// 2. Install + Configure Claude Code (MUST reuse managed Node without re-downloading).
	t.Setenv("AGENT_ONBOARD_API_KEY", claudeSecret)
	if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "claude"}); err != nil {
		t.Fatalf("Claude install failed: %v\nstdout:\n%s", err, out.String())
	}
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{
		Agent:   "claude",
		BaseURL: srv.URL + "/anthropic",
		Model:   "claude-sonnet-4-5",
		Yes:     true,
	}); err != nil {
		t.Fatalf("Claude configure failed: %v\nstdout:\n%s", err, out.String())
	}
	if nodeDownloadHits.Load() != 1 {
		t.Fatalf("expected managed Node reused (still 1 download), got %d", nodeDownloadHits.Load())
	}

	// Verify state tracks both agents sharing portable Node.
	st, err := state.Load(appHome, eng.Version)
	if err != nil {
		t.Fatalf("state.Load: %v", err)
	}
	if st.Runtimes["node"] == nil || st.Targets["codex-cli"] == nil || st.Targets["claude-cli"] == nil {
		t.Fatalf("expected node runtime and both targets recorded, got runtimes=%+v targets=%+v", st.Runtimes, st.Targets)
	}

	// Verify both agents via live probes.
	if err := eng.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "claude"}); err != nil {
		t.Fatalf("Claude verify failed: %v", err)
	}
	if messagesHits.Load() != 1 {
		t.Fatalf("expected 1 /anthropic/v1/messages hit, got %d", messagesHits.Load())
	}

	// 3. Single-uninstall Claude -> Claude binary removed, user config PRESERVED, shared portable Node PRESERVED, Codex still works!
	out.Reset()
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "claude", Yes: true}); err != nil {
		t.Fatalf("single uninstall claude failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeHome, "settings.json")); err != nil {
		t.Fatalf("expected Claude settings.json preserved after single uninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeHome, ".claude.json")); err != nil {
		t.Fatalf("expected Claude .claude.json preserved after single uninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appHome, "agents", "claude-cli", "npm")); !os.IsNotExist(err) {
		t.Fatalf("expected Claude npm dir removed after single uninstall")
	}
	if _, err := os.Stat(filepath.Join(install.RuntimeDir(appHome, "node"), "node.exe")); err != nil {
		t.Fatalf("shared portable Node MUST remain while Codex is still managed: %v", err)
	}
	if !strings.Contains(userStore.val, install.RuntimeDir(appHome, "node")) {
		t.Fatalf("shared Node PATH entry must remain in user PATH, got %q", userStore.val)
	}
	if strings.Contains(userStore.val, filepath.Join(appHome, "agents", "claude-cli", "npm")) {
		t.Fatalf("Claude exclusive PATH entry should be removed, got %q", userStore.val)
	}
	t.Setenv("AGENT_ONBOARD_AGENT", "codex")
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Yes: true}); err == nil {
		t.Fatal("must not guess the only remaining client")
	}

	// Codex must continue working cleanly.
	if err := eng.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err != nil {
		t.Fatalf("Codex verify after Claude uninstall failed: %v", err)
	}
	if responsesHits.Load() != 1 {
		t.Fatalf("expected 1 /openai/v1/responses hit, got %d", responsesHits.Load())
	}

	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex-cli", Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(appHome, "agents", "codex-cli", "npm")); !os.IsNotExist(err) {
		t.Fatal("expected Codex CLI removed")
	}
	for _, p := range []string{
		filepath.Join(codexHome, "config.toml"),
		filepath.Join(claudeHome, "settings.json"),
		filepath.Join(claudeHome, ".claude.json"),
		filepath.Join(codexHome, config.BackupDirName, config.ManifestFile),
		filepath.Join(claudeHome, config.BackupDirName, config.ManifestFile),
		install.RuntimeDir(appHome, "node"),
		filepath.Join(appHome, "state.json"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(userStore.val, install.RuntimeDir(appHome, "node")) || !strings.Contains(userStore.val, existingPath) {
		t.Fatalf("lost existing PATH entries: %q", userStore.val)
	}
}

func TestDualAgentRejectsAmbiguousUninstallAndIgnoresBrokenBackup(t *testing.T) {
	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "sysbin")

	nodeDir := install.RuntimeDir(appHome, "node")
	codexDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
	claudeDir := filepath.Join(appHome, "agents", "claude-cli", "npm")
	for _, d := range []string{nodeDir, codexDir, claudeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("node"), 0o755)
	_ = os.WriteFile(filepath.Join(codexDir, "codex.cmd"), []byte("codex"), 0o755)
	_ = os.WriteFile(filepath.Join(claudeDir, "claude.cmd"), []byte("claude"), 0o755)

	authPath := filepath.Join(codexHome, "auth.json")
	const originalAuth = `{"existing":true}`
	if err := os.WriteFile(authPath, []byte(originalAuth), 0o600); err != nil {
		t.Fatal(err)
	}
	codexRes, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "sk-codex-failclosed-12345678",
		Model:    "gpt-5.4-codex",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatal(err)
	}
	claudeRes, err := claude.NewClaudeWriter(claudeHome).Write(config.WriteOptions{
		BaseURL:  "https://api.anthropic.example.com",
		APIKey:   "sk-claude-failclosed-12345678",
		Model:    "claude-sonnet-4-5",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatal(err)
	}

	st := state.New("0.3.0-test")
	rt := st.EnsureRuntime("node")
	rt.InstallDir = nodeDir
	st.AddRuntimePathEntry("node", nodeDir)

	agCodex := st.EnsureTarget("codex-cli")
	agCodex.ManagedInstall = true
	agCodex.InstallDir = codexDir
	agCodex.ConfigHome = codexHome
	agCodex.BackupDir = codexRes.BackupDir
	st.AddTargetPathEntry("codex-cli", codexDir)

	agClaude := st.EnsureTarget("claude-cli")
	agClaude.ManagedInstall = true
	agClaude.InstallDir = claudeDir
	agClaude.ConfigHome = claudeHome
	agClaude.BackupDir = claudeRes.BackupDir
	st.AddTargetPathEntry("claude-cli", claudeDir)

	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	userStore := &memPathStore{val: strings.Join([]string{claudeDir, codexDir, nodeDir, existingPath}, string(os.PathListSeparator))}
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.3.0-test"
		e.UI = p
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.PathStore = userStore
	})

	before := userStore.val
	err = eng.RunUninstall(context.Background(), UninstallOptions{Yes: true})
	if err == nil || !strings.Contains(err.Error(), "--target") {
		t.Fatalf("expected Fail-Closed refusal for ambiguous uninstall --yes, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(codexHome, "config.toml")); statErr != nil {
		t.Fatalf("Fail-Closed must not delete Codex config: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(claudeHome, "settings.json")); statErr != nil {
		t.Fatalf("Fail-Closed must not delete Claude config: %v", statErr)
	}
	if _, statErr := os.Stat(nodeDir); statErr != nil {
		t.Fatalf("Fail-Closed must not delete managed Node: %v", statErr)
	}

	// 2. Conflicting --agent + --all MUST error cleanly.
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "codex", All: true, Yes: true}); err == nil {
		t.Fatalf("expected conflict error when both --agent and --all are set")
	}

	codexManifest := filepath.Join(codexHome, config.BackupDirName, config.ManifestFile)
	if err := os.WriteFile(codexManifest, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", Restore: true, Yes: true}); err == nil {
		t.Fatal("restore must reject a corrupt manifest")
	}
	if userStore.val != before {
		t.Fatal("rejected requests changed PATH")
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex-cli", Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(codexDir); !os.IsNotExist(err) {
		t.Fatal("broken backup must not block binary removal")
	}
	if data, err := os.ReadFile(codexManifest); err != nil || string(data) != "{corrupt" {
		t.Fatal("uninstall changed broken backup")
	}
	if data, err := os.ReadFile(authPath); err != nil || string(data) != originalAuth {
		t.Fatal("uninstall changed existing auth.json")
	}
	for _, p := range []string{
		filepath.Join(codexHome, "config.toml"),
		filepath.Join(claudeHome, "settings.json"),
		filepath.Join(claudeHome, ".claude.json"),
		nodeDir,
		claudeDir,
		filepath.Join(appHome, "state.json"),
	} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatal(statErr)
		}
	}
}

func TestExplicitRestoreRejectsTamperedClaudeWithoutChangingCodex(t *testing.T) {
	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "sysbin")

	nodeDir := install.RuntimeDir(appHome, "node")
	codexDir := filepath.Join(appHome, "agents", "codex", "npm")
	claudeDir := filepath.Join(appHome, "agents", "claude", "npm")
	for _, d := range []string{nodeDir, codexDir, claudeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	codexRes, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "sk-atomic-codex-12345678",
		Model:    "gpt-5.4-codex",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatal(err)
	}
	claudeRes, err := claude.NewClaudeWriter(claudeHome).Write(config.WriteOptions{
		BaseURL:  "https://api.anthropic.example.com",
		APIKey:   "sk-atomic-claude-12345678",
		Model:    "claude-sonnet-4-5",
		TargetOS: "windows",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Corrupt ONLY the second agent's backup manifest (Claude) while keeping Codex 100% intact.
	claudeSettingsPath := filepath.Join(claudeHome, "settings.json")
	claudeManifestPath := filepath.Join(claudeHome, config.BackupDirName, config.ManifestFile)
	manifest, err := os.ReadFile(claudeManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeManifestPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	st := state.New("0.3.0-test")
	rt := st.EnsureRuntime("node")
	rt.InstallDir = nodeDir
	st.AddRuntimePathEntry("node", nodeDir)

	agCodex := st.EnsureTarget("codex-cli")
	agCodex.ManagedInstall = true
	agCodex.InstallDir = codexDir
	agCodex.ConfigHome = codexHome
	agCodex.BackupDir = codexRes.BackupDir
	st.AddTargetPathEntry("codex-cli", codexDir)

	agClaude := st.EnsureTarget("claude-cli")
	agClaude.ManagedInstall = true
	agClaude.InstallDir = claudeDir
	agClaude.ConfigHome = claudeHome
	agClaude.BackupDir = claudeRes.BackupDir
	st.AddTargetPathEntry("claude-cli", claudeDir)

	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	origPathVal := strings.Join([]string{claudeDir, codexDir, nodeDir, existingPath}, string(os.PathListSeparator))
	userStore := &memPathStore{val: origPathVal}
	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.3.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
		e.PathStore = userStore
	})

	restore := ConfigureOptions{Agent: "claude", Restore: true, Yes: true}
	if err := eng.RunConfigure(context.Background(), restore); err == nil {
		t.Fatal("expected restore to reject the corrupt Claude manifest")
	}
	if err := os.WriteFile(claudeManifestPath, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSettingsPath, []byte(`{"user_added":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunConfigure(context.Background(), restore); err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Errorf("expected restore to reject invalid live settings.json, got %v", err)
	}

	for _, mustRemain := range []string{
		filepath.Join(codexHome, "config.toml"),
		filepath.Join(codexHome, config.BackupDirName, config.ManifestFile),
		claudeSettingsPath,
		filepath.Join(claudeHome, config.BackupDirName, config.ManifestFile),
		nodeDir,
		codexDir,
		claudeDir,
		filepath.Join(appHome, "state.json"),
	} {
		if _, statErr := os.Stat(mustRemain); statErr != nil {
			t.Fatalf("two-phase atomic pre-check violated: %s was mutated/removed on failure: %v", mustRemain, statErr)
		}
	}
	if userStore.val != origPathVal {
		t.Fatalf("user PATH mutated on failed pre-check: got %q want %q", userStore.val, origPathVal)
	}
}

func TestCorruptStateRecoveryInUninstallAndInstall(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	t.Run("RunUninstall recovers cleanly from corrupt state.json via FallbackFromDisk", func(t *testing.T) {
		appHome := filepath.Join(t.TempDir(), "agent-onboard")
		nodeDir := install.RuntimeDir(appHome, "node")
		npmDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
		binDir := filepath.Join(appHome, "bin")
		for _, dir := range []string{nodeDir, npmDir, binDir} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("managed-node"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(npmDir, "codex.cmd"), []byte("managed-codex"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "agent-onboard.exe"), []byte("managed-self"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appHome, "state.json"), []byte("{corrupt-json"), 0o600); err != nil {
			t.Fatal(err)
		}

		agentPathEntry := npmDir
		if runtime.GOOS != "windows" {
			agentPathEntry = filepath.Join(npmDir, "bin")
		}
		keepUserDir := filepath.Join(t.TempDir(), "keep-user-bin")
		userStore := &memPathStore{
			val: strings.Join([]string{binDir, agentPathEntry, nodeDir, keepUserDir}, string(os.PathListSeparator)),
		}

		var out, errOut bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.3.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.AppHome = appHome
			e.AgentHomeRoot = t.TempDir()
			e.PathStore = userStore
			e.ExePathFn = nil
			{
				exeVal := filepath.Join(t.TempDir(), "outside-agent-onboard.exe")
				e.ExePathFn = func() (string, error) { return exeVal, nil }
			}
		})

		if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex-cli", Yes: true}); err != nil {
			t.Fatalf("RunUninstall with corrupt state.json failed: %v", err)
		}
		if !strings.Contains(out.String(), "state.json") {
			t.Fatalf("expected corrupt state.json warning in output:\n%s", out.String())
		}
		if _, err := os.Stat(npmDir); !os.IsNotExist(err) {
			t.Fatal("expected recovered Codex CLI removed")
		}
		for _, p := range []string{nodeDir, binDir, filepath.Join(appHome, "state.json")} {
			if _, err := os.Stat(p); err != nil {
				t.Fatal(err)
			}
		}
		if userStore.val != strings.Join([]string{binDir, nodeDir, keepUserDir}, string(os.PathListSeparator)) {
			t.Fatalf("unexpected PATH after recovery: %q", userStore.val)
		}
	})

	t.Run("runInstallForAgent quarantines corrupt state.json to state.json.corrupt and rebuilds via FallbackFromDisk", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		appHome := filepath.Join(t.TempDir(), "agent-onboard")
		claudeNpmDir := filepath.Join(appHome, "agents", "claude-cli", "npm")
		if err := os.MkdirAll(claudeNpmDir, 0o755); err != nil {
			t.Fatal(err)
		}
		corruptBytes := "{corrupt-install-state"
		if err := os.WriteFile(filepath.Join(appHome, "state.json"), []byte(corruptBytes), 0o600); err != nil {
			t.Fatal(err)
		}

		sysBin := t.TempDir()
		userStore := &memPathStore{val: sysBin}
		winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		srcExe := filepath.Join(t.TempDir(), "agent-onboard.exe")
		if err := os.WriteFile(srcExe, []byte("self-exe"), 0o755); err != nil {
			t.Fatal(err)
		}

		var out, errOut bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.3.0-test"
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.AppHome = appHome
			e.AgentHomeRoot = t.TempDir()
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.ProxyOverride = &direct
			e.PathStore = userStore
			e.ExePathFn = nil
			{
				exeVal := srcExe
				e.ExePathFn = func() (string, error) { return exeVal, nil }
			}
			e.DetectOpts = &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "node" {
						return filepath.Join(sysBin, "node.exe"), "v22.14.0", true
					}
					if name == "codex" {
						return filepath.Join(sysBin, "codex.cmd"), "0.174.0", true
					}
					return "", "", false
				},
			}
		})

		if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "codex"}); err != nil {
			t.Fatalf("RunInstallWithOptions with corrupt state.json failed: %v", err)
		}
		if !strings.Contains(out.String(), "state.json.corrupt") {
			t.Fatalf("expected quarantine warning mentioning state.json.corrupt, got:\n%s", out.String())
		}
		gotCorrupt, err := os.ReadFile(filepath.Join(appHome, "state.json.corrupt"))
		if err != nil {
			t.Fatalf("expected state.json.corrupt to exist: %v", err)
		}
		if string(gotCorrupt) != corruptBytes {
			t.Fatalf("state.json.corrupt content = %q, want %q", string(gotCorrupt), corruptBytes)
		}
		rebuilt, err := state.Load(appHome, eng.Version)
		if err != nil {
			t.Fatalf("expected valid rebuilt state.json after recovery: %v", err)
		}
		if rebuilt.Targets["claude-cli"] == nil || rebuilt.Targets["claude-cli"].InstallDir != claudeNpmDir {
			t.Fatalf("expected FallbackFromDisk to preserve on-disk claude-cli dir %q, got %+v", claudeNpmDir, rebuilt.Targets["claude-cli"])
		}
	})
}

func TestOrphanBackupDirWithoutManifestDoesNotWedgeUninstall(t *testing.T) {
	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()

	// Simulate an orphan manifest-less backup directory left by an interrupted run.
	if err := os.MkdirAll(filepath.Join(codexHome, config.BackupDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(claudeHome, config.BackupDirName), 0o700); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
	})

	if err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "self", Yes: true}); err != nil {
		t.Fatalf("RunUninstall must not be wedged by orphan manifest-less backup dirs: %v", err)
	}
}

func TestStoreUninstallFailurePreservesConfigBackups(t *testing.T) {
	appHome := t.TempDir()
	codexHome := t.TempDir()

	cw := codex.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "sk-stage2-atomicity-test-123456",
		Model:    "gpt-5.4",
		TargetOS: "windows",
	}); err != nil {
		t.Fatalf("codex.Write: %v", err)
	}

	st := state.New("0.6.0-test")
	appTg := st.EnsureTarget(catalog.ComponentCodexApp)
	appTg.AuthScope = catalog.AuthScopeCodex
	appTg.InstallKind = state.InstallKindMSStore
	appTg.ManagedInstall = true
	appTg.PackageName = catalog.AppxNameCodexApp
	appTg.BackupDir = cw.BackupDir()
	if err := state.Save(appHome, st); err != nil {
		t.Fatalf("state.Save: %v", err)
	}

	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.6.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", t.TempDir())
		e.PathStore = &memPathStore{}
		e.DetectOpts = &detect.Options{
			AppHome:    appHome,
			OSOverride: &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
		}
		e.Runner = func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			return "", errors.New("simulated Remove-AppxPackage failure")
		}
	})

	err := eng.RunUninstall(context.Background(), UninstallOptions{Target: "codex-app", Yes: true})
	if err == nil || !strings.Contains(err.Error(), "simulated Remove-AppxPackage failure") {
		t.Fatalf("expected Store app uninstall failure, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(codexHome, "config.toml")); statErr != nil {
		t.Fatal(statErr)
	}
	if _, statErr := os.Stat(filepath.Join(cw.BackupDir(), config.ManifestFile)); statErr != nil {
		t.Fatal(statErr)
	}
	if _, statErr := os.Stat(filepath.Join(appHome, "state.json")); statErr != nil {
		t.Fatal(statErr)
	}
}

func TestUninstallSelfDoesNotInferSiblingFromBackup(t *testing.T) {
	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	appHome := filepath.Join(root, "app")
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	reg := agent.NewRegistry(codex.NewCLI(), codex.NewApp())

	engApp := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.6.0-test"
		e.Registry = reg
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{
			OSOverride: &win11,
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})

	sharedState := state.New("v0.6.0-test")
	tgApp := sharedState.EnsureTarget(catalog.ComponentCodexApp)
	tgApp.AuthScope = catalog.AuthScopeCodex
	tgApp.ManagedInstall = true
	backupDir := filepath.Join(codexHome, ".agent-onboard-backup")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, config.ManifestFile), []byte(`{"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := state.Save(appHome, sharedState); err != nil {
		t.Fatal(err)
	}
	if err := engApp.RunUninstall(context.Background(), UninstallOptions{Target: "self", Yes: true}); err != nil {
		t.Fatal(err)
	}
	saved, err := state.Load(appHome, engApp.Version)
	if err != nil || saved.Targets[catalog.ComponentCodexCLI] != nil || !saved.HasManagedTarget(catalog.ComponentCodexApp) || saved.Targets[catalog.ComponentCodexApp].BackupDir != "" {
		t.Fatalf("uninstall inferred install or backup records: %+v, %v", saved, err)
	}
}
