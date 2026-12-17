package detect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/netutil"
)

func TestRegistryEnvConflictsCheckItemAndZeroSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	origFn := readRegistryEnvConflictsFn
	simulatedSecret := "sk-simulated-registry-secret-never-emit"
	readRegistryEnvConflictsFn = func() []RegistryEnvConflict {
		_ = simulatedSecret // ensure only scope + name are ever returned
		return []RegistryEnvConflict{
			{Scope: "HKCU", Name: "ANTHROPIC_BASE_URL"},
			{Scope: "HKCU", Name: "OPENAI_API_KEY"},
			{Scope: "HKLM", Name: "ANTHROPIC_AUTH_TOKEN"},
		}
	}
	t.Cleanup(func() { readRegistryEnvConflictsFn = origFn })

	rep := RunHost(context.Background(), Options{
		AppHome:        t.TempDir(),
		TargetHome:     t.TempDir(),
		MirrorCheckURL: srv.URL,
		HTTPClient:     srv.Client(),
		OSOverride:     &OSInfo{GOOS: "windows", GOARCH: "amd64", Display: "Windows 11", Supported: true},
		ProxyOverride:  &netutil.ProxyConfig{Mode: netutil.ProxyModeDirect},
		FreeDiskFn:     func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil },
		LookToolFn:     func(context.Context, string, []string, string) (string, string, bool) { return "node", "v22.0.0", true },
		ExePathFn:      func() (string, error) { return "", nil },
	})

	if len(rep.EnvAudit.RegistryEnvConflicts) != 3 {
		t.Fatalf("RegistryEnvConflicts = %+v, want 3 entries", rep.EnvAudit.RegistryEnvConflicts)
	}
	var found *CheckItem
	for i := range rep.Items {
		if rep.Items[i].ID == CheckIDRegistryEnvConflict {
			found = &rep.Items[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected CheckItem %q in report items: %+v", CheckIDRegistryEnvConflict, rep.Items)
	}
	if found.Status != StatusWarn || found.Blocking {
		t.Fatalf("got status=%q blocking=%v, want warn/non-blocking", found.Status, found.Blocking)
	}
	for _, want := range []string{`HKCU\ANTHROPIC_BASE_URL`, `HKCU\OPENAI_API_KEY`, `HKLM\ANTHROPIC_AUTH_TOKEN`} {
		if !strings.Contains(found.Detail, want) {
			t.Fatalf("Detail missing %q: %s", want, found.Detail)
		}
	}
	for _, wantCmd := range []string{
		`reg delete "HKCU\Environment" /v ANTHROPIC_BASE_URL /f`,
		`reg delete "HKCU\Environment" /v OPENAI_API_KEY /f`,
		`reg delete "HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment" /v ANTHROPIC_AUTH_TOKEN /f`,
	} {
		if !strings.Contains(found.Fix, wantCmd) {
			t.Fatalf("Fix missing command %q: %s", wantCmd, found.Fix)
		}
	}

	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("json.Marshal(rep) error = %v", err)
	}
	if strings.Contains(string(raw), simulatedSecret) {
		t.Fatalf("report JSON leaked secret: %s", string(raw))
	}
}

func TestConflictRegistryEnvVarsIncludesAntigravity(t *testing.T) {
	for _, want := range []string{
		"GEMINI_API_KEY",
		"GOOGLE_GEMINI_BASE_URL",
		"AGY_LLM_GATEWAY_URL",
		"AGY_LLM_GATEWAY_API_KEY",
		"AGY_LLM_GATEWAY_WIRE_PROTOCOL",
		"AGY_LLM_GATEWAY_MODELS",
		"AGY_LLM_GATEWAY_HEADERS",
		"AGY_LLM_GATEWAY_CA_CERT",
	} {
		if !slices.Contains(conflictRegistryEnvVars, want) {
			t.Fatalf("conflictRegistryEnvVars missing %q: %v", want, conflictRegistryEnvVars)
		}
	}
}
