//go:build windows

package engine

import (
	"strings"
	"testing"
)

func TestExpandWindowsEnvVarsInBuildWorkspaceEnv(t *testing.T) {
	t.Setenv("AO_TEST_ROOT", `C:\Users\TestUser`)
	got := expandWindowsEnvVars(`%AO_TEST_ROOT%\AppData\Local\agent-onboard\bin`)
	want := `C:\Users\TestUser\AppData\Local\agent-onboard\bin`
	if got != want {
		t.Fatalf("expandWindowsEnvVars = %q, want %q", got, want)
	}
	// Literal single '%' or unknown var stays intact.
	if same := expandWindowsEnvVars(`C:\Users\100%dev\bin`); same != `C:\Users\100%dev\bin` {
		t.Fatalf("literal percent mangled: %q", same)
	}
	if !strings.Contains(expandWindowsEnvVars(`%AO_TEST_ROOT%\node`), `TestUser\node`) {
		t.Fatal("expected expanded path")
	}
}
