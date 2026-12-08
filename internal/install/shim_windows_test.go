//go:build windows

package install

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func buildStubNodeExe(t *testing.T, outPath string) {
	t.Helper()
	srcDir := t.TempDir()
	srcPath := filepath.Join(srcDir, "main.go")
	src := `package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	arg1Exists := false
	if len(os.Args) > 1 {
		if info, err := os.Stat(os.Args[1]); err == nil && !info.IsDir() {
			arg1Exists = true
		}
	}
	fmt.Printf("STUB_NODE_OK arg1_exists=%v args=%s\n", arg1Exists, strings.Join(os.Args[2:], "|"))
	for _, a := range os.Args[2:] {
		if a == "--fail42" {
			os.Exit(42)
		}
	}
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", outPath, srcPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build stub node.exe: %v\n%s", err, string(out))
	}
}

func TestPinNpmCmdExecutionSpecialPathCodepagesAndExitCode(t *testing.T) {
	// Isolated temp dir containing CJK, ')', '!OS!', '&', '^', and '100%'.
	appHome := filepath.Join(t.TempDir(), "测试)dir!OS!1 & a^b 100%")
	nodeDir := filepath.Join(appHome, "node")
	npmDir := filepath.Join(appHome, "npm-global")
	jsPath := filepath.Join(npmDir, "node_modules", "@vendor", "agent-cli", "bin", "agent.js")

	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(jsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsPath, []byte("// fake agent.js\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	buildStubNodeExe(t, filepath.Join(nodeDir, "node.exe"))

	cmdPath := filepath.Join(npmDir, "agent.cmd")
	npmShim := strings.Join([]string{
		"@ECHO off",
		"GOTO start",
		":find_dp0",
		"SET dp0=%~dp0",
		"EXIT /b",
		":start",
		"SETLOCAL",
		"CALL :find_dp0",
		"",
		`IF EXIST "%dp0%\node.exe" (`,
		`  SET "_prog=%dp0%\node.exe"`,
		`) ELSE (`,
		`  SET "_prog=node"`,
		`  SET PATHEXT=%PATHEXT:;.JS;=;%`,
		`)`,
		"",
		`endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\node_modules\@vendor\agent-cli\bin\agent.js" %*`,
		"",
	}, "\r\n")
	if err := os.WriteFile(cmdPath, []byte(npmShim), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := PinNpmCmdToManagedNode(cmdPath, nodeDir); err != nil {
		t.Fatalf("PinNpmCmdToManagedNode: %v", err)
	}

	cmdExe := resolveSystemExe("cmd.exe")
	runCmd := func(t *testing.T, vFlag, inner string, extraEnv ...string) (string, int) {
		t.Helper()
		cmd := exec.Command(cmdExe)
		cmd.Dir = npmDir
		cmd.Env = append(os.Environ(), extraEnv...)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags: windows.CREATE_NO_WINDOW,
			CmdLine:       fmt.Sprintf(`"%s" /d %s /s /c "%s"`, cmdExe, vFlag, inner),
		}
		out, err := cmd.CombinedOutput()
		if err == nil {
			return string(out), 0
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return string(out), exitErr.ExitCode()
		}
		t.Fatalf("unexpected exec error: %v (output=%q)", err, string(out))
		return "", -1
	}

	for _, cp := range []string{"936", "65001"} {
		for _, vFlag := range []string{"/v:off", "/v:on"} {
			name := fmt.Sprintf("CP%s_%s", cp, strings.TrimPrefix(vFlag, "/"))
			t.Run(name, func(t *testing.T) {
				// 1. Normal invocation with special characters in arguments.
				out, code := runCmd(t, vFlag, fmt.Sprintf(`chcp %s >nul & agent.cmd --version "hello ) & world"`, cp))
				if code != 0 {
					t.Fatalf("expected exit 0, got %d; out=%q", code, out)
				}
				if !strings.Contains(out, "STUB_NODE_OK arg1_exists=true") {
					t.Fatalf("expected managed stub node to find agent.js, got %q", out)
				}
				if !strings.Contains(out, "hello ) & world") {
					t.Fatalf("expected quoted special-char arg preserved, got %q", out)
				}

				// 2. Non-zero exit code (42) under poisoned ERRORLEVEL=0 env var (direct invocation).
				out42, code42 := runCmd(t, vFlag, fmt.Sprintf(`chcp %s >nul & agent.cmd --fail42`, cp), "ERRORLEVEL=0")
				if code42 != 42 {
					t.Fatalf("direct poisoned ERRORLEVEL=0: expected exit 42, got %d; out=%q", code42, out42)
				}

				// 3. CALL invocation under poisoned ERRORLEVEL=0 must also preserve exit 42 and leak zero vars.
				callOut, callCode := runCmd(
					t,
					vFlag,
					fmt.Sprintf(`chcp %s >nul & call agent.cmd --fail42 & set _rc=%%ERRORLEVEL%% & if defined dp0 (echo LEAK_DP0=YES) else (echo LEAK_DP0=NO) & if defined _prog (echo LEAK_PROG=YES) else (echo LEAK_PROG=NO)`, cp),
					"ERRORLEVEL=0",
				)
				if !strings.Contains(callOut, "LEAK_DP0=NO") || !strings.Contains(callOut, "LEAK_PROG=NO") {
					t.Fatalf("agent.cmd leaked local variables (code=%d): %q", callCode, callOut)
				}
				// Verify CALL itself returns exact 42 when last command in caller.
				_, callExit42 := runCmd(t, vFlag, fmt.Sprintf(`chcp %s >nul & call agent.cmd --fail42`, cp), "ERRORLEVEL=0")
				if callExit42 != 42 {
					t.Fatalf("call poisoned ERRORLEVEL=0: expected exit 42, got %d", callExit42)
				}
			})
		}
	}
}
