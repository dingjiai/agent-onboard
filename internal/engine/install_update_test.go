package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/setup"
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
	"time"
)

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
	eng1 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out1, &errOut1)
		e.AppHome = appHome1
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.PathStore = pathStore1
		e.MachinePathStore = &memPathStore{}
		e.DetectOpts = &detect.Options{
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
		}
		e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "--version") {
				return "0.174.0\n", nil
			}
			return "ok", nil
		}
	})

	if _, err := eng1.RunInstallWithOptions(context.Background(), InstallOptions{}); err != nil {
		t.Fatalf("RunInstall (reuse node): %v", err)
	}
	if nodeDownloadHits != 0 {
		t.Fatalf("expected 0 portable node downloads when Node v20 exists, got %d", nodeDownloadHits)
	}
	if !strings.Contains(out1.String(), "复用本机已有的 Node.js") {
		t.Fatalf("expected reuse node message, got:\n%s", out1.String())
	}
	// Uninstall should NOT delete user's existing fakeUserBin.
	if err := eng1.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("RunUninstall: %v", err)
	}
	if _, err := os.Stat(fakeNpm); err != nil {
		t.Fatalf("uninstall must not touch user existing node/npm dir: %v", err)
	}

	// Case 2: Existing old Node v16 (<18) must trigger portable Node LTS download & install.
	appHome2 := t.TempDir()
	var out2, errOut2 bytes.Buffer
	pathStore2 := &memPathStore{val: fakeUserBin}
	eng2 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out2, &errOut2)
		e.AppHome = appHome2
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.PathStore = pathStore2
		e.MachinePathStore = &memPathStore{}
		e.DetectOpts = &detect.Options{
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
		}
		e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "-v") {
				return "v22.14.0\n", nil
			}
			if strings.Contains(joined, "--version") {
				return "0.174.0\n", nil
			}
			return "ok", nil
		}
	})

	if _, err := eng2.RunInstallWithOptions(context.Background(), InstallOptions{}); err != nil {
		t.Fatalf("RunInstall (old node <18): %v", err)
	}
	if nodeDownloadHits != 1 {
		t.Fatalf("expected portable node download for old Node v16, got hits=%d", nodeDownloadHits)
	}
	if _, err := os.Stat(filepath.Join(install.RuntimeDir(appHome2, "node"), "node.exe")); err != nil {
		t.Fatalf("expected managed portable node.exe installed: %v", err)
	}
}

func TestRunUpdateFlowAndSafety(t *testing.T) {
	origUpdateDelay := setup.UpdateRetryBaseDelay
	origDLDelay := download.RetryBaseDelay
	setup.UpdateRetryBaseDelay = time.Millisecond
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() {
		setup.UpdateRetryBaseDelay = origUpdateDelay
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
		return testEngineBuilder(t, func(e *Engine) {
			e.Version = ver
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.HTTPClient = srv.Client()
			e.UpdateManifestURL = srv.URL + "/manifest.json"
			e.ExePathFn = nil
			e.ExePathFn = func() (string, error) { return fakeExe, nil }
		}), &out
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
	eng1 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out1, &errOut1)
		e.AppHome = appHome
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.PathStore = userStore
		e.MachinePathStore = machineStore
		e.ExePathFn = nil
		{
			exeVal := srcExe
			e.ExePathFn = func() (string, error) { return exeVal, nil }
		}
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
		e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "-v") {
				return "v22.14.0\n", nil
			}
			return "npm ERR! simulated failure", errors.New("exit status 1")
		}
	})

	if _, err := eng1.RunInstallWithOptions(context.Background(), InstallOptions{}); err == nil {
		t.Fatalf("expected Codex CLI install failure")
	}
	if !strings.Contains(out1.String(), "优先级更高的旧版 node") || !strings.Contains(out1.String(), sysNodeDir) {
		t.Fatalf("expected HKLM shadowing warning for %s, got:\n%s", sysNodeDir, out1.String())
	}

	// Verify incremental checkpoint saved managed node BEFORE Codex failed (without implicit self-copy).
	savedSt, err := state.Load(appHome, "0.1.0-test")
	if err != nil {
		t.Fatalf("state.Load after partial failure: %v", err)
	}
	wantNodeDir := install.RuntimeDir(appHome, "node")
	if savedSt.Runtimes["node"] == nil || savedSt.Runtimes["node"].InstallDir != wantNodeDir {
		t.Fatalf("expected checkpointed Runtimes[node], got %+v", savedSt)
	}
	if savedSt.SelfBinDir != "" {
		t.Fatalf("install must not implicitly self-copy into SelfBinDir, got %q", savedSt.SelfBinDir)
	}
	if len(savedSt.AllTrackedPathEntries()) == 0 {
		t.Fatalf("expected checkpointed tracked PATH entries, got empty")
	}

	// Uninstall after partial failure must cleanly remove node, bin, and restore user PATH.
	if err := eng1.RunUninstall(context.Background(), UninstallOptions{All: true, Yes: true}); err != nil {
		t.Fatalf("RunUninstall after partial failure: %v", err)
	}
	if userStore.val != existingUserPath {
		t.Fatalf("expected user PATH restored to %q, got %q", existingUserPath, userStore.val)
	}
	if _, err := os.Stat(install.RuntimeDir(appHome, "node")); !os.IsNotExist(err) {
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
	preNodeDir := install.RuntimeDir(appHome2, "node")
	preNodeExe := filepath.Join(preNodeDir, "node.exe")
	_ = os.MkdirAll(preNodeDir, 0o755)
	_ = os.WriteFile(preNodeExe, []byte("pre-existing-node"), 0o755)
	_ = os.WriteFile(filepath.Join(preNodeDir, "npm.cmd"), []byte("pre-existing-npm"), 0o755)

	preNpmDir := filepath.Join(appHome2, "agents", "codex-cli", "npm")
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
	eng2 := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out2, &errOut2)
		e.AppHome = appHome2
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.PathStore = userStore2
		e.MachinePathStore = machineStore
		e.DetectOpts = &detect.Options{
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
		}
	})
	if _, err := eng2.RunInstallWithOptions(context.Background(), InstallOptions{}); err != nil {
		t.Fatalf("RunInstall (partial recovery): %v", err)
	}
	if !strings.Contains(userStore2.val, preNodeDir) {
		t.Fatalf("expected recovered managed node dir %q in user PATH, got %q", preNodeDir, userStore2.val)
	}
	recSt, err := state.Load(appHome2, "0.1.0-test")
	if err != nil {
		t.Fatalf("state.Load after recovery: %v", err)
	}
	if recSt.Runtimes["node"] == nil || recSt.Runtimes["node"].InstallDir != preNodeDir || recSt.Targets["codex-cli"] == nil || !recSt.Targets["codex-cli"].ManagedInstall {
		t.Fatalf("expected recovered Runtimes[node] and Targets[codex-cli], got %+v", recSt)
	}
	if _, err := os.Stat(preCodexPS1); !os.IsNotExist(err) {
		t.Fatalf("expected recovered codex.ps1 removed")
	}
	pinnedCodex, err := os.ReadFile(preCodexCmd)
	if err != nil || !strings.Contains(string(pinnedCodex), "node.exe") || !strings.Contains(string(pinnedCodex), `runtimes\node\node.exe`) {
		t.Fatalf("expected recovered codex.cmd pinned to managed node, err=%v content:\n%s", err, string(pinnedCodex))
	}
	if !strings.Contains(out2.String(), "优先级更高的旧版 node") {
		t.Fatalf("expected node shadowing warning on recovered managed node, got:\n%s", out2.String())
	}
	if !strings.Contains(out2.String(), "优先级更高的同名 codex") {
		t.Fatalf("expected codex shadowing warning on recovered managed codex, got:\n%s", out2.String())
	}
}

func TestRunUpdateMultiMirrorFailoverURLsHTTPGuardAndOldCleanup(t *testing.T) {
	origUpdateDelay := setup.UpdateRetryBaseDelay
	origDLDelay := download.RetryBaseDelay
	setup.UpdateRetryBaseDelay = time.Millisecond
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() {
		setup.UpdateRetryBaseDelay = origUpdateDelay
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
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.HTTPClient = srv.Client()
		e.UpdateBases = []string{srv.URL + "/base1", srv.URL + "/base2"}
		e.ExePathFn = nil
		e.ExePathFn = func() (string, error) { return fakeExe, nil }
	})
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
	engExplicit := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0"
		e.HTTPClient = srv.Client()
		e.UpdateBaseURL = srv.URL + "/base1"
		e.UpdateBases = []string{srv.URL + "/base2"}
		e.ExePathFn = nil
		e.ExePathFn = func() (string, error) { return fakeExe, nil }
	})
	if err := engExplicit.RunUpdate(context.Background(), UpdateOptions{}); err == nil {
		t.Fatalf("expected explicit UpdateBaseURL failure without failover")
	}

	// 3. Non-localhost http:// artifact URL is rejected even when UpdateBaseURL starts with http://.
	engEvil := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.1.0"
		e.HTTPClient = srv.Client()
		e.UpdateBaseURL = srv.URL + "/evil-http"
		e.ExePathFn = nil
		e.ExePathFn = func() (string, error) { return fakeExe, nil }
	})
	err := engEvil.RunUpdate(context.Background(), UpdateOptions{})
	if err == nil || !strings.Contains(err.Error(), "不安全") {
		t.Fatalf("expected insecure non-localhost http:// artifact rejection, got: %v", err)
	}

	// 4. Direct unit check of selfupdate.ValidateUpdateURL: localhost http:// rejected when allowLocalHTTP=false.
	if _, err := selfupdate.ValidateUpdateURL("http://127.0.0.1:8080/bin.exe", false); err == nil {
		t.Fatalf("expected localhost http:// rejected when allowLocalHTTP=false")
	}
	if _, err := selfupdate.ValidateUpdateURL("http://127.0.0.1:8080/bin.exe", true); err != nil {
		t.Fatalf("expected localhost http:// allowed when allowLocalHTTP=true, got: %v", err)
	}
	if _, err := selfupdate.ValidateUpdateURL("https://get.dingjiai.com/bin.exe", false); err != nil {
		t.Fatalf("expected https:// allowed, got: %v", err)
	}
}

func TestRunUpdateBlockedInZipPreviewMakesZeroHTTPRequests(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"version":"0.2.0","artifacts":{}}`))
	}))
	defer srv.Close()

	zipPreviewExe := filepath.Join(t.TempDir(), "Temp1_agent-onboard_v1.0.0.zip", "agent-onboard.exe")
	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.HTTPClient = srv.Client()
		e.UpdateManifestURL = srv.URL + "/manifest.json"
		e.ExePathFn = func() (string, error) { return zipPreviewExe, nil }
	})

	err := eng.RunUpdate(context.Background(), UpdateOptions{})
	if err == nil {
		t.Fatalf("expected ZIP-preview hard block for full RunUpdate")
	}
	if got := ui.ErrorExitCode(err); got != ui.ExitEnvBlocked {
		t.Fatalf("exit code = %d, want %d (err=%v)", got, ui.ExitEnvBlocked, err)
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) || !strings.Contains(ue.Title, "压缩包预览目录") {
		t.Fatalf("expected ZIP-preview UserError title, got: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("full RunUpdate in ZIP-preview must make 0 HTTP requests, got %d", hits.Load())
	}

	// Read-only CheckOnly must NOT be blocked by ZIP-preview (ENG-P1-7 / A-NEW-1).
	if err := eng.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
		t.Fatalf("CheckOnly RunUpdate in ZIP-preview should succeed read-only, got: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 manifest HTTP request for CheckOnly, got %d", hits.Load())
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
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.ProxyOverride = &direct
		e.PathStore = userStore
		e.MachinePathStore = &memPathStore{}
		e.ExePathFn = func() (string, error) { return previewExe, nil }
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			TargetHome:     codexHome,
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
		}
	})

	rep, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{})
	if err != nil {
		t.Fatalf("RunInstall from ZIP preview must NOT be blocked, got: %v", err)
	}
	if !rep.EnvAudit.ZipPreview.Detected {
		t.Fatalf("expected ZipPreview.Detected=true via ExePathFn pass-through")
	}
	if !strings.Contains(out.String(), "运行位置") {
		t.Fatalf("expected ZIP-preview warning item in doctor output:\n%s", out.String())
	}
	// Install must NOT implicitly self-copy agent-onboard.exe into <appHome>/bin.
	rescuedExe := filepath.Join(appHome, "bin", "agent-onboard.exe")
	if _, err := os.Stat(rescuedExe); !os.IsNotExist(err) {
		t.Fatalf("RunInstall must not implicitly self-copy to %s", rescuedExe)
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
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.HTTPClient = skewClient
		e.NpmRegistry = "https://registry.npmmirror.com"
		e.ProxyOverride = &direct
		e.EnvAuditFn = func(string, string) detect.EnvAudit { return detect.EnvAudit{System32InPath: true} }
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: "https://registry.npmmirror.com",
			HTTPClient:     skewClient,
			OSOverride:     &win11,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})

	rep, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{})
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
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.3.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.Registry = agent.NewRegistry(
			codex.NewCLI(),
			claude.NewCLI(),
			stub,
		)
		e.AgentHomeRoot = homeRoot
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
		}
	})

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
	if eng.AgentHomes["codex"] != "" {
		t.Fatalf("running --agent opencode must NOT eagerly populate CodexHome (A-NEW-4), got %q", eng.AgentHomes["codex"])
	}
	if got := agent.ResolveConfigHomeOverride(eng.AgentHomes, eng.AgentHomeRoot, "codex"); got != filepath.Join(homeRoot, "codex") {
		t.Fatalf("DefaultAgentHomeRoot should lazily isolate CodexHome without touching host: got %q", got)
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
	managedNodeDir := install.RuntimeDir(appHome, "node")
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
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.3.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.AgentHomeRoot = t.TempDir()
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
				if name == "node" {
					return managedNodeExe, "v22.14.0", true
				}
				if name == "codex" {
					return sysCodexPath, "0.174.0", true
				}
				return "", "", false
			},
		}
	})

	if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunInstallWithOptions(codex) failed: %v", err)
	}
	managedCodexDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
	if _, err := os.Stat(managedCodexDir); !os.IsNotExist(err) {
		t.Fatalf("must NOT create empty managed codex dir when reusing system Codex outside appHome")
	}
	if strings.Contains(userStore.val, managedCodexDir) {
		t.Fatalf("must NOT add unused managed codex dir to user PATH, got %q", userStore.val)
	}
	st, err := state.Load(appHome, eng.Version)
	if err != nil {
		t.Fatal(err)
	}
	if ag := st.Targets["codex-cli"]; ag != nil && ag.InstallDir != "" {
		t.Fatalf("expected Targets[codex-cli].InstallDir empty, got %q", ag.InstallDir)
	}
}

func TestFetchManifestFromMirrorsRetryClassification(t *testing.T) {
	origDelay := selfupdate.ManifestRetryBaseDelay
	selfupdate.ManifestRetryBaseDelay = time.Millisecond
	t.Cleanup(func() { selfupdate.ManifestRetryBaseDelay = origDelay })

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
			res, err := selfupdate.Check(context.Background(), selfupdate.Config{
				CurrentVersion:    "0.1.0",
				UpdateBases:       []string{srv.URL + tc.path, srv.URL + "/ok/manifest.json"},
				AllowLoopbackHTTP: true,
				HTTPClient:        srv.Client(),
			})
			if err != nil {
				t.Fatalf("selfupdate.Check failed: %v", err)
			}
			if res.RemoteVersion != "0.9.9" {
				t.Fatalf("manifest version = %q, want 0.9.9", res.RemoteVersion)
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
		got, err := selfupdate.CompareSemVer(tc.a, tc.b)
		ok := err == nil
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("CompareSemVer(%q, %q) = (%d, %v), want (%d, %v)", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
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
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = curVer
			e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
			e.HTTPClient = srv.Client()
			e.UpdateManifestURL = srv.URL + "/manifest.json"
		})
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

func TestFetchManifestFromMirrorsNoDuplicateErrorDetail(t *testing.T) {
	origDelay := selfupdate.ManifestRetryBaseDelay
	selfupdate.ManifestRetryBaseDelay = 0
	t.Cleanup(func() { selfupdate.ManifestRetryBaseDelay = origDelay })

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
	_, err := selfupdate.Check(context.Background(), selfupdate.Config{
		CurrentVersion:    "0.1.0",
		UpdateBases:       []string{u1, u2},
		AllowLoopbackHTTP: true,
		HTTPClient:        srv.Client(),
	})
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

func TestRunInstallWithOptionsHotUpdatesManagedCLIWithoutUpgradingCompatibleNode(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	appHome := t.TempDir()
	fakeUserBin := t.TempDir()
	fakeNpm := filepath.Join(fakeUserBin, "npm")
	if runtime.GOOS == "windows" {
		fakeNpm = filepath.Join(fakeUserBin, "npm.cmd")
	}
	if err := os.WriteFile(fakeNpm, []byte("@echo off\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Setenv("PATH", fakeUserBin+string(os.PathListSeparator)+origPath)

	managedCodexDir := filepath.Join(appHome, "agents", "codex-cli", "npm")
	if err := os.MkdirAll(managedCodexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexBin := filepath.Join(managedCodexDir, "codex.cmd")
	if err := os.WriteFile(codexBin, []byte("@echo off\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var nodeDownloadHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/node/index.json":
			nodeDownloadHits.Add(1)
			_, _ = w.Write([]byte(`[{"version":"v24.14.0","lts":"Krypton","files":["win-x64-zip"]}]`))
		case "/npm/@openai/codex/latest":
			_, _ = w.Write([]byte(`{"version":"0.119.0","engines":{"node":">=18.0.0"}}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	var (
		installedVer string
		curVer       = "0.118.0"
		out, errOut  bytes.Buffer
	)
	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.AppHome = appHome
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.ProxyOverride = &direct
		e.PathStore = &memPathStore{val: fakeUserBin}
		e.MachinePathStore = &memPathStore{}
		e.DetectOpts = &detect.Options{
			AppHome:        appHome,
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &goodOS,
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
				switch name {
				case "node":
					return filepath.Join(fakeUserBin, "node"), "v20.11.0", true
				case "codex":
					return codexBin, curVer, true
				}
				return "", "", false
			},
		}
		e.Runner = func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "@openai/codex@0.119.0") {
				installedVer = "0.119.0"
				curVer = "0.119.0"
				return "added 1 package", nil
			}
			if strings.Contains(joined, "--version") {
				return curVer + "\n", nil
			}
			return "ok", nil
		}
	})

	if _, err := eng.RunInstallWithOptions(context.Background(), InstallOptions{Agent: "codex"}); err != nil {
		t.Fatalf("RunInstallWithOptions(codex hot update): %v", err)
	}
	if installedVer != "0.119.0" {
		t.Fatalf("expected managed codex hot-updated to 0.119.0, got installedVer=%q\nout:\n%s", installedVer, out.String())
	}
	if nodeDownloadHits.Load() != 0 {
		t.Fatalf("expected 0 portable node mirror hits when external Node v20.11.0 is compatible, got %d", nodeDownloadHits.Load())
	}
}
