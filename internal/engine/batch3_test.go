package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestBatch3NonTTYConfigureFastFail(t *testing.T) {
	t.Setenv("AGENT_ONBOARD_API_KEY", "")
	t.Setenv("AGENT_ONBOARD_BASE_URL", "")
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
		e.UI = p
		e.SetAgentHome("codex", t.TempDir())
	})
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex"}); err == nil {
		t.Fatal("expected non-TTY RunConfigure without BaseURL to fail fast")
	}
	if err := eng.RunConfigure(context.Background(), ConfigureOptions{Agent: "codex", BaseURL: "https://api.example.com/v1"}); err == nil {
		t.Fatal("expected non-TTY RunConfigure without APIKey to fail fast")
	}
}

func TestBatch3DoctorJSONIncludesAgentNetworkFields(t *testing.T) {
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mirrorSrv.Close()

	eng := newNetworkTestEngine(t)
	eng.HTTPClient = mirrorSrv.Client()
	eng.DetectOpts.MirrorCheckURL = mirrorSrv.URL
	eng.DetectOpts.HTTPClient = mirrorSrv.Client()
	if _, err := eng.ConfigureAgentNetwork(context.Background(), "claude", config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://alice:supersecret99@127.0.0.1:7897",
	}); err != nil {
		t.Fatalf("ConfigureAgentNetwork failed: %v", err)
	}
	var out, errOut bytes.Buffer
	p := ui.NewPrinter(strings.NewReader(""), &out, &errOut)
	p.IsTTYFunc = func() bool { return false }
	eng.UI = p

	if _, err := eng.RunDoctorWithOptions(context.Background(), DoctorOptions{JSON: true}); err != nil {
		t.Fatalf("RunDoctorWithOptions(JSON): %v", err)
	}
	raw := out.String()
	if strings.Contains(raw, "supersecret99") {
		t.Fatalf("doctor --json leaked proxy password:\n%s", raw)
	}
	var env struct {
		Report detect.Report `json:"report"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("unmarshal doctor json: %v\n%s", err, raw)
	}
	claudeRep, ok := env.Report.Agents["claude"]
	if !ok {
		t.Fatalf("missing claude in report.agents: %+v", env.Report.Agents)
	}
	if claudeRep.NetworkMode != "proxy" || !strings.Contains(claudeRep.ProxyURL, "127.0.0.1:7897") {
		t.Fatalf("unexpected claude network fields in doctor.json: %+v", claudeRep)
	}
}

func TestBatch3FormatRegistryConflictsMultilineAndHKLM(t *testing.T) {
	items := []RegistryConflictItem{
		{Scope: "HKCU", Name: "OPENAI_API_KEY", DeleteCmd: `reg delete "HKCU\Environment" /v OPENAI_API_KEY /f`},
		{Scope: "HKLM", Name: "OPENAI_BASE_URL", DeleteCmd: `reg delete "HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment" /v OPENAI_BASE_URL /f`},
	}
	names, cmds, adminHint := formatRegistryConflicts(items)
	if !strings.Contains(names, `HKCU\OPENAI_API_KEY`) || !strings.Contains(names, `HKLM\OPENAI_BASE_URL`) {
		t.Fatalf("unexpected names: %q", names)
	}
	if strings.Contains(cmds, " ; ") {
		t.Fatalf("cmds must not join with CMD-incompatible ' ; ': %q", cmds)
	}
	if !strings.Contains(cmds, "\n  ") {
		t.Fatalf("expected multiline indented reg delete commands, got: %q", cmds)
	}
	if adminHint == "" {
		t.Fatal("expected HKLM admin hint when HKLM conflict is present")
	}
}

func TestBatch3DiagnoseAgentNetworkModeOverride(t *testing.T) {
	eng := newNetworkTestEngine(t)
	if _, err := eng.ConfigureAgentNetwork(context.Background(), "claude", config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://127.0.0.1:17897",
	}); err != nil {
		t.Fatalf("ConfigureAgentNetwork: %v", err)
	}

	origProbe := networkProbeFn
	origSniff := networkSniffFn
	t.Cleanup(func() {
		networkProbeFn = origProbe
		networkSniffFn = origSniff
	})
	networkSniffFn = func(context.Context, string, []int) []netutil.LocalProxyCandidate { return nil }

	var mu sync.Mutex
	var seenProxies []netutil.ProxyConfig
	networkProbeFn = func(_ context.Context, targetURL string, proxy netutil.ProxyConfig, _ bool) netutil.EndpointProbeResult {
		if strings.Contains(targetURL, "cdn-cgi/trace") {
			mu.Lock()
			seenProxies = append(seenProxies, proxy)
			mu.Unlock()
		}
		return netutil.EndpointProbeResult{URL: targetURL, Reachable: true, ExitLoc: "US", LatencyMs: 12}
	}

	// Unsaved override to direct must bypass saved proxy on disk.
	if _, err := eng.DiagnoseAgentNetworkWithOptions(context.Background(), "claude", "direct", ""); err != nil {
		t.Fatalf("DiagnoseAgentNetworkWithOptions(direct): %v", err)
	}
	mu.Lock()
	gotProxies := append([]netutil.ProxyConfig(nil), seenProxies...)
	mu.Unlock()
	if len(gotProxies) != 2 {
		t.Fatalf("expected 2 cdn-cgi/trace probes, got %d (%+v)", len(gotProxies), gotProxies)
	}
	for i, p := range gotProxies {
		if p.Mode != netutil.ProxyModeDirect {
			t.Fatalf("probe[%d]: expected direct proxy on mode=direct, got %+v", i, p)
		}
	}

	// Unsaved override to proxy with empty URL must fail cleanly.
	if _, err := eng.DiagnoseAgentNetworkWithOptions(context.Background(), "claude", "proxy", ""); err == nil {
		t.Fatal("expected error when mode=proxy with empty proxy URL")
	}

	// Verify ConfigureAgentNetwork warnings no longer carry duplicate "提示：" / "Note: " prefix.
	res, err := eng.ConfigureAgentNetwork(context.Background(), "codex", config.NetworkOptions{Mode: config.NetworkModeDirect})
	if err != nil {
		t.Fatalf("ConfigureAgentNetwork(codex direct): %v", err)
	}
	for _, w := range res.Warnings {
		if strings.HasPrefix(w, "提示：") || strings.HasPrefix(w, "Note: ") {
			t.Fatalf("warning must not carry redundant prefix: %q", w)
		}
	}
}

func TestBatch3MenuQuitSupportsQ(t *testing.T) {
	for _, input := range []string{"q\n", "Q\n", "quit\n"} {
		var out, errOut bytes.Buffer
		p := ui.NewPrinter(strings.NewReader(input), &out, &errOut)
		p.IsTTYFunc = func() bool { return true }
		eng := testEngineBuilder(t, func(e *Engine) {
			e.Version = "0.2.0-test"
			e.UI = p
		})
		if err := eng.runModularMenu(context.Background()); err != nil {
			t.Fatalf("runModularMenu(%q) returned error: %v", input, err)
		}
	}
}

func TestBatch3UpdateCLIFutureSchemaNotSwallowed(t *testing.T) {
	eng := testEngineBuilder(t, func(e *Engine) {
		e.Version = "0.2.0-test"
	})
	if err := os.MkdirAll(eng.AppHome, 0o755); err != nil {
		t.Fatal(err)
	}
	futureJSON := `{"schema_version": 999, "version": "9.9.9"}`
	if err := os.WriteFile(filepath.Join(eng.AppHome, "state.json"), []byte(futureJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := eng.updateInstalledCLIsWithClient(context.Background(), http.DefaultClient, netutil.ProxyConfig{Mode: netutil.ProxyModeDirect}, false)
	if !errors.Is(err, state.ErrFutureSchemaVersion) {
		t.Fatalf("expected ErrFutureSchemaVersion when checkOnly=false, got %v", err)
	}
}
