//go:build windows

package launch

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestExpandWindowsEnvVarsInBuildWorkspaceEnv(t *testing.T) {
	t.Setenv("AO_TEST_ROOT", `C:\Users\TestUser`)
	got := expandPlatformEnvVars(`%AO_TEST_ROOT%\AppData\Local\agent-onboard\bin`)
	want := `C:\Users\TestUser\AppData\Local\agent-onboard\bin`
	if got != want {
		t.Fatalf("expandPlatformEnvVars = %q, want %q", got, want)
	}
	if same := expandPlatformEnvVars(`C:\Users\100%dev\bin`); same != `C:\Users\100%dev\bin` {
		t.Fatalf("literal percent mangled: %q", same)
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

	args := buildWTLaunchArgs(`C:\Users\Alice\Desktop\AI-Workspace`, `C:\ao\runtimes\pwsh\pwsh.exe`, encoded)
	for i, arg := range args {
		if strings.Contains(arg, ";") {
			t.Fatalf("wt arg[%d] must not contain bare semicolon: %q", i, arg)
		}
	}
	wantPrefix := []string{"-w", "new", "-d", `C:\Users\Alice\Desktop\AI-Workspace`, "--", `C:\ao\runtimes\pwsh\pwsh.exe`, "-NoLogo", "-NoProfile", "-NoExit", "-ExecutionPolicy", "Bypass", "-EncodedCommand"}
	for i, want := range wantPrefix {
		if args[i] != want {
			t.Fatalf("wt arg[%d] = %q, want %q (all=%v)", i, args[i], want, args)
		}
	}

	decoded := decodeUTF16LEBase64(t, args[len(args)-1])
	for _, wantSub := range []string{
		`$env:PATH = 'C:\ao\agents\codex-cli\npm;C:\ao\runtimes\node;C:\ao\runtimes\pwsh' + ';' + $env:PATH`,
		`Remove-Item -Path ('Env:' + 'NODE_OPTIONS') -ErrorAction SilentlyContinue`,
		`Remove-Item -Path ('Env:' + 'OPENAI_API_KEY') -ErrorAction SilentlyContinue`,
		`Set-Item -Path ('Env:' + 'CLAUDE_CODE_GIT_BASH_PATH') -Value 'C:\ao\runtimes\git\bin\bash.exe'`,
		`Set-Item -Path ('Env:' + 'HTTP_PROXY') -Value 'http://127.0.0.1:7890'`,
		`& 'C:\ao\agents\codex-cli\npm\codex.cmd' 'login' '--device-auth' 'hello;world' 'it''s'`,
	} {
		if !strings.Contains(decoded, wantSub) {
			t.Fatalf("decoded bootstrap script missing %q:\n%s", wantSub, decoded)
		}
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
	cmdLine, err := formatCmdLaunchCommandLine(`C:\Windows\System32\cmd.exe`, `C:\A&B(1)^%TEMP%\codex.cmd`, []string{"login", "--device-auth"})
	if err != nil || cmdLine != `"C:\Windows\System32\cmd.exe" /d /s /k ""C:\A&B(1)^%TEMP%\codex.cmd" "login" "--device-auth""` {
		t.Fatalf("unexpected cmd line: %q err=%v", cmdLine, err)
	}
	if _, err := formatCmdLaunchCommandLine(`cmd.exe`, "C:\\bad\ncodex.cmd", nil); err == nil {
		t.Fatal("expected newline in cmd targetBin rejected")
	}
}
