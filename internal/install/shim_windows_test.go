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
	nodeDir := RuntimeDir(appHome, "node")
	npmDir := ManagedInstallDir(appHome, "agents/codex/npm")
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
		// Strip ambient dp0/_prog inherited when tests are launched from a Windows npm .cmd shim.
		baseEnv := os.Environ()
		filtered := make([]string, 0, len(baseEnv)+len(extraEnv))
		for _, kv := range baseEnv {
			k, _, _ := strings.Cut(kv, "=")
			if strings.EqualFold(k, "dp0") || strings.EqualFold(k, "_prog") {
				continue
			}
			filtered = append(filtered, kv)
		}
		cmd.Env = append(filtered, extraEnv...)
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

				out42, code42 := runCmd(t, vFlag, fmt.Sprintf(`chcp %s >nul & agent.cmd --fail42`, cp), "ERRORLEVEL=0")
				if code42 != 42 {
					t.Fatalf("direct poisoned ERRORLEVEL=0: expected exit 42, got %d; out=%q", code42, out42)
				}

				callOut, callCode := runCmd(
					t,
					vFlag,
					fmt.Sprintf(`chcp %s >nul & call agent.cmd --fail42 & set _rc=%%ERRORLEVEL%% & if defined dp0 (echo LEAK_DP0=YES) else (echo LEAK_DP0=NO) & if defined _prog (echo LEAK_PROG=YES) else (echo LEAK_PROG=NO)`, cp),
					"ERRORLEVEL=0",
				)
				if !strings.Contains(callOut, "LEAK_DP0=NO") || !strings.Contains(callOut, "LEAK_PROG=NO") {
					t.Fatalf("agent.cmd leaked local variables (code=%d): %q", callCode, callOut)
				}
				_, callExit42 := runCmd(t, vFlag, fmt.Sprintf(`chcp %s >nul & call agent.cmd --fail42`, cp), "ERRORLEVEL=0")
				if callExit42 != 42 {
					t.Fatalf("call poisoned ERRORLEVEL=0: expected exit 42, got %d", callExit42)
				}
			})
		}
	}
}

func TestPinNpmShToManagedNodeAndRebindIgnoresBinaries(t *testing.T) {
	appHome := t.TempDir()
	nodeDir := RuntimeDir(appHome, "node")
	npmDir := ManagedInstallDir(appHome, "agents/codex-cli/npm")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(npmDir, 0o755); err != nil {
		t.Fatal(err)
	}

	shPath := filepath.Join(npmDir, "codex")
	origSh := strings.Join([]string{
		"#!/bin/sh",
		`basedir=$(dirname "$(echo "$0" | sed -e 's,\\,/,g')")`,
		"",
		"case `uname` in",
		"    *CYGWIN*|*MINGW*|*MSYS*)",
		"        if command -v cygpath > /dev/null 2>&1; then",
		"            basedir=`cygpath -w \"$basedir\"`",
		"        fi",
		"    ;;",
		"esac",
		"",
		`if [ -x "$basedir/node" ]; then`,
		`  exec "$basedir/node"  "$basedir/node_modules/@openai/codex/bin/codex.js" "$@"`,
		"else ",
		`  exec node  "$basedir/node_modules/@openai/codex/bin/codex.js" "$@"`,
		"fi",
		"",
	}, "\n")
	if err := os.WriteFile(shPath, []byte(origSh), 0o755); err != nil {
		t.Fatal(err)
	}

	// Extensionless native binary must never be modified.
	binPath := filepath.Join(npmDir, "nativebin")
	origBin := []byte{'M', 'Z', 0x90, 0x00, 0x03, 0x00, '!', '#', '/', 'b', 'i', 'n', '/', 's', 'h'}
	if err := os.WriteFile(binPath, origBin, 0o755); err != nil {
		t.Fatal(err)
	}

	// Non-npm shell script without node_modules/ must never be modified.
	otherShPath := filepath.Join(npmDir, "customtool")
	origOtherSh := "#!/bin/sh\necho custom\n"
	if err := os.WriteFile(otherShPath, []byte(origOtherSh), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := RebindAllManagedNpmShims(appHome, nodeDir); err != nil {
		t.Fatalf("RebindAllManagedNpmShims: %v", err)
	}

	gotShBytes, err := os.ReadFile(shPath)
	if err != nil {
		t.Fatal(err)
	}
	gotSh := string(gotShBytes)
	wantNode := filepath.ToSlash(filepath.Join(filepath.Clean(nodeDir), "node.exe"))
	if !strings.Contains(gotSh, managedNodeShShimMarker) {
		t.Fatalf("expected managed node marker in sh shim, got:\n%s", gotSh)
	}
	if !strings.Contains(gotSh, wantNode) {
		t.Fatalf("expected managed node path %q in sh shim, got:\n%s", wantNode, gotSh)
	}
	if !strings.Contains(gotSh, `exec "$_managed_node"  "$basedir/node_modules/@openai/codex/bin/codex.js" "$@"`) {
		t.Fatalf("expected _managed_node exec line in sh shim, got:\n%s", gotSh)
	}

	// Idempotent second pass.
	if err := PinNpmShToManagedNode(shPath, nodeDir); err != nil {
		t.Fatalf("second PinNpmShToManagedNode: %v", err)
	}
	gotShBytes2, err := os.ReadFile(shPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotShBytes2) != gotSh {
		t.Fatalf("PinNpmShToManagedNode is not idempotent")
	}

	// Native binary and non-npm sh script must remain byte-for-byte identical.
	gotBin, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBin) != string(origBin) {
		t.Fatalf("native binary was unexpectedly modified")
	}
	gotOtherSh, err := os.ReadFile(otherShPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotOtherSh) != origOtherSh {
		t.Fatalf("non-npm sh script was unexpectedly modified: %q", string(gotOtherSh))
	}
}
