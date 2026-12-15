//go:build !windows

package launch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/ui"
	"golang.org/x/sys/unix"
)

func TestDarwinTerminalCommandFormatting(t *testing.T) {
	darwinNoDir, _, err := formatDarwinTerminalCommand(WorkspaceLaunchRequest{Args: []string{"login"}}, "/opt/bin/codex", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(darwinNoDir, "cd ''") || strings.Contains(darwinNoDir, "cd ") {
		t.Fatalf("empty WorkspaceDir must not emit cd command: %s", darwinNoDir)
	}
	darwinCmd, payload, err := formatDarwinTerminalCommand(WorkspaceLaunchRequest{
		WorkspaceDir: "/Users/me/AI Workspace",
		ExtraPaths:   []string{"/opt/bin"},
		UnsetEnv:     []string{"OPENAI_API_KEY"},
		ExtraEnv:     map[string]string{"HTTPS_PROXY": "http://127.0.0.1:7897"},
		Args:         []string{"login", "--device-auth"},
	}, "/opt/bin/codex", "/tmp/example")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(darwinCmd, "127.0.0.1") || payload != "http://127.0.0.1:7897\n" {
		t.Fatal("proxy value should travel through the pipe only")
	}
	for _, want := range []string{
		`export PATH='/opt/bin':"$PATH"`,
		`unset OPENAI_API_KEY`,
		`IFS= read -r HTTPS_PROXY`,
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
			if got, _, err := formatDarwinTerminalCommand(tc.req, tc.targetBin, "/tmp/example"); err == nil {
				t.Fatalf("expected error for %s, got command %q", tc.name, got)
			}
		})
	}
}

func TestDarwinTerminalEnvPipe(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "launch env")
	if err := unix.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	const key = `fake-secret-'$()\value`
	const proxy = "https://user:fake-password@localhost:8080"
	req := WorkspaceLaunchRequest{
		ExtraEnv: map[string]string{"GEMINI_API_KEY": key, "HTTPS_PROXY": proxy},
		Args:     []string{"-c", `printf '%s\n%s' "$GEMINI_API_KEY" "$HTTPS_PROXY"`},
	}
	command, payload, err := formatDarwinTerminalCommand(req, "/bin/sh", pipe)
	if err != nil || strings.Contains(command, "fake-secret") || strings.Contains(command, "fake-password") {
		t.Fatalf("expected credential-free command: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	child.Env = []string{"PATH=/usr/bin:/bin"}
	var output strings.Builder
	child.Stdout = &output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	sendErr := sendDarwinEnv(ctx, pipe, payload)
	if err := child.Wait(); err != nil || sendErr != nil || output.String() != key+"\n"+proxy {
		t.Fatalf("terminal transfer failed: send=%v child=%v", sendErr, err)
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

func TestRunForegroundWorkspaceEnvDirSignalAndExitCode(t *testing.T) {
	wsDir := t.TempDir()
	homeDir := t.TempDir()
	const secret = "fake-antigravity-token-7b"

	// 1. Success: inherits controlled WorkspaceDir and in-memory MergedEnv without writing shell RC files.
	var stdout, stderr bytes.Buffer
	err := runForegroundWorkspace(WorkspaceLaunchRequest{
		BinaryName:   "agy",
		WorkspaceDir: wsDir,
		Args:         []string{"-c", `printf '%s|%s' "$PWD" "$GEMINI_API_KEY"`},
		MergedEnv: []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + homeDir,
			"GEMINI_API_KEY=" + secret,
		},
	}, "/bin/sh", strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("runForegroundWorkspace success case failed: %v (stderr=%s)", err, stderr.String())
	}
	resolvedWS, _ := filepath.EvalSymlinks(wsDir)
	if resolvedWS == "" {
		resolvedWS = wsDir
	}
	wantOut := resolvedWS + "|" + secret
	if stdout.String() != wantOut && stdout.String() != wsDir+"|"+secret {
		t.Fatalf("foreground output = %q, want %q", stdout.String(), wantOut)
	}
	if entries, rErr := os.ReadDir(homeDir); rErr != nil || len(entries) != 0 {
		t.Fatalf("foreground launch must not write shell config files in HOME, entries=%v err=%v", entries, rErr)
	}

	// 2. Non-zero exit code is preserved via ui.UserError.ExitCode.
	err = runForegroundWorkspace(WorkspaceLaunchRequest{
		BinaryName:   "codex",
		WorkspaceDir: wsDir,
		Args:         []string{"-c", "exit 7"},
		MergedEnv:    []string{"PATH=/usr/bin:/bin"},
	}, "/bin/sh", strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	var ue *ui.UserError
	if !errors.As(err, &ue) || ue.ExitCode != 7 {
		t.Fatalf("expected UserError with ExitCode 7, got %v", err)
	}

	// 3. Signal termination (SIGINT) reports standard POSIX exit code 130 (128 + SIGINT).
	err = runForegroundWorkspace(WorkspaceLaunchRequest{
		BinaryName:   "codex",
		WorkspaceDir: wsDir,
		Args:         []string{"-c", "kill -INT $$"},
		MergedEnv:    []string{"PATH=/usr/bin:/bin"},
	}, "/bin/sh", strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	ue = nil
	if !errors.As(err, &ue) || ue.ExitCode != 130 {
		t.Fatalf("expected UserError with ExitCode 130 on SIGINT, got %v", err)
	}
	if ui.HasForegroundChild() {
		t.Fatal("foreground child counter must return to zero after exit")
	}

	// 4. Bare binary name resolves via req.MergedEnv PATH (not only parent process PATH).
	binDir := t.TempDir()
	toolPath := filepath.Join(binDir, "ao-fake-cli")
	if err := os.WriteFile(toolPath, []byte("#!/bin/sh\nprintf 'managed-ok'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	err = runForegroundWorkspace(WorkspaceLaunchRequest{
		BinaryName:   "ao-fake-cli",
		WorkspaceDir: wsDir,
		MergedEnv:    []string{"PATH=" + binDir + ":/usr/bin:/bin"},
	}, "ao-fake-cli", strings.NewReader(""), &stdout, &bytes.Buffer{})
	if err != nil || stdout.String() != "managed-ok" {
		t.Fatalf("expected bare binary resolved from MergedEnv PATH, got out=%q err=%v", stdout.String(), err)
	}

	// 5. RequireNewWindow fails fast on non-macOS instead of blocking synchronously.
	if runtime.GOOS != "darwin" {
		if err := defaultLaunchWorkspace(WorkspaceLaunchRequest{
			BinaryName:       "codex",
			BinaryPath:       "/bin/sh",
			RequireNewWindow: true,
		}); err == nil {
			t.Fatal("expected RequireNewWindow=true to fail fast on non-macOS/non-Windows")
		}
	}
}
