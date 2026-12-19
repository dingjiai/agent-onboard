package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInstallStoreAppComponentPreCheckSkipsWhenAlreadyLatest(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_CODEX_APP_URL", "")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	var msixDownloads int
	var cmdCalls int
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/windows-release.json") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"schemaVersion":1,"packageVersion":"26.1209.2770.0"}`)),
					Header:     make(http.Header),
					Request:    req,
				}, nil
			}
			if strings.Contains(strings.ToLower(req.URL.Path), ".msix") {
				msixDownloads++
				t.Errorf("unexpected MSIX download when already up to date: %s", req.URL.String())
			}
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       http.NoBody,
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
	}

	var out bytes.Buffer
	r := &Runner{
		Version:       "0.6.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
		AppHome:       t.TempDir(),
		TargetOS:      "windows",
		TargetArch:    "amd64",
		HTTPClient:    client,
		ProxyOverride: &direct,
		CmdRunner: func(context.Context, string, []string, []string) (string, error) {
			cmdCalls++
			return "", nil
		},
		ProbeComponentFn: func(context.Context, string) ComponentProbe {
			return ComponentProbe{
				Installed: true,
				Version:   "26.1209.2770.0",
			}
		},
	}

	res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
	if err != nil {
		t.Fatalf("installStoreAppComponent returned error: %v", err)
	}
	if !res.Success || !res.Skipped {
		t.Fatalf("expected Success=true Skipped=true when already latest, got %+v", res)
	}
	if msixDownloads != 0 || cmdCalls != 0 {
		t.Fatalf("expected 0 downloads and 0 cmd calls, got downloads=%d cmdCalls=%d", msixDownloads, cmdCalls)
	}
}

func TestInstallStoreAppComponentPostUpgradeVersionVerification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("MOCK_MSIX_PAYLOAD"))
	}))
	defer srv.Close()

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("Fails honestly when post-upgrade version does not advance and leaves state unmanaged", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_CODEX_APP_URL", srv.URL+"/codex.msix")
		appHome := t.TempDir()
		var out bytes.Buffer
		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			AppHome:       appHome,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
			CmdRunner:     func(context.Context, string, []string, []string) (string, error) { return "", nil },
			ProbeComponentFn: func(context.Context, string) ComponentProbe {
				return ComponentProbe{
					Installed: true,
					Version:   "26.1209.2770.0",
				}
			},
		}

		res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err == nil || res.Success {
			t.Fatalf("expected upgrade failure when version unchanged, got res=%+v err=%v", res, err)
		}
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
		}
		if st, loadErr := state.Load(appHome, r.Version); loadErr == nil && st.HasManagedTarget(catalog.ComponentCodexApp) {
			t.Fatalf("failed upgrade must NOT mark codex-app as managed in state.json")
		}
	})

	t.Run("Succeeds and preserves unmanaged ownership when upgrading external install", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_CODEX_APP_URL", srv.URL+"/codex.msix")
		appHome := t.TempDir()
		var out bytes.Buffer
		var probeCalls int
		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			AppHome:       appHome,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
			CmdRunner:     func(context.Context, string, []string, []string) (string, error) { return "", nil },
			ProbeComponentFn: func(context.Context, string) ComponentProbe {
				probeCalls++
				if probeCalls == 1 {
					return ComponentProbe{Installed: true, Managed: false, Version: "26.1209.2770.0"}
				}
				return ComponentProbe{Installed: true, Managed: false, Version: "26.1209.4107.0"}
			},
		}

		res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err != nil || !res.Success {
			t.Fatalf("expected upgrade success when arch version advances, got res=%+v err=%v", res, err)
		}
		if st, loadErr := state.LoadReadOnly(appHome, r.Version); loadErr == nil && st.HasManagedTarget(catalog.ComponentCodexApp) {
			t.Fatalf("upgrading external codex-app must preserve unmanaged ownership, got st=%+v", st)
		}
	})

	t.Run("Succeeds and keeps managed state when upgrading managed install via bundle version", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_CODEX_APP_URL", srv.URL+"/codex.msix")
		appHome := t.TempDir()
		var out bytes.Buffer
		var probeCalls int
		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			AppHome:       appHome,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
			CmdRunner:     func(context.Context, string, []string, []string) (string, error) { return "", nil },
			ProbeComponentFn: func(context.Context, string) ComponentProbe {
				probeCalls++
				if probeCalls == 1 {
					return ComponentProbe{Installed: true, Managed: true, Version: "1.22.10352.0", BundleVersion: "2026.100.1.0"}
				}
				return ComponentProbe{Installed: true, Managed: true, Version: "1.22.10352.0", BundleVersion: "2026.215.100.0"}
			},
		}

		res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err != nil || !res.Success {
			t.Fatalf("expected upgrade success when bundle version advances, got res=%+v err=%v", res, err)
		}
		st, loadErr := state.Load(appHome, r.Version)
		if loadErr != nil || !st.HasManagedTarget(catalog.ComponentCodexApp) {
			t.Fatalf("expected managed codex-app recorded in state.json, err=%v st=%+v", loadErr, st)
		}
	})
}

func TestInstallStoreAppComponentElevationCanceledReturnsFriendlyErrorAndLeavesUnmanaged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("MOCK_MSIX_PAYLOAD"))
	}))
	defer srv.Close()

	t.Setenv("AGENT_ONBOARD_CODEX_APP_URL", srv.URL+"/codex.msix")
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	appHome := t.TempDir()
	var out bytes.Buffer
	r := &Runner{
		Version:       "0.6.0-test",
		UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
		AppHome:       appHome,
		TargetOS:      "windows",
		TargetArch:    "amd64",
		HTTPClient:    srv.Client(),
		ProxyOverride: &direct,
		CmdRunner: func(context.Context, string, []string, []string) (string, error) {
			return "", install.ErrElevationCanceled
		},
		ProbeComponentFn: func(context.Context, string) ComponentProbe {
			return ComponentProbe{Installed: true, Version: "26.1209.2770.0"}
		},
	}

	res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
	if err == nil || res.Success {
		t.Fatalf("expected Success=false and non-nil error on UAC cancel, got res=%+v err=%v", res, err)
	}
	if !errors.Is(err, install.ErrElevationCanceled) {
		t.Fatalf("expected error to wrap ErrElevationCanceled, got %v", err)
	}
	var ue *ui.UserError
	if !errors.As(err, &ue) {
		t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
	}
	if !strings.Contains(ue.Cause, "缓存") && !strings.Contains(strings.ToLower(ue.Cause), "cache") {
		t.Fatalf("expected UserError cause to mention retained local cache, got %q", ue.Cause)
	}
	if st, loadErr := state.Load(appHome, r.Version); loadErr == nil && st.HasManagedTarget(catalog.ComponentCodexApp) {
		t.Fatalf("UAC-canceled install must NOT mark codex-app as managed in state.json")
	}
}

func TestInstallStoreAppStateSaveFailureReportsPartialSuccessAndRetrySkips(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("fresh install fails honestly when state.json save fails, then retry skips without reinstall", func(t *testing.T) {
		t.Setenv("AGENT_ONBOARD_CODEX_APP_URL", "")
		root := t.TempDir()
		// Block state.json creation by making AppHome a regular file.
		blockedHome := filepath.Join(root, "blocked-home")
		if err := os.WriteFile(blockedHome, []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}

		var installed bool
		var installCalls int
		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			AppHome:       blockedHome,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			ProxyOverride: &direct,
			StoreAppInstallerFn: func(context.Context, string) (string, string, error) {
				installCalls++
				installed = true
				return "openai-cdn", "installed 26.1209.4107.0", nil
			},
			ProbeComponentFn: func(context.Context, string) ComponentProbe {
				if !installed {
					return ComponentProbe{}
				}
				return ComponentProbe{Installed: true, Managed: false, Version: "26.1209.4107.0"}
			},
		}

		res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err == nil || res.Success {
			t.Fatalf("expected partial-success error when state.Save fails, got res=%+v err=%v", res, err)
		}
		var ue *ui.UserError
		if !errors.As(err, &ue) || (!strings.Contains(ue.Title, "已安装完成") && !strings.Contains(ue.Title, "was installed")) {
			t.Fatalf("expected UserError distinguishing installed app from failed state save, got %v", err)
		}
		if installCalls != 1 {
			t.Fatalf("expected 1 install call, got %d", installCalls)
		}

		// Retry after AppHome becomes writable, using live Store path pre-check: must NOT reinstall.
		writableHome := filepath.Join(root, "writable-home")
		var msixHits, cmdHits int
		r.AppHome = writableHome
		r.StoreAppInstallerFn = nil
		r.CmdRunner = func(context.Context, string, []string, []string) (string, error) {
			cmdHits++
			return "", nil
		}
		r.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/windows-release.json") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"schemaVersion":1,"packageVersion":"26.1209.4107.0"}`)),
					Header:     make(http.Header),
					Request:    req,
				}, nil
			}
			if strings.Contains(strings.ToLower(req.URL.Path), ".msix") {
				msixHits++
			}
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Header: make(http.Header), Request: req}, nil
		})}
		retryRes, retryErr := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
		if retryErr != nil || !retryRes.Success || !retryRes.Skipped || msixHits != 0 || cmdHits != 0 {
			t.Fatalf("expected retry to detect already-latest installed app without reinstall, res=%+v err=%v msixHits=%d cmdHits=%d", retryRes, retryErr, msixHits, cmdHits)
		}
	})

	t.Run("upgrading external Windows Terminal preserves unmanaged state even if AppHome is unwritable", func(t *testing.T) {
		root := t.TempDir()
		blockedHome := filepath.Join(root, "blocked-home")
		if err := os.WriteFile(blockedHome, []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
			AppHome:       blockedHome,
			TargetOS:      "windows",
			TargetArch:    "amd64",
			ProxyOverride: &direct,
			StoreAppInstallerFn: func(context.Context, string) (string, string, error) {
				return "msstore-fe3", "updated wt", nil
			},
			ProbeComponentFn: func(context.Context, string) ComponentProbe {
				return ComponentProbe{Installed: true, Managed: false, Version: "1.22.10352.0"}
			},
		}
		res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentWT)
		if err != nil || !res.Success {
			t.Fatalf("external WT upgrade should not write managed state, got res=%+v err=%v", res, err)
		}
	})

	t.Run("live Store MSIX path reports partial success when state.json save fails on fresh install and managed upgrade", func(t *testing.T) {
		msixSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("MOCK_MSIX_PAYLOAD"))
		}))
		defer msixSrv.Close()
		t.Setenv("AGENT_ONBOARD_CODEX_APP_URL", msixSrv.URL+"/codex.msix")

		for _, managedUpgrade := range []bool{false, true} {
			appHome := t.TempDir()
			if err := os.MkdirAll(filepath.Join(appHome, "state.json"), 0o755); err != nil {
				t.Fatal(err)
			}
			var probes int
			r := &Runner{
				Version:       "0.6.0-test",
				UI:            ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
				AppHome:       appHome,
				TargetOS:      "windows",
				TargetArch:    "amd64",
				HTTPClient:    msixSrv.Client(),
				ProxyOverride: &direct,
				CmdRunner:     func(context.Context, string, []string, []string) (string, error) { return "", nil },
				ProbeComponentFn: func(context.Context, string) ComponentProbe {
					probes++
					if managedUpgrade {
						if probes == 1 {
							return ComponentProbe{Installed: true, Managed: true, Version: "26.1209.2770.0"}
						}
						return ComponentProbe{Installed: true, Managed: true, Version: "26.1209.4107.0", Location: "Microsoft Store (OpenAI.Codex_26.1209.4107.0_x64__2p2nqsd0c76g0)"}
					}
					if probes == 1 {
						return ComponentProbe{}
					}
					return ComponentProbe{Installed: true, Version: "26.1209.4107.0", Location: "Microsoft Store (OpenAI.Codex_26.1209.4107.0_x64__2p2nqsd0c76g0)"}
				},
			}
			res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
			if err == nil || res.Success {
				t.Fatalf("managedUpgrade=%v: expected partial-success error when state.json blocked, res=%+v err=%v", managedUpgrade, res, err)
			}
			var ue *ui.UserError
			if !errors.As(err, &ue) || (!strings.Contains(ue.Title, "已安装完成") && !strings.Contains(ue.Title, "was installed")) {
				t.Fatalf("managedUpgrade=%v: expected StateSaveAfterInstallErr UserError, got %T: %v", managedUpgrade, err, err)
			}
			if managedUpgrade && probes != 2 {
				t.Fatalf("managed Store upgrade should reuse afterPr.Location without 3rd probe, got %d probes", probes)
			}
		}
	})
}

func TestInstallMacAppGuardsIntelAndExternalCopy(t *testing.T) {
	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}

	t.Run("Intel Mac rejected before network", func(t *testing.T) {
		var out bytes.Buffer
		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			AppHome:       t.TempDir(),
			TargetOS:      "darwin",
			TargetArch:    "amd64",
			ProxyOverride: &direct,
		}
		res, err := r.installMacAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err == nil || res.Success {
			t.Fatalf("expected Intel Mac rejection, got res=%+v err=%v", res, err)
		}
		if !strings.Contains(err.Error(), "Apple Silicon") {
			t.Fatalf("expected Apple Silicon guidance, got: %v", err)
		}
	})

	t.Run("Rosetta 2 on arm64 Mac advises native darwin/arm64 binary", func(t *testing.T) {
		var out bytes.Buffer
		rosettaOS := detect.OSInfo{
			GOOS: "darwin", GOARCH: "amd64", HostArch: "arm64", Emulated: true,
			Display: "macOS 15.2 (amd64)", Major: 15, Supported: true,
		}
		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			AppHome:       t.TempDir(),
			TargetOS:      "darwin",
			TargetArch:    "amd64",
			DetectOpts:    &detect.Options{OSOverride: &rosettaOS},
			ProxyOverride: &direct,
		}
		res, err := r.installMacAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err == nil || res.Success {
			t.Fatalf("expected Rosetta 2 rejection, got res=%+v err=%v", res, err)
		}
		if !strings.Contains(err.Error(), "Rosetta 2") {
			t.Fatalf("expected Rosetta 2 guidance, got: %v", err)
		}
	})

	t.Run("External /Applications copy refuses silent overwrite or duplicate install", func(t *testing.T) {
		var out bytes.Buffer
		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			AppHome:       t.TempDir(),
			TargetOS:      "darwin",
			TargetArch:    "arm64",
			ProxyOverride: &direct,
			ProbeComponentFn: func(context.Context, string) ComponentProbe {
				return ComponentProbe{
					Installed:       true,
					Managed:         false,
					Version:         "26.1215.22330",
					Location:        "/Applications/ChatGPT.app",
					PackageFullName: catalog.MacBundleIDCodexApp,
				}
			},
		}
		res, err := r.installMacAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err == nil || res.Success {
			t.Fatalf("expected external macOS app overwrite guard, got res=%+v err=%v", res, err)
		}
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected *ui.UserError, got %T: %v", err, err)
		}
	})

	t.Run("Managed upgrade fetches appcast once and returns early when up to date", func(t *testing.T) {
		var out bytes.Buffer
		appcastFetches := 0
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/appcast.xml" {
				appcastFetches++
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<rss xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle" version="2.0">
  <channel><item>
    <sparkle:version>43690</sparkle:version>
    <sparkle:shortVersionString>26.1215.22330</sparkle:shortVersionString>
    <sparkle:minimumSystemVersion>13.0</sparkle:minimumSystemVersion>
    <sparkle:hardwareRequirements>arm64</sparkle:hardwareRequirements>
    <enclosure url="` + srv.URL + `/pkg.zip" length="128" type="application/octet-stream" />
  </item></channel>
</rss>`))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()
		t.Setenv(catalog.MacURLOverrideEnvCodexApp, srv.URL+"/appcast.xml")

		r := &Runner{
			Version:       "0.6.0-test",
			UI:            ui.NewPrinter(strings.NewReader(""), &out, &out),
			AppHome:       t.TempDir(),
			TargetOS:      "darwin",
			TargetArch:    "arm64",
			HTTPClient:    srv.Client(),
			ProxyOverride: &direct,
			ProbeComponentFn: func(context.Context, string) ComponentProbe {
				return ComponentProbe{
					Installed:       true,
					Managed:         true,
					Version:         "26.1215.22330",
					BundleVersion:   "43690",
					Location:        "/tmp/Applications/Codex.app",
					PackageFullName: catalog.MacBundleIDCodexApp,
				}
			},
		}
		res, err := r.installMacAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err != nil || !res.Success || !res.Skipped {
			t.Fatalf("expected skipped up-to-date result, got res=%+v err=%v", res, err)
		}
		if appcastFetches != 1 {
			t.Fatalf("expected exactly 1 appcast fetch, got %d", appcastFetches)
		}
	})
}

func TestStoreAppxAllowlistAndPackageFullNameRemoval(t *testing.T) {
	if !isSafeStoreAppxPackageName(catalog.ComponentCodexApp, "OpenAI.Codex") {
		t.Fatal("expected OpenAI.Codex allowed")
	}
	if !isSafeStoreAppxPackageName(catalog.ComponentCodexApp, "OpenAI.CodexBeta") {
		t.Fatal("expected OpenAI.CodexBeta allowed")
	}
	for _, blocked := range []string{"OpenAI.Codex.Runtime", "OpenAI.CodexRuntime", "OpenAI.ChatGPT", "OpenAI.Codex_evil"} {
		if isSafeStoreAppxPackageName(catalog.ComponentCodexApp, blocked) {
			t.Fatalf("expected %q rejected by codex-app allowlist", blocked)
		}
	}
	betaPFN := "OpenAI.CodexBeta_26.1209.4107.0_x64__2p2nqsd0c76g0"
	if !isSafeStoreAppxPackageFullName(catalog.ComponentCodexApp, betaPFN) {
		t.Fatalf("expected %q accepted as PackageFullName", betaPFN)
	}
	if isSafeStoreAppxPackageFullName(catalog.ComponentCodexApp, "OpenAI.CodexRuntime_1.0.0.0_x64__2p2nqsd0c76g0") {
		t.Fatal("expected runtime PackageFullName rejected")
	}
	if cmd := buildRemoveStoreAppxCommand(betaPFN); !strings.Contains(cmd, "$_.PackageFullName -eq '"+betaPFN+"'") {
		t.Fatalf("expected PackageFullName filter in command: %s", cmd)
	}
	if cmd := buildRemoveStoreAppxCommand("OpenAI.CodexBeta"); !strings.Contains(cmd, "$_.Name -eq 'OpenAI.CodexBeta'") {
		t.Fatalf("expected Name filter for bare package name: %s", cmd)
	}

	var gotCmd string
	r := &Runner{
		TargetOS: "windows",
		ProbeComponentFn: func(context.Context, string) ComponentProbe {
			return ComponentProbe{Installed: true, PackageFullName: betaPFN}
		},
		CmdRunner: func(_ context.Context, _ string, args []string, _ []string) (string, error) {
			gotCmd = args[len(args)-1]
			return "", nil
		},
	}
	if err := r.UninstallManagedStoreApp(context.Background(), catalog.ComponentCodexApp, "OpenAI.CodexBeta"); err != nil {
		t.Fatalf("UninstallManagedStoreApp: %v", err)
	}
	if !strings.Contains(gotCmd, "$_.PackageFullName -eq '"+betaPFN+"'") {
		t.Fatalf("expected UninstallManagedStoreApp to remove by confirmed PackageFullName, got %s", gotCmd)
	}
	if err := r.UninstallManagedStoreApp(context.Background(), catalog.ComponentCodexApp, "OpenAI.Codex.Runtime"); err == nil {
		t.Fatal("expected runtime package refused by UninstallManagedStoreApp")
	}
}
