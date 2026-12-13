package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/detect"
)

func TestWave4ProbeFailFastOnChatOnlyGatewayWithoutTouchingDisk(t *testing.T) {
	var (
		nodeIndexHits atomic.Int32
		npmInstallOps atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/node"):
			nodeIndexHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/chatonly/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4-codex"}]}`))
		case r.URL.Path == "/chatonly/v1/responses":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"Not Found"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	winOS := detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11 (mock)", Supported: true}
	eng := testEngineBuilder(t, func(e *Engine) {
		e.HTTPClient = srv.Client()
		e.NodeMirrorBase = srv.URL + "/node"
		e.NpmRegistry = srv.URL + "/npm/"
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL + "/npm/",
			HTTPClient:     srv.Client(),
			OSOverride:     &winOS,
			FreeDiskFn:     func(string) (uint64, error) { return 20 * 1024 * 1024 * 1024, nil },
			LookToolFn: func(context.Context, string, []string, string) (string, string, bool) {
				return "", "", false
			},
		}
		e.Runner = func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			npmInstallOps.Add(1)
			return "ok", nil
		}
	})

	res, err := eng.TestConfigDirect(context.Background(), DirectConfigureOptions{
		Agent:   "codex",
		BaseURL: srv.URL + "/chatonly",
		APIKey:  "sk-test-failfast-key-12345678",
	})
	if err != nil {
		t.Fatalf("expected semi-pass with models list on /models 200 + /responses 404, got err=%v", err)
	}
	if res == nil || !res.GatewayOK || res.ChatOK || res.ChatStatusCode != http.StatusNotFound || len(res.Models) != 1 || res.Models[0] != "gpt-5.4-codex" {
		t.Fatalf("expected GatewayOK=true, ChatOK=false, ChatStatusCode=404, Models=[gpt-5.4-codex], got %+v", res)
	}
	if nodeIndexHits.Load() != 0 || npmInstallOps.Load() != 0 {
		t.Fatalf("expected ZERO Node downloads and ZERO npm installs, got nodeHits=%d npmOps=%d", nodeIndexHits.Load(), npmInstallOps.Load())
	}
	if _, statErr := os.Stat(filepath.Join(eng.AgentHomes["codex"], "config.toml")); !os.IsNotExist(statErr) {
		t.Fatalf("TestConfigDirect must never write config.toml")
	}
}
