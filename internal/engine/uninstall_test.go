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
	p := ui.NewPrinter(strings.NewReader("n\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = p
		e.AppHome = appHome
		e.PathStore = &memPathStore{}
	})
	if err := eng.RunUninstall(context.Background(), UninstallOptions{}); err == nil {
		t.Fatalf("expected non-TTY uninstall refusal without --yes")
	}

	p.IsTTYFunc = func() bool { return true }
	if err := eng.RunUninstall(context.Background(), UninstallOptions{}); err != nil {
		t.Fatalf("cancelled uninstall returned error: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("cancelled uninstall should not delete appHome: %v", err)
	}
}

func TestRunDefaultDoubleClickQuickMenuAndLogCleanupOnUninstall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_menu","object":"response","output_text":"菜单验活通过"}`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"version":"v0.1.0-test","artifacts":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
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

	// Choice 4: verify via modular main menu
	var out1, errOut1 bytes.Buffer
	p1 := ui.NewPrinter(strings.NewReader("4\n0\n"), &out1, &errOut1)
	p1.IsTTYFunc = func() bool { return true }
	eng1 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p1
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.UpdateManifestURL = srv.URL + "/manifest.json"
	})
	if err := eng1.RunDefault(context.Background()); err != nil {
		t.Fatalf("modular menu choice 4 (verify) failed: %v", err)
	}
	if !strings.Contains(out1.String(), "AI 编程助手工作台") || !strings.Contains(out1.String(), "菜单验活通过") {
		t.Fatalf("unexpected menu choice 4 output:\n%s", out1.String())
	}

	// Choice 6 -> 2: update check via maintenance submenu
	var out3, errOut3 bytes.Buffer
	p3 := ui.NewPrinter(strings.NewReader("6\n2\n0\n"), &out3, &errOut3)
	p3.IsTTYFunc = func() bool { return true }
	eng3 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p3
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.UpdateManifestURL = srv.URL + "/manifest.json"
	})
	if err := eng3.RunDefault(context.Background()); err != nil {
		t.Fatalf("modular menu choice 5->2 (update) failed: %v", err)
	}
	if !strings.Contains(out3.String(), "已是最新版本") {
		t.Fatalf("unexpected menu choice 5->2 output:\n%s", out3.String())
	}

	// Choice 0: exit cleanly
	var out0, errOut0 bytes.Buffer
	p0 := ui.NewPrinter(strings.NewReader("0\n"), &out0, &errOut0)
	p0.IsTTYFunc = func() bool { return true }
	eng0 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.1.0-test"
		e.UI = p0
		e.SetAgentHome("codex", codexHome)
	})
	if err := eng0.RunDefault(context.Background()); err != nil {
		t.Fatalf("quick menu choice 0 failed: %v", err)
	}
	if !strings.Contains(out0.String(), "已退出") {
		t.Fatalf("unexpected menu choice 0 output:\n%s", out0.String())
	}

	// Verify RunUninstall closes an open DiagLogger handle and deletes appHome/logs cleanly on Windows.
	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	logger, err := ui.NewDiagLogger(filepath.Join(appHome, "logs"), 5)
	if err != nil {
		t.Fatalf("NewDiagLogger: %v", err)
	}
	var outU, errOutU bytes.Buffer
	pU := ui.NewPrinter(strings.NewReader(""), &outU, &errOutU)
	pU.Logger = logger
	engU := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.1.0-test"
		e.UI = pU
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.PathStore = &memPathStore{}
	})
	if err := engU.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("RunUninstall with open logger failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appHome, "logs")); !os.IsNotExist(err) {
		t.Fatalf("expected logs dir removed cleanly on uninstall even with open logger")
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
	userStore.val = userStore.val + string(os.PathListSeparator) + filepath.Dir(installedExe)
	var deferredExe, deferredBin, deferredHome string
	{
		exeVal := installedExe
		eng.ExePathFn = func() (string, error) { return exeVal, nil }
	}
	eng.DeferredSelfDeleteFn = func(exePath, binDir, aHome string) error {
		deferredExe, deferredBin, deferredHome = exePath, binDir, aHome
		return nil
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("RunUninstall (deferred): %v", err)
	}
	if deferredExe != installedExe || deferredBin != filepath.Join(appHome, "bin") || deferredHome != appHome {
		t.Fatalf("unexpected deferred delete args: exe=%q bin=%q home=%q", deferredExe, deferredBin, deferredHome)
	}
	if userStore.val != existingUserPath {
		t.Fatalf("expected user PATH restored to %q, got %q", existingUserPath, userStore.val)
	}
}

func TestDualAgentCoexistenceSharedNodeGCAndFullTeardown(t *testing.T) {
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
	if _, err := os.Stat(filepath.Join(appHome, "agents", "claude", "npm")); !os.IsNotExist(err) {
		t.Fatalf("expected Claude npm dir removed after single uninstall")
	}
	if _, err := os.Stat(filepath.Join(install.RuntimeDir(appHome, "node"), "node.exe")); err != nil {
		t.Fatalf("shared portable Node MUST remain while Codex is still managed: %v", err)
	}
	if !strings.Contains(userStore.val, install.RuntimeDir(appHome, "node")) {
		t.Fatalf("shared Node PATH entry must remain in user PATH, got %q", userStore.val)
	}
	if strings.Contains(userStore.val, filepath.Join(appHome, "agents", "claude", "npm")) {
		t.Fatalf("Claude exclusive PATH entry should be removed, got %q", userStore.val)
	}
	if !strings.Contains(out.String(), "自动保留") || !strings.Contains(out.String(), "Codex CLI") {
		t.Fatalf("expected shared Node preserved notice with DisplayName, got:\n%s", out.String())
	}

	// Codex must continue working cleanly.
	if err := eng.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err != nil {
		t.Fatalf("Codex verify after Claude uninstall failed: %v", err)
	}
	if responsesHits.Load() != 1 {
		t.Fatalf("expected 1 /openai/v1/responses hit, got %d", responsesHits.Load())
	}

	// 4. Full uninstall (--all) -> restores all configs & zero-trace teardown!
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("full uninstall (--all) failed: %v", err)
	}
	for _, p := range []string{
		filepath.Join(codexHome, "config.toml"),
		filepath.Join(codexHome, "auth.json"),
		filepath.Join(claudeHome, "settings.json"),
		filepath.Join(claudeHome, ".claude.json"),
		filepath.Join(appHome, "agents", "codex", "npm"),
		install.RuntimeDir(appHome, "node"),
		filepath.Join(appHome, "state.json"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after full uninstall", p)
		}
	}
	if userStore.val != existingPath {
		t.Fatalf("expected user PATH restored to %q, got %q", existingPath, userStore.val)
	}
}

func TestDualAgentUninstallFailClosedAndAllTeardown(t *testing.T) {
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
	_ = os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("node"), 0o755)
	_ = os.WriteFile(filepath.Join(codexDir, "codex.cmd"), []byte("codex"), 0o755)
	_ = os.WriteFile(filepath.Join(claudeDir, "claude.cmd"), []byte("claude"), 0o755)

	// Seed configs with backups for both Codex and Claude.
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

	// 1. Fail-Closed: uninstall --yes without --agent/--all MUST refuse when >=2 agents are managed.
	err = eng.RunUninstall(context.Background(), UninstallOptions{Yes: true})
	if err == nil || !strings.Contains(err.Error(), "托管多个 AI 助手") {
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

	// 3. Config backup pre-check BEFORE binary deletion: corrupt Codex manifest.json -> --all --yes
	// MUST abort before deleting any binary or PATH!
	codexManifest := filepath.Join(codexHome, config.BackupDirName, config.ManifestFile)
	goodCodexManifest, _ := os.ReadFile(codexManifest)
	if err := os.WriteFile(codexManifest, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err == nil {
		t.Fatalf("expected corrupt manifest failure on --all --yes")
	}
	if _, statErr := os.Stat(nodeDir); statErr != nil {
		t.Fatalf("must NOT delete node dir when config restore pre-check failed: %v", statErr)
	}
	if _, statErr := os.Stat(claudeDir); statErr != nil {
		t.Fatalf("must NOT delete claude dir when config restore pre-check failed: %v", statErr)
	}
	if err := os.WriteFile(codexManifest, goodCodexManifest, 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. --all --yes MUST cleanly wipe both agents, shared Node, state.json, and PATH!
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true, Force: true}); err != nil {
		t.Fatalf("uninstall --all --yes --force failed: %v", err)
	}
	for _, p := range []string{
		filepath.Join(codexHome, "config.toml"),
		filepath.Join(codexHome, "auth.json"),
		filepath.Join(claudeHome, "settings.json"),
		filepath.Join(claudeHome, ".claude.json"),
		nodeDir,
		codexDir,
		claudeDir,
		filepath.Join(appHome, "state.json"),
	} {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("expected %s removed after --all --yes --force", p)
		}
	}
	if userStore.val != existingPath {
		t.Fatalf("expected user PATH restored to %q, got %q", existingPath, userStore.val)
	}
}

func TestUninstallAllTwoPhaseAtomicPrecheckCodexIntactClaudeTampered(t *testing.T) {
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

	// Must abort in Phase 1 PlanRestore BEFORE mutating Codex config/backup or deleting any binary/PATH!
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err == nil {
		t.Fatalf("expected uninstall --all --yes to fail when Claude settings.json is tampered")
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

		if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
			t.Fatalf("RunUninstall with corrupt state.json failed: %v", err)
		}
		if !strings.Contains(out.String(), "state.json") {
			t.Fatalf("expected corrupt state.json warning in output:\n%s", out.String())
		}
		for _, p := range []string{nodeDir, npmDir, binDir, filepath.Join(appHome, "state.json")} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed on uninstall recovery, stat err=%v", p, err)
			}
		}
		if userStore.val != keepUserDir {
			t.Fatalf("expected user PATH restored to %q, got %q", keepUserDir, userStore.val)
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

	if managed := eng.discoverManagedAgents(nil); len(managed) != 0 {
		t.Fatalf("orphan manifest-less backup dirs must not mark agents as managed, got %d", len(managed))
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("RunUninstall must not be wedged by orphan manifest-less backup dirs: %v", err)
	}
}

func TestFullUninstallStage2FailureDoesNotRestoreConfigBackups(t *testing.T) {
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

	err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true})
	if err == nil || !strings.Contains(err.Error(), "simulated Remove-AppxPackage failure") {
		t.Fatalf("expected Stage 2 Store app uninstall failure, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(codexHome, "config.toml")); statErr != nil {
		t.Fatalf("Stage 3 MUST NOT restore/remove config.toml when Stage 2 fails: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(cw.BackupDir(), config.ManifestFile)); statErr != nil {
		t.Fatalf("Stage 3 MUST NOT consume backup manifest when Stage 2 fails: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(appHome, "state.json")); statErr != nil {
		t.Fatalf("state.json MUST remain intact when Stage 2 fails: %v", statErr)
	}
}
