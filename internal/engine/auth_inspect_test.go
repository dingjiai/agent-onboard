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
	"testing"

	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func newAuthInspectTestEngine(t *testing.T, out *bytes.Buffer) *Engine {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	return testEngineBuilder(t, func(e *Engine) {
		e.UI = ui.NewPrinter(strings.NewReader(""), out, &bytes.Buffer{})
		e.HTTPClient = srv.Client()
		e.NpmRegistry = srv.URL
		e.DetectOpts = &detect.Options{
			MirrorCheckURL: srv.URL,
			HTTPClient:     srv.Client(),
			OSOverride:     &detect.OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
			FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
			LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "node", "v22.0.0", true },
		}
	})
}

func TestInspectAndDoctorOfficialOAuthAndConflict(t *testing.T) {
	t.Run("official_oauth_ready_and_doctor_json", func(t *testing.T) {
		var out bytes.Buffer
		e := newAuthInspectTestEngine(t, &out)
		codexHome := e.AgentHomes["codex"]
		if err := os.MkdirAll(codexHome, 0o755); err != nil {
			t.Fatal(err)
		}
		secretToken := "eyJhbGciOiJSUzI1NiJ9.codex-oauth-secret"
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"`+secretToken+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		sum, err := e.InspectDevice(context.Background())
		if err != nil {
			t.Fatalf("InspectDevice() error = %v", err)
		}
		var codexAg *TargetStatus
		for i := range sum.Targets {
			if sum.Targets[i].TargetID == "codex-cli" {
				codexAg = &sum.Targets[i]
			}
		}
		if codexAg == nil || !codexAg.Configured || !codexAg.OAuthConfigured || codexAg.CredentialState != config.CredOfficialOAuth {
			t.Fatalf("codex status = %+v, want Configured=true OAuthConfigured=true state=official_oauth", codexAg)
		}
		var cfgItem *SummaryItem
		for i := range sum.CoreItems {
			if sum.CoreItems[i].Key == "config_key" {
				cfgItem = &sum.CoreItems[i]
			}
		}
		if cfgItem == nil || cfgItem.Status != string(ui.StatusOK) {
			t.Fatalf("config_key item = %+v, want ok status", cfgItem)
		}
		if !strings.Contains(cfgItem.Value, "官方登录") && !strings.Contains(cfgItem.Value, "Official Login") {
			t.Fatalf("config_key value = %q, want Official Login indicator", cfgItem.Value)
		}

		if _, err := e.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
			t.Fatalf("RunDoctorWithOptions(JSON) error = %v", err)
		}
		if strings.Contains(out.String(), secretToken) {
			t.Fatalf("doctor --json leaked OAuth secret")
		}
		var env doctorJSONEnvelope
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal doctor json: %v", err)
		}
		if env.SchemaVersion != 3 {
			t.Fatalf("schema_version = %d, want 3", env.SchemaVersion)
		}
		agRep := env.Report.Agents["codex-cli"]
		if !agRep.Configured || !agRep.OAuthConfigured || agRep.CredentialState != string(config.CredOfficialOAuth) {
			t.Fatalf("doctor report codex = %+v, want configured official_oauth", agRep)
		}
	})

	t.Run("conflict_emits_non_blocking_warning", func(t *testing.T) {
		var out bytes.Buffer
		e := newAuthInspectTestEngine(t, &out)
		claudeHome := e.AgentHomes["claude"]
		if err := os.MkdirAll(claudeHome, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claudeHome, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"oat-conflict-secret"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claudeHome, "settings.json"), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://relay.example.com"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		sum, err := e.InspectDevice(context.Background())
		if err != nil {
			t.Fatalf("InspectDevice() error = %v", err)
		}
		if sum.AdvancedWarnCount < 1 {
			t.Fatalf("AdvancedWarnCount = %d, want >= 1", sum.AdvancedWarnCount)
		}
		var conflictItem *detect.CheckItem
		for i := range sum.AdvancedItems {
			if sum.AdvancedItems[i].ID == "auth_conflict:claude-cli" {
				conflictItem = &sum.AdvancedItems[i]
			}
		}
		if conflictItem == nil || conflictItem.Status != detect.StatusWarn || conflictItem.Blocking {
			t.Fatalf("auth_conflict item = %+v, want non-blocking warn", conflictItem)
		}
		for _, it := range sum.CoreItems {
			if it.Key == "config_key" && it.Status != string(ui.StatusWarn) {
				t.Fatalf("config_key status = %q, want warn on conflict", it.Status)
			}
		}
	})

	t.Run("ensure_baseline_only_not_reported_incomplete", func(t *testing.T) {
		var out bytes.Buffer
		e := newAuthInspectTestEngine(t, &out)
		if _, err := codex.NewCodexWriter(e.AgentHomes["codex"]).EnsureBaseline(config.BaselineOptions{TargetOS: "windows"}); err != nil {
			t.Fatalf("codex EnsureBaseline: %v", err)
		}
		cw := claude.NewClaudeWriter(e.AgentHomes["claude"])
		cw.StatePath = filepath.Join(e.AgentHomes["claude"], ".claude.json")
		if _, err := cw.EnsureBaseline(config.BaselineOptions{TargetOS: "windows", GitBashPath: `C:\Git\bin\bash.exe`}); err != nil {
			t.Fatalf("claude EnsureBaseline: %v", err)
		}

		sum, err := e.InspectDevice(context.Background())
		if err != nil {
			t.Fatalf("InspectDevice() error = %v", err)
		}
		var cfgItem *SummaryItem
		for i := range sum.CoreItems {
			if sum.CoreItems[i].Key == "config_key" {
				cfgItem = &sum.CoreItems[i]
			}
		}
		if cfgItem == nil || cfgItem.Status != string(ui.StatusMuted) {
			t.Fatalf("baseline-only config_key = %+v, want muted unconfigured (not incomplete)", cfgItem)
		}
	})
}
