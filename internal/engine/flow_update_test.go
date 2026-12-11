package engine

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type updateTestPathStore struct{ val string }

func (m *updateTestPathStore) Get() (string, error) { return m.val, nil }
func (m *updateTestPathStore) Set(v string) error   { m.val = v; return nil }

func TestUpdateInstalledCLIsIncrementalAndSkipAndExternal(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	nodeDir := filepath.Join(appHome, "runtimes", "node")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "npm"), []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	managedCodexBin := filepath.Join(appHome, "agents", "codex-cli", "npm", "codex")
	externalClaudeBin := filepath.Join(root, "external-bin", "claude")

	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/@openai/codex/latest":
			_, _ = w.Write([]byte(`{"version":"0.175.0"}`))
		case "/@anthropic-ai/claude-code/latest":
			_, _ = w.Write([]byte(`{"version":"2.1.400"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer npmSrv.Close()

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("upgrades managed outdated CLI and only warns for external CLI", func(t *testing.T) {
		var out bytes.Buffer
		var npmCalls atomic.Int32
		var lastInstallArgs string

		eng := &Engine{
			Version:       "0.2.0",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			Registry:      agent.NewRegistry(codex.New(), claude.New()),
			AppHome:       appHome,
			NpmRegistry:   npmSrv.URL,
			HTTPClient:    npmSrv.Client(),
			ProxyOverride: &direct,
			PathStore:     &updateTestPathStore{},
			DetectOpts: &detect.Options{
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					switch name {
					case "codex":
						return managedCodexBin, "codex-cli 0.170.0", true
					case "claude":
						return externalClaudeBin, "2.1.337 (Claude Code)", true
					default:
						return "", "", false
					}
				},
			},
			Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
				if len(args) > 0 && args[0] == "--version" {
					return "codex-cli 0.175.0", nil
				}
				npmCalls.Add(1)
				lastInstallArgs = strings.Join(args, " ")
				return "ok", nil
			},
		}

		items, err := eng.UpdateInstalledCLIs(context.Background(), false)
		if err != nil {
			t.Fatalf("UpdateInstalledCLIs failed: %v", err)
		}
		if len(items) != 2 {
			t.Fatalf("expected 2 installed CLI items, got %d", len(items))
		}
		if npmCalls.Load() != 1 {
			t.Fatalf("expected exactly 1 npm upgrade call (for managed codex only), got %d", npmCalls.Load())
		}
		if !strings.Contains(lastInstallArgs, "@openai/codex@0.175.0") {
			t.Fatalf("expected pinned upgrade spec @openai/codex@0.175.0, got %q", lastInstallArgs)
		}
		if !strings.Contains(out.String(), "npm install -g @anthropic-ai/claude-code@latest") {
			t.Fatalf("expected manual upgrade hint for external claude CLI, got:\n%s", out.String())
		}
	})

	t.Run("skips managed CLI when already at latest version", func(t *testing.T) {
		var out bytes.Buffer
		var npmCalls atomic.Int32

		eng := &Engine{
			Version:       "0.2.0",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			Registry:      agent.NewRegistry(codex.New()),
			AppHome:       appHome,
			NpmRegistry:   npmSrv.URL,
			HTTPClient:    npmSrv.Client(),
			ProxyOverride: &direct,
			PathStore:     &updateTestPathStore{},
			DetectOpts: &detect.Options{
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "codex" {
						return managedCodexBin, "codex-cli 0.175.0", true
					}
					return "", "", false
				},
			},
			Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
				npmCalls.Add(1)
				return "ok", nil
			},
		}

		items, err := eng.UpdateInstalledCLIs(context.Background(), false)
		if err != nil {
			t.Fatalf("UpdateInstalledCLIs failed: %v", err)
		}
		if len(items) != 1 || items[0].Available || items[0].Updated {
			t.Fatalf("expected no-op latest item, got %+v", items)
		}
		if npmCalls.Load() != 0 {
			t.Fatalf("expected 0 npm calls when already latest, got %d", npmCalls.Load())
		}
	})

	t.Run("RunUpdate continues upgrading CLI even when self-update manifest fails", func(t *testing.T) {
		var out bytes.Buffer
		var npmCalls atomic.Int32

		badManifestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer badManifestSrv.Close()

		eng := &Engine{
			Version:           "0.2.0",
			UI:                ui.NewPrinter(strings.NewReader(""), &out, &out),
			Registry:          agent.NewRegistry(codex.New()),
			AppHome:           appHome,
			UpdateManifestURL: badManifestSrv.URL + "/manifest.json",
			AllowLoopbackHTTP: true,
			NpmRegistry:       npmSrv.URL,
			HTTPClient:        npmSrv.Client(),
			ProxyOverride:     &direct,
			PathStore:         &updateTestPathStore{},
			DetectOpts: &detect.Options{
				LookToolFn: func(_ context.Context, name string, _ []string, _ string) (string, string, bool) {
					if name == "codex" {
						return managedCodexBin, "codex-cli 0.170.0", true
					}
					return "", "", false
				},
			},
			Runner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
				if len(args) > 0 && args[0] == "--version" {
					return "codex-cli 0.175.0", nil
				}
				npmCalls.Add(1)
				return "ok", nil
			},
		}

		err := eng.RunUpdate(context.Background(), UpdateOptions{})
		if err == nil {
			t.Fatal("expected RunUpdate to return self-update error")
		}
		if npmCalls.Load() != 1 {
			t.Fatalf("expected RunUpdate to still upgrade managed CLI despite self-update failure, got npmCalls=%d", npmCalls.Load())
		}
	})
}

func TestUpdateInstalledCLIsIncludesManagedCodexAppAndSkipsExternalCodexApp(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	mockCodexHTTPClient := func(manifestStatus int, manifestBody string) *http.Client {
		return &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/windows-store-update.json") {
					return &http.Response{
						StatusCode: manifestStatus,
						Body:       io.NopCloser(strings.NewReader(manifestBody)),
						Header:     make(http.Header),
						Request:    req,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       http.NoBody,
					Header:     make(http.Header),
					Request:    req,
				}, nil
			}),
		}
	}

	t.Run("upgrades managed codex-app automatically", func(t *testing.T) {
		appHome := t.TempDir()
		st := state.New("0.6.0-test")
		tg := st.EnsureTarget(catalog.ComponentCodexApp)
		tg.InstallKind = state.InstallKindMSStore
		tg.ManagedInstall = true
		tg.PackageName = catalog.AppxNameCodexApp
		if err := state.Save(appHome, st); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		var appInstallHits atomic.Int32
		eng := &Engine{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			Registry:      agent.NewRegistry(codex.NewApp()),
			AppHome:       appHome,
			HTTPClient:    mockCodexHTTPClient(http.StatusOK, `{"schemaVersion":1,"buildVersion":"26.1209.2433.0"}`),
			ProxyOverride: &direct,
			DetectOpts: &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			},
			DetectAppxFn: func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				if opts.ExactName == catalog.AppxNameCodexApp {
					return detect.AppxPackageInfo{
						PackageFullName: "OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0",
						PackageName:     "OpenAI.Codex",
						ArchVersion:     "26.1201.5006.0",
					}, true
				}
				return detect.AppxPackageInfo{}, false
			},
			CodexAppInstallerFn: func(context.Context) (string, string, error) {
				appInstallHits.Add(1)
				return string(msstore.ChannelOpenAICDN), "upgraded to 26.1209.2433.0", nil
			},
		}

		items, err := eng.UpdateInstalledCLIs(context.Background(), false)
		if err != nil {
			t.Fatalf("UpdateInstalledCLIs failed: %v", err)
		}
		if len(items) != 1 || items[0].AgentID != catalog.ComponentCodexApp || !items[0].Managed || !items[0].Updated || items[0].Skipped {
			t.Fatalf("expected updated managed codex-app item, got %+v", items)
		}
		if appInstallHits.Load() != 1 {
			t.Fatalf("expected CodexAppInstallerFn called once, got %d", appInstallHits.Load())
		}
	})

	t.Run("skips external codex-app without silent takeover", func(t *testing.T) {
		appHome := t.TempDir()
		var out bytes.Buffer
		var appInstallHits atomic.Int32
		eng := &Engine{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			Registry:      agent.NewRegistry(codex.NewApp()),
			AppHome:       appHome,
			HTTPClient:    mockCodexHTTPClient(http.StatusOK, `{"schemaVersion":1,"buildVersion":"26.1209.2433.0"}`),
			ProxyOverride: &direct,
			DetectOpts: &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			},
			DetectAppxFn: func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				if opts.ExactName == catalog.AppxNameCodexApp {
					return detect.AppxPackageInfo{
						PackageFullName: "OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0",
						PackageName:     "OpenAI.Codex",
						ArchVersion:     "26.1201.5006.0",
					}, true
				}
				return detect.AppxPackageInfo{}, false
			},
			CodexAppInstallerFn: func(context.Context) (string, string, error) {
				appInstallHits.Add(1)
				return string(msstore.ChannelOpenAICDN), "should not run", nil
			},
		}

		items, err := eng.UpdateInstalledCLIs(context.Background(), false)
		if err != nil {
			t.Fatalf("UpdateInstalledCLIs failed: %v", err)
		}
		if len(items) != 1 || items[0].AgentID != catalog.ComponentCodexApp || items[0].Managed || !items[0].Available || !items[0].Skipped || items[0].Updated {
			t.Fatalf("expected skipped external codex-app item, got %+v", items)
		}
		if appInstallHits.Load() != 0 {
			t.Fatalf("external codex-app must NEVER be silently taken over, got %d install calls", appInstallHits.Load())
		}
	})

	t.Run("external codex-app remote 503 never fails global update", func(t *testing.T) {
		appHome := t.TempDir()
		var out bytes.Buffer
		eng := &Engine{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			Registry:      agent.NewRegistry(codex.NewApp()),
			AppHome:       appHome,
			HTTPClient:    mockCodexHTTPClient(http.StatusServiceUnavailable, ""),
			ProxyOverride: &direct,
			DetectOpts: &detect.Options{
				OSOverride: &win11,
				LookToolFn: func(context.Context, string, []string, string) (string, string, bool) { return "", "", false },
			},
			DetectAppxFn: func(_ context.Context, opts detect.AppxMatchOptions) (detect.AppxPackageInfo, bool) {
				if opts.ExactName == catalog.AppxNameCodexApp {
					return detect.AppxPackageInfo{
						PackageFullName: "OpenAI.Codex_26.1201.5006.0_x64__2p2nqsd0c76g0",
						PackageName:     "OpenAI.Codex",
						ArchVersion:     "26.1201.5006.0",
					}, true
				}
				return detect.AppxPackageInfo{}, false
			},
		}

		items, err := eng.UpdateInstalledCLIs(context.Background(), false)
		if err != nil {
			t.Fatalf("external codex-app 503 must NOT fail UpdateInstalledCLIs, got err=%v", err)
		}
		if len(items) != 0 {
			t.Fatalf("expected 0 items when external codex-app check is skipped on 503, got %+v", items)
		}
	})
}
