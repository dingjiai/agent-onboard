package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestWave4UpfrontOnboardingFailsFastBeforeNodeDownload(t *testing.T) {
	var (
		nodeIndexHits atomic.Int32
		npmInstallOps atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/npm/":
			w.WriteHeader(http.StatusOK)
		case "/node/index.json":
			nodeIndexHits.Add(1)
			_, _ = w.Write([]byte(`[{"version":"v22.14.0","lts":"Jod","files":["win-x64-zip"]}]`))
		case "/chatonly/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case "/chatonly/v1/responses":
			// Chat-completions-only relay: /v1/responses returns 404!
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true}
	var out, errOut bytes.Buffer
	eng := testEngineBuilder(t, func(e *Engine) {
		e.UI = ui.NewPrinter(strings.NewReader(""), &out, &errOut)
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			// Simulate blank machine with NO Node.js and NO Codex CLI installed!
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
				return "", "", false
			},
		}
		e.Runner = func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			npmInstallOps.Add(1)
			return "ok", nil
		}
	})

	t.Setenv("AGENT_ONBOARD_API_KEY", "sk-test-failfast-key-12345678")
	err := eng.RunOnboarding(context.Background(), ConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/chatonly",
		Yes:     true,
	})
	if err == nil || !strings.Contains(err.Error(), "Responses 接口") {
		t.Fatalf("expected upfront Step-2 /responses failure, got %v", err)
	}
	if nodeIndexHits.Load() != 0 || npmInstallOps.Load() != 0 {
		t.Fatalf("expected ZERO Node downloads and ZERO npm installs when Step-2 validation fails, got nodeHits=%d npmOps=%d", nodeIndexHits.Load(), npmInstallOps.Load())
	}
	if _, statErr := os.Stat(filepath.Join(eng.AgentHomes["codex"], "config.toml")); !os.IsNotExist(statErr) {
		t.Fatalf("config.toml must not be written when Step-2 fails")
	}
}

func TestWave4InteractiveModelSelectorAndDomesticUnsupportedModelRecovery(t *testing.T) {
	bearerSecret := "zhipu-domestic-bearer-secret-77889900112233445566"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/picker/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"},{"id":"gpt-4.1"}]}`))
		case "/picker/v1/responses":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"missing input"}}`))

		case "/domestic/v1/models":
			// Domestic gateway does not expose /v1/models
			w.WriteHeader(http.StatusNotFound)
		case "/domestic/v1/messages/count_tokens":
			// Reject x-api-key, require Authorization: Bearer
			if r.Header.Get("Authorization") != "Bearer "+bearerSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Model != "glm-4.7" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"unsupported model"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"input_tokens":7}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Interactive model picker: choose option #2 ("gpt-4.1") then confirm "y".
	t.Run("InteractivePickerSelectsOption2", func(t *testing.T) {
		codexHome := t.TempDir()
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader("2\ny\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }

		eng := testEngineBuilder(t, func(e *Engine) {
			e.UI = p
			e.SetAgentHome("codex", codexHome)
			e.HTTPClient = srv.Client()
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "sk-picker-secret-12345678")
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{
			Agent:   "codex",
			BaseURL: srv.URL + "/picker",
		}); err != nil {
			t.Fatalf("RunConfigure picker failed: %v\nstdout:\n%s", err, out.String())
		}
		cur, err := codex.NewCodexWriter(codexHome).ReadCurrent()
		if err != nil {
			t.Fatalf("ReadCurrent: %v", err)
		}
		if cur.Model != "gpt-4.1" {
			t.Fatalf("expected interactive selection #2 -> gpt-4.1, got %q", cur.Model)
		}
	})

	// 2. Domestic Anthropic gateway without /v1/models rejects default claude-sonnet-4-5:
	// RunConfigure recovers in-place by prompting ONLY for custom model ("glm-4.7") without re-asking BaseURL/Key,
	// locks AuthModeBearer, and writes ANTHROPIC_AUTH_TOKEN + both model fields!
	t.Run("InPlaceDomesticModelRecoveryWithBearerAuth", func(t *testing.T) {
		claudeHome := t.TempDir()
		var out, errOut bytes.Buffer
		// BaseURL once -> custom model "glm-4.7" on recovery -> "y" confirm write
		p := ui.NewPrinter(strings.NewReader(srv.URL+"/domestic\nglm-4.7\ny\n"), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		secretPrompts := 0
		p.ReadSecretFn = func(_ string) (string, error) {
			secretPrompts++
			return bearerSecret, nil
		}

		eng := testEngineBuilder(t, func(e *Engine) {
			e.UI = p
			e.SetAgentHome("claude", claudeHome)
			e.HTTPClient = srv.Client()
		})
		t.Setenv("AGENT_ONBOARD_API_KEY", "")
		if err := eng.RunConfigure(context.Background(), ConfigureOptions{
			Agent: "claude",
		}); err != nil {
			t.Fatalf("RunConfigure domestic recovery failed: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
		}
		if secretPrompts != 1 {
			t.Fatalf("expected API key prompted ONLY once during in-place model recovery, got %d", secretPrompts)
		}
		cur, err := claude.NewClaudeWriter(claudeHome).ReadCurrent()
		if err != nil {
			t.Fatalf("ReadCurrent claude: %v", err)
		}
		if cur.AuthMode != config.AuthModeBearer || cur.Model != "glm-4.7" || cur.APIKey != bearerSecret {
			t.Fatalf("expected Bearer auth + glm-4.7 persisted, got %+v", cur)
		}
	})
}
