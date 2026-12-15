package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestEngineSingleInstanceLockContentionAndReentrancy(t *testing.T) {
	origPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origPath) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"id":"resp_lock","object":"response","output_text":"ok"}`))
		case "/manifest.json":
			_, _ = w.Write([]byte(`{"version":"0.1.0-test","artifacts":{}}`))
		case "/@openai/codex/latest", "/@anthropic-ai/claude-code/latest":
			_, _ = w.Write([]byte(`{"version":"0.174.0"}`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	codexHome := t.TempDir()
	if _, err := codex.NewCodexWriter(codexHome).Write(config.WriteOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  "sk-lock-test-1234567890",
		Model:   "gpt-5.4-codex",
	}); err != nil {
		t.Fatal(err)
	}

	goodOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	newEng := func() *Engine {
		return testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.1.0-test"
			e.AppHome = appHome
			e.SetAgentHome("codex", codexHome)
			e.HTTPClient = srv.Client()
			e.NpmRegistry = srv.URL
			e.UpdateBaseURL = srv.URL
			e.DetectOpts = &detect.Options{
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
			}
		})
	}

	// 1. Hold external instance lock -> all 5 mutating commands must reject with clear Chinese UserError.
	lk, err := fsutil.AcquireInstanceLock(appHome)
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
	_, installErr := engLocked.RunInstallWithOptions(context.Background(), InstallOptions{})
	assertLocked("RunInstall", installErr)
	assertLocked("RunConfigure", engLocked.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}))
	assertLocked("RunUpdate(full)", engLocked.RunUpdate(context.Background(), UpdateOptions{CheckOnly: false}))
	assertLocked("RunUninstall", engLocked.RunUninstall(context.Background(), UninstallOptions{Target: "self", Yes: true}))

	// 2. Read-only RunDoctor, RunVerify, and RunUpdate(CheckOnly) MUST remain unlocked while another instance holds the lock.
	if _, err := engLocked.RunDoctorWithOptions(context.Background(), DoctorOptions{}); err != nil {
		t.Fatalf("RunDoctor should stay unlocked, got: %v", err)
	}
	if err := engLocked.RunVerifyWithOptions(context.Background(), VerifyOptions{}); err != nil {
		t.Fatalf("RunVerify should stay unlocked, got: %v", err)
	}
	if err := engLocked.RunUpdate(context.Background(), UpdateOptions{CheckOnly: true}); err != nil {
		t.Fatalf("RunUpdate(CheckOnly) should stay unlocked, got: %v", err)
	}

	// 3. Release lock -> RunInstall + RunConfigure must succeed cleanly without deadlocking, and release the lock afterward.
	if err := lk.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-lock-test-1234567890")
	engReentrant := newEng()
	if _, err := engReentrant.RunInstallWithOptions(context.Background(), InstallOptions{}); err != nil {
		t.Fatalf("RunInstallWithOptions failed: %v", err)
	}
	if err := engReentrant.RunConfigure(context.Background(), ConfigureOptions{BaseURL: srv.URL, Yes: true}); err != nil {
		t.Fatalf("RunConfigure failed: %v", err)
	}

	// Lock must be released after RunConfigure returns.
	lkAfter, err := fsutil.AcquireInstanceLock(appHome)
	if err != nil {
		t.Fatalf("expected instance lock released after RunConfigure, got: %v", err)
	}
	_ = lkAfter.Release()
}
