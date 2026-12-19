//go:build windows

package cmdutil

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestPrepareCommandRepairsWindowsBaseEnv(t *testing.T) {
	dir := t.TempDir()
	fakeTool := filepath.Join(dir, "demo.cmd")
	if err := os.WriteFile(fakeTool, []byte("@echo hi\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd, err := PrepareCommandWithBaseEnv(
		context.Background(),
		"demo",
		[]string{"--version"},
		[]string{"SystemRoot=C:\\Windows"},
		[]string{"PATH=" + dir, "PATHEXT=.JS"},
	)
	if err != nil {
		t.Fatalf("PrepareCommandWithBaseEnv: %v", err)
	}
	if !strings.EqualFold(filepath.Base(cmd.Path), "cmd.exe") {
		t.Fatalf("expected cmd.exe wrapper for .cmd target, got %q", cmd.Path)
	}
	if cmd.SysProcAttr == nil || !strings.Contains(strings.ToLower(cmd.SysProcAttr.CmdLine), strings.ToLower(fakeTool)) {
		t.Fatalf("expected SysProcAttr.CmdLine referencing %q, got %+v", fakeTool, cmd.SysProcAttr)
	}
	pathVal, _ := LookupEnv(cmd.Env, "PATH")
	if !strings.Contains(strings.ToLower(pathVal), `c:\windows\system32`) {
		t.Fatalf("expected System32 repaired into PATH, got %q", pathVal)
	}
	extVal, _ := LookupEnv(cmd.Env, "PATHEXT")
	if !strings.Contains(extVal, ".CMD") || !strings.Contains(extVal, ".EXE") {
		t.Fatalf("expected PATHEXT repaired, got %q", extVal)
	}
}

func TestRunGracefullyDegradesWhenJobObjectUnavailable(t *testing.T) {
	origCreate := createJobObjectFn
	t.Cleanup(func() { createJobObjectFn = origCreate })
	createJobObjectFn = func() (windows.Handle, error) {
		return 0, errors.New("job object disabled")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd, err := PrepareCommand(ctx, "cmd.exe", []string{"/c", "echo", "ok"}, nil)
	if err != nil {
		t.Fatalf("PrepareCommand: %v", err)
	}
	out, err := CombinedOutput(cmd)
	if err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("expected ok output without job object, err=%v out=%q", err, out)
	}
}

func TestPrepareCommandExecutesBatchScriptsWithSpacesAndArgs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dir with spaces")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{".cmd", ".bat"} {
		script := filepath.Join(dir, "tool"+ext)
		if err := os.WriteFile(script, []byte("@echo off\r\necho ARGS:[%1] [%2]\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd, err := PrepareCommand(context.Background(), script, []string{"--registry=https://example.com", "hello world"}, nil)
		if err != nil {
			t.Fatalf("PrepareCommand(%s): %v", ext, err)
		}
		out, err := CombinedOutput(cmd)
		if err != nil {
			t.Fatalf("CombinedOutput(%s) failed: %v (%s)", ext, err, string(out))
		}
		got := string(out)
		if !strings.Contains(got, "--registry=https://example.com") || !strings.Contains(got, "hello world") {
			t.Fatalf("unexpected %s output: %q", ext, got)
		}
	}
}

func TestPrepareCommandHidesWindowOnlyInGUIWorker(t *testing.T) {
	dir := t.TempDir()
	cmdScript := filepath.Join(dir, "codex.cmd")
	if err := os.WriteFile(cmdScript, []byte("@echo ok\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Normal CLI mode (env unset): must NOT set CREATE_NO_WINDOW.
	t.Setenv("AGENT_ONBOARD_GUI_WORKER", "")
	exeCmdCLI, err := PrepareCommand(context.Background(), "cmd.exe", []string{"/c", "echo", "hi"}, nil)
	if err != nil {
		t.Fatalf("PrepareCommand(.exe, CLI): %v", err)
	}
	if exeCmdCLI.SysProcAttr != nil && exeCmdCLI.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW != 0 {
		t.Fatalf("normal CLI mode must not set CREATE_NO_WINDOW on .exe: %+v", exeCmdCLI.SysProcAttr)
	}
	batCmdCLI, err := PrepareCommand(context.Background(), cmdScript, []string{"--version"}, nil)
	if err != nil {
		t.Fatalf("PrepareCommand(.cmd, CLI): %v", err)
	}
	if batCmdCLI.SysProcAttr == nil || batCmdCLI.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW != 0 {
		t.Fatalf("normal CLI mode must not set CREATE_NO_WINDOW on .cmd: %+v", batCmdCLI.SysProcAttr)
	}

	// 2. GUI Worker mode (AGENT_ONBOARD_GUI_WORKER=1): MUST set CREATE_NO_WINDOW on both .exe and .cmd.
	t.Setenv("AGENT_ONBOARD_GUI_WORKER", "1")
	exeCmdGUI, err := PrepareCommand(context.Background(), "cmd.exe", []string{"/c", "echo", "hi"}, nil)
	if err != nil {
		t.Fatalf("PrepareCommand(.exe, GUI): %v", err)
	}
	if exeCmdGUI.SysProcAttr == nil || exeCmdGUI.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("GUI worker mode must set CREATE_NO_WINDOW on .exe: %+v", exeCmdGUI.SysProcAttr)
	}
	batCmdGUI, err := PrepareCommand(context.Background(), cmdScript, []string{"--version"}, nil)
	if err != nil {
		t.Fatalf("PrepareCommand(.cmd, GUI): %v", err)
	}
	if batCmdGUI.SysProcAttr == nil || batCmdGUI.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("GUI worker mode must set CREATE_NO_WINDOW on .cmd: %+v", batCmdGUI.SysProcAttr)
	}
	if !strings.Contains(strings.ToLower(batCmdGUI.SysProcAttr.CmdLine), strings.ToLower(cmdScript)) {
		t.Fatalf("GUI worker .cmd branch must preserve CmdLine, got %q", batCmdGUI.SysProcAttr.CmdLine)
	}
}

func TestPathHasExactDirRejectsSubdirSubstringMatch(t *testing.T) {
	if pathHasExactDir(`C:\Windows\System32\Wbem;C:\Windows\System32\OpenSSH`, `C:\Windows\System32`) {
		t.Fatal("pathHasExactDir must not treat System32\\Wbem as System32")
	}
	if !pathHasExactDir(`"C:\Windows\System32\";C:\Tools`, `C:\Windows\System32`) {
		t.Fatal("pathHasExactDir should match quoted System32 with trailing backslash")
	}
}

func TestPrepareCommandRejectsDisallowedBatchArgs(t *testing.T) {
	dir := t.TempDir()
	for _, ext := range []string{".cmd", ".bat"} {
		script := filepath.Join(dir, "tool"+ext)
		if err := os.WriteFile(script, []byte("@echo ok\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		badArgs := []struct {
			name string
			arg  string
		}{
			{"cr", "a\rb"},
			{"lf", "a\nb"},
			{"nul", "a\x00b"},
			{"quote", `foo" & calc`},
			{"percent", `%COMSPEC%`},
		}
		for _, tc := range badArgs {
			t.Run(ext+"_"+tc.name, func(t *testing.T) {
				if cmd, err := PrepareCommand(context.Background(), script, []string{tc.arg}, nil); err == nil {
					t.Fatalf("expected PrepareCommand(%s, %q) to reject disallowed arg, got cmd=%+v", ext, tc.arg, cmd)
				}
			})
		}
	}
}

func TestQuotePowerShellLiteralRoundTripWindows(t *testing.T) {
	psExe := ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	cases := []string{
		`C:\O'Brien\app`,
		"C:\\O\u2018\u2019\u201a\u201bBrien\\app",
		"a\u2019'b",
		"a'\u2019b",
		"\u2019'; Write-Output PWNED; '",
		"'\u2018\u2019\u201a\u201b; $(Write-Output PWNED); \u201b\u201a\u2019\u2018'",
	}
	for _, tc := range cases {
		script := "[Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes(" + QuotePowerShellLiteral(tc) + "))"
		cmd, err := PrepareCommand(context.Background(), psExe, []string{"-NoProfile", "-NonInteractive", "-Command", script}, nil)
		if err != nil {
			t.Fatalf("PrepareCommand(%q): %v", tc, err)
		}
		out, err := Output(cmd)
		if err != nil {
			t.Fatalf("PowerShell failed for %q: %v", tc, err)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
		if err != nil {
			t.Fatalf("invalid base64 for %q: %q (%v)", tc, string(out), err)
		}
		if got := string(raw); got != tc {
			t.Fatalf("PowerShell round-trip mismatch: got %q, want %q", got, tc)
		}
	}
}
