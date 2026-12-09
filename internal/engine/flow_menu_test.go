package engine

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestModularMenuSelfConfigureSkipPrintsPathWithoutWriting(t *testing.T) {
	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	claudeHome := filepath.Join(root, "claude")

	// Main menu -> [3] Configure -> [1] Codex -> [2] Manual skip -> [0] Exit
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader("3\n1\n2\n0\n"), &out, &errOut)
	p.IsTTYFunc = func() bool { return true }

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.AppHome = filepath.Join(root, "app")
		e.SetAgentHome("codex", codexHome)
		e.SetAgentHome("claude", claudeHome)
	})
	if err := eng.RunDefault(context.Background()); err != nil {
		t.Fatalf("RunDefault manual skip failed: %v", err)
	}

	// Self-configure skip must NOT create codexHome or write any files.
	if _, err := os.Stat(codexHome); !os.IsNotExist(err) {
		t.Fatalf("self-configure skip must not create codexHome: %v", err)
	}
	got := out.String()
	for _, want := range []string{"自行配置（跳过）", "已跳过自动配置", filepath.Join(codexHome, "config.toml")} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in output:\n%s", want, got)
		}
	}
}

func TestParseComponentSelectionMultiSelect(t *testing.T) {
	comps := []InstallComponentInfo{
		{ID: "codex", DisplayName: "Codex CLI"},
		{ID: ComponentIDCodexApp, DisplayName: "Codex App"},
		{ID: "claude", DisplayName: "Claude Code"},
	}

	got, ok := parseComponentSelection("1, 2，1", comps)
	if !ok || len(got) != 2 || got[0] != "codex" || got[1] != ComponentIDCodexApp {
		t.Fatalf("parseComponentSelection(1, 2, 1) = %v, %v", got, ok)
	}

	all, ok := parseComponentSelection("all", comps)
	if !ok || len(all) != 3 {
		t.Fatalf("parseComponentSelection(all) = %v, %v", all, ok)
	}

	if _, ok := parseComponentSelection("99", comps); ok {
		t.Fatalf("expected out-of-range selection to fail")
	}
}

func TestConfigureDirectWritesConfigAndRedactsSecret(t *testing.T) {
	secretKey := "sk-direct-gui-secret-9999888877"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5-codex"}]}`))
		case "/v1/responses":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)

	direct := netutil.ProxyConfig{Mode: netutil.ProxyModeDirect, Source: "direct", Alive: true}
	win11 := detect.EvaluateWindowsOS(10, 0, 22631, "amd64", "amd64")

	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "v0.4.0-test"
		e.UI = p
		e.AppHome = filepath.Join(root, "app")
		e.SetAgentHome("codex", codexHome)
		e.HTTPClient = srv.Client()
		e.ProxyOverride = &direct
		e.DetectOpts = &detect.Options{OSOverride: &win11}
	})

	res, err := eng.ConfigureDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/v1",
		APIKey:  secretKey,
	})
	if err != nil {
		t.Fatalf("ConfigureDirect failed: %v", err)
	}
	if res == nil || len(res.WrittenPaths) == 0 {
		t.Fatalf("expected written paths, got %+v", res)
	}
	if strings.Contains(out.String(), secretKey) || strings.Contains(errOut.String(), secretKey) {
		t.Fatalf("ConfigureDirect leaked plaintext secret in UI output")
	}
}
