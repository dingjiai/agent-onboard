package engine

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type memPathStore struct{ val string }

func (m *memPathStore) Get() (string, error) { return m.val, nil }
func (m *memPathStore) Set(v string) error   { m.val = v; return nil }

func makeFakeNodeZip(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string]string{
		"node-v22.14.0-win-x64/node.exe":     "fake-node",
		"node-v22.14.0-win-x64/npm.cmd":      "fake-npm",
		"node-v22.14.0-win-x64/npm.ps1":      "fake-ps1",
		"node-v22.14.0-win-x64/npx.ps1":      "fake-ps1",
		"node-v22.14.0-win-x64/corepack.ps1": "fake-ps1",
	} {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:])
}

func TestRunDoctorBlockingReturnsExitCode60(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	badOS := detect.OSInfo{GOOS: "windows", GOARCH: "386", Display: "Windows 7", Supported: false, Reason: "系统版本过旧"}
	eng := &Engine{
		Version:   "0.1.0-test",
		UI:        ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:   t.TempDir(),
		CodexHome: t.TempDir(),
		DetectOpts: &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &badOS,
			FreeDiskFn:     func(string) (uint64, error) { return 50 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
		},
	}

	_, err := eng.RunDoctor(context.Background())
	if err == nil {
		t.Fatalf("expected blocking doctor error")
	}
	if got := ui.ErrorExitCode(err); got != ui.ExitEnvBlocked {
		t.Fatalf("exit code = %d, want %d (err=%v)", got, ui.ExitEnvBlocked, err)
	}
}

func TestRunInstallReusesExistingNodeAndHandlesOldNode(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	zipBytes, zipHash := makeFakeNodeZip(t)
	var nodeDownloadHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/node/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip","win-arm64-zip"]}]`))
		case "/node/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n" + zipHash + "  node-v22.14.0-win-arm64.zip\n"))
		case "/node/v22.14.0/node-v22.14.0-win-x64.zip", "/node/v22.14.0/node-v22.14.0-win-arm64.zip":
			nodeDownloadHits++
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Case 1: Existing Node v20 (>=18) should be reused without downloading portable Node.
	appHome1 := t.TempDir()
	// Provide a fake npm in a temp dir on PATH so findNpmBinary succeeds without touching host npm.
	fakeUserBin := t.TempDir()
	fakeNpm := filepath.Join(fakeUserBin, "npm")
	if runtime.GOOS == "windows" {
		fakeNpm = filepath.Join(fakeUserBin, "npm.cmd")
	}
	if err := os.WriteFile(fakeNpm, []byte("@echo off\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Setenv("PATH", fakeUserBin+string(os.PathListSeparator)+origPath)

	var out1, errOut1 bytes.Buffer
	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	pathStore1 := &memPathStore{val: fakeUserBin}
	eng1 := &Engine{
		Version:        "0.1.0-test",
		UI:             ui.NewPrinter(strings.NewReader(""), &out1, &errOut1),
		AppHome:        appHome1,
		CodexHome:      t.TempDir(),
		HTTPClient:     srv.Client(),
		NodeMirrorBase: srv.URL + "/node",
		NpmRegistry:    srv.URL + "/npm/",
		PathStore:      pathStore1,
		DetectOpts: &detect.Options{
			AppHome:        appHome1,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return filepath.Join(fakeUserBin, "node"), "v20.11.0", true
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return true, "mock-codex-app" },
		},
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "--version") {
				return "0.174.0\n", nil
			}
			return "ok", nil
		},
	}

	if _, err := eng1.RunInstall(context.Background()); err != nil {
		t.Fatalf("RunInstall (reuse node): %v", err)
	}
	if nodeDownloadHits != 0 {
		t.Fatalf("expected 0 portable node downloads when Node v20 exists, got %d", nodeDownloadHits)
	}
	if !strings.Contains(out1.String(), "复用本机已有的 Node.js") {
		t.Fatalf("expected reuse node message, got:\n%s", out1.String())
	}
	// Uninstall should NOT delete user's existing fakeUserBin.
	if err := eng1.RunUninstall(context.Background(), UninstallOptions{Yes: true}); err != nil {
		t.Fatalf("RunUninstall: %v", err)
	}
	if _, err := os.Stat(fakeNpm); err != nil {
		t.Fatalf("uninstall must not touch user existing node/npm dir: %v", err)
	}

	// Case 2: Existing old Node v16 (<18) must trigger portable Node LTS download & install.
	appHome2 := t.TempDir()
	var out2, errOut2 bytes.Buffer
	pathStore2 := &memPathStore{val: fakeUserBin}
	eng2 := &Engine{
		Version:        "0.1.0-test",
		UI:             ui.NewPrinter(strings.NewReader(""), &out2, &errOut2),
		AppHome:        appHome2,
		CodexHome:      t.TempDir(),
		HTTPClient:     srv.Client(),
		NodeMirrorBase: srv.URL + "/node",
		NpmRegistry:    srv.URL + "/npm/",
		PathStore:      pathStore2,
		DetectOpts: &detect.Options{
			AppHome:        appHome2,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return filepath.Join(fakeUserBin, "node"), "v16.20.2", true
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		},
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "-v") {
				return "v22.14.0\n", nil
			}
			if strings.Contains(joined, "--version") {
				return "0.174.0\n", nil
			}
			return "ok", nil
		},
	}

	if _, err := eng2.RunInstall(context.Background()); err != nil {
		t.Fatalf("RunInstall (old node <18): %v", err)
	}
	if nodeDownloadHits != 1 {
		t.Fatalf("expected portable node download for old Node v16, got hits=%d", nodeDownloadHits)
	}
	if _, err := os.Stat(filepath.Join(appHome2, "node", "node.exe")); err != nil {
		t.Fatalf("expected managed portable node.exe installed: %v", err)
	}
}

func TestRunConfigureNonTTYCancelRetryRestoreAndOverrides(t *testing.T) {
	badSecret := "sk-wrong-secret-000011112222"
	goodSecret := "sk-valid-secret-999988887777"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+goodSecret {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid key ` + badSecret + `"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"},{"id":"gpt-4.1"}]}`))
		case "/no-models/v1/models", "/no-models/models":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Non-TTY without --yes must refuse and leave CodexHome untouched.
	codexHome1 := t.TempDir()
	t.Setenv("AGENT_ONBOARD_API_KEY", goodSecret)
	var out1, errOut1 bytes.Buffer
	p1 := ui.NewPrinter(strings.NewReader("y\n"), &out1, &errOut1)
	p1.IsTTYFunc = func() bool { return false }
	eng1 := &Engine{
		Version:    "0.1.0-test",
		UI:         p1,
		AppHome:    t.TempDir(),
		CodexHome:  codexHome1,
		HTTPClient: srv.Client(),
	}
	if err := eng1.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL}); err == nil {
		t.Fatalf("expected non-TTY refusal without --yes")
	}
	if _, err := os.Stat(filepath.Join(codexHome1, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("config.toml must not be written when non-TTY refused")
	}

	// 2. TTY user answers 'n' on confirmation -> no files written.
	var out2, errOut2 bytes.Buffer
	p2 := ui.NewPrinter(strings.NewReader("n\n"), &out2, &errOut2)
	p2.IsTTYFunc = func() bool { return true }
	eng2 := &Engine{
		Version:    "0.1.0-test",
		UI:         p2,
		AppHome:    t.TempDir(),
		CodexHome:  codexHome1,
		HTTPClient: srv.Client(),
	}
	if err := eng2.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL}); err != nil {
		t.Fatalf("cancel configure returned error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(codexHome1, "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("config.toml must not be written when user cancelled")
	}

	// 3. Interactive 401 retry: first attempt wrong key, second attempt valid key; secrets must NEVER leak.
	t.Setenv("AGENT_ONBOARD_API_KEY", "")
	codexHome3 := t.TempDir()
	var out3, errOut3 bytes.Buffer
	p3 := ui.NewPrinter(strings.NewReader(srv.URL+"\n"+srv.URL+"\ny\n"), &out3, &errOut3)
	p3.IsTTYFunc = func() bool { return true }
	secretCall := 0
	p3.ReadSecretFn = func(_ string) (string, error) {
		secretCall++
		if secretCall == 1 {
			return badSecret, nil
		}
		return goodSecret, nil
	}
	eng3 := &Engine{
		Version:    "0.1.0-test",
		UI:         p3,
		AppHome:    t.TempDir(),
		CodexHome:  codexHome3,
		HTTPClient: srv.Client(),
	}
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{Model: "gpt-4.1"}); err != nil {
		t.Fatalf("configure retry failed: %v", err)
	}
	if secretCall != 2 {
		t.Fatalf("expected 2 secret prompts (1 retry), got %d", secretCall)
	}
	combined := out3.String() + "\n" + errOut3.String()
	if strings.Contains(combined, badSecret) || strings.Contains(combined, goodSecret) {
		t.Fatalf("terminal output leaked secret during retry:\n%s", combined)
	}
	cur, err := config.NewCodexWriter(codexHome3).ReadCurrent()
	if err != nil {
		t.Fatalf("ReadCurrent: %v", err)
	}
	if cur.Model != "gpt-4.1" {
		t.Fatalf("expected --model override gpt-4.1, got %q", cur.Model)
	}

	// 4. Tamper protection on RunConfigure(--restore) then --force restore.
	cfgPath := filepath.Join(codexHome3, "config.toml")
	rawCfg, _ := os.ReadFile(cfgPath)
	if err := os.WriteFile(cfgPath, append(rawCfg, []byte("# user edited\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{Restore: true, Yes: true}); err == nil {
		t.Fatalf("expected tamper protection refusal on restore")
	}
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{Restore: true, Yes: true, Force: true}); err != nil {
		t.Fatalf("expected forced restore to succeed: %v", err)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected config.toml removed after restore")
	}

	// 5. /models 404 fallback uses default model gracefully.
	t.Setenv("AGENT_ONBOARD_API_KEY", goodSecret)
	codexHome5 := t.TempDir()
	var out5, errOut5 bytes.Buffer
	eng5 := &Engine{
		Version:    "0.1.0-test",
		UI:         ui.NewPrinter(strings.NewReader(""), &out5, &errOut5),
		AppHome:    t.TempDir(),
		CodexHome:  codexHome5,
		HTTPClient: srv.Client(),
	}
	if err := eng5.RunConfigure(context.Background(), ConfigureOptions{
		BaseURL: srv.URL + "/no-models",
		Yes:     true,
	}); err != nil {
		t.Fatalf("404 /models fallback configure failed: %v", err)
	}
	if !strings.Contains(out5.String(), "未开放 /models") {
		t.Fatalf("expected 404 fallback warning in output:\n%s", out5.String())
	}
}

func TestRunUpdateFlowAndSafety(t *testing.T) {
	newBin := []byte("fake-agent-onboard-v0.2.0-binary-payload")
	sum := sha256.Sum256(newBin)
	goodHash := hex.EncodeToString(sum[:])
	badHash := strings.Repeat("f", 64)
	platformKey := runtime.GOOS + "/" + runtime.GOARCH

	var (
		serveVersion = "0.2.0"
		serveHash    = goodHash
		omitPlatform = false
		manifestCode = http.StatusOK
		rawManifest  = ""
	)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			if manifestCode != http.StatusOK {
				w.WriteHeader(manifestCode)
				return
			}
			if rawManifest != "" {
				_, _ = w.Write([]byte(rawManifest))
				return
			}
			m := map[string]any{
				"version":   serveVersion,
				"artifacts": map[string]any{},
			}
			if !omitPlatform {
				m["artifacts"] = map[string]any{
					platformKey: map[string]string{
						"url":    srv.URL + "/agent-onboard.bin",
						"sha256": serveHash,
					},
				}
			}
			_ = json.NewEncoder(w).Encode(m)
		case "/agent-onboard.bin":
			_, _ = w.Write(newBin)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "agent-onboard.exe")
	origBin := []byte("fake-agent-onboard-v0.1.0-original")
	if err := os.WriteFile(fakeExe, origBin, 0o755); err != nil {
		t.Fatal(err)
	}

	newEng := func(ver string) (*Engine, *bytes.Buffer) {
		var out, errOut bytes.Buffer
		return &Engine{
			Version:           ver,
			UI:                ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:           t.TempDir(),
			CodexHome:         t.TempDir(),
			HTTPClient:        srv.Client(),
			UpdateManifestURL: srv.URL + "/manifest.json",
			ExecutablePathFn:  func() (string, error) { return fakeExe, nil },
		}, &out
	}

	// 1. Already latest version.
	engLatest, outLatest := newEng("v0.2.0")
	if err := engLatest.RunUpdate(context.Background(), UpdateOptions{}); err != nil {
		t.Fatalf("already latest error: %v", err)
	}
	if !strings.Contains(outLatest.String(), "已是最新版本") {
		t.Fatalf("expected already latest message, got:\n%s", outLatest.String())
	}

	// 2. --check only reports available update without modifying binary.
	engCheck, outCheck := newEng("0.1.0")
	if err := engCheck.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
		t.Fatalf("check only error: %v", err)
	}
	if !strings.Contains(outCheck.String(), "发现新版本：0.2.0") {
		t.Fatalf("expected new version notice, got:\n%s", outCheck.String())
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, origBin) {
		t.Fatalf("--check must not modify executable")
	}

	// 3. SHA-256 mismatch must fail and leave original executable untouched.
	serveHash = badHash
	engBad, _ := newEng("0.1.0")
	if err := engBad.RunUpdate(context.Background(), UpdateOptions{}); err == nil {
		t.Fatalf("expected SHA-256 mismatch error")
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, origBin) {
		t.Fatalf("original executable was modified on SHA-256 mismatch!")
	}
	serveHash = goodHash

	// 4. Missing platform artifact returns clear error.
	omitPlatform = true
	engNoPlat, _ := newEng("0.1.0")
	if err := engNoPlat.RunUpdate(context.Background(), UpdateOptions{}); err == nil {
		t.Fatalf("expected missing platform artifact error")
	}
	omitPlatform = false

	// 5. Invalid manifest JSON and HTTP 404 return errors.
	rawManifest = "{not-json"
	engBadJSON, _ := newEng("0.1.0")
	if err := engBadJSON.RunUpdate(context.Background(), UpdateOptions{}); err == nil {
		t.Fatalf("expected invalid manifest JSON error")
	}
	rawManifest = ""
	manifestCode = http.StatusNotFound
	eng404, _ := newEng("0.1.0")
	if err := eng404.RunUpdate(context.Background(), UpdateOptions{}); err == nil {
		t.Fatalf("expected HTTP 404 manifest error")
	}
	manifestCode = http.StatusOK

	// 6. Full self-update downloads, verifies SHA-256, and replaces binary cleanly.
	engApply, outApply := newEng("0.1.0")
	if err := engApply.RunUpdate(context.Background(), UpdateOptions{}); err != nil {
		t.Fatalf("self-update failed: %v", err)
	}
	if !strings.Contains(outApply.String(), "更新完成") {
		t.Fatalf("expected update complete message, got:\n%s", outApply.String())
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, newBin) {
		t.Fatalf("updated binary mismatch: got %q want %q", string(got), string(newBin))
	}
	if runtime.GOOS == "windows" {
		if oldGot, err := os.ReadFile(fakeExe + ".old"); err != nil || !bytes.Equal(oldGot, origBin) {
			t.Fatalf("expected original binary backed up as .old on Windows, err=%v", err)
		}
	}
}

func TestRunUninstallNonTTYRefusalAndCancelNoOp(t *testing.T) {
	appHome := t.TempDir()
	marker := filepath.Join(appHome, "keep.txt")
	if err := os.WriteFile(marker, []byte("stay"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("n\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }
	eng := &Engine{
		Version:   "0.1.0-test",
		UI:        p,
		AppHome:   appHome,
		CodexHome: t.TempDir(),
		PathStore: &memPathStore{},
	}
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
	w := config.NewCodexWriter(codexHome)
	if _, err := w.Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-menu-secret-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	// Choice 1: verify via quick menu
	var out1, errOut1 bytes.Buffer
	p1 := ui.NewPrinter(strings.NewReader("1\n"), &out1, &errOut1)
	p1.IsTTYFunc = func() bool { return true }
	eng1 := &Engine{
		Version:            "v0.1.0-test",
		UI:                 p1,
		AppHome:            t.TempDir(),
		CodexHome:          codexHome,
		HTTPClient:         srv.Client(),
		UpdateManifestURL:  srv.URL + "/manifest.json",
		DoubleClickCheckFn: func() bool { return true },
	}
	if err := eng1.RunDefault(context.Background()); err != nil {
		t.Fatalf("quick menu choice 1 failed: %v", err)
	}
	if !strings.Contains(out1.String(), "快捷管理菜单") || !strings.Contains(out1.String(), "菜单验活通过") {
		t.Fatalf("unexpected menu choice 1 output:\n%s", out1.String())
	}

	// Choice 3: update check via quick menu
	var out3, errOut3 bytes.Buffer
	p3 := ui.NewPrinter(strings.NewReader("3\n"), &out3, &errOut3)
	p3.IsTTYFunc = func() bool { return true }
	eng3 := &Engine{
		Version:            "v0.1.0-test",
		UI:                 p3,
		AppHome:            t.TempDir(),
		CodexHome:          codexHome,
		HTTPClient:         srv.Client(),
		UpdateManifestURL:  srv.URL + "/manifest.json",
		DoubleClickCheckFn: func() bool { return true },
	}
	if err := eng3.RunDefault(context.Background()); err != nil {
		t.Fatalf("quick menu choice 3 failed: %v", err)
	}
	if !strings.Contains(out3.String(), "已是最新版本") {
		t.Fatalf("unexpected menu choice 3 output:\n%s", out3.String())
	}

	// Choice 0: exit cleanly
	var out0, errOut0 bytes.Buffer
	p0 := ui.NewPrinter(strings.NewReader("0\n"), &out0, &errOut0)
	p0.IsTTYFunc = func() bool { return true }
	eng0 := &Engine{
		Version:            "v0.1.0-test",
		UI:                 p0,
		AppHome:            t.TempDir(),
		CodexHome:          codexHome,
		DoubleClickCheckFn: func() bool { return true },
	}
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
	engU := &Engine{
		Version:   "v0.1.0-test",
		UI:        pU,
		AppHome:   appHome,
		CodexHome: codexHome,
		PathStore: &memPathStore{},
	}
	if err := engU.RunUninstall(context.Background(), UninstallOptions{Yes: true}); err != nil {
		t.Fatalf("RunUninstall with open logger failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appHome, "logs")); !os.IsNotExist(err) {
		t.Fatalf("expected logs dir removed cleanly on uninstall even with open logger")
	}
}
