//go:build !windows

package launch

import (
	"strings"
	"testing"
)

func TestDarwinTerminalCommandFormatting(t *testing.T) {
	darwinNoDir := formatDarwinTerminalCommand(WorkspaceLaunchRequest{Args: []string{"login"}}, "/opt/bin/codex")
	if strings.Contains(darwinNoDir, "cd ''") || strings.Contains(darwinNoDir, "cd ") {
		t.Fatalf("empty WorkspaceDir must not emit cd command: %s", darwinNoDir)
	}
	darwinCmd := formatDarwinTerminalCommand(WorkspaceLaunchRequest{
		WorkspaceDir: "/Users/me/AI Workspace",
		ExtraPaths:   []string{"/opt/bin"},
		UnsetEnv:     []string{"OPENAI_API_KEY"},
		ExtraEnv:     map[string]string{"HTTPS_PROXY": "http://127.0.0.1:7897"},
		Args:         []string{"login", "--device-auth"},
	}, "/opt/bin/codex")
	for _, want := range []string{
		`export PATH='/opt/bin':"$PATH"`,
		`unset OPENAI_API_KEY`,
		`export HTTPS_PROXY='http://127.0.0.1:7897'`,
		`cd '/Users/me/AI Workspace'`,
		`'/opt/bin/codex' 'login' '--device-auth'`,
	} {
		if !strings.Contains(darwinCmd, want) {
			t.Fatalf("darwin command missing %q: %s", want, darwinCmd)
		}
	}
}
