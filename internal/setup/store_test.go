package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/catalog"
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

	t.Run("Succeeds and records managed state when arch version advances", func(t *testing.T) {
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
					return ComponentProbe{Installed: true, Version: "26.1209.2770.0"}
				}
				return ComponentProbe{Installed: true, Version: "26.1209.4107.0"}
			},
		}

		res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err != nil || !res.Success {
			t.Fatalf("expected upgrade success when arch version advances, got res=%+v err=%v", res, err)
		}
		st, loadErr := state.Load(appHome, r.Version)
		if loadErr != nil || !st.HasManagedTarget(catalog.ComponentCodexApp) {
			t.Fatalf("expected codex-app recorded as managed in state.json, err=%v st=%+v", loadErr, st)
		}
	})

	t.Run("Succeeds and records managed state when bundle version advances", func(t *testing.T) {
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
					return ComponentProbe{Installed: true, Version: "1.22.10352.0", BundleVersion: "2026.100.1.0"}
				}
				return ComponentProbe{Installed: true, Version: "1.22.10352.0", BundleVersion: "2026.215.100.0"}
			},
		}

		res, err := r.installStoreAppComponent(context.Background(), catalog.ComponentCodexApp)
		if err != nil || !res.Success {
			t.Fatalf("expected upgrade success when bundle version advances, got res=%+v err=%v", res, err)
		}
		st, loadErr := state.Load(appHome, r.Version)
		if loadErr != nil || !st.HasManagedTarget(catalog.ComponentCodexApp) {
			t.Fatalf("expected codex-app recorded as managed in state.json, err=%v st=%+v", loadErr, st)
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
