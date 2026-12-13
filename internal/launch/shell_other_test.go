//go:build !windows

package launch

import (
	"errors"
	"strings"
	"testing"
)

func TestDarwinTerminalCommandFormatting(t *testing.T) {
	darwinNoDir, err := formatDarwinTerminalCommand(WorkspaceLaunchRequest{Args: []string{"login"}}, "/opt/bin/codex")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(darwinNoDir, "cd ''") || strings.Contains(darwinNoDir, "cd ") {
		t.Fatalf("empty WorkspaceDir must not emit cd command: %s", darwinNoDir)
	}
	darwinCmd, err := formatDarwinTerminalCommand(WorkspaceLaunchRequest{
		WorkspaceDir: "/Users/me/AI Workspace",
		ExtraPaths:   []string{"/opt/bin"},
		UnsetEnv:     []string{"OPENAI_API_KEY"},
		ExtraEnv:     map[string]string{"HTTPS_PROXY": "http://127.0.0.1:7897"},
		Args:         []string{"login", "--device-auth"},
	}, "/opt/bin/codex")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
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

func TestDarwinTerminalCommandRejectsInvalidEnvAndControlChars(t *testing.T) {
	cases := []struct {
		name      string
		req       WorkspaceLaunchRequest
		targetBin string
	}{
		{name: "bad_unset_hyphen", req: WorkspaceLaunchRequest{UnsetEnv: []string{"BAD-NAME"}}, targetBin: "/opt/bin/codex"},
		{name: "bad_unset_injection", req: WorkspaceLaunchRequest{UnsetEnv: []string{"FOO;rm -rf /"}}, targetBin: "/opt/bin/codex"},
		{name: "bad_extra_env_digit", req: WorkspaceLaunchRequest{ExtraEnv: map[string]string{"1BAD": "val"}}, targetBin: "/opt/bin/codex"},
		{name: "newline_in_target_bin", req: WorkspaceLaunchRequest{}, targetBin: "/opt/bin/codex\nid"},
		{name: "cr_in_workspace_dir", req: WorkspaceLaunchRequest{WorkspaceDir: "/tmp/a\rb"}, targetBin: "/opt/bin/codex"},
		{name: "nul_in_arg", req: WorkspaceLaunchRequest{Args: []string{"ok", "bad\x00arg"}}, targetBin: "/opt/bin/codex"},
		{name: "newline_in_env_val", req: WorkspaceLaunchRequest{ExtraEnv: map[string]string{"FOO": "a\nb"}}, targetBin: "/opt/bin/codex"},
		{name: "newline_in_extra_path", req: WorkspaceLaunchRequest{ExtraPaths: []string{"/opt/bin\n/evil"}}, targetBin: "/opt/bin/codex"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := formatDarwinTerminalCommand(tc.req, tc.targetBin); err == nil {
				t.Fatalf("expected error for %s, got command %q", tc.name, got)
			}
		})
	}
}

func TestMapDarwinOsascriptError(t *testing.T) {
	if err := mapDarwinOsascriptError(nil, nil); err != nil {
		t.Fatalf("expected nil for nil err, got %v", err)
	}
	permErr := mapDarwinOsascriptError(
		errors.New("exit status 1"),
		[]byte(`29:66: execution error: Not authorized to send Apple events to Terminal. (-1743)`),
	)
	if permErr == nil || !strings.Contains(permErr.Error(), "-1743") {
		t.Fatalf("expected -1743 automation guidance error, got %v", permErr)
	}
	otherErr := mapDarwinOsascriptError(errors.New("exit status 1"), []byte("syntax error"))
	if otherErr == nil || !strings.Contains(otherErr.Error(), "syntax error") {
		t.Fatalf("expected output preserved for non-1743 error, got %v", otherErr)
	}
}
