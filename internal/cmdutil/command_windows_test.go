//go:build windows

package cmdutil

import (
	"context"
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

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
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
