package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"github.com/dingjiai/agent-onboard/internal/verify"
)

func TestWave3_UCI6_ManagedSubdirFreezeAndIdempotentAdapterRepair(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	if got := codex.New().Meta().ManagedSubdir; got != "npm-global" {
		t.Fatalf("UCI-6 violated: codex ManagedSubdir = %q, want %q", got, "npm-global")
	}
	if got := claude.New().Meta().ManagedSubdir; got != "agents/claude/npm" {
		t.Fatalf("UCI-6 violated: claude ManagedSubdir = %q, want %q", got, "agents/claude/npm")
	}

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	if got := install.ManagedInstallDir(appHome, codex.New().Meta().ManagedSubdir); got != filepath.Join(appHome, "npm-global") {
		t.Fatalf("codex ManagedInstallDir = %q, want %q", got, filepath.Join(appHome, "npm-global"))
	}
	if got := install.ManagedInstallDir(appHome, claude.New().Meta().ManagedSubdir); got != filepath.Join(appHome, "agents", "claude", "npm") {
		t.Fatalf("claude ManagedInstallDir = %q, want %q", got, filepath.Join(appHome, "agents", "claude", "npm"))
	}

	// Seed an existing managed Node + managed Codex install needing .ps1 removal, .cmd Node pin, and PATH repair.
	nodeDir := filepath.Join(appHome, "node")
	npmGlobalDir := filepath.Join(appHome, "npm-global")
	for _, d := range []string{nodeDir, npmGlobalDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	nodeExe := filepath.Join(nodeDir, "node.exe")
	if err := os.WriteFile(nodeExe, []byte("managed-node"), 0o755); err != nil {
		t.Fatal(err)
	}
	codexPs1 := filepath.Join(npmGlobalDir, "codex.ps1")
	if err := os.WriteFile(codexPs1, []byte("# leftover ps1"), 0o644); err != nil {
		t.Fatal(err)
	}
	codexCmd := filepath.Join(npmGlobalDir, "codex.cmd")
	origShim := strings.Join([]string{
		"@ECHO off",
		"GOTO start",
		":find_dp0",
		"SET dp0=%~dp0",
		"EXIT /b",
		":start",
		"@SETLOCAL",
		"CALL :find_dp0",
		`IF EXIST "%dp0%\node.exe" (`,
		`  SET "_prog=%dp0%\node.exe"`,
		") ELSE (",
		`  SET "_prog=node"`,
		`  SET PATHEXT=%PATHEXT:;.JS;=;%`,
		")",
		`ENDLOCAL & GOTO #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\node_modules\@openai\codex\bin\codex.js" %*`,
		"",
	}, "\r\n")
	if err := os.WriteFile(codexCmd, []byte(origShim), 0o755); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	userBin := filepath.Join(t.TempDir(), "user-bin")
	userStore := &memPathStore{val: userBin}
	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.PathStore = userStore
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					return nodeExe, "v22.14.0", true
				case "codex":
					return codexCmd, "0.174.0", true
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		}
	})

	if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunInstallWithOptions(codex) repair failed: %v", err)
	}
	if _, err := os.Stat(codexPs1); !os.IsNotExist(err) {
		t.Fatalf("expected codex.ps1 removed during idempotent Adapter.Install repair, stat err=%v", err)
	}
	repairedCmd, err := os.ReadFile(codexCmd)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(repairedCmd), ":ao_managed_node") || !strings.Contains(string(repairedCmd), "@SETLOCAL DISABLEDELAYEDEXPANSION") {
		t.Fatalf("expected codex.cmd pinned with :ao_managed_node and @SETLOCAL DISABLEDELAYEDEXPANSION (RT-NEW-10), got:\n%s", string(repairedCmd))
	}
	if !strings.Contains(userStore.val, npmGlobalDir) {
		t.Fatalf("expected repaired user PATH to contain %s, got %q", npmGlobalDir, userStore.val)
	}
}

type failingDetectAdapter struct {
	home string
}

func (f *failingDetectAdapter) Meta() agent.Meta {
	return agent.Meta{ID: "broken", DisplayName: "BrokenAgent", BinaryName: "broken"}
}
func (f *failingDetectAdapter) ConfigHome(agent.RuntimeDeps) (string, error) { return f.home, nil }
func (f *failingDetectAdapter) Detect(context.Context, agent.RuntimeDeps, *detect.Report) (*agent.DetectResult, error) {
	return nil, errors.New("simulated adapter detect failure")
}
func (f *failingDetectAdapter) Install(context.Context, agent.RuntimeDeps, *agent.DetectResult, *state.State) error {
	return nil
}
func (f *failingDetectAdapter) Config(agent.RuntimeDeps) (config.Writer, error) {
	return nil, errors.New("simulated config writer init error")
}
func (f *failingDetectAdapter) SelectModel([]string) (string, bool) { return "m", true }
func (f *failingDetectAdapter) Verify(context.Context, agent.RuntimeDeps, *config.CurrentConfig) (*verify.ProbeResult, error) {
	return nil, nil
}
func (f *failingDetectAdapter) WrapUpHints(*agent.DetectResult, *config.WriteResult) agent.WrapUpInfo {
	return agent.WrapUpInfo{}
}

func TestWave3_UCI7_And_ENG_P1_8_ReadOnlyDoctorFutureSchemaAndDetectErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	brokenHome := t.TempDir()

	// Seed future SchemaVersion 99 state.json on disk.
	futureStateJSON := []byte("{\n  \"schema_version\": 99,\n  \"version\": \"9.9.9\"\n}\n")
	statePath := filepath.Join(appHome, "state.json")
	if err := os.WriteFile(statePath, futureStateJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.CodexHome = codexHome
		e.ClaudeHome = claudeHome
		e.EnvAuditFn = nil // Exercise real read-only directory inspection (ENG-P1-8)!
		e.Registry = agent.NewRegistry(
			codex.New(),
			&claude.Adapter{FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) { return `C:\Git\bin\bash.exe`, true }},
			&failingDetectAdapter{home: brokenHome},
		)
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			TargetHome:     codexHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
				return `C:\bin\tool`, "v22.14.0", true
			},
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		}
	})

	rep, err := eng.RunDoctor(context.Background())
	if err != nil {
		t.Fatalf("RunDoctor with future schema v99 and adapter detect error must stay operational: %v", err)
	}

	// 1. Zero write-probe files created in codexHome, claudeHome, or brokenHome; state.json untouched in appHome.
	for _, dir := range []string{codexHome, claudeHome, brokenHome} {
		entries, rErr := os.ReadDir(dir)
		if rErr != nil {
			t.Fatal(rErr)
		}
		if len(entries) != 0 {
			t.Fatalf("RunDoctor must be 100%% read-only (0 probe files in %s), found %d entries", dir, len(entries))
		}
	}
	gotStateBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotStateBytes, futureStateJSON) {
		t.Fatalf("RunDoctor mutated future v99 state.json:\ngot:  %s\nwant: %s", gotStateBytes, futureStateJSON)
	}

	// 2. Both future state.json warning and failingDetectAdapter error must be surfaced in rep.Items.
	foundFutureWarn := false
	foundAdapterErr := false
	for _, item := range rep.Items {
		if item.Name == "状态文件 (state.json)" && item.Status == detect.StatusWarn && strings.Contains(item.Fix, filepath.Join(appHome, "bin")) {
			foundFutureWarn = true
		}
		if item.Name == "BrokenAgent" && item.Status == detect.StatusWarn && strings.Contains(item.Detail, "simulated adapter detect failure") {
			foundAdapterErr = true
		}
	}
	if !foundFutureWarn {
		t.Fatalf("expected future SchemaVersion warning with installed binary hint in rep.Items: %+v", rep.Items)
	}
	if !foundAdapterErr {
		t.Fatalf("expected failingDetectAdapter error surfaced as CheckItem in rep.Items: %+v", rep.Items)
	}
}

func TestWave3_UCI8_FullUninstallUnlinksInstanceLockAndRemovesAppHome(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	codexHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(appHome, "npm-global"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "sk-uci8-clean-uninstall-123456",
		Model:    "gpt-5.4-codex",
		TargetOS: runtime.GOOS,
	}); err != nil {
		t.Fatal(err)
	}

	st := state.New("0.2.0-test")
	ag := st.EnsureAgent("codex")
	ag.ManagedInstall = true
	ag.InstallDir = filepath.Join(appHome, "npm-global")
	ag.ConfigHome = codexHome
	ag.BackupDir = filepath.Join(codexHome, config.BackupDirName)
	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.AppHome = appHome
		e.CodexHome = codexHome
		e.ExePathFn = nil
		e.SelfExePath = filepath.Join(t.TempDir(), "external-agent-onboard.exe")
	})

	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("RunUninstall(--all --yes) failed: %v", err)
	}

	lockPath := filepath.Join(appHome, ".agent-onboard.lock")
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("UCI-8 violated: .agent-onboard.lock remained after full uninstall: %v", err)
	}
	if _, err := os.Stat(appHome); !os.IsNotExist(err) {
		t.Fatalf("UCI-8 violated: appHome %s remained after full uninstall: %v", appHome, err)
	}
}

func TestWave3_UCI9_RunUpdateSelfUpdateIntegration(t *testing.T) {
	newPayload := []byte("verified-v0.3.0-selfupdate-binary")
	sum := sha256.Sum256(newPayload)
	validSHA := hex.EncodeToString(sum[:])
	platformKey := runtime.GOOS + "/" + runtime.GOARCH

	t.Run("RejectsNonSemVerRemoteManifestFailClosed", func(t *testing.T) {
		for _, badVer := range []string{"0.2", "latest", "+0.+1.+5"} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": badVer,
					"artifacts": map[string]any{
						platformKey: map[string]string{
							"url":    "https://get.dingjiai.com/bin",
							"sha256": validSHA,
						},
					},
				})
			}))
			fakeExe := filepath.Join(t.TempDir(), "agent-onboard.exe")
			if err := os.WriteFile(fakeExe, []byte("orig"), 0o755); err != nil {
				srv.Close()
				t.Fatal(err)
			}
			eng := testEngineBuilder(t, func(e *Engine) {
				e.Version = "0.1.4"
				e.HTTPClient = srv.Client()
				e.UpdateManifestURL = srv.URL + "/manifest.json"
				e.ExePathFn = func() (string, error) { return fakeExe, nil }
			})
			err := eng.RunUpdate(context.Background(), UpdateOptions{})
			srv.Close()
			if err == nil {
				t.Fatalf("expected fail-closed error for non-SemVer remote version %q", badVer)
			}
			got, _ := os.ReadFile(fakeExe)
			if string(got) != "orig" {
				t.Fatalf("binary modified despite non-SemVer manifest %q", badVer)
			}
		}
	})

	t.Run("Blocks302RedirectToNonLoopbackHTTPAndPreValidates64HexSHA256", func(t *testing.T) {
		var binHits atomic.Int32
		mode := "redirect"
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				if mode == "redirect" {
					http.Redirect(w, r, "http://evil.example.com/manifest.json", http.StatusFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": "0.3.0",
					"artifacts": map[string]any{
						platformKey: map[string]string{
							"url":    srv.URL + "/bin",
							"sha256": "short-invalid-hex",
						},
					},
				})
			case "/bin":
				binHits.Add(1)
				_, _ = w.Write(newPayload)
			}
		}))
		defer srv.Close()

		fakeExe := filepath.Join(t.TempDir(), "agent-onboard.exe")
		if err := os.WriteFile(fakeExe, []byte("orig"), 0o755); err != nil {
			t.Fatal(err)
		}
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.1.4"
			e.HTTPClient = srv.Client()
			e.UpdateManifestURL = srv.URL + "/manifest.json"
			e.ExePathFn = func() (string, error) { return fakeExe, nil }
		})

		// 1. 302 redirect from loopback HTTP to external plaintext HTTP must be blocked per-hop (ENG-P0-1).
		if err := eng.RunUpdate(context.Background(), UpdateOptions{}); err == nil {
			t.Fatalf("expected 302 redirect to external plaintext HTTP to be rejected")
		}

		// 2. Malformed SHA-256 must fail BEFORE downloading binary (RT-NEW-4).
		mode = "badsha"
		if err := eng.RunUpdate(context.Background(), UpdateOptions{}); err == nil {
			t.Fatalf("expected malformed SHA-256 to be rejected pre-download")
		}
		if binHits.Load() != 0 {
			t.Fatalf("expected 0 binary download hits when SHA-256 format is invalid, got %d", binHits.Load())
		}
	})

	t.Run("RefreshesInstalledAppHomeBinCopyWhenUpdatingExternalBinary", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": "0.3.0",
					"artifacts": map[string]any{
						platformKey: map[string]string{
							"url":    srv.URL + "/bin",
							"sha256": validSHA,
						},
					},
				})
			case "/bin":
				_, _ = w.Write(newPayload)
			}
		}))
		defer srv.Close()

		appHome := t.TempDir()
		installedBin := filepath.Join(appHome, "bin", install.SelfBinaryName(runtime.GOOS))
		if err := os.MkdirAll(filepath.Dir(installedBin), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(installedBin, []byte("old-installed-v0.1.4"), 0o755); err != nil {
			t.Fatal(err)
		}

		downloadsExe := filepath.Join(t.TempDir(), install.SelfBinaryName(runtime.GOOS))
		if err := os.WriteFile(downloadsExe, []byte("old-downloads-v0.1.4"), 0o755); err != nil {
			t.Fatal(err)
		}

		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.1.4"
			e.AppHome = appHome
			e.HTTPClient = srv.Client()
			e.UpdateManifestURL = srv.URL + "/manifest.json"
			e.ExePathFn = func() (string, error) { return downloadsExe, nil }
		})

		if err := eng.RunUpdate(context.Background(), UpdateOptions{}); err != nil {
			t.Fatalf("RunUpdate failed: %v", err)
		}
		for _, p := range []string{downloadsExe, installedBin} {
			got, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("read %s: %v", p, err)
			}
			if !bytes.Equal(got, newPayload) {
				t.Fatalf("expected %s updated to new payload, got %q", p, string(got))
			}
		}
	})
}

func TestWave3_UCI10_DoctorJSONSchemaV1ExactKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	writableTrue := true

	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.CodexHome = codexHome
		e.ClaudeHome = claudeHome
		e.Registry = agent.NewRegistry(
			codex.New(),
			&claude.Adapter{FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) { return `C:\Git\bin\bash.exe`, true }},
		)
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.EnvAuditFn = func(string, string) detect.EnvAudit {
			return detect.EnvAudit{
				System32InPath:     true,
				TargetHomeWritable: &writableTrue,
				AppHomeWritable:    &writableTrue,
			}
		}
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			TargetHome:     codexHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					return `C:\node\node.exe`, "v22.14.0", true
				case "codex":
					return `C:\npm\codex.cmd`, "0.174.0", true
				case "claude":
					return `C:\claude\claude.cmd`, "2.1.0", true
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return true, `C:\CodexApp\Codex.exe` },
		}
	})

	if _, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
		t.Fatalf("RunDoctorWithOptions(JSON: true): %v", err)
	}

	var root map[string]any
	if err := json.Unmarshal(out.Bytes(), &root); err != nil {
		t.Fatalf("unmarshal doctor JSON: %v\nraw:\n%s", err, out.String())
	}
	if root["schema_version"] != float64(1) {
		t.Fatalf("schema_version = %v, want 1", root["schema_version"])
	}
	repMap, ok := root["report"].(map[string]any)
	if !ok {
		t.Fatalf("missing report object: %+v", root)
	}
	for key, want := range map[string]any{
		"codex_cli_found":   true,
		"codex_cli_version": "0.174.0",
		"codex_cli_path":    `C:\npm\codex.cmd`,
		"codex_app_found":   true,
		"codex_app_path":    `C:\CodexApp\Codex.exe`,
	} {
		if got, exists := repMap[key]; !exists || got != want {
			t.Fatalf("UCI-10 violated: report[%q] = %#v (exists=%v), want %#v", key, got, exists, want)
		}
	}
	envAuditMap, ok := repMap["env_audit"].(map[string]any)
	if !ok {
		t.Fatalf("missing report.env_audit object: %+v", repMap)
	}
	if got, exists := envAuditMap["codex_home_writable"]; !exists || got != true {
		t.Fatalf("UCI-10 violated: report.env_audit.codex_home_writable = %#v (exists=%v), want true", got, exists)
	}
	if _, leakedInternal := envAuditMap["target_home_writable"]; leakedInternal {
		t.Fatalf("UCI-10 violated: internal target_home_writable key leaked onto doctor --json v1 wire")
	}
}

func TestWave3_RT_NEW_2_ConfigureBaseURLTransportPolicy(t *testing.T) {
	var networkHits atomic.Int32
	mockClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			networkHits.Add(1)
			body := `{"data":[{"id":"gpt-5.4-codex"}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}),
	}

	// 1. Private LAN HTTP -> non-blocking [提示] note, allowed in --yes mode.
	t.Run("PrivateLANHTTPPrintsHintAndProceeds", func(t *testing.T) {
		networkHits.Store(0)
		var out, errOut bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.HTTPClient = mockClient
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-rt-new-2-transport-guard-123456")
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{
			Agent:   "codex",
			BaseURL: "http://192.168.1.50:11434/v1",
			Yes:     true,
		}); err != nil {
			t.Fatalf("expected private LAN HTTP to succeed with hint, got: %v", err)
		}
		if !strings.Contains(out.String(), "[提示]") || !strings.Contains(out.String(), "192.168.1.50") {
			t.Fatalf("expected non-blocking LAN HTTP [提示] in output, got:\n%s", out.String())
		}
		if networkHits.Load() == 0 {
			t.Fatalf("expected mock probe executed for private LAN HTTP")
		}
	})

	// 2. Public internet plaintext HTTP in --yes mode WITHOUT AllowInsecureHTTP -> Fail-Closed with ZERO network packets!
	t.Run("PublicHTTPYesModeFailsClosedBeforeTransmittingKey", func(t *testing.T) {
		networkHits.Store(0)
		codexHome := t.TempDir()
		var out, errOut bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.CodexHome = codexHome
			e.HTTPClient = mockClient
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-rt-new-2-transport-guard-123456")
		err := eng.RunConfigure(context.Background(), ConfigureOptions{
			Agent:   "codex",
			BaseURL: "http://api.public-relay.example.com/v1",
			Yes:     true,
		})
		if err == nil {
			t.Fatalf("expected public plaintext HTTP in --yes mode to fail closed")
		}
		if networkHits.Load() != 0 {
			t.Fatalf("API key was transmitted (%d requests) before public HTTP block!", networkHits.Load())
		}
		if _, statErr := os.Stat(filepath.Join(codexHome, "config.toml")); !os.IsNotExist(statErr) {
			t.Fatalf("config.toml must not be written when public HTTP is blocked")
		}
	})

	// 3. Public internet plaintext HTTP in --yes mode WITH AllowInsecureHTTP -> succeeds.
	t.Run("PublicHTTPYesModeWithAllowInsecureHTTPSucceeds", func(t *testing.T) {
		networkHits.Store(0)
		var out, errOut bytes.Buffer
		eng := testEngineBuilder(t, func(e *Engine) {
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.HTTPClient = mockClient
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-rt-new-2-transport-guard-123456")
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{
			Agent:             "codex",
			BaseURL:           "http://api.public-relay.example.com/v1",
			Yes:               true,
			AllowInsecureHTTP: true,
		}); err != nil {
			t.Fatalf("expected AllowInsecureHTTP=true to permit public HTTP in --yes mode: %v", err)
		}
		if networkHits.Load() == 0 {
			t.Fatalf("expected probe executed when AllowInsecureHTTP=true")
		}
	})

	// 4. Interactive TTY mode declining public HTTP Confirm -> cancels cleanly with ZERO network packets!
	t.Run("PublicHTTPInteractiveDeclineSendsZeroPackets", func(t *testing.T) {
		networkHits.Store(0)
		codexHome := t.TempDir()
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("n\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := testEngineBuilder(t, func(e *Engine) {
			e.UI = p
			e.CodexHome = codexHome
			e.HTTPClient = mockClient
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-rt-new-2-transport-guard-123456")
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{
			Agent:   "codex",
			BaseURL: "http://api.public-relay.example.com/v1",
			Yes:     false,
		}); err != nil {
			t.Fatalf("declining public HTTP confirm should cancel cleanly, got: %v", err)
		}
		if networkHits.Load() != 0 {
			t.Fatalf("API key was transmitted (%d requests) despite declining public HTTP confirmation!", networkHits.Load())
		}
		if _, statErr := os.Stat(filepath.Join(codexHome, "config.toml")); !os.IsNotExist(statErr) {
			t.Fatalf("config.toml must not be written after declining public HTTP confirmation")
		}
	})

	// 5. Interactive TTY mode explicitly approving public HTTP Confirm -> succeeds.
	t.Run("PublicHTTPInteractiveConfirmProceeds", func(t *testing.T) {
		networkHits.Store(0)
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("y\ny\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := testEngineBuilder(t, func(e *Engine) {
			e.UI = p
			e.HTTPClient = mockClient
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-rt-new-2-transport-guard-123456")
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{
			Agent:   "codex",
			BaseURL: "http://api.public-relay.example.com/v1",
			Yes:     false,
		}); err != nil {
			t.Fatalf("expected interactive public HTTP approval to succeed, got: %v", err)
		}
		if networkHits.Load() == 0 {
			t.Fatalf("expected probe executed after interactive approval")
		}
	})
}

func TestWave3_ENG_P1_2_3_4_6_And_A_NEW_2_3_4_Regressions(t *testing.T) {
	t.Run("ENG_P1_2_UninstallFailsClosedOnAdapterConfigError", func(t *testing.T) {
		appHome := t.TempDir()
		st := state.New("0.2.0-test")
		st.EnsureAgent("broken").ManagedInstall = true
		if err := state.Save(appHome, st); err != nil {
			t.Fatal(err)
		}
		eng := testEngineBuilder(t, func(e *Engine) {
			e.AppHome = appHome
			e.Registry = agent.NewRegistry(&failingDetectAdapter{home: t.TempDir()})
		})
		err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "broken", Yes: true})
		if err == nil || !strings.Contains(err.Error(), "simulated config writer init error") {
			t.Fatalf("expected Phase-1 fail-closed error from Adapter.Config, got: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(appHome, "state.json")); statErr != nil {
			t.Fatalf("state.json must remain untouched when Phase 1 fails closed: %v", statErr)
		}
	})

	t.Run("ENG_P1_3_And_A_NEW_3_StateSaveFailureSurfacedAndOnDiskBackupPreventsFullWipe", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		}))
		defer srv.Close()

		// Part A: RunConfigure must return an error if state.Save fails (e.g. state.json is a directory).
		badAppHome := t.TempDir()
		if err := os.MkdirAll(filepath.Join(badAppHome, "state.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		engSaveFail := testEngineBuilder(t, func(e *Engine) {
			e.AppHome = badAppHome
			e.HTTPClient = srv.Client()
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-a-new-3-regression-123456")
		errSave := engSaveFail.RunConfigure(context.Background(), ConfigureOptions{
			Agent:   "codex",
			BaseURL: srv.URL,
			Yes:     true,
		})
		if errSave == nil || !strings.Contains(errSave.Error(), "状态") {
			t.Fatalf("expected RunConfigure to surface state.Load/Save failure instead of silent split-brain, got: %v", errSave)
		}

		// Part B: Single-agent uninstall of codex when claude exists ONLY as an on-disk backup manifest
		// must preserve shared node, bin, state.json, and claude config!
		appHome := filepath.Join(t.TempDir(), "agent-onboard")
		nodeDir := filepath.Join(appHome, "node")
		binDir := filepath.Join(appHome, "bin")
		codexNpmDir := filepath.Join(appHome, "npm-global")
		for _, d := range []string{nodeDir, binDir, codexNpmDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		_ = os.WriteFile(filepath.Join(nodeDir, "node.exe"), []byte("shared-node"), 0o755)
		_ = os.WriteFile(filepath.Join(binDir, "agent-onboard.exe"), []byte("self"), 0o755)

		codexHome := t.TempDir()
		claudeHome := t.TempDir()
		if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
			BaseURL: "https://api.example.com/v1",
			APIKey:  "sk-codex-single-uninstall-1234",
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := claude.NewClaudeWriter(claudeHome).Write(config.WriteOptions{
			BaseURL: "https://api.anthropic.example.com",
			APIKey:  "sk-claude-untracked-on-disk-1234",
			Model:   "claude-sonnet-4-5",
		}); err != nil {
			t.Fatal(err)
		}

		// Save state.json mentioning ONLY codex (omitting claude to simulate prior drift).
		st := state.New("0.2.0-test")
		st.EnsureRuntime("node").InstallDir = nodeDir
		st.ManagedNodeDir = nodeDir
		st.AddRuntimeUser("node", "codex")
		ag := st.EnsureAgent("codex")
		ag.ManagedInstall = true
		ag.InstallDir = codexNpmDir
		ag.ConfigHome = codexHome
		ag.BackupDir = filepath.Join(codexHome, config.BackupDirName)
		if err := state.Save(appHome, st); err != nil {
			t.Fatal(err)
		}

		engSingle := testEngineBuilder(t, func(e *Engine) {
			e.AppHome = appHome
			e.CodexHome = codexHome
			e.ClaudeHome = claudeHome
			e.ExePathFn = nil
			e.SelfExePath = filepath.Join(t.TempDir(), "external.exe")
		})
		if err := engSingle.RunUninstall(context.Background(), UninstallOptions{Agent: "codex", Yes: true}); err != nil {
			t.Fatalf("single-agent RunUninstall(codex) failed: %v", err)
		}

		if _, err := os.Stat(codexNpmDir); !os.IsNotExist(err) {
			t.Fatalf("expected codex managed dir removed, stat err=%v", err)
		}
		for _, mustStay := range []string{
			binDir,
			filepath.Join(appHome, "state.json"),
			filepath.Join(claudeHome, "settings.json"),
			filepath.Join(claudeHome, config.BackupDirName, config.ManifestFile),
		} {
			if _, err := os.Stat(mustStay); err != nil {
				t.Fatalf("ENG-P1-3/A-NEW-3 violated: %s was wiped during single-agent codex uninstall: %v", mustStay, err)
			}
		}
	})

	t.Run("A_NEW_2_CrossAgentPhase2FailureRollsBackEarlierAgentsAndAllowsCleanRetry", func(t *testing.T) {
		appHome := filepath.Join(t.TempDir(), "agent-onboard")
		codexHome := t.TempDir()
		claudeHome := t.TempDir()

		// Pre-existing user files so restore writes back via WritePrivateFile.
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("# user comment\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claudeHome, "settings.json"), []byte("{\"theme\":\"dark\"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
			BaseURL: "https://api.example.com/v1",
			APIKey:  "sk-phase2-rollback-codex-1234",
			Model:   "gpt-5.4-codex",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := claude.NewClaudeWriter(claudeHome).Write(config.WriteOptions{
			BaseURL: "https://api.anthropic.example.com",
			APIKey:  "sk-phase2-rollback-claude-1234",
			Model:   "claude-sonnet-4-5",
		}); err != nil {
			t.Fatal(err)
		}

		codexManagedSnapshot, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}

		claudeSettingsPath := filepath.Join(claudeHome, "settings.json")
		faultActive := true
		restoreHook := config.SetPrivateFileWriterForTest(func(path string, data []byte, perm os.FileMode) (bool, string, error) {
			if faultActive && filepath.Clean(path) == filepath.Clean(claudeSettingsPath) {
				return false, "", errors.New("simulated Phase-2 write failure on Claude settings.json")
			}
			if wErr := os.WriteFile(path, data, perm); wErr != nil {
				return false, "", wErr
			}
			return true, "", nil
		})
		defer restoreHook()

		eng := testEngineBuilder(t, func(e *Engine) {
			e.AppHome = appHome
			e.CodexHome = codexHome
			e.ClaudeHome = claudeHome
			e.ExePathFn = nil
			e.SelfExePath = filepath.Join(t.TempDir(), "external.exe")
		})

		if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err == nil {
			t.Fatalf("expected Phase-2 write failure on Claude settings.json")
		}

		// Codex config.toml and backup manifest MUST have been rolled back intact!
		gotCodexAfterFail, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotCodexAfterFail, codexManagedSnapshot) {
			t.Fatalf("A-NEW-2 violated: Codex config.toml was not rolled back on Claude Phase-2 failure:\ngot:\n%s\nwant:\n%s", gotCodexAfterFail, codexManagedSnapshot)
		}
		for _, manifest := range []string{
			filepath.Join(codexHome, config.BackupDirName, config.ManifestFile),
			filepath.Join(claudeHome, config.BackupDirName, config.ManifestFile),
		} {
			if _, err := os.Stat(manifest); err != nil {
				t.Fatalf("A-NEW-2 violated: %s missing after Phase-2 rollback: %v", manifest, err)
			}
		}

		// Clear fault -> retry uninstall --all must succeed cleanly with zero false tamper error!
		faultActive = false
		if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
			t.Fatalf("retry RunUninstall(--all) after Phase-2 rollback failed: %v", err)
		}
	})

	t.Run("ENG_P1_4_TTYCtrlCDuringProbeModelsAbortsImmediately", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancelClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cancel()
				return nil, context.Canceled
			}),
		}

		promptCalls := 0
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("https://api.example.com/v1\nSHOULD_NOT_BE_READ\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ReadSecretFn = func(string) (string, error) {
			promptCalls++
			return "sk-ctrlc-probe-abort-123456", nil
		}

		eng := testEngineBuilder(t, func(e *Engine) {
			e.UI = p
			e.HTTPClient = cancelClient
		})
		err := eng.RunConfigure(ctx, ConfigureOptions{Agent: "codex"})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected immediate context.Canceled return on 1st Ctrl+C, got: %v", err)
		}
		if promptCalls != 1 {
			t.Fatalf("ENG-P1-4 violated: expected 1 secret prompt call (no retry loop after Ctrl+C), got %d", promptCalls)
		}
	})

	t.Run("ENG_P1_6_ExePathPriorityAnd_A_NEW_4_ClaudeNeverResolvesCodexHome", func(t *testing.T) {
		eng := testEngineBuilder(t, func(e *Engine) {
			e.ExePathFn = func() (string, error) { return "/prio1/exe", nil }
			e.ExecutablePathFn = func() (string, error) { return "/prio2/exe", nil }
			e.SelfExePath = "/prio3/exe"
		})
		p1, err := eng.exePathFunc()()
		if err != nil || p1 != "/prio1/exe" || eng.resolveCurrentExe() != "/prio1/exe" {
			t.Fatalf("ENG-P1-6 violated: exePathFunc=%q resolveCurrentExe=%q", p1, eng.resolveCurrentExe())
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"input_tokens":1}`))
		}))
		defer srv.Close()
		engClaude := testEngineBuilder(t, func(e *Engine) {
			e.HTTPClient = srv.Client()
			e.CodexHome = ""
			e.ClaudeHome = t.TempDir()
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-claude-only-no-codex-home-12345")
		if err := engClaude.RunConfigure(context.Background(), ConfigureOptions{
			Agent:   "claude",
			BaseURL: srv.URL,
			Yes:     true,
		}); err != nil {
			t.Fatalf("RunConfigure(claude) failed: %v", err)
		}
		if engClaude.CodexHome != "" {
			t.Fatalf("A-NEW-4 violated: running --agent claude eagerly populated CodexHome=%q", engClaude.CodexHome)
		}
	})
}
