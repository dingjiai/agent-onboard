package engine

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
	"github.com/dingjiai/agent-onboard/internal/verify"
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
		Version:    "0.1.0-test",
		UI:         ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:    t.TempDir(),
		CodexHome:  t.TempDir(),
		ClaudeHome: t.TempDir(),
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
		Version:          "0.1.0-test",
		UI:               ui.NewPrinter(strings.NewReader(""), &out1, &errOut1),
		AppHome:          appHome1,
		CodexHome:        t.TempDir(),
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		NodeMirrorBase:   srv.URL + "/node",
		NpmRegistry:      srv.URL + "/npm/",
		PathStore:        pathStore1,
		MachinePathStore: &memPathStore{},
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
		Version:          "0.1.0-test",
		UI:               ui.NewPrinter(strings.NewReader(""), &out2, &errOut2),
		AppHome:          appHome2,
		CodexHome:        t.TempDir(),
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		NodeMirrorBase:   srv.URL + "/node",
		NpmRegistry:      srv.URL + "/npm/",
		PathStore:        pathStore2,
		MachinePathStore: &memPathStore{},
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
		ClaudeHome: t.TempDir(),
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
		ClaudeHome: t.TempDir(),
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
		ClaudeHome: t.TempDir(),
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

	// 4a. Manifest v2 surgical restore: appending unmanaged comments/sections is preserved
	// on non-force restore while agent-onboard managed keys are removed cleanly.
	cfgPath := filepath.Join(codexHome3, "config.toml")
	rawCfg, _ := os.ReadFile(cfgPath)
	unmanagedTail := "\n# user edited\n[projects.\"D:\\\\work\"]\ntrust_level = \"trusted\"\n"
	if err := os.WriteFile(cfgPath, append(rawCfg, []byte(unmanagedTail)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{Restore: true, Yes: true}); err != nil {
		t.Fatalf("expected surgical restore to succeed when only unmanaged content was added: %v", err)
	}
	afterSurgical, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("expected config.toml preserved with unmanaged section: %v", err)
	}
	if !strings.Contains(string(afterSurgical), "# user edited") || !strings.Contains(string(afterSurgical), `trust_level = "trusted"`) {
		t.Fatalf("expected unmanaged comments/section preserved, got:\n%s", string(afterSurgical))
	}
	if strings.Contains(string(afterSurgical), "agent_onboard") || strings.Contains(string(afterSurgical), "gpt-4.1") {
		t.Fatalf("expected managed keys removed after surgical restore, got:\n%s", string(afterSurgical))
	}
	// Clean up before contract 4b so fresh-install backup semantics are exercised cleanly.
	_ = os.Remove(cfgPath)

	// 4b. Tamper protection: modifying a managed key MUST be blocked without --force,
	// and --force MUST restore completely to pre-write state.
	t.Setenv("AGENT_ONBOARD_API_KEY", goodSecret)
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Model: "gpt-4.1", Yes: true}); err != nil {
		t.Fatalf("re-configure for tamper test failed: %v", err)
	}
	rawCfg2, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(rawCfg2), `model = "gpt-4.1"`, `model = "user-manual-model"`, 1)
	if tampered == string(rawCfg2) {
		t.Fatalf("failed to tamper managed model line in:\n%s", string(rawCfg2))
	}
	if err := os.WriteFile(cfgPath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{Restore: true, Yes: true}); err == nil {
		t.Fatalf("expected tamper protection refusal on restore when managed key was modified")
	}
	if err := eng3.RunConfigure(context.Background(), ConfigureOptions{Restore: true, Yes: true, Force: true}); err != nil {
		t.Fatalf("expected forced restore to succeed: %v", err)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected config.toml removed after forced restore")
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
		ClaudeHome: t.TempDir(),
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
	origUpdateDelay := updateRetryBaseDelay
	origDLDelay := download.RetryBaseDelay
	updateRetryBaseDelay = time.Millisecond
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() {
		updateRetryBaseDelay = origUpdateDelay
		download.RetryBaseDelay = origDLDelay
	})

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
			ClaudeHome:        t.TempDir(),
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
		Version:    "0.1.0-test",
		UI:         p,
		AppHome:    appHome,
		CodexHome:  t.TempDir(),
		ClaudeHome: t.TempDir(),
		PathStore:  &memPathStore{},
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
		ClaudeHome:         t.TempDir(),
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
		ClaudeHome:         t.TempDir(),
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
		ClaudeHome:         t.TempDir(),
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
		Version:    "v0.1.0-test",
		UI:         pU,
		AppHome:    appHome,
		CodexHome:  codexHome,
		ClaudeHome: t.TempDir(),
		PathStore:  &memPathStore{},
	}
	if err := engU.RunUninstall(context.Background(), UninstallOptions{Yes: true}); err != nil {
		t.Fatalf("RunUninstall with open logger failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appHome, "logs")); !os.IsNotExist(err) {
		t.Fatalf("expected logs dir removed cleanly on uninstall even with open logger")
	}
}

func TestRunInstallCheckpointsPartialRecoveryAndHKLMShadowing(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	zipBytes, zipHash := makeFakeNodeZip(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/node/index.json":
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip","win-arm64-zip"]}]`))
		case "/node/v22.14.0/SHASUMS256.txt":
			_, _ = w.Write([]byte(zipHash + "  node-v22.14.0-win-x64.zip\n" + zipHash + "  node-v22.14.0-win-arm64.zip\n"))
		case "/node/v22.14.0/node-v22.14.0-win-x64.zip", "/node/v22.14.0/node-v22.14.0-win-arm64.zip":
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Node succeeds, Codex fails -> state.json MUST already checkpoint ManagedNodeDir,
	// ManagedBinDir, and AddedPathEntries, AND HKLM shadowing warning must fire even though
	// AddUserPathEntries prepended managedNodeDir to process PATH!
	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	srcExe := filepath.Join(t.TempDir(), "agent-onboard.exe")
	if err := os.WriteFile(srcExe, []byte("self-exe-payload"), 0o755); err != nil {
		t.Fatal(err)
	}
	sysNodeDir := t.TempDir()
	sysNodeBin := "node"
	if runtime.GOOS == "windows" {
		sysNodeBin = "node.exe"
	}
	if err := os.WriteFile(filepath.Join(sysNodeDir, sysNodeBin), []byte("old-sys-node"), 0o755); err != nil {
		t.Fatal(err)
	}

	existingUserPath := filepath.Join(t.TempDir(), "user-bin")
	userStore := &memPathStore{val: existingUserPath}
	machineStore := &memPathStore{val: sysNodeDir}
	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}

	var out1, errOut1 bytes.Buffer
	eng1 := &Engine{
		Version:          "0.1.0-test",
		UI:               ui.NewPrinter(strings.NewReader(""), &out1, &errOut1),
		AppHome:          appHome,
		CodexHome:        t.TempDir(),
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		NodeMirrorBase:   srv.URL + "/node",
		NpmRegistry:      srv.URL + "/npm/",
		PathStore:        userStore,
		MachinePathStore: machineStore,
		SelfExePath:      srcExe,
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
		},
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "-v") {
				return "v22.14.0\n", nil
			}
			return "npm ERR! simulated failure", errors.New("exit status 1")
		},
	}

	if _, err := eng1.RunInstall(context.Background()); err == nil {
		t.Fatalf("expected Codex CLI install failure")
	}
	if !strings.Contains(out1.String(), "优先级更高的旧版 node") || !strings.Contains(out1.String(), sysNodeDir) {
		t.Fatalf("expected HKLM shadowing warning for %s, got:\n%s", sysNodeDir, out1.String())
	}

	// Verify incremental checkpoint saved self-bin + managed node BEFORE Codex failed.
	savedSt, err := state.Load(appHome, "0.1.0-test")
	if err != nil {
		t.Fatalf("state.Load after partial failure: %v", err)
	}
	if savedSt.ManagedNodeDir != filepath.Join(appHome, "node") || savedSt.ManagedBinDir != filepath.Join(appHome, "bin") {
		t.Fatalf("expected checkpointed ManagedNodeDir & ManagedBinDir, got %+v", savedSt)
	}
	if len(savedSt.AddedPathEntries) == 0 {
		t.Fatalf("expected checkpointed AddedPathEntries, got empty")
	}

	// Uninstall after partial failure must cleanly remove node, bin, and restore user PATH.
	if err := eng1.RunUninstall(context.Background(), UninstallOptions{Yes: true}); err != nil {
		t.Fatalf("RunUninstall after partial failure: %v", err)
	}
	if userStore.val != existingUserPath {
		t.Fatalf("expected user PATH restored to %q, got %q", existingUserPath, userStore.val)
	}
	if _, err := os.Stat(filepath.Join(appHome, "node")); !os.IsNotExist(err) {
		t.Fatalf("expected managed node removed on uninstall")
	}
	if _, err := os.Stat(filepath.Join(appHome, "bin")); !os.IsNotExist(err) {
		t.Fatalf("expected managed bin removed on uninstall")
	}

	// 2. Partial-install PATH recovery: AppHome\node and AppHome\npm-global exist on disk from an
	// earlier interrupted run WITHOUT state.json or userStore entry. RunInstall must detect them via
	// rep.NodePath / rep.CodexCLIPath, add them to userStore, pin codex.cmd to managed node.exe,
	// remove codex.ps1, checkpoint state.json, and emit shadowing warnings when HKLM shadows them.
	appHome2 := filepath.Join(t.TempDir(), "agent-onboard-recover")
	preNodeDir := filepath.Join(appHome2, "node")
	preNodeExe := filepath.Join(preNodeDir, "node.exe")
	_ = os.MkdirAll(preNodeDir, 0o755)
	_ = os.WriteFile(preNodeExe, []byte("pre-existing-node"), 0o755)
	_ = os.WriteFile(filepath.Join(preNodeDir, "npm.cmd"), []byte("pre-existing-npm"), 0o755)

	preNpmDir := filepath.Join(appHome2, "npm-global")
	preCodexCmd := filepath.Join(preNpmDir, "codex.cmd")
	preCodexPS1 := filepath.Join(preNpmDir, "codex.ps1")
	_ = os.MkdirAll(preNpmDir, 0o755)
	_ = os.WriteFile(preCodexCmd, []byte("@ECHO off\r\nSET \"_prog=node\"\r\nendLocal & \"%_prog%\" %*\r\n"), 0o755)
	_ = os.WriteFile(preCodexPS1, []byte("ps1-shim"), 0o644)

	sysCodexBin := "codex"
	if runtime.GOOS == "windows" {
		sysCodexBin = "codex.cmd"
	}
	if err := os.WriteFile(filepath.Join(sysNodeDir, sysCodexBin), []byte("old-sys-codex"), 0o755); err != nil {
		t.Fatal(err)
	}

	userStore2 := &memPathStore{val: existingUserPath}
	var out2, errOut2 bytes.Buffer
	eng2 := &Engine{
		Version:          "0.1.0-test",
		UI:               ui.NewPrinter(strings.NewReader(""), &out2, &errOut2),
		AppHome:          appHome2,
		CodexHome:        t.TempDir(),
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		NodeMirrorBase:   srv.URL + "/node",
		NpmRegistry:      srv.URL + "/npm/",
		PathStore:        userStore2,
		MachinePathStore: machineStore,
		DetectOpts: &detect.Options{
			AppHome:        appHome2,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return preNodeExe, "v22.14.0", true
				}
				if name == "codex" {
					return preCodexCmd, "0.174.0", true
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		},
	}
	if _, err := eng2.RunInstall(context.Background()); err != nil {
		t.Fatalf("RunInstall (partial recovery): %v", err)
	}
	if !strings.Contains(userStore2.val, preNodeDir) {
		t.Fatalf("expected recovered managed node dir %q in user PATH, got %q", preNodeDir, userStore2.val)
	}
	recSt, err := state.Load(appHome2, "0.1.0-test")
	if err != nil {
		t.Fatalf("state.Load after recovery: %v", err)
	}
	if recSt.ManagedNodeDir != preNodeDir || !recSt.ManagedCodex {
		t.Fatalf("expected recovered ManagedNodeDir=%q and ManagedCodex=true, got %+v", preNodeDir, recSt)
	}
	if _, err := os.Stat(preCodexPS1); !os.IsNotExist(err) {
		t.Fatalf("expected recovered codex.ps1 removed")
	}
	pinnedCodex, err := os.ReadFile(preCodexCmd)
	if err != nil || !strings.Contains(string(pinnedCodex), "node.exe") || !strings.Contains(string(pinnedCodex), preNodeDir) {
		t.Fatalf("expected recovered codex.cmd pinned to managed node dir %q, err=%v content:\n%s", preNodeDir, err, string(pinnedCodex))
	}
	if !strings.Contains(out2.String(), "优先级更高的旧版 node") {
		t.Fatalf("expected node shadowing warning on recovered managed node, got:\n%s", out2.String())
	}
	if !strings.Contains(out2.String(), "优先级更高的同名 codex") {
		t.Fatalf("expected codex shadowing warning on recovered managed codex, got:\n%s", out2.String())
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
	eng := &Engine{
		Version:          "0.1.0-test",
		UI:               ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:          appHome,
		CodexHome:        t.TempDir(),
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		NpmRegistry:      srv.URL,
		PathStore:        userStore,
		MachinePathStore: &memPathStore{},
		SelfExePath:      srcExe,
		DetectOpts: &detect.Options{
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
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		},
	}

	if _, err := eng.RunInstall(context.Background()); err != nil {
		t.Fatalf("RunInstall: %v", err)
	}
	installedExe := filepath.Join(appHome, "bin", "agent-onboard.exe")
	if got, err := os.ReadFile(installedExe); err != nil || string(got) != "self-exe-v1" {
		t.Fatalf("expected self-installed exe at %s, err=%v got=%q", installedExe, err, string(got))
	}
	if !strings.Contains(userStore.val, filepath.Join(appHome, "bin")) {
		t.Fatalf("expected binDir in user PATH, got %q", userStore.val)
	}

	// Now simulate running uninstall FROM the installed bin\agent-onboard.exe -> DeferredSelfDeleteFn must be called.
	var deferredExe, deferredBin, deferredHome string
	eng.SelfExePath = installedExe
	eng.DeferredSelfDeleteFn = func(exePath, binDir, aHome string) error {
		deferredExe, deferredBin, deferredHome = exePath, binDir, aHome
		return nil
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Yes: true}); err != nil {
		t.Fatalf("RunUninstall (deferred): %v", err)
	}
	if deferredExe != installedExe || deferredBin != filepath.Join(appHome, "bin") || deferredHome != appHome {
		t.Fatalf("unexpected deferred delete args: exe=%q bin=%q home=%q", deferredExe, deferredBin, deferredHome)
	}
	if userStore.val != existingUserPath {
		t.Fatalf("expected user PATH restored to %q, got %q", existingUserPath, userStore.val)
	}
}

func TestRunUpdateMultiMirrorFailoverURLsHTTPGuardAndOldCleanup(t *testing.T) {
	origUpdateDelay := updateRetryBaseDelay
	origDLDelay := download.RetryBaseDelay
	updateRetryBaseDelay = time.Millisecond
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() {
		updateRetryBaseDelay = origUpdateDelay
		download.RetryBaseDelay = origDLDelay
	})

	newBin := []byte("agent-onboard-v0.3.0-multi-mirror-payload")
	sum := sha256.Sum256(newBin)
	goodHash := hex.EncodeToString(sum[:])
	platformKey := runtime.GOOS + "/" + runtime.GOARCH

	var base1Hits, badArtHits, goodArtHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base1/manifest.json":
			base1Hits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case "/base2/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.3.0",
				"artifacts": map[string]any{
					platformKey: map[string]any{
						"urls":   []string{srv.URL + "/bad-bin", srv.URL + "/good-bin"},
						"url":    srv.URL + "/bad-bin",
						"sha256": goodHash,
					},
				},
			})
		case "/evil-http/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.3.0",
				"artifacts": map[string]any{
					platformKey: map[string]any{
						"urls":   []string{"http://evil.example.com/agent-onboard.exe"},
						"sha256": goodHash,
					},
				},
			})
		case "/bad-bin":
			badArtHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "/good-bin":
			goodArtHits.Add(1)
			_, _ = w.Write(newBin)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Multi-base manifest failover (base1 retries 3x -> base2 succeeds) + multi-URL binary failover (bad-bin -> good-bin)
	// + stale .old cleanup inside withInstanceLock().
	appHome := t.TempDir()
	exeDir := t.TempDir()
	fakeExe := filepath.Join(exeDir, "agent-onboard.exe")
	if err := os.WriteFile(fakeExe, []byte("old-v0.1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	staleBinOld := filepath.Join(appHome, "bin", "agent-onboard.exe.old")
	_ = os.MkdirAll(filepath.Dir(staleBinOld), 0o755)
	_ = os.WriteFile(staleBinOld, []byte("stale-old"), 0o644)

	var out, errOut bytes.Buffer
	eng := &Engine{
		Version:          "0.1.0",
		UI:               ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:          appHome,
		CodexHome:        t.TempDir(),
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		UpdateBases:      []string{srv.URL + "/base1", srv.URL + "/base2"},
		ExecutablePathFn: func() (string, error) { return fakeExe, nil },
	}
	if err := eng.RunUpdate(context.Background(), UpdateOptions{}); err != nil {
		t.Fatalf("RunUpdate multi-mirror failover failed: %v", err)
	}
	if base1Hits.Load() != 3 {
		t.Fatalf("expected 3 retry attempts on base1, got %d", base1Hits.Load())
	}
	if badArtHits.Load() < 1 || goodArtHits.Load() != 1 {
		t.Fatalf("expected bad-bin failure and good-bin success, got bad=%d good=%d", badArtHits.Load(), goodArtHits.Load())
	}
	if got, _ := os.ReadFile(fakeExe); !bytes.Equal(got, newBin) {
		t.Fatalf("updated binary mismatch")
	}
	if _, err := os.Stat(staleBinOld); !os.IsNotExist(err) {
		t.Fatalf("expected stale appHome/bin/agent-onboard.exe.old cleaned up on startup")
	}

	// 2. Explicit UpdateBaseURL must NOT fail over to UpdateBases.
	base1Hits.Store(0)
	engExplicit := &Engine{
		Version:          "0.1.0",
		UI:               ui.NewPrinter(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}),
		AppHome:          t.TempDir(),
		CodexHome:        t.TempDir(),
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		UpdateBaseURL:    srv.URL + "/base1",
		UpdateBases:      []string{srv.URL + "/base2"},
		ExecutablePathFn: func() (string, error) { return fakeExe, nil },
	}
	if err := engExplicit.RunUpdate(context.Background(), UpdateOptions{}); err == nil {
		t.Fatalf("expected explicit UpdateBaseURL failure without failover")
	}

	// 3. Non-localhost http:// artifact URL is rejected even when UpdateBaseURL starts with http://.
	engEvil := &Engine{
		Version:          "0.1.0",
		UI:               ui.NewPrinter(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}),
		AppHome:          t.TempDir(),
		CodexHome:        t.TempDir(),
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		UpdateBaseURL:    srv.URL + "/evil-http",
		ExecutablePathFn: func() (string, error) { return fakeExe, nil },
	}
	err := engEvil.RunUpdate(context.Background(), UpdateOptions{})
	if err == nil || !strings.Contains(err.Error(), "不安全") {
		t.Fatalf("expected insecure non-localhost http:// artifact rejection, got: %v", err)
	}

	// 4. Direct unit check of validateArtifactURL: localhost http:// rejected when allowLocalHTTP=false.
	if err := validateArtifactURL("http://127.0.0.1:8080/bin.exe", false); err == nil {
		t.Fatalf("expected localhost http:// rejected when allowLocalHTTP=false")
	}
	if err := validateArtifactURL("http://127.0.0.1:8080/bin.exe", true); err != nil {
		t.Fatalf("expected localhost http:// allowed when allowLocalHTTP=true, got: %v", err)
	}
	if err := validateArtifactURL("https://get.dingjiai.com/bin.exe", false); err != nil {
		t.Fatalf("expected https:// allowed, got: %v", err)
	}
}

func TestEngineSingleInstanceLockContentionAndReentrancy(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_lock","object":"response","output_text":"ok"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	if _, err := config.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-lock-test-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}

	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	newEng := func() *Engine {
		return &Engine{
			Version:          "0.1.0-test",
			UI:               ui.NewPrinter(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}),
			AppHome:          appHome,
			CodexHome:        codexHome,
			ClaudeHome:       t.TempDir(),
			HTTPClient:       srv.Client(),
			NpmRegistry:      srv.URL,
			UpdateBaseURL:    srv.URL,
			PathStore:        &memPathStore{},
			MachinePathStore: &memPathStore{},
			DetectOpts: &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &goodOS,
				FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "node" {
						return filepath.Join(t.TempDir(), "node.exe"), "v22.14.0", true
					}
					return filepath.Join(t.TempDir(), "codex.cmd"), "0.174.0", true
				},
				DetectAppFn: func(context.Context) (bool, string) { return false, "" },
			},
		}
	}

	// 1. Hold external instance lock -> all 5 mutating commands must reject with clear Chinese UserError.
	release, err := state.AcquireInstanceLock(appHome)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}

	assertLocked := func(name string, gotErr error) {
		t.Helper()
		var ue *ui.UserError
		if !errors.As(gotErr, &ue) || !strings.Contains(ue.Title, "另一个 agent-onboard 实例正在运行") {
			t.Fatalf("%s: expected single-instance lock UserError, got: %v", name, gotErr)
		}
	}

	engLocked := newEng()
	assertLocked("RunOnboarding", engLocked.RunOnboarding(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}))
	_, installErr := engLocked.RunInstall(context.Background())
	assertLocked("RunInstall", installErr)
	assertLocked("RunConfigure", engLocked.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}))
	assertLocked("RunUpdate", engLocked.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}))
	assertLocked("RunUninstall", engLocked.RunUninstall(context.Background(), UninstallOptions{Yes: true}))

	// 2. Read-only RunDoctor and RunVerify MUST remain unlocked while another instance holds the lock.
	if _, err := engLocked.RunDoctor(context.Background()); err != nil {
		t.Fatalf("RunDoctor should stay unlocked, got: %v", err)
	}
	if err := engLocked.RunVerify(context.Background()); err != nil {
		t.Fatalf("RunVerify should stay unlocked, got: %v", err)
	}

	// 3. Release lock -> RunOnboarding (nested RunDoctor + runInstallWithReport + RunConfigure)
	// must succeed cleanly via re-entrant lock without deadlocking, and release the lock afterward.
	release()
	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-lock-test-1234567890")
	engReentrant := newEng()
	if err := engReentrant.RunOnboarding(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err != nil {
		t.Fatalf("RunOnboarding re-entrant lock failed: %v", err)
	}

	// Lock must be released after RunOnboarding returns.
	releaseAfter, err := state.AcquireInstanceLock(appHome)
	if err != nil {
		t.Fatalf("expected instance lock released after RunOnboarding, got: %v", err)
	}
	releaseAfter()
}

func TestRunDoctorShowFixDeduplicationAndPriority(t *testing.T) {
	// 1. Unit test selectDoctorFixes priority & deduplication directly.
	items := []detect.CheckItem{
		{Name: "warn1", Status: detect.StatusWarn, Fix: "警告修复A"},
		{Name: "fail_nonblock", Status: detect.StatusFail, Blocking: false, Fix: "非阻断失败修复"},
		{Name: "fail_block", Status: detect.StatusFail, Blocking: true, Fix: "阻断根因修复"},
		{Name: "fail_block_dup", Status: detect.StatusFail, Blocking: true, Fix: "阻断根因修复"},
		{Name: "warn2_dup", Status: detect.StatusWarn, Fix: "警告修复A"},
		{Name: "warn3", Status: detect.StatusWarn, Fix: "警告修复B"},
	}
	primary, others := selectDoctorFixes(items)
	if primary != "阻断根因修复" {
		t.Fatalf("primary = %q, want 阻断根因修复", primary)
	}
	wantOthers := []string{"非阻断失败修复", "警告修复A", "警告修复B"}
	if len(others) != len(wantOthers) {
		t.Fatalf("others = %v, want %v", others, wantOthers)
	}
	for i := range wantOthers {
		if others[i] != wantOthers[i] {
			t.Fatalf("others[%d] = %q, want %q", i, others[i], wantOthers[i])
		}
	}

	// 2. End-to-end RunDoctor renders primary fix at bottom + compact secondary hints,
	//    without dumping inline "建议：" under every item.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	emulatedWin11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "arm64")
	deadProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINETDead,
		Source:      "direct",
		ProbeTarget: "127.0.0.1:7890",
		Warning:     "检测到 Windows 系统代理（127.0.0.1:7890）但端口无响应，已自动回退直连。",
	}
	falseVal := false
	eng := &Engine{
		Version:       "0.1.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:       t.TempDir(),
		CodexHome:     t.TempDir(),
		ClaudeHome:    t.TempDir(),
		ProxyOverride: &deadProxy,
		EnvAuditFn: func(string, string) detect.EnvAudit {
			return detect.EnvAudit{
				SmartAppControl: "enabled",
				System32InPath:  false,
				AppHomeWritable: &falseVal,
			}
		},
		DetectOpts: &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &emulatedWin11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
			DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
		},
	}

	_, err := eng.RunDoctor(context.Background())
	if err == nil || ui.ErrorExitCode(err) != ui.ExitEnvBlocked {
		t.Fatalf("expected ExitEnvBlocked for unwritable dir, got %v", err)
	}
	output := out.String()
	if !strings.Contains(output, "主要修复建议（根因优先）：") {
		t.Fatalf("expected primary root-cause fix highlight, got:\n%s", output)
	}
	if !strings.Contains(output, "其他提示：") {
		t.Fatalf("expected compact secondary hints section, got:\n%s", output)
	}
	// Primary fix must be the blocking directory permission error, not a warning.
	primaryLineIdx := strings.Index(output, "主要修复建议（根因优先）：")
	primarySection := output[primaryLineIdx:]
	firstNewline := strings.IndexByte(primarySection, '\n')
	if firstNewline > 0 {
		primarySection = primarySection[:firstNewline]
	}
	if !strings.Contains(primarySection, "受控文件夹访问") {
		t.Fatalf("expected blocking permission fix as primary, got line: %q", primarySection)
	}

	// 3. Controlled Folder Access ranking: Blocking Fail ranks above CFA=enabled Warn,
	//    while CFA=audit (StatusPass, empty Fix) produces zero fix entries.
	cfaItems := []detect.CheckItem{
		{Name: "受控文件夹访问 (CFA)", Status: detect.StatusWarn, Fix: "请放行 agent-onboard.exe"},
		{Name: "目录写入权限", Status: detect.StatusFail, Blocking: true, Fix: "目录不可写阻断修复"},
	}
	cfaPrimary, cfaOthers := selectDoctorFixes(cfaItems)
	if cfaPrimary != "目录不可写阻断修复" {
		t.Fatalf("primary = %q, want 目录不可写阻断修复", cfaPrimary)
	}
	if len(cfaOthers) != 1 || cfaOthers[0] != "请放行 agent-onboard.exe" {
		t.Fatalf("others = %v, want [请放行 agent-onboard.exe]", cfaOthers)
	}

	auditPrimary, auditOthers := selectDoctorFixes([]detect.CheckItem{
		{Name: "受控文件夹访问 (CFA)", Status: detect.StatusPass, Detail: "审核模式"},
	})
	if auditPrimary != "" || len(auditOthers) != 0 {
		t.Fatalf("CFA audit StatusPass must emit no fixes, got primary=%q others=%v", auditPrimary, auditOthers)
	}
}

func TestRunDoctorJSONOutputIsPureValidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	eng := &Engine{
		Version:       "1.2.3-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:       t.TempDir(),
		CodexHome:     t.TempDir(),
		ClaudeHome:    t.TempDir(),
		ProxyOverride: &direct,
		EnvAuditFn:    func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		DetectOpts: &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.0.0", true },
			DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
		},
	}

	if _, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
		t.Fatalf("RunDoctorWithOptions(JSON): %v", err)
	}

	raw := strings.TrimSpace(out.String())
	if !strings.HasPrefix(raw, "{") || !strings.HasSuffix(raw, "}") {
		t.Fatalf("JSON mode output must contain zero banners/prose, got:\n%s", raw)
	}
	var env struct {
		SchemaVersion int           `json:"schema_version"`
		Version       string        `json:"version"`
		Report        detect.Report `json:"report"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, raw)
	}
	if env.SchemaVersion != 1 || env.Version != "1.2.3-test" {
		t.Fatalf("unexpected envelope header: schema=%d version=%q", env.SchemaVersion, env.Version)
	}
	if env.Report.OS.Display != "Windows 11 (Build 22631, amd64)" || env.Report.Proxy.Mode != netutil.ProxyModeDirect {
		t.Fatalf("unexpected report payload: %+v", env.Report)
	}
}

func TestEngineProxyNoticeInInstallConfigureAndUpdate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"version":"0.1.0-test","artifacts":{}}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	// 1. ProxyModeWinINET emits Info notice once in RunConfigure.
	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-proxy-notice-12345678")
	var outCfg, errCfg bytes.Buffer
	aliveProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINET,
		Source:      "wininet",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		Alive:       true,
		ProbeTarget: "127.0.0.1:7890",
	}
	engCfg := &Engine{
		Version:       "0.1.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &outCfg, &errCfg),
		AppHome:       t.TempDir(),
		CodexHome:     t.TempDir(),
		ClaudeHome:    t.TempDir(),
		HTTPClient:    srv.Client(),
		ProxyOverride: &aliveProxy,
	}
	if err := engCfg.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err != nil {
		t.Fatalf("RunConfigure: %v", err)
	}
	if !strings.Contains(outCfg.String(), "已自动识别并复用 Windows 系统代理") {
		t.Fatalf("expected WinINET proxy info notice in RunConfigure, got:\n%s", outCfg.String())
	}

	// 2. ProxyModeWinINETDead emits Warn notice once in RunUpdate.
	var outUpd, errUpd bytes.Buffer
	deadProxy := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINETDead,
		Source:      "direct",
		Alive:       false,
		ProbeTarget: "127.0.0.1:7890",
		Warning:     "检测到 Windows 系统代理（127.0.0.1:7890）但端口无响应，已自动回退直连。",
	}
	engUpd := &Engine{
		Version:           "0.1.0-test",
		UI:                ui.NewPrinter(strings.NewReader(""), &outUpd, &errUpd),
		AppHome:           t.TempDir(),
		CodexHome:         t.TempDir(),
		ClaudeHome:        t.TempDir(),
		HTTPClient:        srv.Client(),
		UpdateManifestURL: srv.URL + "/manifest.json",
		ProxyOverride:     &deadProxy,
	}
	if err := engUpd.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
		t.Fatalf("RunUpdate: %v", err)
	}
	if !strings.Contains(outUpd.String(), "[提示]") || !strings.Contains(outUpd.String(), "127.0.0.1:7890") {
		t.Fatalf("expected dead WinINET proxy warn notice in RunUpdate, got:\n%s", outUpd.String())
	}

	// 3. RunVerifyWithOptions emits WinINET proxy info/warn notices after reading valid config,
	//    and does not emit a spurious proxy notice when local config is missing.
	verifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}]}`))
	}))
	defer verifySrv.Close()

	verifyCodexHome := t.TempDir()
	if _, err := config.NewCodexWriter(verifyCodexHome).Write(config.WriteOptions{
		BaseURL: verifySrv.URL + "/v1",
		APIKey:  "sk-verify-proxy-notice-1234",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed codex config for verify: %v", err)
	}

	var outVerAlive, errVerAlive bytes.Buffer
	engVerAlive := &Engine{
		Version:       "0.1.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &outVerAlive, &errVerAlive),
		AppHome:       t.TempDir(),
		CodexHome:     verifyCodexHome,
		ClaudeHome:    t.TempDir(),
		HTTPClient:    verifySrv.Client(),
		ProxyOverride: &aliveProxy,
	}
	if err := engVerAlive.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunVerifyWithOptions (alive proxy): %v", err)
	}
	if !strings.Contains(outVerAlive.String(), "已自动识别并复用 Windows 系统代理") {
		t.Fatalf("expected WinINET proxy info notice in RunVerifyWithOptions, got:\n%s", outVerAlive.String())
	}

	var outVerDead, errVerDead bytes.Buffer
	engVerDead := &Engine{
		Version:       "0.1.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &outVerDead, &errVerDead),
		AppHome:       t.TempDir(),
		CodexHome:     verifyCodexHome,
		ClaudeHome:    t.TempDir(),
		HTTPClient:    verifySrv.Client(),
		ProxyOverride: &deadProxy,
	}
	if err := engVerDead.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunVerifyWithOptions (dead proxy): %v", err)
	}
	if !strings.Contains(outVerDead.String(), "[提示]") || !strings.Contains(outVerDead.String(), "127.0.0.1:7890") {
		t.Fatalf("expected dead WinINET proxy warn notice in RunVerifyWithOptions, got:\n%s", outVerDead.String())
	}

	var outVerMissing, errVerMissing bytes.Buffer
	engVerMissing := &Engine{
		Version:       "0.1.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &outVerMissing, &errVerMissing),
		AppHome:       t.TempDir(),
		CodexHome:     t.TempDir(),
		ClaudeHome:    t.TempDir(),
		HTTPClient:    verifySrv.Client(),
		ProxyOverride: &aliveProxy,
	}
	if err := engVerMissing.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err == nil {
		t.Fatalf("expected error when config is missing")
	}
	if strings.Contains(outVerMissing.String(), "代理") {
		t.Fatalf("missing local config must not emit proxy notice, got:\n%s", outVerMissing.String())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type stubWarningWriter struct {
	codexHome string
	warnings  []string
}

func (s *stubWarningWriter) ClientID() string { return "codex" }
func (s *stubWarningWriter) TargetPaths() []string {
	return []string{filepath.Join(s.codexHome, "config.toml"), filepath.Join(s.codexHome, "auth.json")}
}
func (s *stubWarningWriter) Write(opts config.WriteOptions) (*config.WriteResult, error) {
	return &config.WriteResult{
		WrittenPaths: s.TargetPaths(),
		BackupDir:    filepath.Join(s.codexHome, "backup-agent-onboard"),
		Warnings:     append([]string(nil), s.warnings...),
	}, nil
}
func (s *stubWarningWriter) Restore(config.RestoreOptions) error { return nil }
func (s *stubWarningWriter) ReadCurrent() (*config.CurrentConfig, error) {
	return nil, errors.New("unused")
}

func inspectBundleZip(t *testing.T, zipPath string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open bundle zip %s: %v", zipPath, err)
	}
	defer zr.Close()
	out := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			_ = rc.Close()
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		_ = rc.Close()
		out[f.Name] = buf.Bytes()
	}
	return out
}

func TestRunDoctorBundleJSONAndBlockingZeroTrace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	secret := "sk-bundle-engine-secret-9988776655"
	fixedNow := func() time.Time { return time.Date(2026, 12, 7, 15, 30, 0, 0, time.UTC) }

	newEnv := func(t *testing.T, osInfo detect.OSInfo) (*Engine, *bytes.Buffer, *bytes.Buffer, string) {
		t.Helper()
		appHome := t.TempDir()
		codexHome := t.TempDir()
		desktopDir := t.TempDir()
		fakeHome := t.TempDir()
		fakeCwd := t.TempDir()
		fakeTemp := t.TempDir()

		// Seed state.json, diag log, and sensitive auth.json/config.toml (must NEVER enter zip).
		st := state.New("0.2.0-test")
		st.MarkStep("doctor")
		if err := state.Save(appHome, st); err != nil {
			t.Fatalf("state.Save: %v", err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"OPENAI_API_KEY":"`+secret+`"}`), 0o600); err != nil {
			t.Fatalf("seed auth.json: %v", err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = \"gpt-5.4\"\n"), 0o600); err != nil {
			t.Fatalf("seed config.toml: %v", err)
		}

		logger, err := ui.NewDiagLogger(filepath.Join(appHome, "logs"), 5)
		if err != nil {
			t.Fatalf("NewDiagLogger: %v", err)
		}
		t.Cleanup(func() { _ = logger.Close() })

		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		p.Logger = logger
		p.RegisterSecret(secret)

		direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
		eng := &Engine{
			Version:             "0.2.0-test",
			UI:                  p,
			AppHome:             appHome,
			CodexHome:           codexHome,
			ClaudeHome:          t.TempDir(),
			HTTPClient:          srv.Client(),
			NpmRegistry:         srv.URL,
			ProxyOverride:       &direct,
			NowFn:               fixedNow,
			DesktopDirFn:        func() (string, error) { return desktopDir, nil },
			BundleUserHomeDirFn: func() (string, error) { return fakeHome, nil },
			BundleCwdFn:         func() (string, error) { return fakeCwd, nil },
			BundleTempDirFn:     func() string { return fakeTemp },
			EnvAuditFn:          func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			DetectOpts: &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &osInfo,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
				DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
			},
		}
		return eng, &out, &errOut, desktopDir
	}

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	// 1. Text mode `doctor --bundle` writes zip into injected Desktop dir with valid doctor.json and no secrets.
	eng1, out1, _, desktop1 := newEnv(t, win11)
	if _, err := eng1.RunDoctorWithOptions(context.Background(), DoctorOptions{Bundle: true}); err != nil {
		t.Fatalf("doctor --bundle failed: %v", err)
	}
	wantZip1 := filepath.Join(desktop1, "agent-onboard-diag-20261207-153000.zip")
	if !strings.Contains(out1.String(), "已导出脱敏诊断包："+wantZip1) {
		t.Fatalf("expected bundle OK path %q in stdout:\n%s", wantZip1, out1.String())
	}
	files1 := inspectBundleZip(t, wantZip1)
	if _, ok := files1["doctor.json"]; !ok {
		t.Fatalf("missing doctor.json in bundle")
	}
	if _, ok := files1["auth.json"]; ok {
		t.Fatalf("auth.json must NEVER be included in bundle")
	}
	if _, ok := files1["config.toml"]; ok {
		t.Fatalf("config.toml must NEVER be included in bundle")
	}
	for name, content := range files1 {
		if strings.Contains(string(content), secret) {
			t.Fatalf("bundle entry %s leaked secret!", name)
		}
	}
	var docParsed map[string]any
	if err := json.Unmarshal(files1["doctor.json"], &docParsed); err != nil {
		t.Fatalf("doctor.json inside zip is not valid JSON: %v", err)
	}

	// 2. Combined `doctor --json --bundle` keeps stdout 100% pure JSON including bundle_path.
	eng2, out2, _, desktop2 := newEnv(t, win11)
	if _, err := eng2.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true, Bundle: true}); err != nil {
		t.Fatalf("doctor --json --bundle failed: %v", err)
	}
	raw2 := strings.TrimSpace(out2.String())
	if !strings.HasPrefix(raw2, "{") || !strings.HasSuffix(raw2, "}") {
		t.Fatalf("stdout must be pure JSON, got:\n%s", raw2)
	}
	var env2 struct {
		SchemaVersion  int           `json:"schema_version"`
		Version        string        `json:"version"`
		Report         detect.Report `json:"report"`
		BundlePath     string        `json:"bundle_path"`
		BundleWarnings []string      `json:"bundle_warnings"`
	}
	if err := json.Unmarshal([]byte(raw2), &env2); err != nil {
		t.Fatalf("parse doctor --json --bundle stdout: %v\nraw:\n%s", err, raw2)
	}
	wantZip2 := filepath.Join(desktop2, "agent-onboard-diag-20261207-153000.zip")
	if env2.BundlePath != wantZip2 {
		t.Fatalf("bundle_path = %q, want %q", env2.BundlePath, wantZip2)
	}
	files2 := inspectBundleZip(t, env2.BundlePath)
	if _, ok := files2["doctor.json"]; !ok {
		t.Fatalf("missing doctor.json in --json --bundle zip")
	}

	// 3. Blocking failure environment STILL emits the diagnostic bundle before returning ExitEnvBlocked!
	badOS := detect.OSInfo{GOOS: "windows", GOARCH: "386", Display: "Windows 7", Supported: false, Reason: "系统版本过旧"}
	eng3, out3, _, desktop3 := newEnv(t, badOS)
	_, err3 := eng3.RunDoctorWithOptions(context.Background(), DoctorOptions{Bundle: true})
	if err3 == nil || ui.ErrorExitCode(err3) != ui.ExitEnvBlocked {
		t.Fatalf("expected ExitEnvBlocked, got %v", err3)
	}
	wantZip3 := filepath.Join(desktop3, "agent-onboard-diag-20261207-153000.zip")
	if _, statErr := os.Stat(wantZip3); statErr != nil {
		t.Fatalf("expected bundle created even on blocking failure: %v", statErr)
	}
	if !strings.Contains(out3.String(), "已导出脱敏诊断包："+wantZip3) {
		t.Fatalf("expected bundle path printed before ExitEnvBlocked:\n%s", out3.String())
	}

	// 4. Blocking failure with BOTH --json and --bundle emits pure JSON with bundle_path AND returns ExitEnvBlocked!
	eng4, out4, _, _ := newEnv(t, badOS)
	customOut4 := filepath.Join(t.TempDir(), "broken-diag.zip")
	_, err4 := eng4.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true, BundleOut: customOut4})
	if err4 == nil || ui.ErrorExitCode(err4) != ui.ExitEnvBlocked {
		t.Fatalf("expected ExitEnvBlocked in --json --bundle-out, got %v", err4)
	}
	var env4 struct {
		BundlePath string `json:"bundle_path"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out4.String())), &env4); err != nil {
		t.Fatalf("expected pure valid JSON on blocking --json --bundle-out: %v\nraw:\n%s", err, out4.String())
	}
	if env4.BundlePath != customOut4 {
		t.Fatalf("bundle_path = %q, want %q", env4.BundlePath, customOut4)
	}
	if _, statErr := os.Stat(customOut4); statErr != nil {
		t.Fatalf("expected custom bundle zip created on disk: %v", statErr)
	}
}

func TestRunQuickMenuChoice6ExportsDiagnosticBundle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	codexHome := t.TempDir()
	if _, err := config.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-menu6-secret-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	desktopDir := t.TempDir()
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("6\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := &Engine{
		Version:             "v0.2.0-test",
		UI:                  p,
		AppHome:             t.TempDir(),
		CodexHome:           codexHome,
		ClaudeHome:          t.TempDir(),
		HTTPClient:          srv.Client(),
		NpmRegistry:         srv.URL,
		ProxyOverride:       &direct,
		DoubleClickCheckFn:  func() bool { return true },
		NowFn:               func() time.Time { return time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC) },
		DesktopDirFn:        func() (string, error) { return desktopDir, nil },
		BundleUserHomeDirFn: func() (string, error) { return t.TempDir(), nil },
		BundleCwdFn:         func() (string, error) { return t.TempDir(), nil },
		BundleTempDirFn:     func() string { return t.TempDir() },
		EnvAuditFn:          func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		DetectOpts: &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
			DetectAppFn:    func(context.Context) (bool, string) { return true, "mock" },
		},
	}

	if err := eng.RunDefault(context.Background()); err != nil {
		t.Fatalf("quick menu choice 6 failed: %v", err)
	}
	wantZip := filepath.Join(desktopDir, "agent-onboard-diag-20261207-160000.zip")
	if _, err := os.Stat(wantZip); err != nil {
		t.Fatalf("expected bundle created at %s: %v", wantZip, err)
	}
	if !strings.Contains(out.String(), "[6] 导出脱敏诊断包") || !strings.Contains(out.String(), wantZip) {
		t.Fatalf("unexpected quick menu [6] output:\n%s", out.String())
	}
}

func TestRunUpdateBlockedInZipPreviewMakesZeroHTTPRequests(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	zipPreviewExe := filepath.Join(t.TempDir(), "Temp1_agent-onboard_v1.0.0.zip", "agent-onboard.exe")
	var out, errOut bytes.Buffer
	eng := &Engine{
		Version:           "0.2.0",
		UI:                ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:           t.TempDir(),
		CodexHome:         t.TempDir(),
		ClaudeHome:        t.TempDir(),
		HTTPClient:        srv.Client(),
		UpdateManifestURL: srv.URL + "/manifest.json",
		ExePathFn:         func() (string, error) { return zipPreviewExe, nil },
	}

	for _, opts := range []UpdateOptions{{}, {CheckOnly: true}} {
		err := eng.RunUpdate(context.Background(), opts)
		if err == nil {
			t.Fatalf("expected ZIP-preview hard block for opts=%+v", opts)
		}
		if got := ui.ErrorExitCode(err); got != ui.ExitEnvBlocked {
			t.Fatalf("exit code = %d, want %d (err=%v)", got, ui.ExitEnvBlocked, err)
		}
		var ue *ui.UserError
		if !errors.As(err, &ue) || !strings.Contains(ue.Title, "压缩包预览目录") {
			t.Fatalf("expected ZIP-preview UserError title, got: %v", err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("RunUpdate in ZIP-preview must make 0 HTTP requests, got %d", hits.Load())
	}
}

func TestRunInstallRescuesFromZipPreviewAndWrapUpRemindsUser(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	previewDir := filepath.Join(t.TempDir(), "Temp1_agent-onboard_v1.0.0.zip")
	if err := os.MkdirAll(previewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	previewExe := filepath.Join(previewDir, "agent-onboard.exe")
	if err := os.WriteFile(previewExe, []byte("zip-preview-binary-v1"), 0o755); err != nil {
		t.Fatal(err)
	}

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	codexHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "user-bin")
	userStore := &memPathStore{val: existingPath}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var out, errOut bytes.Buffer
	eng := &Engine{
		Version:          "0.2.0-test",
		UI:               ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:          appHome,
		CodexHome:        codexHome,
		ClaudeHome:       t.TempDir(),
		HTTPClient:       srv.Client(),
		NpmRegistry:      srv.URL,
		ProxyOverride:    &direct,
		PathStore:        userStore,
		MachinePathStore: &memPathStore{},
		ExePathFn:        func() (string, error) { return previewExe, nil },
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			CodexHome:      codexHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return filepath.Join(existingPath, "node.exe"), "v22.14.0", true
				}
				return filepath.Join(existingPath, "codex.cmd"), "0.174.0", true
			},
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		},
	}

	rep, err := eng.RunInstall(context.Background())
	if err != nil {
		t.Fatalf("RunInstall from ZIP preview must NOT be blocked, got: %v", err)
	}
	if !rep.EnvAudit.ZipPreview.Detected {
		t.Fatalf("expected ZipPreview.Detected=true via ExePathFn pass-through")
	}
	if !strings.Contains(out.String(), "运行位置") {
		t.Fatalf("expected ZIP-preview warning item in doctor output:\n%s", out.String())
	}
	rescuedExe := filepath.Join(appHome, "bin", "agent-onboard.exe")
	if got, err := os.ReadFile(rescuedExe); err != nil || string(got) != "zip-preview-binary-v1" {
		t.Fatalf("expected static exe rescued to %s, err=%v got=%q", rescuedExe, err, string(got))
	}

	// Verify printWrapUp reminds the user to use the installed binary going forward.
	out.Reset()
	eng.printWrapUp(rep)
	if !strings.Contains(out.String(), rescuedExe) || !strings.Contains(out.String(), "请勿继续从压缩包预览窗口") {
		t.Fatalf("expected ZIP-preview reminder in wrap-up:\n%s", out.String())
	}
}

func TestRunInstallClockSkewTLSPromotesWindowsTimeSyncFirst(t *testing.T) {
	skewClient := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, x509.CertificateInvalidError{Reason: x509.Expired, Detail: "current time is before notBefore"}
		}),
	}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var out, errOut bytes.Buffer
	eng := &Engine{
		Version:       "0.2.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:       t.TempDir(),
		CodexHome:     t.TempDir(),
		ClaudeHome:    t.TempDir(),
		HTTPClient:    skewClient,
		NpmRegistry:   "https://registry.npmmirror.com",
		ProxyOverride: &direct,
		EnvAuditFn:    func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		DetectOpts: &detect.Options{
			MirrorCheckURL: "https://registry.npmmirror.com",
			HTTPClient:     skewClient,
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
		},
	}

	rep, err := eng.RunInstall(context.Background())
	if err == nil || ui.ErrorExitCode(err) != ui.ExitEnvBlocked {
		t.Fatalf("expected ExitEnvBlocked on TLS clock skew when install needed, got %v", err)
	}
	if !rep.ClockSkew.Skewed || rep.ClockSkew.Source != "tls_cert" {
		t.Fatalf("expected tls_cert ClockSkew, got %+v", rep.ClockSkew)
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) || len(ue.Fix) == 0 {
		t.Fatalf("expected UserError with Fix, got %v", err)
	}
	if !strings.Contains(ue.Fix[0], "设置 → 时间和语言 → 日期和时间 → 立即同步") {
		t.Fatalf("expected Windows time-sync fix FIRST, got Fix=%v", ue.Fix)
	}
	if !strings.Contains(out.String(), "主要修复建议（根因优先）：请打开 Windows「设置 → 时间和语言 → 日期和时间 → 立即同步」") {
		t.Fatalf("expected primaryFix to highlight Windows clock sync, got:\n%s", out.String())
	}
}

func TestRunConfigureLogsWriteResultWarningsToDiagLogger(t *testing.T) {
	secret := "sk-warn-config-secret-55667788"
	t.Setenv("AGENT_ONBOARD_API_KEY", secret)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	logger, err := ui.NewDiagLogger(filepath.Join(appHome, "logs"), 5)
	if err != nil {
		t.Fatalf("NewDiagLogger: %v", err)
	}
	defer logger.Close()

	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.Logger = logger

	warnText := "当前文件系统不支持 NTFS ACL，已跳过 auth.json 权限加固"
	eng := &Engine{
		Version:    "0.2.0-test",
		UI:         p,
		AppHome:    appHome,
		CodexHome:  codexHome,
		ClaudeHome: t.TempDir(),
		HTTPClient: srv.Client(),
		ConfigWriterFn: func(home string) config.Writer {
			return &stubWarningWriter{
				codexHome: home,
				warnings:  []string{warnText},
			}
		},
	}

	if err := eng.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err != nil {
		t.Fatalf("RunConfigure: %v", err)
	}
	if err := logger.Sync(); err != nil {
		t.Fatalf("logger.Sync: %v", err)
	}
	logRaw, err := os.ReadFile(logger.Path())
	if err != nil {
		t.Fatalf("read diag log: %v", err)
	}
	if !strings.Contains(out.String(), warnText) {
		t.Fatalf("expected ACL warning in output:\n%s", out.String())
	}
	if !strings.Contains(string(logRaw), `"level":"warn"`) || !strings.Contains(string(logRaw), warnText) {
		t.Fatalf("expected ACL warning recorded in DiagLogger:\n%s", string(logRaw))
	}
	if strings.Contains(string(logRaw), secret) || strings.Contains(out.String(), secret) {
		t.Fatalf("secret leaked in log or stdout!")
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
			responsesHits.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+codexSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"resp_coexist","object":"response","output_text":"Codex正常"}`))
		case "/anthropic/v1/messages/count_tokens":
			if r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("x-api-key") != claudeSecret || r.Header.Get("Authorization") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"input_tokens":8}`))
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
	eng := &Engine{
		Version:          "0.3.0-test",
		UI:               ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		Registry:         agent.NewRegistry(codex.New(), &claude.Adapter{FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) { return `C:\Git\bin\bash.exe`, true }}),
		AppHome:          appHome,
		CodexHome:        codexHome,
		ClaudeHome:       claudeHome,
		HTTPClient:       srv.Client(),
		NodeMirrorBase:   srv.URL + "/node",
		NpmRegistry:      srv.URL + "/npm/",
		ProxyOverride:    &direct,
		PathStore:        userStore,
		MachinePathStore: &memPathStore{},
		EnvAuditFn:       func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					p := filepath.Join(appHome, "node", "node.exe")
					if _, err := os.Stat(p); err == nil {
						return p, "v22.14.0", true
					}
				case "codex":
					p := filepath.Join(appHome, "npm-global", "codex.cmd")
					if _, err := os.Stat(p); err == nil {
						return p, "0.174.0", true
					}
				case "claude":
					p := filepath.Join(appHome, "agents", "claude", "npm", "claude.cmd")
					if _, err := os.Stat(p); err == nil {
						return p, "1.0.20", true
					}
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		},
		Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "@openai/codex") {
				_ = os.MkdirAll(filepath.Join(appHome, "npm-global"), 0o755)
				_ = os.WriteFile(filepath.Join(appHome, "npm-global", "codex.cmd"), []byte("@ECHO off\r\nSET \"_prog=node\"\r\n"), 0o755)
				return "installed codex", nil
			}
			if strings.Contains(joined, "@anthropic-ai/claude-code") {
				dir := filepath.Join(appHome, "agents", "claude", "npm")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "claude.cmd"), []byte("@ECHO off\r\nSET \"_prog=node\"\r\n"), 0o755)
				return "installed claude", nil
			}
			if strings.Contains(joined, "-v") {
				return "v22.14.0\n", nil
			}
			return "1.0.0\n", nil
		},
	}

	// 1. Install + Configure Codex (downloads portable Node once).
	t.Setenv("AGENT_ONBOARD_API_KEY", codexSecret)
	if err := eng.RunOnboarding(context.Background(), ConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/openai",
		Yes:     true,
	}); err != nil {
		t.Fatalf("Codex onboarding failed: %v\nstdout:\n%s", err, out.String())
	}
	if nodeDownloadHits.Load() != 1 {
		t.Fatalf("expected 1 portable Node download, got %d", nodeDownloadHits.Load())
	}

	// 2. Install + Configure Claude Code (MUST reuse managed Node without re-downloading).
	t.Setenv("AGENT_ONBOARD_API_KEY", claudeSecret)
	if err := eng.RunOnboarding(context.Background(), ConfigureOptions{
		Agent:   "claude",
		BaseURL: srv.URL + "/anthropic/v1",
		Yes:     true,
	}); err != nil {
		t.Fatalf("Claude onboarding failed: %v\nstdout:\n%s", err, out.String())
	}
	if nodeDownloadHits.Load() != 1 {
		t.Fatalf("expected managed Node reused (still 1 download), got %d", nodeDownloadHits.Load())
	}

	// Verify state tracks both agents sharing portable Node.
	st, err := state.Load(appHome, eng.Version)
	if err != nil {
		t.Fatalf("state.Load: %v", err)
	}
	if st.Runtimes["node"] == nil || len(st.Runtimes["node"].UsedBy) != 2 {
		t.Fatalf("expected node UsedBy=[codex claude], got %+v", st.Runtimes["node"])
	}

	// Verify both agents via live probes.
	if err := eng.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "claude"}); err != nil {
		t.Fatalf("Claude verify failed: %v", err)
	}
	if messagesHits.Load() != 1 {
		t.Fatalf("expected 1 /anthropic/v1/messages hit, got %d", messagesHits.Load())
	}

	// 3. Single-uninstall Claude -> Claude removed, shared portable Node PRESERVED, Codex still works!
	out.Reset()
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "claude", Yes: true}); err != nil {
		t.Fatalf("single uninstall claude failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeHome, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("expected Claude settings.json removed after single uninstall")
	}
	if _, err := os.Stat(filepath.Join(claudeHome, ".claude.json")); !os.IsNotExist(err) {
		t.Fatalf("expected Claude .claude.json removed after single uninstall")
	}
	if _, err := os.Stat(filepath.Join(appHome, "agents", "claude", "npm")); !os.IsNotExist(err) {
		t.Fatalf("expected Claude npm dir removed after single uninstall")
	}
	if _, err := os.Stat(filepath.Join(appHome, "node", "node.exe")); err != nil {
		t.Fatalf("shared portable Node MUST remain while Codex is still managed: %v", err)
	}
	if !strings.Contains(userStore.val, filepath.Join(appHome, "node")) {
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

	// 4. Uninstall remaining Codex -> automatic full zero-trace teardown!
	if err := eng.RunUninstall(context.Background(), UninstallOptions{Agent: "codex", Yes: true}); err != nil {
		t.Fatalf("uninstall final agent codex failed: %v", err)
	}
	for _, p := range []string{
		filepath.Join(codexHome, "config.toml"),
		filepath.Join(codexHome, "auth.json"),
		filepath.Join(appHome, "npm-global"),
		filepath.Join(appHome, "node"),
		filepath.Join(appHome, "state.json"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after final uninstall", p)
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

	nodeDir := filepath.Join(appHome, "node")
	codexDir := filepath.Join(appHome, "npm-global")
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
	codexRes, err := config.NewCodexWriter(codexHome).Write(config.WriteOptions{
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
	st.ManagedNodeDir = nodeDir
	st.AddRuntimePathEntry("node", nodeDir)
	st.AddRuntimeUser("node", "codex")
	st.AddRuntimeUser("node", "claude")

	agCodex := st.EnsureAgent("codex")
	agCodex.ManagedInstall = true
	agCodex.InstallDir = codexDir
	agCodex.ConfigHome = codexHome
	agCodex.BackupDir = codexRes.BackupDir
	st.ManagedCodex = true
	st.ManagedNpmDir = codexDir
	st.ConfigBackups["codex"] = codexRes.BackupDir
	st.AddAgentPathEntry("codex", codexDir)

	agClaude := st.EnsureAgent("claude")
	agClaude.ManagedInstall = true
	agClaude.InstallDir = claudeDir
	agClaude.ConfigHome = claudeHome
	agClaude.BackupDir = claudeRes.BackupDir
	st.ConfigBackups["claude"] = claudeRes.BackupDir
	st.AddAgentPathEntry("claude", claudeDir)

	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	userStore := &memPathStore{val: strings.Join([]string{claudeDir, codexDir, nodeDir, existingPath}, string(os.PathListSeparator))}
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }

	eng := &Engine{
		Version:    "0.3.0-test",
		UI:         p,
		AppHome:    appHome,
		CodexHome:  codexHome,
		ClaudeHome: claudeHome,
		PathStore:  userStore,
	}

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

	// 3. Config pre-check BEFORE binary deletion: tamper Codex managed key -> --all --yes (without --force)
	// MUST abort before deleting any binary or PATH!
	cfgPath := filepath.Join(codexHome, "config.toml")
	rawCfg, _ := os.ReadFile(cfgPath)
	tampered := strings.Replace(string(rawCfg), `model = "gpt-5.4-codex"`, `model = "tampered-model"`, 1)
	if err := os.WriteFile(cfgPath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err == nil {
		t.Fatalf("expected tamper failure on --all --yes without --force")
	}
	if _, statErr := os.Stat(nodeDir); statErr != nil {
		t.Fatalf("must NOT delete node dir when config restore failed: %v", statErr)
	}
	if _, statErr := os.Stat(claudeDir); statErr != nil {
		t.Fatalf("must NOT delete claude dir when config restore failed: %v", statErr)
	}

	// 4. --all --yes --force MUST cleanly wipe both agents, shared Node, state.json, and PATH!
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

func TestConfigurePreviewAndWrapUpForCodexWindowsAndClaudeGitBash(t *testing.T) {
	codexSecret := "sk-codex-preview-1234567890"
	claudeSecret := "sk-claude-preview-1234567890"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/openai/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/anthropic/v1/messages/count_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":8}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("Codex Windows fresh applies unelevated default and prints confirmation + wrap-up hint", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", codexSecret)
		appHome := t.TempDir()
		codexHome := t.TempDir()
		var out, errOut bytes.Buffer
		eng := &Engine{
			Version:          "0.3.0-test",
			UI:               ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:          appHome,
			CodexHome:        codexHome,
			ClaudeHome:       t.TempDir(),
			HTTPClient:       srv.Client(),
			NpmRegistry:      srv.URL + "/npm/",
			ProxyOverride:    &direct,
			PathStore:        &memPathStore{},
			MachinePathStore: &memPathStore{},
			EnvAuditFn:       func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			DetectOpts: &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL + "/npm/",
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
				DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
			},
		}
		if err := eng.RunOnboarding(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: srv.URL + "/openai", Yes: true}); err != nil {
			t.Fatalf("RunOnboarding codex failed: %v", err)
		}
		rawCfg, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawCfg), `sandbox = "unelevated"`) {
			t.Fatalf("expected unelevated sandbox written on Windows, got:\n%s", string(rawCfg))
		}
		got := out.String()
		if !strings.Contains(got, "开箱优化：Windows 免管理员沙箱（unelevated") {
			t.Fatalf("expected confirmation preview for Windows sandbox, got:\n%s", got)
		}
		if !strings.Contains(got, "已默认启用免管理员沙箱") {
			t.Fatalf("expected wrap-up sandbox hint when default was applied, got:\n%s", got)
		}
		if !strings.Contains(got, "如需再配置 Claude Code，重新双击 agent-onboard 即可，便携 Node.js 会自动复用。") {
			t.Fatalf("expected multi-agent hint appended in section 4 for Codex without desktop app, got:\n%s", got)
		}
	})

	t.Run("Codex Windows existing elevated sandbox is preserved without wrap-up applied hint", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", codexSecret)
		appHome := t.TempDir()
		codexHome := t.TempDir()
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("[windows]\nsandbox = \"elevated\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		eng := &Engine{
			Version:          "0.3.0-test",
			UI:               ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:          appHome,
			CodexHome:        codexHome,
			ClaudeHome:       t.TempDir(),
			HTTPClient:       srv.Client(),
			NpmRegistry:      srv.URL + "/npm/",
			ProxyOverride:    &direct,
			PathStore:        &memPathStore{},
			MachinePathStore: &memPathStore{},
			EnvAuditFn:       func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			DetectOpts: &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL + "/npm/",
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
				DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
			},
		}
		if err := eng.RunOnboarding(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: srv.URL + "/openai", Yes: true}); err != nil {
			t.Fatalf("RunOnboarding codex existing sandbox failed: %v", err)
		}
		rawCfg, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
		if !strings.Contains(string(rawCfg), `sandbox = "elevated"`) {
			t.Fatalf("existing elevated sandbox must NOT be downgraded, got:\n%s", string(rawCfg))
		}
		got := out.String()
		if !strings.Contains(got, "开箱优化：检测到你已配置过 Windows 沙箱模式，将保持原样不修改") {
			t.Fatalf("expected preserved sandbox preview line, got:\n%s", got)
		}
		if strings.Contains(got, "已默认启用免管理员沙箱") {
			t.Fatalf("wrap-up must NOT claim sandbox was newly applied when already set:\n%s", got)
		}
	})

	t.Run("Claude Windows missing Git Bash applies hasCompletedOnboarding and prints Git Bash warning", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", claudeSecret)
		appHome := t.TempDir()
		claudeHome := t.TempDir()
		var out, errOut bytes.Buffer
		claudeAdapter := &claude.Adapter{
			FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) { return "", false },
		}
		eng := &Engine{
			Version:          "0.3.0-test",
			UI:               ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			Registry:         agent.NewRegistry(codex.New(), claudeAdapter),
			AppHome:          appHome,
			CodexHome:        t.TempDir(),
			ClaudeHome:       claudeHome,
			HTTPClient:       srv.Client(),
			NpmRegistry:      srv.URL + "/npm/",
			ProxyOverride:    &direct,
			PathStore:        &memPathStore{},
			MachinePathStore: &memPathStore{},
			EnvAuditFn:       func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			DetectOpts: &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL + "/npm/",
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
				DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
			},
		}
		if err := eng.RunOnboarding(context.Background(), ConfigureOptions{Agent: "claude", BaseURL: srv.URL + "/anthropic/v1", Yes: true}); err != nil {
			t.Fatalf("RunOnboarding claude failed: %v", err)
		}
		rawState, err := os.ReadFile(filepath.Join(claudeHome, ".claude.json"))
		if err != nil {
			t.Fatalf("expected .claude.json written: %v", err)
		}
		if !strings.Contains(string(rawState), `"hasCompletedOnboarding": true`) {
			t.Fatalf("expected hasCompletedOnboarding=true in .claude.json, got:\n%s", string(rawState))
		}
		got := out.String()
		if !strings.Contains(got, "开箱优化：跳过首次英文引导（hasCompletedOnboarding=true") {
			t.Fatalf("expected onboarding default preview in confirmation, got:\n%s", got)
		}
		if !strings.Contains(got, "已为你跳过首次英文登录引导") {
			t.Fatalf("expected onboarding wrap-up hint, got:\n%s", got)
		}
		if !strings.Contains(got, "https://git-scm.com/downloads/win") {
			t.Fatalf("expected non-blocking Windows Git Bash warning in wrap-up, got:\n%s", got)
		}
		if !strings.Contains(got, "agent-onboard verify --agent claude") {
			t.Fatalf("expected claude-specific verify command in wrap-up, got:\n%s", got)
		}
	})
}

func TestMultiAgentQuickMenuAndDoctorBundleZeroLeak(t *testing.T) {
	codexSecret := "sk-multi-codex-secret-1111222233"
	claudeSecret := "sk-multi-claude-secret-4444555566"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_menu","content":[{"type":"text","text":"Claude快捷验活成功"}]}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	desktopDir := t.TempDir()

	if _, err := config.NewCodexWriter(codexHome).Write(config.WriteOptions{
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
	// Seed extra Claude sensitive files that must NEVER enter the diagnostic ZIP.
	_ = os.WriteFile(filepath.Join(claudeHome, ".credentials.json"), []byte(`{"token":"`+claudeSecret+`"}`), 0o600)

	// 1. Double-click quick menu shows both configured agents and [7], and choice 1 -> 2 verifies Claude.
	var outMenu, errMenu bytes.Buffer
	pMenu := ui.NewPrinter(strings.NewReader("1\n2\n"), &outMenu, &errMenu)
	pMenu.IsTTYFunc = func() bool { return true }
	engMenu := &Engine{
		Version:            "v0.3.0-test",
		UI:                 pMenu,
		AppHome:            appHome,
		CodexHome:          codexHome,
		ClaudeHome:         claudeHome,
		HTTPClient:         srv.Client(),
		DoubleClickCheckFn: func() bool { return true },
	}
	if err := engMenu.RunDefault(context.Background()); err != nil {
		t.Fatalf("multi-agent quick menu verify claude failed: %v", err)
	}
	menuOut := outMenu.String()
	for _, want := range []string{
		"快捷管理菜单",
		"已配置：Codex、Claude Code",
		"[7] 安装或配置其他 AI 助手",
		"请选择要操作的助手：",
		"Claude快捷验活成功",
	} {
		if !strings.Contains(menuOut, want) {
			t.Fatalf("expected %q in quick menu output:\n%s", want, menuOut)
		}
	}

	// 2. doctor --json --bundle includes Report.Agents["codex"] & ["claude"], keeps top-level Codex fields,
	// and leaks ZERO secrets or sensitive files into the ZIP archive.
	var outDoc, errDoc bytes.Buffer
	pDoc := ui.NewPrinter(strings.NewReader(""), &outDoc, &errDoc)
	pDoc.RegisterSecret(codexSecret)
	pDoc.RegisterSecret(claudeSecret)

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	engDoc := &Engine{
		Version:             "v0.3.0-test",
		UI:                  pDoc,
		Registry:            agent.NewRegistry(codex.New(), &claude.Adapter{FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) { return `C:\Git\bin\bash.exe`, true }}),
		AppHome:             appHome,
		CodexHome:           codexHome,
		ClaudeHome:          claudeHome,
		HTTPClient:          srv.Client(),
		NpmRegistry:         srv.URL,
		ProxyOverride:       &direct,
		NowFn:               func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) },
		DesktopDirFn:        func() (string, error) { return desktopDir, nil },
		BundleUserHomeDirFn: func() (string, error) { return t.TempDir(), nil },
		BundleCwdFn:         func() (string, error) { return t.TempDir(), nil },
		BundleTempDirFn:     func() string { return t.TempDir() },
		EnvAuditFn:          func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		DetectOpts: &detect.Options{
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
					return `C:\claude\claude.cmd`, "1.0.20", true
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return true, `C:\CodexApp` },
		},
	}

	if _, err := engDoc.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true, Bundle: true}); err != nil {
		t.Fatalf("doctor --json --bundle failed: %v", err)
	}
	var env struct {
		Report     detect.Report `json:"report"`
		BundlePath string        `json:"bundle_path"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(outDoc.String())), &env); err != nil {
		t.Fatalf("unmarshal doctor JSON: %v\nraw:\n%s", err, outDoc.String())
	}
	if !env.Report.CodexCLIFound || !env.Report.CodexAppFound {
		t.Fatalf("top-level Codex fields must remain populated for backward compatibility: %+v", env.Report)
	}
	if !env.Report.Agents["codex"].Installed || !env.Report.Agents["codex"].Configured {
		t.Fatalf("expected report.agents[codex] installed & configured, got %+v", env.Report.Agents["codex"])
	}
	if !env.Report.Agents["claude"].Installed || !env.Report.Agents["claude"].Configured {
		t.Fatalf("expected report.agents[claude] installed & configured, got %+v", env.Report.Agents["claude"])
	}

	files := inspectBundleZip(t, env.BundlePath)
	for _, forbidden := range []string{"auth.json", "config.toml", "settings.json", ".claude.json", ".credentials.json"} {
		if _, exists := files[forbidden]; exists {
			t.Fatalf("forbidden sensitive file %s found in diagnostic bundle!", forbidden)
		}
	}
	for name, content := range files {
		text := string(content)
		if strings.Contains(text, codexSecret) || strings.Contains(text, claudeSecret) {
			t.Fatalf("bundle entry %s leaked plaintext secret!", name)
		}
	}
}

func TestUninstallAllTwoPhaseAtomicPrecheckCodexIntactClaudeTampered(t *testing.T) {
	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	existingPath := filepath.Join(t.TempDir(), "sysbin")

	nodeDir := filepath.Join(appHome, "node")
	codexDir := filepath.Join(appHome, "npm-global")
	claudeDir := filepath.Join(appHome, "agents", "claude", "npm")
	for _, d := range []string{nodeDir, codexDir, claudeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	codexRes, err := config.NewCodexWriter(codexHome).Write(config.WriteOptions{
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

	// Tamper ONLY the second agent (Claude settings.json) while keeping Codex 100% intact.
	claudeSettingsPath := filepath.Join(claudeHome, "settings.json")
	rawClaude, err := os.ReadFile(claudeSettingsPath)
	if err != nil {
		t.Fatal(err)
	}
	tamperedClaude := strings.Replace(string(rawClaude), `"claude-sonnet-4-5"`, `"claude-user-tampered"`, 1)
	if tamperedClaude == string(rawClaude) {
		t.Fatalf("failed to tamper Claude settings.json:\n%s", string(rawClaude))
	}
	if err := os.WriteFile(claudeSettingsPath, []byte(tamperedClaude), 0o600); err != nil {
		t.Fatal(err)
	}

	st := state.New("0.3.0-test")
	rt := st.EnsureRuntime("node")
	rt.InstallDir = nodeDir
	st.ManagedNodeDir = nodeDir
	st.AddRuntimePathEntry("node", nodeDir)
	st.AddRuntimeUser("node", "codex")
	st.AddRuntimeUser("node", "claude")

	agCodex := st.EnsureAgent("codex")
	agCodex.ManagedInstall = true
	agCodex.InstallDir = codexDir
	agCodex.ConfigHome = codexHome
	agCodex.BackupDir = codexRes.BackupDir
	st.ConfigBackups["codex"] = codexRes.BackupDir
	st.AddAgentPathEntry("codex", codexDir)

	agClaude := st.EnsureAgent("claude")
	agClaude.ManagedInstall = true
	agClaude.InstallDir = claudeDir
	agClaude.ConfigHome = claudeHome
	agClaude.BackupDir = claudeRes.BackupDir
	st.ConfigBackups["claude"] = claudeRes.BackupDir
	st.AddAgentPathEntry("claude", claudeDir)

	if err := state.Save(appHome, st); err != nil {
		t.Fatal(err)
	}

	origPathVal := strings.Join([]string{claudeDir, codexDir, nodeDir, existingPath}, string(os.PathListSeparator))
	userStore := &memPathStore{val: origPathVal}
	var out, errOut bytes.Buffer
	eng := &Engine{
		Version:    "0.3.0-test",
		UI:         ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:    appHome,
		CodexHome:  codexHome,
		ClaudeHome: claudeHome,
		PathStore:  userStore,
	}

	// Must abort in Phase 1 PlanRestore BEFORE mutating Codex config/backup or deleting any binary/PATH!
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err == nil {
		t.Fatalf("expected uninstall --all --yes to fail when Claude settings.json is tampered")
	}

	for _, mustRemain := range []string{
		filepath.Join(codexHome, "config.toml"),
		filepath.Join(codexHome, "auth.json"),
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

func TestDoctorScopedToTargetAgentDoesNotLeakUnrelatedWarnings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	claudeNoGitBash := &claude.Adapter{
		FindGitBashFn: func(context.Context, agent.RuntimeDeps) (string, bool) { return "", false },
	}

	newEng := func(out, errOut *bytes.Buffer) *Engine {
		// Isolate ALL agents via DefaultAgentHomeRoot alone (no CodexHome / ClaudeHome set).
		return &Engine{
			Version:              "0.3.0-test",
			UI:                   ui.NewPrinter(strings.NewReader(""), out, errOut),
			Registry:             agent.NewRegistry(codex.New(), claudeNoGitBash),
			AppHome:              t.TempDir(),
			DefaultAgentHomeRoot: t.TempDir(),
			HTTPClient:           srv.Client(),
			NpmRegistry:          srv.URL,
			ProxyOverride:        &direct,
			EnvAuditFn:           func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			DetectOpts: &detect.Options{
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &winOS,
				FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "node" {
						return `C:\node\node.exe`, "v22.14.0", true
					}
					return "", "", false
				},
				DetectAppFn: func(context.Context) (bool, string) { return false, "" },
			},
		}
	}

	// 1. Scoped to codex -> must NOT include Claude CLI or Git Bash warnings/fixes.
	var outCodex, errCodex bytes.Buffer
	repCodex, err := newEng(&outCodex, &errCodex).RunDoctorWithOptions(context.Background(), DoctorOptions{Agent: "codex"})
	if err != nil {
		t.Fatalf("doctor --agent codex failed: %v", err)
	}
	if _, ok := repCodex.Agents["codex"]; !ok {
		t.Fatalf("expected codex in rep.Agents")
	}
	if _, ok := repCodex.Agents["claude"]; ok {
		t.Fatalf("claude must NOT be detected when scoped to codex")
	}
	if strings.Contains(outCodex.String(), "Claude Code") || strings.Contains(outCodex.String(), "Git Bash") || strings.Contains(outCodex.String(), "git-scm.com") {
		t.Fatalf("codex-scoped doctor leaked unrelated Claude/Git Bash items:\n%s", outCodex.String())
	}

	// 2. Scoped to claude -> must NOT include Codex CLI or Codex App items.
	var outClaude, errClaude bytes.Buffer
	repClaude, err := newEng(&outClaude, &errClaude).RunDoctorWithOptions(context.Background(), DoctorOptions{Agent: "claude"})
	if err != nil {
		t.Fatalf("doctor --agent claude failed: %v", err)
	}
	if _, ok := repClaude.Agents["claude"]; !ok {
		t.Fatalf("expected claude in rep.Agents")
	}
	if _, ok := repClaude.Agents["codex"]; ok {
		t.Fatalf("codex must NOT be detected when scoped to claude")
	}
	if strings.Contains(outClaude.String(), "Codex CLI") || strings.Contains(outClaude.String(), "Codex App") {
		t.Fatalf("claude-scoped doctor leaked unrelated Codex items:\n%s", outClaude.String())
	}

	// 3. Global doctor (no --agent) -> detects BOTH agents.
	var outAll, errAll bytes.Buffer
	repAll, err := newEng(&outAll, &errAll).RunDoctorWithOptions(context.Background(), DoctorOptions{})
	if err != nil {
		t.Fatalf("global doctor failed: %v", err)
	}
	if _, ok := repAll.Agents["codex"]; !ok {
		t.Fatalf("expected codex in global rep.Agents")
	}
	if _, ok := repAll.Agents["claude"]; !ok {
		t.Fatalf("expected claude in global rep.Agents")
	}
}

type stubNonNodeAdapter struct {
	installCalled bool
	seenHome      string
}

func (s *stubNonNodeAdapter) Meta() agent.Meta {
	return agent.Meta{
		ID:           "opencode",
		DisplayName:  "OpenCode",
		ShortDesc:    "原生二进制助手",
		BinaryName:   "opencode",
		MinNodeMajor: 0, // Explicitly does NOT require Node.js
	}
}

func (s *stubNonNodeAdapter) ConfigHome(deps agent.RuntimeDeps) (string, error) {
	return deps.ConfigHomeOverride, nil
}

func (s *stubNonNodeAdapter) Detect(_ context.Context, deps agent.RuntimeDeps, _ *detect.Report) (*agent.DetectResult, error) {
	s.seenHome = deps.ConfigHomeOverride
	return &agent.DetectResult{
		AgentID:      "opencode",
		Installed:    false,
		NeedsInstall: true,
		CheckItems: []detect.CheckItem{
			{Name: "OpenCode", Status: detect.StatusWarn, Detail: "未安装 OpenCode"},
		},
	}, nil
}

func (s *stubNonNodeAdapter) Install(_ context.Context, deps agent.RuntimeDeps, _ *agent.DetectResult, st *state.State) error {
	s.installCalled = true
	s.seenHome = deps.ConfigHomeOverride
	ag := st.EnsureAgent("opencode")
	ag.ManagedInstall = true
	return nil
}

func (s *stubNonNodeAdapter) Config(agent.RuntimeDeps) (config.Writer, error) {
	return nil, errors.New("unused")
}
func (s *stubNonNodeAdapter) SelectModel([]string) (string, bool) { return "m1", false }
func (s *stubNonNodeAdapter) Verify(context.Context, agent.RuntimeDeps, *config.CurrentConfig) (*verify.ProbeResult, error) {
	return nil, errors.New("unused")
}
func (s *stubNonNodeAdapter) WrapUpHints(*agent.DetectResult, *config.WriteResult) agent.WrapUpInfo {
	return agent.WrapUpInfo{LaunchCommand: "opencode"}
}

func TestNonNodeAdapterSkipsNodeInstallAndDefaultAgentHomeRootIsolatesAll(t *testing.T) {
	var nodeHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/node") {
			nodeHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	stub := &stubNonNodeAdapter{}
	homeRoot := t.TempDir()
	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var out, errOut bytes.Buffer
	eng := &Engine{
		Version:              "0.3.0-test",
		UI:                   ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		Registry:             agent.NewRegistry(codex.New(), claude.New(), stub),
		AppHome:              t.TempDir(),
		DefaultAgentHomeRoot: homeRoot,
		HTTPClient:           srv.Client(),
		NodeMirrorBase:       srv.URL + "/node",
		NpmRegistry:          srv.URL + "/npm/",
		ProxyOverride:        &direct,
		PathStore:            &memPathStore{},
		MachinePathStore:     &memPathStore{},
		EnvAuditFn:           func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		DetectOpts: &detect.Options{
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		},
	}

	if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "opencode"}); err != nil {
		t.Fatalf("RunInstallWithOptions(opencode) failed: %v", err)
	}
	if !stub.installCalled {
		t.Fatalf("expected opencode adapter Install called")
	}
	if nodeHits.Load() != 0 {
		t.Fatalf("non-Node adapter (MinNodeMajor=0) must NOT attempt to download Node, got %d hits", nodeHits.Load())
	}
	wantHome := filepath.Join(homeRoot, "opencode")
	if stub.seenHome != wantHome {
		t.Fatalf("DefaultAgentHomeRoot isolation: got %q want %q", stub.seenHome, wantHome)
	}
	if eng.CodexHome != filepath.Join(homeRoot, "codex") {
		t.Fatalf("DefaultAgentHomeRoot should also isolate CodexHome without touching host: got %q", eng.CodexHome)
	}
}

func TestReuseManagedNodeWithSystemCodexDoesNotCreateEmptyNpmGlobal(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	managedNodeDir := filepath.Join(appHome, "node")
	if err := os.MkdirAll(managedNodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	managedNodeExe := filepath.Join(managedNodeDir, "node.exe")
	_ = os.WriteFile(managedNodeExe, []byte("managed-node"), 0o755)

	sysCodexPath := filepath.Join(t.TempDir(), "sys-codex", "codex.cmd")
	userStore := &memPathStore{val: filepath.Join(t.TempDir(), "orig-bin")}
	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var out, errOut bytes.Buffer
	eng := &Engine{
		Version:              "0.3.0-test",
		UI:                   ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:              appHome,
		DefaultAgentHomeRoot: t.TempDir(),
		HTTPClient:           srv.Client(),
		NpmRegistry:          srv.URL,
		ProxyOverride:        &direct,
		PathStore:            userStore,
		MachinePathStore:     &memPathStore{},
		EnvAuditFn:           func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return managedNodeExe, "v22.14.0", true
				}
				if name == "codex" {
					return sysCodexPath, "0.174.0", true
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		},
	}

	if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunInstallWithOptions(codex) failed: %v", err)
	}
	npmGlobalDir := filepath.Join(appHome, "npm-global")
	if _, err := os.Stat(npmGlobalDir); !os.IsNotExist(err) {
		t.Fatalf("must NOT create empty npm-global when reusing system Codex outside appHome")
	}
	if strings.Contains(userStore.val, npmGlobalDir) {
		t.Fatalf("must NOT add unused npm-global to user PATH, got %q", userStore.val)
	}
	st, err := state.Load(appHome, eng.Version)
	if err != nil {
		t.Fatal(err)
	}
	if st.ManagedNpmDir != "" {
		t.Fatalf("expected ManagedNpmDir empty, got %q", st.ManagedNpmDir)
	}
}

func TestQuickMenuReturnZeroDoesNotConsumeInvalidAttemptsAndPrintsHint(t *testing.T) {
	homeRoot := t.TempDir()
	codexHome := filepath.Join(homeRoot, "codex")
	claudeHome := filepath.Join(homeRoot, "claude")
	if _, err := config.NewCodexWriter(codexHome).Write(config.WriteOptions{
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

	// Return from submenu 4 times (exceeds 3 invalidAttempts limit if wrongly counted!), then exit cleanly via 0.
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("1\n0\n1\n0\n1\n0\n1\n0\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }
	eng := &Engine{
		Version:              "v0.3.0-test",
		UI:                   p,
		AppHome:              t.TempDir(),
		DefaultAgentHomeRoot: homeRoot,
		DoubleClickCheckFn:   func() bool { return true },
	}
	if err := eng.RunDefault(context.Background()); err != nil {
		t.Fatalf("RunDefault failed: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "多次输入无效") {
		t.Fatalf("returning [0] from submenu must NOT consume invalidAttempts:\n%s", got)
	}
	if !strings.Contains(got, "已返回快捷管理菜单（1验活 2改配置 3更新 4卸载 5体检 6诊断包 7装新助手 0退出）。") {
		t.Fatalf("expected concise return reminder line:\n%s", got)
	}
	if !strings.Contains(got, "已退出。") {
		t.Fatalf("expected clean exit after [0]:\n%s", got)
	}
}

func TestConfigurePreviewDefaultsFailsClosedOnCorruptConfigAndRestoreCleansState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/openai/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/anthropic/v1/messages/count_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":8}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Run("corrupt config.toml fails closed during PreviewDefaults before confirmation", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-corrupt-preview-12345678")
		homeRoot := t.TempDir()
		codexHome := filepath.Join(homeRoot, "codex")
		if err := os.MkdirAll(codexHome, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = [broken\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("y\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := &Engine{
			Version:              "0.3.0-test",
			UI:                   p,
			AppHome:              t.TempDir(),
			DefaultAgentHomeRoot: homeRoot,
			HTTPClient:           srv.Client(),
			DetectOpts:           &detect.Options{OSOverride: &winOS},
		}
		err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: srv.URL + "/openai"})
		if err == nil {
			t.Fatalf("expected PreviewDefaults to fail closed on corrupt config.toml")
		}
		if strings.Contains(out.String(), "确认写入配置") {
			t.Fatalf("must fail BEFORE confirmation prompt when PreviewDefaults errors:\n%s", out.String())
		}
	})

	t.Run("configure --restore cleans state.json backup references", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-restore-state-12345678")
		appHome := t.TempDir()
		homeRoot := t.TempDir()
		var out, errOut bytes.Buffer
		eng := &Engine{
			Version:              "0.3.0-test",
			UI:                   ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:              appHome,
			DefaultAgentHomeRoot: homeRoot,
			HTTPClient:           srv.Client(),
		}
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "claude", BaseURL: srv.URL + "/anthropic", Yes: true}); err != nil {
			t.Fatalf("configure claude failed: %v", err)
		}
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "claude", Restore: true, Yes: true}); err != nil {
			t.Fatalf("configure --restore claude failed: %v", err)
		}
		st, err := state.Load(appHome, eng.Version)
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := st.ConfigBackups["claude"]; exists {
			t.Fatalf("expected ConfigBackups[claude] cleared after configure --restore")
		}
		if _, exists := st.Agents["claude"]; exists {
			t.Fatalf("expected config-only Agents[claude] cleared after configure --restore")
		}
	})
}

func TestRunDoctorJSONScrubsSecretsPreservesPathsAndUint64(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	appHome := filepath.Join(t.TempDir(), "agent-onboard")
	nodePath := filepath.Join(appHome, "node", "node.exe")
	codexPath := filepath.Join(appHome, "npm-global", "codex.cmd")
	const exactFreeBytes uint64 = 9007199254740993 // 2^53 + 1: loses precision if decoded as float64

	registeredSecret := "custom-registered-secret-token-xyz"
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.RegisterSecret(registeredSecret)

	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	proxyCfg := netutil.ProxyConfig{
		Mode:          netutil.ProxyModeWinINET,
		Source:        "wininet",
		HTTPProxy:     "http://alice:proxy-pass-999@127.0.0.1:7890",
		HTTPSProxy:    "https://CORP\\bob:ad-secret-888@proxy.corp.local:8443",
		AutoConfigURL: "http://pac.corp.local/proxy.pac?token=pac-secret-token-777&api_key=pac-key-666",
		Alive:         true,
		Warning:       "Authorization: Bearer bearer-secret-555; leaked=" + registeredSecret,
	}

	eng := &Engine{
		Version:              "0.3.0-test",
		UI:                   p,
		AppHome:              appHome,
		DefaultAgentHomeRoot: t.TempDir(),
		HTTPClient:           srv.Client(),
		NpmRegistry:          srv.URL,
		ProxyOverride:        &proxyCfg,
		EnvAuditFn: func(string, string) detect.EnvAudit {
			return detect.EnvAudit{
				System32InPath: true,
				CmdAutoRun:     []string{"set OPENAI_API_KEY=sk-autorun-secret-abcdef12345"},
			}
		},
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return exactFreeBytes, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				if name == "node" {
					return nodePath, "v22.14.0", true
				}
				if name == "codex" {
					return codexPath, "0.174.0", true
				}
				return "", "", false
			},
			DetectAppFn: func(context.Context) (bool, string) { return false, "" },
		},
	}

	if _, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
		t.Fatalf("RunDoctorWithOptions(JSON): %v", err)
	}

	raw := out.String()
	for _, secret := range []string{
		"proxy-pass-999",
		"ad-secret-888",
		"pac-secret-token-777",
		"pac-key-666",
		"bearer-secret-555",
		registeredSecret,
		"sk-autorun-secret-abcdef12345",
	} {
		if strings.Contains(raw, secret) {
			t.Fatalf("doctor --json leaked secret %q:\n%s", secret, raw)
		}
	}
	if !strings.Contains(raw, "9007199254740993") {
		t.Fatalf("doctor --json lost exact uint64 precision for free_disk_bytes:\n%s", raw)
	}

	var env doctorJSONEnvelope
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &env); err != nil {
		t.Fatalf("doctor --json output is not valid JSON: %v\nraw:\n%s", err, raw)
	}
	if env.Report == nil {
		t.Fatalf("expected non-nil report in doctor JSON envelope")
	}
	if env.Report.FreeDiskBytes != exactFreeBytes {
		t.Fatalf("free_disk_bytes = %d, want %d", env.Report.FreeDiskBytes, exactFreeBytes)
	}
	if env.Report.NodePath != nodePath {
		t.Fatalf("expected unmasked local NodePath %q, got %q", nodePath, env.Report.NodePath)
	}
	if env.Report.CodexCLIPath != codexPath {
		t.Fatalf("expected unmasked local CodexCLIPath %q, got %q", codexPath, env.Report.CodexCLIPath)
	}
}

func TestCorruptStateRecoveryInUninstallAndInstall(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	t.Run("RunUninstall recovers cleanly from corrupt state.json via FallbackFromDisk", func(t *testing.T) {
		appHome := filepath.Join(t.TempDir(), "agent-onboard")
		nodeDir := filepath.Join(appHome, "node")
		npmDir := filepath.Join(appHome, "npm-global")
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
		eng := &Engine{
			Version:              "0.3.0-test",
			UI:                   ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:              appHome,
			DefaultAgentHomeRoot: t.TempDir(),
			PathStore:            userStore,
			SelfExePath:          filepath.Join(t.TempDir(), "outside-agent-onboard.exe"),
		}

		if err := eng.RunUninstall(context.Background(), UninstallOptions{Yes: true}); err != nil {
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
		claudeNpmDir := filepath.Join(appHome, "agents", "claude", "npm")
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
		eng := &Engine{
			Version:              "0.3.0-test",
			UI:                   ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:              appHome,
			DefaultAgentHomeRoot: t.TempDir(),
			HTTPClient:           srv.Client(),
			NpmRegistry:          srv.URL,
			ProxyOverride:        &direct,
			PathStore:            userStore,
			MachinePathStore:     &memPathStore{},
			SelfExePath:          srcExe,
			EnvAuditFn:           func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
			DetectOpts: &detect.Options{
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
				DetectAppFn: func(context.Context) (bool, string) { return false, "" },
			},
		}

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
		if rebuilt.Agents["claude"] == nil || rebuilt.Agents["claude"].InstallDir != claudeNpmDir {
			t.Fatalf("expected FallbackFromDisk to preserve on-disk claude agent dir %q, got %+v", claudeNpmDir, rebuilt.Agents["claude"])
		}
	})
}

func TestFetchManifestFromMirrorsRetryClassification(t *testing.T) {
	origDelay := updateRetryBaseDelay
	updateRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { updateRetryBaseDelay = origDelay })

	var hits404, hits403, hits429, hits502, hits408, hitsOK atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m404/manifest.json":
			hits404.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/m403/manifest.json":
			hits403.Add(1)
			w.WriteHeader(http.StatusForbidden)
		case "/m429/manifest.json":
			hits429.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		case "/m502/manifest.json":
			hits502.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case "/m408/manifest.json":
			hits408.Add(1)
			w.WriteHeader(http.StatusRequestTimeout)
		case "/ok/manifest.json":
			hitsOK.Add(1)
			_, _ = w.Write([]byte(`{"version":"0.9.9","artifacts":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cases := []struct {
		name     string
		path     string
		counter  *atomic.Int32
		wantHits int32
	}{
		{name: "404 fails over in 1 hit", path: "/m404/manifest.json", counter: &hits404, wantHits: 1},
		{name: "403 fails over in 1 hit", path: "/m403/manifest.json", counter: &hits403, wantHits: 1},
		{name: "429 retries 3x before failover", path: "/m429/manifest.json", counter: &hits429, wantHits: 3},
		{name: "502 retries 3x before failover", path: "/m502/manifest.json", counter: &hits502, wantHits: 3},
		{name: "408 retries 3x before failover", path: "/m408/manifest.json", counter: &hits408, wantHits: 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.counter.Store(0)
			hitsOK.Store(0)
			m, err := fetchManifestFromMirrors(context.Background(), srv.Client(), []string{
				srv.URL + tc.path,
				srv.URL + "/ok/manifest.json",
			})
			if err != nil {
				t.Fatalf("fetchManifestFromMirrors failed: %v", err)
			}
			if m.Version != "0.9.9" {
				t.Fatalf("manifest version = %q, want 0.9.9", m.Version)
			}
			if got := tc.counter.Load(); got != tc.wantHits {
				t.Fatalf("mirror 1 hits = %d, want %d", got, tc.wantHits)
			}
			if got := hitsOK.Load(); got != 1 {
				t.Fatalf("mirror 2 hits = %d, want 1", got)
			}
		})
	}
}

func TestReadOnlyDoctorAndVerifyDoNotCleanupStaleOldBinaries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_ro","object":"response","output_text":"ok"}`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"version":"0.2.0","artifacts":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	claudeHome := t.TempDir()
	fakeExe := filepath.Join(t.TempDir(), "agent-onboard.exe")
	staleExeOld := fakeExe + ".old"
	staleBinOld := filepath.Join(appHome, "bin", "agent-onboard.exe.old")
	if err := os.MkdirAll(filepath.Dir(staleBinOld), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleExeOld, []byte("exe-old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleBinOld, []byte("bin-old"), 0o644); err != nil {
		t.Fatal(err)
	}

	cw := config.NewCodexWriter(codexHome)
	if _, err := cw.Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-readonly-verify-1234",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}

	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	var out, errOut bytes.Buffer
	eng := &Engine{
		Version:           "0.2.0",
		UI:                ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:           appHome,
		CodexHome:         codexHome,
		ClaudeHome:        claudeHome,
		SelfExePath:       fakeExe,
		HTTPClient:        srv.Client(),
		NpmRegistry:       srv.URL + "/npm/",
		UpdateManifestURL: srv.URL + "/manifest.json",
		ProxyOverride:     &direct,
		EnvAuditFn:        func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} },
		DetectOpts: &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "ok", "v22.14.0", true },
			DetectAppFn:    func(context.Context) (bool, string) { return false, "" },
		},
	}

	if _, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
		t.Fatalf("RunDoctorWithOptions: %v", err)
	}
	if err := eng.RunVerifyWithOptions(context.Background(), VerifyOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunVerifyWithOptions: %v", err)
	}
	for _, p := range []string{staleExeOld, staleBinOld} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("read-only doctor/verify must NOT remove %s: %v", p, err)
		}
	}

	// Mutating locked operation cleans up stale .old binaries once inside withInstanceLock.
	if err := eng.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
		t.Fatalf("RunUpdate: %v", err)
	}
	for _, p := range []string{staleExeOld, staleBinOld} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected locked mutating operation to clean up %s, stat err=%v", p, err)
		}
	}
}

type failTransport struct{ err error }

func (f failTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

func TestRunConfigureForwardsProxyConfigToProbeErrors(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-proxy-hint-test-123456")

	var out, errOut bytes.Buffer
	proxyCfg := netutil.ProxyConfig{
		Mode:        netutil.ProxyModeWinINET,
		Source:      "wininet",
		HTTPProxy:   "http://127.0.0.1:7890",
		HTTPSProxy:  "http://127.0.0.1:7890",
		ProbeTarget: "127.0.0.1:7890",
		Alive:       false,
	}
	eng := &Engine{
		Version:       "0.2.0",
		UI:            ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:       t.TempDir(),
		CodexHome:     t.TempDir(),
		ClaudeHome:    t.TempDir(),
		ProxyOverride: &proxyCfg,
		HTTPClient:    &http.Client{Transport: failTransport{err: errors.New("proxyconnect tcp: dial tcp 127.0.0.1:7890: connectex: connection refused")}},
	}

	err := eng.RunConfigure(context.Background(), ConfigureOptions{
		Agent:   "codex",
		BaseURL: "https://api.example.com/v1",
		Yes:     true,
	})
	if err == nil {
		t.Fatalf("expected configure probe failure")
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
	}
	joinedFix := strings.Join(ue.Fix, "\n")
	if !strings.Contains(joinedFix, "代理") {
		t.Fatalf("expected proxy diagnostic hint in UserError.Fix when ProxyConfig is forwarded, got:\n%s", joinedFix)
	}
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
	eng := &Engine{
		Version:    "0.2.0",
		UI:         ui.NewPrinter(strings.NewReader(""), &out, &errOut),
		AppHome:    appHome,
		CodexHome:  codexHome,
		ClaudeHome: claudeHome,
		PathStore:  &memPathStore{},
	}

	if managed := eng.discoverManagedAgents(nil); len(managed) != 0 {
		t.Fatalf("orphan manifest-less backup dirs must not mark agents as managed, got %d", len(managed))
	}
	if err := eng.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("RunUninstall must not be wedged by orphan manifest-less backup dirs: %v", err)
	}
}

func TestCompareSemverAndRunUpdatePreventsStaleMirrorDowngrade(t *testing.T) {
	cases := []struct {
		a, b   string
		want   int
		wantOK bool
	}{
		{"0.1.2", "0.1.1", 1, true},
		{"0.1.1", "0.1.2", -1, true},
		{"v0.1.2", "0.1.2", 0, true},
		{"0.1.2", "0.1.2-rc.1", 1, true},
		{"0.1.2-rc.1", "0.1.2", -1, true},
		{"0.1.2-rc.2", "0.1.2-rc.10", -1, true},
		{"0.1.2-alpha.1", "0.1.2-beta.1", -1, true},
		{"0.1.2+build.1", "0.1.2+build.2", 0, true},
		{"dev", "0.1.2", 0, false},
		{"0.1.2-", "0.1.2", 0, false},
	}
	for _, tc := range cases {
		got, ok := compareSemver(tc.a, tc.b)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("compareSemver(%q, %q) = (%d, %v), want (%d, %v)", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
		}
	}

	var binHits atomic.Int32
	serveVer := "0.1.9"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": serveVer,
				"artifacts": map[string]any{
					runtime.GOOS + "/" + runtime.GOARCH: map[string]string{
						"url":    srv.URL + "/bin",
						"sha256": strings.Repeat("a", 64),
					},
				},
			})
		case "/bin":
			binHits.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	runCheck := func(curVer, remoteVer string) string {
		serveVer = remoteVer
		var out, errOut bytes.Buffer
		eng := &Engine{
			Version:           curVer,
			UI:                ui.NewPrinter(strings.NewReader(""), &out, &errOut),
			AppHome:           t.TempDir(),
			CodexHome:         t.TempDir(),
			ClaudeHome:        t.TempDir(),
			HTTPClient:        srv.Client(),
			UpdateManifestURL: srv.URL + "/manifest.json",
		}
		if err := eng.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
			t.Fatalf("RunUpdate(%s -> %s): %v", curVer, remoteVer, err)
		}
		return out.String()
	}

	if out := runCheck("0.2.0", "0.1.9"); !strings.Contains(out, "已是最新版本") {
		t.Fatalf("stale mirror downgrade 0.2.0 -> 0.1.9 should be skipped, got:\n%s", out)
	}
	if out := runCheck("0.2.0", "0.2.0-rc.1"); !strings.Contains(out, "已是最新版本") {
		t.Fatalf("stable 0.2.0 must not downgrade to prerelease 0.2.0-rc.1, got:\n%s", out)
	}
	if out := runCheck("0.2.0-rc.1", "0.2.0"); !strings.Contains(out, "发现新版本：0.2.0") {
		t.Fatalf("prerelease 0.2.0-rc.1 should upgrade to stable 0.2.0, got:\n%s", out)
	}
	if out := runCheck("dev", "0.2.0"); !strings.Contains(out, "发现新版本：0.2.0") {
		t.Fatalf("non-semver current 'dev' should fall back cleanly and detect 0.2.0, got:\n%s", out)
	}
	if binHits.Load() != 0 {
		t.Fatalf("expected 0 binary download hits, got %d", binHits.Load())
	}
}

func TestRunConfigureRenderErrorOnceOnRetryAndDeferredOnTerminalFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	}))
	defer srv.Close()

	// (a1) Non-TTY invalid key format -> returns error with zero inline RenderError output.
	t.Run("NonTTYInvalidKeyDefersRenderToMain", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", "bad")
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		p.IsTTYFunc = func() bool { return false }
		eng := &Engine{
			Version:    "0.1.0-test",
			UI:         p,
			AppHome:    t.TempDir(),
			CodexHome:  t.TempDir(),
			ClaudeHome: t.TempDir(),
			HTTPClient: srv.Client(),
		}
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err == nil {
			t.Fatalf("expected error for invalid key")
		}
		if errOut.Len() != 0 {
			t.Fatalf("non-TTY terminal key failure must not render error inline (would duplicate main.go), got:\n%s", errOut.String())
		}
	})

	// (a2) Non-TTY 401 probe failure -> returns error with zero inline RenderError output.
	t.Run("NonTTY401ProbeDefersRenderToMain", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-non-tty-401-test-1234")
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		p.IsTTYFunc = func() bool { return false }
		eng := &Engine{
			Version:    "0.1.0-test",
			UI:         p,
			AppHome:    t.TempDir(),
			CodexHome:  t.TempDir(),
			ClaudeHome: t.TempDir(),
			HTTPClient: srv.Client(),
		}
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err == nil {
			t.Fatalf("expected 401 probe error")
		}
		if errOut.Len() != 0 {
			t.Fatalf("non-TTY terminal probe failure must not render error inline (would duplicate main.go), got:\n%s", errOut.String())
		}
	})

	// (b) TTY 3 failed attempts -> renders inline only on attempts 1 & 2 (count == 2); attempt 3 deferred to main.go.
	t.Run("TTYThreeFailedAttemptsRenderTwiceInline", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_API_KEY", "")
		t.Setenv("AGENT_ONBOARD_BASE_URL", "")
		in := strings.NewReader(srv.URL + "\n" + srv.URL + "\n" + srv.URL + "\n")
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(in, &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		p.ReadSecretFn = func(string) (string, error) { return "sk-tty-401-retry-1234", nil }
		eng := &Engine{
			Version:    "0.1.0-test",
			UI:         p,
			AppHome:    t.TempDir(),
			CodexHome:  t.TempDir(),
			ClaudeHome: t.TempDir(),
			HTTPClient: srv.Client(),
		}
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{Yes: true}); err == nil {
			t.Fatalf("expected 401 probe error after 3 attempts")
		}
		if got := strings.Count(errOut.String(), "[失败]"); got != 2 {
			t.Fatalf("expected exactly 2 inline [失败] renders (attempts 1 & 2), got %d:\n%s", got, errOut.String())
		}
	})
}

func TestConfigureAndOnboardingProtocolAwareWording(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/messages/count_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":1}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-wording-check-12345678")
	goodOS := detect.OSInfo{GOOS: "linux", GOARCH: "amd64", Display: "Ubuntu 24.04", Supported: true}
	newEng := func(out, errOut *bytes.Buffer) *Engine {
		appHome := t.TempDir()
		toolDir := t.TempDir()
		return &Engine{
			Version:    "0.1.0-test",
			UI:         ui.NewPrinter(strings.NewReader(""), out, errOut),
			AppHome:    appHome,
			CodexHome:  t.TempDir(),
			ClaudeHome: t.TempDir(),
			HTTPClient: srv.Client(),
			PathStore:  &memPathStore{},
			DetectOpts: &detect.Options{
				AppHome:        appHome,
				MirrorCheckURL: srv.URL,
				HTTPClient:     srv.Client(),
				OSOverride:     &goodOS,
				FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					switch name {
					case "node":
						return filepath.Join(toolDir, "node"), "v22.14.0", true
					case "claude":
						return filepath.Join(toolDir, "claude"), "2.1.0", true
					default:
						return filepath.Join(toolDir, "codex"), "0.174.0", true
					}
				},
				DetectAppFn: func(context.Context) (bool, string) { return false, "" },
			},
		}
	}

	// Claude RunConfigure & RunOnboarding: must mention /v1/messages/count_tokens, never /models wording.
	for _, mode := range []string{"configure", "onboarding"} {
		var out, errOut bytes.Buffer
		eng := newEng(&out, &errOut)
		var err error
		if mode == "configure" {
			err = eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "claude", BaseURL: srv.URL, Yes: true})
		} else {
			err = eng.RunOnboarding(context.Background(), ConfigureOptions{Agent: "claude", BaseURL: srv.URL, Yes: true})
		}
		if err != nil {
			t.Fatalf("claude %s: %v", mode, err)
		}
		got := out.String()
		if !strings.Contains(got, "/v1/messages/count_tokens") {
			t.Fatalf("claude %s expected /v1/messages/count_tokens wording, got:\n%s", mode, got)
		}
		if strings.Contains(got, "免费模型列表接口") || strings.Contains(got, "免费 /models") {
			t.Fatalf("claude %s must not contain stale /models wording, got:\n%s", mode, got)
		}
	}

	// Codex RunConfigure & RunOnboarding: must preserve existing /models wording.
	for _, mode := range []string{"configure", "onboarding"} {
		var out, errOut bytes.Buffer
		eng := newEng(&out, &errOut)
		var err error
		if mode == "configure" {
			err = eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: srv.URL, Yes: true})
		} else {
			err = eng.RunOnboarding(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: srv.URL, Yes: true})
		}
		if err != nil {
			t.Fatalf("codex %s: %v", mode, err)
		}
		got := out.String()
		if !strings.Contains(got, "免费模型列表接口") {
			t.Fatalf("codex %s expected 免费模型列表接口 wording, got:\n%s", mode, got)
		}
		if mode == "onboarding" && !strings.Contains(got, "免费 /models") {
			t.Fatalf("codex onboarding expected 免费 /models step title, got:\n%s", got)
		}
	}
}

func TestFetchManifestFromMirrorsNoDuplicateErrorDetail(t *testing.T) {
	origDelay := updateRetryBaseDelay
	updateRetryBaseDelay = 0
	t.Cleanup(func() { updateRetryBaseDelay = origDelay })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m1/manifest.json":
			w.WriteHeader(http.StatusNotFound)
		case "/m2/manifest.json":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u1 := srv.URL + "/m1/manifest.json"
	u2 := srv.URL + "/m2/manifest.json"
	_, err := fetchManifestFromMirrors(context.Background(), srv.Client(), []string{u1, u2})
	if err == nil {
		t.Fatalf("expected error when all manifest mirrors fail")
	}

	var httpErr *download.HTTPStatusError
	if !errors.As(err, &httpErr) {
		t.Fatalf("expected errors.As(*download.HTTPStatusError) to succeed, got: %v", err)
	}

	var buf bytes.Buffer
	ui.RenderError(&buf, err)
	rendered := buf.String()
	for _, u := range []string{u1, u2} {
		if count := strings.Count(rendered, u); count != 1 {
			t.Fatalf("expected mirror URL %s once in rendered error, got %d:\n%s", u, count, rendered)
		}
	}
	if strings.Contains(rendered, " (") {
		t.Fatalf("expected no duplicate parenthetical wrap in rendered error, got:\n%s", rendered)
	}
}
