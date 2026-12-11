package engine

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
