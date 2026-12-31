//go:build windows

package launch

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unicode/utf16"
)

func TestExpandWindowsEnvVarsInBuildWorkspaceEnv(t *testing.T) {
	t.Setenv("AO_TEST_ROOT", `C:\Users\TestUser`)
	t.Setenv("AO_TEST_EMPTY", "")
	got := expandPlatformEnvVars(`%AO_TEST_ROOT%\AppData\Local\agent-onboard\bin`)
	want := `C:\Users\TestUser\AppData\Local\agent-onboard\bin`
	if got != want {
		t.Fatalf("expandPlatformEnvVars = %q, want %q", got, want)
	}
	if same := expandPlatformEnvVars(`C:\Users\100%dev\bin`); same != `C:\Users\100%dev\bin` {
		t.Fatalf("literal percent mangled: %q", same)
	}
	if undef := expandPlatformEnvVars(`%AO_UNDEF_NONEXISTENT_VAR_999%\bin`); undef != `%AO_UNDEF_NONEXISTENT_VAR_999%\bin` {
		t.Fatalf("undefined env var mangled: %q", undef)
	}
	if empty := expandPlatformEnvVars(`%AO_TEST_EMPTY%\bin`); empty != `\bin` {
		t.Fatalf("empty env var = %q, want \\bin", empty)
	}
	if dbl := expandPlatformEnvVars(`C:\Users\a%%b\bin`); dbl != `C:\Users\a%%b\bin` {
		t.Fatalf("double percent mangled: %q", dbl)
	}
	if !strings.Contains(expandPlatformEnvVars(`%AO_TEST_ROOT%\node`), `TestUser\node`) {
		t.Fatal("expected expanded path")
	}
}

func decodeUTF16LEBase64(t *testing.T, encoded string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("base64 decode failed: %v", err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("expected even UTF-16LE byte length, got %d", len(raw))
	}
	u16 := make([]uint16, len(raw)/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
	return string(utf16.Decode(u16))
}

func TestBuildWTLaunchArgsAndEncodedCommandAvoidsSemicolons(t *testing.T) {
	req := WorkspaceLaunchRequest{
		WorkspaceDir: `C:\Users\Alice;Bob\Desktop\AI-Workspace`,
		ExtraPaths:   []string{`C:\ao\agents\codex-cli\npm`, `C:\ao\runtimes\node`, `C:\ao\runtimes\pwsh`},
		ExtraEnv: map[string]string{
			"CLAUDE_CODE_GIT_BASH_PATH": `C:\ao\runtimes\git\bin\bash.exe`,
			"HTTP_PROXY":                "http://127.0.0.1:7890",
		},
		UnsetEnv: []string{"OPENAI_API_KEY"},
		Args:     []string{"login", "--device-auth", "hello;world", "it's"},
	}

	script := buildPowerShellBootstrapScript(req, `C:\ao\agents\codex-cli\npm\codex.cmd`)
	encoded := encodePowerShellUTF16LEBase64(script)
	if strings.Contains(encoded, ";") {
		t.Fatalf("encoded command must never contain bare semicolon: %q", encoded)
	}

	args, ok := buildWTLaunchArgs(`C:\Users\Alice\Desktop\AI-Workspace`, `C:\ao\runtimes\pwsh\pwsh.exe`, `C:\ao\agents\codex-cli\npm\codex.cmd`, encoded)
	if !ok {
		t.Fatal("expected buildWTLaunchArgs ok for workspace without semicolon")
	}
	for i, arg := range args {
		if strings.Contains(arg, ";") {
			t.Fatalf("wt arg[%d] must not contain bare semicolon: %q", i, arg)
		}
	}
	wantPrefix := []string{"-w", "new", "-d", `C:\Users\Alice\Desktop\AI-Workspace`, "--", `C:\ao\runtimes\pwsh\pwsh.exe`, "-NoLogo", "-NoProfile", "-NoExit", "-EncodedCommand"}
	for i, want := range wantPrefix {
		if args[i] != want {
			t.Fatalf("wt arg[%d] = %q, want %q (all=%v)", i, args[i], want, args)
		}
	}

	if _, ok := buildWTLaunchArgs(req.WorkspaceDir, `C:\ao\runtimes\pwsh\pwsh.exe`, `C:\ao\agents\codex-cli\npm\codex.cmd`, encoded); ok {
		t.Fatal("expected buildWTLaunchArgs to fall back to console launch when WorkspaceDir contains ';'")
	}
	ps1Args, ok := buildWTLaunchArgs(`C:\Users\Alice\Desktop\AI-Workspace`, `C:\ao\runtimes\pwsh\pwsh.exe`, `C:\ao\agents\codex-cli\npm\codex.PS1`, encoded)
	if !ok {
		t.Fatal("expected buildWTLaunchArgs ok for .PS1 target")
	}
	if !strings.Contains(strings.Join(ps1Args, " "), "-ExecutionPolicy Bypass") {
		t.Fatalf("expected -ExecutionPolicy Bypass for .ps1 target, got %v", ps1Args)
	}
	if strings.Contains(buildPowerShellCmdLine(`C:\pwsh.exe`, `C:\codex.cmd`, encoded), "-ExecutionPolicy") {
		t.Fatal("console PowerShell command for .cmd must not pass -ExecutionPolicy Bypass")
	}
	if !strings.Contains(buildPowerShellCmdLine(`C:\pwsh.exe`, `C:\codex.ps1`, encoded), "-ExecutionPolicy Bypass") {
		t.Fatal("console PowerShell command for .ps1 must pass -ExecutionPolicy Bypass")
	}

	decoded := decodeUTF16LEBase64(t, args[len(args)-1])
	for _, wantSub := range []string{
		`'C:\ao\agents\codex-cli\npm;C:\ao\runtimes\node;C:\ao\runtimes\pwsh'`,
		`[Environment]::GetEnvironmentVariable('Path','Machine')`,
		`[Environment]::GetEnvironmentVariable('Path','User')`,
		`Remove-Item -Path ('Env:' + 'NODE_OPTIONS') -ErrorAction SilentlyContinue`,
		`Remove-Item -Path ('Env:' + 'OPENAI_API_KEY') -ErrorAction SilentlyContinue`,
		`& 'C:\ao\agents\codex-cli\npm\codex.cmd' 'login' '--device-auth' 'hello;world' 'it''s'`,
	} {
		if !strings.Contains(decoded, wantSub) {
			t.Fatalf("decoded bootstrap script missing %q:\n%s", wantSub, decoded)
		}
	}
}

func TestPowerShellPassesCredentialsOnlyThroughEnvironment(t *testing.T) {
	const key = "fake-key-9a73a58b"
	const proxy = "https://user:fake-password-79e4@localhost:8080"
	if os.Args[len(os.Args)-1] == "ao-test-launch-child" {
		if os.Getenv("GEMINI_API_KEY") != key || os.Getenv("HTTPS_PROXY") != proxy {
			t.Fatal("child did not receive the expected environment")
		}
		return
	}
	runner := Runner{PathStore: &stubPathStore{}, MachinePathStore: &stubPathStore{}}
	req := WorkspaceLaunchRequest{
		TargetOS: "windows",
		ExtraEnv: map[string]string{"GEMINI_API_KEY": key, "HTTPS_PROXY": proxy},
		Args:     []string{"-test.run=^TestPowerShellPassesCredentialsOnlyThroughEnvironment$", "ao-test-launch-child"},
	}
	req.MergedEnv = runner.BuildWorkspaceEnv(req)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := buildPowerShellBootstrapScript(req, binary) + "; exit $LASTEXITCODE"
	encoded := encodePowerShellUTF16LEBase64(script)
	if strings.Contains(script, key) || strings.Contains(script, "fake-password-79e4") {
		t.Fatal("credential in PowerShell script")
	}
	shell := filepath.Join(os.Getenv("SystemRoot"), `System32\WindowsPowerShell\v1.0\powershell.exe`)
	cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-EncodedCommand", encoded)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = req.MergedEnv
	if err := cmd.Run(); err != nil {
		t.Fatalf("PowerShell child check failed: %v", err)
	}
}

func TestResolveWindowsLaunchShellPriority(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "ao")
	managedPwsh := filepath.Join(appHome, "runtimes", "pwsh", "pwsh.exe")
	sysPwsh := filepath.Join(root, "ProgramFiles", "PowerShell", "7", "pwsh.exe")
	sysPS := filepath.Join(root, "Windows", "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	sysCmd := filepath.Join(root, "Windows", "System32", "cmd.exe")

	for _, p := range []string{managedPwsh, sysPwsh, sysPS, sysCmd} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	lookWithPwsh := func(name string) (string, error) {
		if name == "pwsh.exe" {
			return sysPwsh, nil
		}
		if name == "powershell.exe" {
			return sysPS, nil
		}
		return "", errors.New("not found")
	}
	sysResolver := func(rel string) string {
		if strings.Contains(strings.ToLower(rel), "powershell") {
			return sysPS
		}
		return sysCmd
	}

	kind, exe := resolveWindowsLaunchShell(appHome, lookWithPwsh, os.Stat, sysResolver)
	if kind != "pwsh" || exe != managedPwsh {
		t.Fatalf("priority 1: got (%q, %q), want (pwsh, %q)", kind, exe, managedPwsh)
	}
	_ = os.Remove(managedPwsh)
	kind, exe = resolveWindowsLaunchShell(appHome, lookWithPwsh, os.Stat, sysResolver)
	if kind != "pwsh" || exe != sysPwsh {
		t.Fatalf("priority 2: got (%q, %q), want (pwsh, %q)", kind, exe, sysPwsh)
	}
	lookNoPwsh := func(name string) (string, error) {
		if name == "powershell.exe" {
			return sysPS, nil
		}
		return "", errors.New("not found")
	}
	kind, exe = resolveWindowsLaunchShell(appHome, lookNoPwsh, os.Stat, sysResolver)
	if kind != "powershell" || exe != sysPS {
		t.Fatalf("priority 3: got (%q, %q), want (powershell, %q)", kind, exe, sysPS)
	}
	_ = os.Remove(sysPS)
	lookNone := func(string) (string, error) { return "", errors.New("not found") }
	kind, exe = resolveWindowsLaunchShell(appHome, lookNone, os.Stat, sysResolver)
	if kind != "cmd" || exe != sysCmd {
		t.Fatalf("priority 4: got (%q, %q), want (cmd, %q)", kind, exe, sysCmd)
	}
}

func TestWindowsCommandEscaping(t *testing.T) {
	psCmd := formatPowerShellLaunchCommand(`C:\O'Brien\codex.cmd`, []string{"login", "--device-auth"})
	if psCmd != `& 'C:\O''Brien\codex.cmd' 'login' '--device-auth'` {
		t.Fatalf("unexpected PowerShell command: %s", psCmd)
	}
	smartCmd := formatPowerShellLaunchCommand("C:\\O\u2019'Brien\\codex.cmd", []string{"\u2018$(Write-Output PWNED)\u2019"})
	if smartCmd != "& 'C:\\O\u2019\u2019''Brien\\codex.cmd' '\u2018\u2018$(Write-Output PWNED)\u2019\u2019'" {
		t.Fatalf("unexpected smart-quote PowerShell command: %s", smartCmd)
	}
	cmdLine, err := formatCmdLaunchCommandLine(`C:\Windows\System32\cmd.exe`, `C:\A&B(1)^%TEMP%\codex.cmd`, []string{"login", "--device-auth"})
	wantCmd := `"C:\Windows\System32\cmd.exe" /d /s /k ""C:\A&B(1)^"^%"TEMP"^%"\codex.cmd" "login" "--device-auth""`
	if err != nil || cmdLine != wantCmd {
		t.Fatalf("unexpected cmd line:\n got: %q\nwant: %q\n err: %v", cmdLine, wantCmd, err)
	}
	if q, err := quoteCmdArg(`C:\Users\Alice\`); err != nil || q != `"C:\Users\Alice\\"` {
		t.Fatalf("trailing backslash quoting = (%q, %v), want %q", q, err, `"C:\Users\Alice\\"`)
	}
	if q, err := quoteCmdArg(`C:\dir\%TEMP%`); err != nil || q != `"C:\dir\\"^%"TEMP"^%""` {
		t.Fatalf("backslash before percent quoting = (%q, %v)", q, err)
	}
	for _, bad := range []string{"C:\\bad\ncodex.cmd", "C:\\bad\rcodex.cmd", "C:\\bad\x00codex.cmd"} {
		if _, err := formatCmdLaunchCommandLine(`cmd.exe`, bad, nil); err == nil {
			t.Fatalf("expected control char in %q rejected", bad)
		}
	}
}

type stubPathStore struct{ val string }

func (s *stubPathStore) Get() (string, error) { return s.val, nil }
func (s *stubPathStore) Set(v string) error   { s.val = v; return nil }

func TestBuildWorkspaceEnvOrdersMachineBeforeUserPath(t *testing.T) {
	managed := `C:\ao\agents\codex-cli\npm`
	machinePython := `C:\Python312`
	userWindowsApps := `C:\Users\Alice\AppData\Local\Microsoft\WindowsApps`
	r := &Runner{
		TargetOS:         "windows",
		PathStore:        &stubPathStore{val: userWindowsApps},
		MachinePathStore: &stubPathStore{val: machinePython},
	}
	env := r.BuildWorkspaceEnv(WorkspaceLaunchRequest{
		TargetOS:   "windows",
		ExtraPaths: []string{managed},
	})
	gotPath := extractEnvValue(env, "PATH")
	idxManaged := strings.Index(gotPath, managed)
	idxMachine := strings.Index(gotPath, machinePython)
	idxUser := strings.Index(gotPath, userWindowsApps)
	if idxManaged < 0 || idxMachine < 0 || idxUser < 0 {
		t.Fatalf("missing expected PATH entries in %q", gotPath)
	}
	if !(idxManaged < idxMachine && idxMachine < idxUser) {
		t.Fatalf("expected ExtraPaths (%d) < HKLM (%d) < HKCU (%d) in PATH=%q", idxManaged, idxMachine, idxUser, gotPath)
	}
}

func TestBuildPowerShellBootstrapScriptInlinesMergedPath(t *testing.T) {
	t.Run("inlines_merged_path_when_present", func(t *testing.T) {
		merged := `C:\ao\node;C:\Python312;C:\Users\Alice\AppData\Local\Microsoft\WindowsApps`
		req := WorkspaceLaunchRequest{
			ExtraPaths: []string{`C:\ao\node`},
			MergedEnv:  []string{"PATH=" + merged},
		}
		script := buildPowerShellBootstrapScript(req, `C:\ao\codex.cmd`)
		want := `$env:PATH = '` + merged + `'`
		if !strings.Contains(script, want) {
			t.Fatalf("expected inlined PATH %q in script:\n%s", want, script)
		}
		if strings.Contains(script, "+ ';' + $env:PATH") {
			t.Fatalf("must not append stale parent $env:PATH when MergedEnv PATH is inlined:\n%s", script)
		}
	})

	t.Run("falls_back_when_merged_path_exceeds_limit", func(t *testing.T) {
		huge := strings.Repeat(`C:\very-long-dir;`, 500)
		req := WorkspaceLaunchRequest{
			ExtraPaths: []string{`C:\ao\node`},
			MergedEnv:  []string{"PATH=" + huge},
		}
		script := buildPowerShellBootstrapScript(req, `C:\ao\codex.cmd`)
		for _, want := range []string{
			`'C:\ao\node'`,
			`[Environment]::GetEnvironmentVariable('Path','Machine')`,
			`[Environment]::GetEnvironmentVariable('Path','User')`,
			`$env:PATH`,
			`HashSet[string]`,
		} {
			if !strings.Contains(script, want) {
				t.Fatalf("expected fallback script to contain %q for oversized PATH:\n%s", want, script)
			}
		}
		if len(script) > maxInlinePowerShellPathLen {
			t.Fatalf("fallback script unexpectedly exceeded limit: len=%d", len(script))
		}
	})
}

type typedStubPathStore struct {
	val        string
	expandVars bool
}

func (s *typedStubPathStore) Get() (string, error)            { return s.val, nil }
func (s *typedStubPathStore) Set(v string) error              { s.val = v; return nil }
func (s *typedStubPathStore) GetTyped() (string, bool, error) { return s.val, s.expandVars, nil }

func TestBuildWorkspaceEnvRespectsRegSZAndQuotedSemicolon(t *testing.T) {
	t.Setenv("AO_TEST_ROOT", `C:\ExpandedRoot`)
	t.Setenv("PATH", `C:\ProcDir\%AO_TEST_ROOT%`)

	r := &Runner{
		TargetOS:         "windows",
		MachinePathStore: &typedStubPathStore{val: `"C:\Program Files\Foo;Bar";%AO_TEST_ROOT%\regsz`, expandVars: false},
		PathStore:        &typedStubPathStore{val: `%AO_TEST_ROOT%\expand`, expandVars: true},
	}
	env := r.BuildWorkspaceEnv(WorkspaceLaunchRequest{TargetOS: "windows"})
	gotPath := extractEnvValue(env, "PATH")
	for _, want := range []string{
		`"C:\Program Files\Foo;Bar"`,
		`%AO_TEST_ROOT%\regsz`,
		`C:\ExpandedRoot\expand`,
		`C:\ProcDir\%AO_TEST_ROOT%`,
	} {
		if !strings.Contains(gotPath, want) {
			t.Fatalf("PATH missing expected entry %q in %q", want, gotPath)
		}
	}
	if strings.Contains(gotPath, `C:\ExpandedRoot\regsz`) {
		t.Fatalf("REG_SZ entry must not be expanded: %q", gotPath)
	}
}

func TestBuildWorkspaceEnvUnsetRunsAfterUserEnvMerge(t *testing.T) {
	orig := readUserEnvFn
	readUserEnvFn = func() map[string]string {
		return map[string]string{
			"NODE_OPTIONS":   "--require=bad.js",
			"OPENAI_API_KEY": "sk-from-hkcu",
			"KEEP_ME":        "ok",
		}
	}
	t.Cleanup(func() { readUserEnvFn = orig })

	r := &Runner{TargetOS: "windows"}
	env := r.BuildWorkspaceEnv(WorkspaceLaunchRequest{
		TargetOS: "windows",
		UnsetEnv: []string{"OPENAI_API_KEY"},
	})
	if v := extractEnvValue(env, "NODE_OPTIONS"); v != "" {
		t.Fatalf("expected NODE_OPTIONS stripped after HKCU merge, got %q", v)
	}
	if v := extractEnvValue(env, "OPENAI_API_KEY"); v != "" {
		t.Fatalf("expected OPENAI_API_KEY stripped after HKCU merge, got %q", v)
	}
	if v := extractEnvValue(env, "KEEP_ME"); v != "ok" {
		t.Fatalf("expected KEEP_ME=ok preserved, got %q", v)
	}
}

func TestBuildUnicodeEnvBlock(t *testing.T) {
	if block, err := buildUnicodeEnvBlock(nil); err != nil || block != nil {
		t.Fatalf("buildUnicodeEnvBlock(nil) = (%v, %v), want (nil, nil)", block, err)
	}
	block, err := buildUnicodeEnvBlock([]string{"A=1", "CLAUDE_CODE_GIT_BASH_PATH=C:\\Git\\bin\\bash.exe"})
	if err != nil {
		t.Fatalf("buildUnicodeEnvBlock error: %v", err)
	}
	if len(block) < 2 || block[len(block)-1] != 0 || block[len(block)-2] != 0 {
		t.Fatalf("expected double-NUL terminated UTF-16 env block, got tail=%v", block)
	}
	decoded := string(utf16.Decode(block[:len(block)-2]))
	want := "A=1\x00CLAUDE_CODE_GIT_BASH_PATH=C:\\Git\\bin\\bash.exe"
	if decoded != want {
		t.Fatalf("decoded env block = %q, want %q", decoded, want)
	}
	if _, err := buildUnicodeEnvBlock([]string{"BAD=a\x00b"}); err == nil {
		t.Fatal("expected NUL byte in env entry to be rejected")
	}
}
