//go:build windows

package cmdutil

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestPrepareCommand_BatchQuotingAndEnvSanitization(t *testing.T) {
	t.Setenv("__AO_CMD_BIN", "C:\\stale\\bad.cmd")
	t.Setenv("__AO_CMD_ARG_0", "stale-zero")
	t.Setenv("__AO_CMD_ARG_99", "stale-ninety-nine")

	script := filepath.Join(t.TempDir(), "tool.cmd")
	if err := os.WriteFile(script, []byte("@echo off\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	args := []string{
		"--version",
		"",
		"--registry=https://registry.npmmirror.com",
		"hello & (world) %TEMP% !x!",
	}
	extraEnv := []string{
		"ComSpec=" + filepath.Join(t.TempDir(), "missing.exe"),
		"PATHEXT=.CUSTOM",
		"PATH=" + t.TempDir(),
	}

	cmd, err := PrepareCommand(context.Background(), script, args, extraEnv)
	if err != nil {
		t.Fatalf("PrepareCommand: %v", err)
	}
	if cmd.SysProcAttr == nil {
		t.Fatalf("expected SysProcAttr.CmdLine for .cmd target")
	}

	cmdLine := cmd.SysProcAttr.CmdLine
	if !strings.Contains(cmdLine, `/d /v:off /s /c ""%__AO_CMD_BIN%"`) {
		t.Fatalf("unexpected CmdLine prefix: %s", cmdLine)
	}
	if !strings.HasSuffix(cmdLine, `"`) {
		t.Fatalf("expected CmdLine to end with outer quote: %s", cmdLine)
	}
	// Arg 0 (--version): safe token -> unquoted
	if !strings.Contains(cmdLine, ` %__AO_CMD_ARG_0% `) {
		t.Fatalf("expected safe token unquoted in CmdLine: %s", cmdLine)
	}
	// Arg 1 (""): literal "" and NO env var
	if !strings.Contains(cmdLine, ` "" `) {
		t.Fatalf("expected empty arg as literal \"\" in CmdLine: %s", cmdLine)
	}
	if _, ok := lookupEnv(cmd.Env, "__AO_CMD_ARG_1"); ok {
		t.Fatalf("empty arg must not create __AO_CMD_ARG_1 env var")
	}
	// Arg 2 (--registry=...): '=' must force quoting
	if !strings.Contains(cmdLine, ` "%__AO_CMD_ARG_2%" `) {
		t.Fatalf("expected '=' arg to be quoted in CmdLine: %s", cmdLine)
	}
	// Arg 3 (metachars): must be quoted
	if !strings.Contains(cmdLine, ` "%__AO_CMD_ARG_3%""`) {
		t.Fatalf("expected metachar arg to be quoted in CmdLine: %s", cmdLine)
	}

	// Verify env values & scrubbing of stale __AO_CMD_*
	if got, ok := lookupEnv(cmd.Env, "__AO_CMD_BIN"); !ok || got != script {
		t.Fatalf("__AO_CMD_BIN = %q (ok=%v), want %q", got, ok, script)
	}
	if got, ok := lookupEnv(cmd.Env, "__AO_CMD_ARG_0"); !ok || got != "--version" {
		t.Fatalf("__AO_CMD_ARG_0 = %q (ok=%v), want --version", got, ok)
	}
	if got, ok := lookupEnv(cmd.Env, "__AO_CMD_ARG_2"); !ok || got != "--registry=https://registry.npmmirror.com" {
		t.Fatalf("__AO_CMD_ARG_2 = %q (ok=%v)", got, ok)
	}
	if _, ok := lookupEnv(cmd.Env, "__AO_CMD_ARG_99"); ok {
		t.Fatalf("stale inherited __AO_CMD_ARG_99 was not scrubbed")
	}

	// Verify canonical ComSpec, PATHEXT, and System32 in PATH
	comSpec, ok := lookupEnv(cmd.Env, "ComSpec")
	if !ok || !strings.HasSuffix(strings.ToLower(comSpec), `\system32\cmd.exe`) {
		t.Fatalf("expected canonical System32 ComSpec, got %q (ok=%v)", comSpec, ok)
	}
	pathExt, ok := lookupEnv(cmd.Env, "PATHEXT")
	if !ok || !strings.Contains(strings.ToUpper(pathExt), ".EXE") || !strings.Contains(strings.ToUpper(pathExt), ".CMD") || !strings.Contains(strings.ToUpper(pathExt), ".BAT") {
		t.Fatalf("expected canonical PATHEXT, got %q (ok=%v)", pathExt, ok)
	}
	pathVal, ok := lookupEnv(cmd.Env, "PATH")
	if !ok || !strings.Contains(strings.ToLower(pathVal), `\system32`) {
		t.Fatalf("expected System32 injected into PATH, got %q (ok=%v)", pathVal, ok)
	}
}

func TestPrepareCommand_RejectsUnsafeBatchChars(t *testing.T) {
	script := filepath.Join(t.TempDir(), "tool.cmd")
	for _, bad := range []string{"a\rb", "a\nb", "a\x00b", `a"b`} {
		if _, err := PrepareCommand(context.Background(), script, []string{bad}, nil); err == nil {
			t.Fatalf("expected error rejecting arg %q", bad)
		}
	}
	if _, err := PrepareCommand(context.Background(), `C:\bad"path\tool.cmd`, nil, nil); err == nil {
		t.Fatalf("expected error rejecting quote in target path")
	}
}

func TestPrepareCommand_NonBatchExeNotWrapped(t *testing.T) {
	exePath := filepath.Join(t.TempDir(), "node.exe")
	cmd, err := PrepareCommand(context.Background(), exePath, []string{"-v"}, nil)
	if err != nil {
		t.Fatalf("PrepareCommand: %v", err)
	}
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.CmdLine != "" {
		t.Fatalf("expected non-batch .exe not to use CmdLine wrapper, got %q", cmd.SysProcAttr.CmdLine)
	}
}

func TestPrepareCommand_BatchTorturePaths(t *testing.T) {
	base := t.TempDir()
	dirs := []string{
		filepath.Join(base, "a&b"),
		filepath.Join(base, "测试 dir & (1) ^ ! 100%TEMP%"),
	}

	batchBody := strings.Join([]string{
		"@echo off",
		"setlocal DisableDelayedExpansion",
		`set "A1=[%~1]"`,
		`set "A2=[%~2]"`,
		`set "A3=[%~3]"`,
		`set "A4=[%~4]"`,
		"set A1",
		"set A2",
		"set A3",
		"set A4",
		"exit /b 0",
		"",
	}, "\r\n")

	args := []string{
		"--version",
		"",
		"--registry=https://registry.npmmirror.com",
		"hello & (world) %TEMP% !x!",
	}

	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(dir, "tool.cmd")
			if err := os.WriteFile(script, []byte(batchBody), 0o644); err != nil {
				t.Fatal(err)
			}

			cmd, err := PrepareCommand(context.Background(), script, args, nil)
			if err != nil {
				t.Fatalf("PrepareCommand(%q): %v", script, err)
			}
			outBytes, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("cmd failed (%v): %s", err, string(outBytes))
			}
			out := string(outBytes)
			for _, want := range []string{
				"A1=[--version]",
				"A2=[]",
				"A3=[--registry=https://registry.npmmirror.com]",
				"A4=[hello & (world) %TEMP% !x!]",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("missing expected line %q in output:\n%s", want, out)
				}
			}
		})
	}
}

func TestPrepareCommand_BrokenComSpecIgnored(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "ok.cmd")
	if err := os.WriteFile(script, []byte("@echo off\r\necho COMSPEC_OK=%ComSpec%\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ComSpec", filepath.Join(dir, "missing-cmd.exe"))

	cmd, err := PrepareCommand(context.Background(), script, nil, nil)
	if err != nil {
		t.Fatalf("PrepareCommand: %v", err)
	}
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("expected execution to succeed with broken ComSpec, err=%v out=%s", err, string(outBytes))
	}
	out := strings.ToLower(string(outBytes))
	if !strings.Contains(out, "comspec_ok=") || !strings.Contains(out, `\system32\cmd.exe`) {
		t.Fatalf("expected canonical System32 cmd.exe in child ComSpec, got: %s", string(outBytes))
	}
}

func TestPrepareCommand_UnwrapsBareNpmCmd(t *testing.T) {
	binDir := filepath.Join(t.TempDir(), "a&b")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	npmCmd := filepath.Join(binDir, "npm.cmd")
	body := "@echo off\r\nsetlocal DisableDelayedExpansion\r\nset \"ARG1=[%~1]\"\r\nset ARG1\r\n"
	if err := os.WriteFile(npmCmd, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	extraEnv := []string{
		"PATH=" + binDir,
		"PATHEXT=",
	}
	cmd, err := PrepareCommand(context.Background(), "npm", []string{"--registry=https://registry.npmmirror.com"}, extraEnv)
	if err != nil {
		t.Fatalf("PrepareCommand(npm): %v", err)
	}
	if cmd.SysProcAttr == nil || !strings.Contains(cmd.SysProcAttr.CmdLine, "/d /v:off /s /c") {
		t.Fatalf("expected bare npm to resolve to npm.cmd and wrap via /d /v:off /s /c, got %+v", cmd.SysProcAttr)
	}
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("npm.cmd failed (%v): %s", err, string(outBytes))
	}
	if !strings.Contains(string(outBytes), "ARG1=[--registry=https://registry.npmmirror.com]") {
		t.Fatalf("unexpected npm.cmd output: %s", string(outBytes))
	}
}

func TestFirstVersionLineAndRunVersionProbe(t *testing.T) {
	if got := FirstVersionLine([]byte("\r\n  v22.14.0  \r\nextra\n"), []byte("WARNING: noisy stderr\n")); got != "v22.14.0" {
		t.Fatalf("FirstVersionLine(stdout+stderr) = %q, want v22.14.0", got)
	}
	if got := FirstVersionLine([]byte("  \r\n"), []byte("\n0.174.0\nsecond\n")); got != "0.174.0" {
		t.Fatalf("FirstVersionLine(stderr fallback) = %q, want 0.174.0", got)
	}

	t.Setenv("NODE_OPTIONS", "--inspect=127.0.0.1:9999")
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-node.cmd")
	body := strings.Join([]string{
		"@echo off",
		"if defined NODE_OPTIONS (",
		"  echo NODE_OPTIONS_LEAKED 1>&2",
		"  exit /b 1",
		")",
		"echo WARNING: ExperimentalWarning noise 1>&2",
		"echo v22.14.0",
		"",
	}, "\r\n")
	if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	ver, err := RunVersionProbe(context.Background(), script, []string{"-v"}, nil)
	if err != nil {
		t.Fatalf("RunVersionProbe: %v (out=%q)", err, ver)
	}
	if ver != "v22.14.0" {
		t.Fatalf("RunVersionProbe = %q, want v22.14.0", ver)
	}
}

func TestPrepareCommand_NonBatchExeGetsWindowsBaseEnvAndWaitDelay(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "node.exe")
	baseEnv := []string{
		"SystemRoot=" + resolveSystemRoot(os.Environ()),
		"ComSpec=" + filepath.Join(tmpDir, "missing-cmd.exe"),
		"PATHEXT=.CUSTOM",
		"PATH=" + tmpDir,
		"CUSTOM_KEEP=yes",
	}

	cmd, err := PrepareCommandWithBaseEnv(context.Background(), exePath, []string{"-v"}, baseEnv, nil)
	if err != nil {
		t.Fatalf("PrepareCommandWithBaseEnv: %v", err)
	}
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.CmdLine != "" {
		t.Fatalf("expected non-batch .exe not to use CmdLine wrapper, got %q", cmd.SysProcAttr.CmdLine)
	}
	if cmd.WaitDelay != defaultCommandWaitDelay || cmd.WaitDelay <= 0 {
		t.Fatalf("WaitDelay = %v, want %v", cmd.WaitDelay, defaultCommandWaitDelay)
	}
	if len(cmd.Env) == 0 {
		t.Fatalf("expected non-empty cmd.Env even when extraEnv is nil")
	}

	comSpec, ok := lookupEnv(cmd.Env, "ComSpec")
	if !ok || !strings.HasSuffix(strings.ToLower(comSpec), `\system32\cmd.exe`) {
		t.Fatalf("expected canonical System32 ComSpec, got %q (ok=%v)", comSpec, ok)
	}
	pathExt, ok := lookupEnv(cmd.Env, "PATHEXT")
	if !ok || !strings.Contains(strings.ToUpper(pathExt), ".EXE") || !strings.Contains(strings.ToUpper(pathExt), ".CMD") || !strings.Contains(strings.ToUpper(pathExt), ".BAT") {
		t.Fatalf("expected canonical PATHEXT, got %q (ok=%v)", pathExt, ok)
	}
	pathVal, ok := lookupEnv(cmd.Env, "PATH")
	if !ok || !strings.Contains(strings.ToLower(pathVal), `\system32`) {
		t.Fatalf("expected System32 injected into PATH, got %q (ok=%v)", pathVal, ok)
	}
	if got, ok := lookupEnv(cmd.Env, "CUSTOM_KEEP"); !ok || got != "yes" {
		t.Fatalf("expected baseEnv entry preserved, got %q (ok=%v)", got, ok)
	}
}

func TestGrandchildPipeHolder(t *testing.T) {
	pidFile := os.Getenv("__AO_TEST_PIPE_HOLDER_PID_FILE")
	if pidFile == "" {
		return
	}
	tmpFile := pidFile + ".tmp"
	_ = os.WriteFile(tmpFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	_ = os.Rename(tmpFile, pidFile)
	time.Sleep(5 * time.Second)
}

func terminateGrandchildByPIDFile(pidFile string) {
	var pid int
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if parsed, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && parsed > 0 {
				pid = parsed
				break
			}
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid <= 0 || pid == os.Getpid() {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_ = windows.TerminateProcess(h, 1)
	_, _ = windows.WaitForSingleObject(h, 2000)
}

func TestPrepareCommand_WaitDelayUnblocksGrandchildPipeHang(t *testing.T) {
	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	tmpDir := t.TempDir()
	pidFile := filepath.Join(tmpDir, "grandchild.pid")
	defer terminateGrandchildByPIDFile(pidFile)

	helperScript := filepath.Join(tmpDir, "spawn-holder.cmd")
	scriptBody := "@echo off\r\n\"%__AO_TEST_PIPE_HOLDER_EXE%\" -test.run=^TestGrandchildPipeHolder$\r\n"
	if err := os.WriteFile(helperScript, []byte(scriptBody), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()

	cmd, err := PrepareCommand(ctx, helperScript, nil, []string{
		"__AO_TEST_PIPE_HOLDER_EXE=" + testExe,
		"__AO_TEST_PIPE_HOLDER_PID_FILE=" + pidFile,
	})
	if err != nil {
		t.Fatalf("PrepareCommand: %v", err)
	}
	if cmd.WaitDelay != defaultCommandWaitDelay {
		t.Fatalf("WaitDelay = %v, want %v", cmd.WaitDelay, defaultCommandWaitDelay)
	}
	// Override to a short delay for fast, deterministic test execution.
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Dir = resolveSystemRoot(os.Environ())

	start := time.Now()
	_, runErr := cmd.CombinedOutput()
	elapsed := time.Since(start)
	if runErr == nil {
		t.Fatalf("expected context deadline error, got nil")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("WaitDelay failed to unblock pipe hang quickly: elapsed=%v", elapsed)
	}
}

func TestArgvEchoHelper(t *testing.T) {
	marker := os.Getenv("__AO_TEST_ARGV_ECHO")
	if marker != "1" {
		return
	}
	outFile := os.Getenv("__AO_TEST_ARGV_FILE")
	if outFile == "" {
		return
	}
	// Find "--" sentinel and write remaining args separated by NUL bytes.
	var userArgs []string
	for i, a := range os.Args {
		if a == "--" {
			userArgs = os.Args[i+1:]
			break
		}
	}
	_ = os.WriteFile(outFile, []byte(strings.Join(userArgs, "\x00")), 0o600)
}

func waitForPIDFile(pidFile string, timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	for {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if parsed, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && parsed > 0 {
				return parsed
			}
		}
		if time.Now().After(deadline) {
			return 0
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunCommand_JobObjectKillsGrandchildTreeAndDegradesGracefully(t *testing.T) {
	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	t.Run("JobObjectTerminatesGrandchildTreeOnTimeout", func(t *testing.T) {
		tmpDir := t.TempDir()
		pidFile := filepath.Join(tmpDir, "grandchild-job.pid")
		defer terminateGrandchildByPIDFile(pidFile)

		helperScript := filepath.Join(tmpDir, "spawn-tree-job.cmd")
		scriptBody := "@echo off\r\n\"%__AO_TEST_PIPE_HOLDER_EXE%\" -test.run=^TestGrandchildPipeHolder$\r\n"
		if err := os.WriteFile(helperScript, []byte(scriptBody), 0o644); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
		defer cancel()

		cmd, err := PrepareCommand(ctx, helperScript, nil, []string{
			"__AO_TEST_PIPE_HOLDER_EXE=" + testExe,
			"__AO_TEST_PIPE_HOLDER_PID_FILE=" + pidFile,
		})
		if err != nil {
			t.Fatalf("PrepareCommand: %v", err)
		}
		cmd.WaitDelay = 200 * time.Millisecond
		cmd.Dir = resolveSystemRoot(os.Environ())

		_, runErr := CombinedOutput(cmd)
		if runErr == nil {
			t.Fatalf("expected context deadline error, got nil")
		}

		pid := waitForPIDFile(pidFile, 500*time.Millisecond)
		if pid <= 0 {
			t.Fatalf("expected grandchild pid recorded in %q", pidFile)
		}

		h, openErr := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
		if openErr == nil {
			defer windows.CloseHandle(h)
			waitRes, waitErr := windows.WaitForSingleObject(h, 1500)
			if waitErr != nil || waitRes != windows.WAIT_OBJECT_0 {
				t.Fatalf("expected grandchild PID %d terminated by JobObject, waitRes=%d waitErr=%v", pid, waitRes, waitErr)
			}
		}
	})

	t.Run("GracefulDegradationWhenJobAssignmentFails", func(t *testing.T) {
		origAssign := assignProcessToJobFn
		assignProcessToJobFn = func(windows.Handle, windows.Handle) error {
			return windows.ERROR_ACCESS_DENIED
		}
		t.Cleanup(func() { assignProcessToJobFn = origAssign })

		script := filepath.Join(t.TempDir(), "degrade.cmd")
		if err := os.WriteFile(script, []byte("@echo off\r\necho DEGRADED_OK\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd, err := PrepareCommand(context.Background(), script, nil, nil)
		if err != nil {
			t.Fatalf("PrepareCommand: %v", err)
		}
		out, err := CombinedOutput(cmd)
		if err != nil {
			t.Fatalf("CombinedOutput degraded failed: %v (%s)", err, string(out))
		}
		if !strings.Contains(string(out), "DEGRADED_OK") {
			t.Fatalf("unexpected output: %q", string(out))
		}
	})
}

func TestPrepareCommand_TrailingBackslashArgsDoNotSwallowClosingQuote(t *testing.T) {
	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	tmpDir := t.TempDir()
	outFile := filepath.Join(tmpDir, "argv.bin")
	shim := filepath.Join(tmpDir, "forward.cmd")
	// Mirrors npm's `%_prog% script.js %*` forwarding to a Win32 CommandLineToArgvW executable.
	shimBody := "@echo off\r\n\"%__AO_ARGV_EXE%\" -test.run=^TestArgvEchoHelper$ -- %*\r\n"
	if err := os.WriteFile(shim, []byte(shimBody), 0o644); err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{
		`C:\dir\`,
		`C:\Program Files\trailing single\`,
		`--prefix=C:\测试 dir\double\\`,
		`--next-flag`,
		`value after backslash`,
	}

	cmd, err := PrepareCommand(context.Background(), shim, wantArgs, []string{
		"__AO_ARGV_EXE=" + testExe,
		"__AO_TEST_ARGV_ECHO=1",
		"__AO_TEST_ARGV_FILE=" + outFile,
	})
	if err != nil {
		t.Fatalf("PrepareCommand: %v", err)
	}
	if out, err := CombinedOutput(cmd); err != nil {
		t.Fatalf("CombinedOutput failed: %v (%s)", err, string(out))
	}

	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read argv output: %v", err)
	}
	gotArgs := strings.Split(string(raw), "\x00")
	if len(gotArgs) != len(wantArgs) {
		t.Fatalf("argv count = %d (%q), want %d (%q)", len(gotArgs), gotArgs, len(wantArgs), wantArgs)
	}
	for i := range wantArgs {
		if gotArgs[i] != wantArgs[i] {
			t.Fatalf("argv[%d] = %q, want %q (all=%q)", i, gotArgs[i], wantArgs[i], gotArgs)
		}
	}
}

func TestPrepareCommand_UnquoteTrimBothOrdersAndDotCommandPATHEXT(t *testing.T) {
	root := t.TempDir()
	dotDir := filepath.Join(root, "tools.v1.2")
	otherDir := filepath.Join(root, "semi;dir")
	for _, d := range []string{dotDir, otherDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Bare dot-containing command (`my.tool` -> `my.tool.cmd`) in a PATH entry with outer spaces + quotes in both orders.
	dotCmd := filepath.Join(dotDir, "my.tool.cmd")
	if err := os.WriteFile(dotCmd, []byte("@echo off\r\necho DOT_CMD_OK\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	semiCmd := filepath.Join(otherDir, "codex-0.1.cmd")
	if err := os.WriteFile(semiCmd, []byte("@echo off\r\necho SEMI_DOT_OK\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sysCmd := resolveSystemCmdExe(os.Environ())
	baseEnv := []string{
		"SystemRoot=" + resolveSystemRoot(os.Environ()),
		`ComSpec= "` + sysCmd + `" `,
		`PATH= "` + dotDir + `" ;"` + " " + otherDir + " " + `"`,
		"PATHEXT=.COM;.EXE;.BAT;.CMD",
	}

	cmd1, err := PrepareCommandWithBaseEnv(context.Background(), "my.tool", nil, baseEnv, nil)
	if err != nil {
		t.Fatalf("PrepareCommandWithBaseEnv(my.tool): %v", err)
	}
	out1, err := CombinedOutput(cmd1)
	if err != nil || !strings.Contains(string(out1), "DOT_CMD_OK") {
		t.Fatalf("my.tool failed: err=%v out=%q", err, string(out1))
	}
	// Verify ComSpec with outer spaces around quotes was recognized as canonical!
	if gotCS, _ := LookupEnv(cmd1.Env, "ComSpec"); unquoteTrim(gotCS) != sysCmd {
		t.Fatalf("unexpected ComSpec %q, want %q", gotCS, sysCmd)
	}

	// 2. Quoted semicolon directory + versioned dot-command (`codex-0.1` -> `codex-0.1.cmd`).
	cmd2, err := PrepareCommandWithBaseEnv(context.Background(), "codex-0.1", nil, baseEnv, nil)
	if err != nil {
		t.Fatalf("PrepareCommandWithBaseEnv(codex-0.1): %v", err)
	}
	out2, err := CombinedOutput(cmd2)
	if err != nil || !strings.Contains(string(out2), "SEMI_DOT_OK") {
		t.Fatalf("codex-0.1 in semicolon dir failed: err=%v out=%q", err, string(out2))
	}

	// 3. Path-qualified command with dot in basename AND outer spaces/quotes in both orders (` "C:\...\my.tool" `).
	wrappedPath := ` "` + filepath.Join(dotDir, "my.tool") + `" `
	cmd3, err := PrepareCommandWithBaseEnv(context.Background(), wrappedPath, nil, baseEnv, nil)
	if err != nil {
		t.Fatalf("PrepareCommandWithBaseEnv(wrappedPath): %v", err)
	}
	out3, err := CombinedOutput(cmd3)
	if err != nil || !strings.Contains(string(out3), "DOT_CMD_OK") {
		t.Fatalf("wrappedPath my.tool failed: err=%v out=%q", err, string(out3))
	}
}
