//go:build windows

package launch

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func expandPlatformEnvVars(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '%' {
			if end := strings.IndexByte(s[i+1:], '%'); end > 0 {
				name := s[i+1 : i+1+end]
				if val, ok := os.LookupEnv(name); ok {
					b.WriteString(val)
					i += end + 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func detectSystemGitBash(appHome string, lookupEnv func(string) string) (string, bool) {
	return install.DetectGitBashWithEnv(appHome, lookupEnv, exec.LookPath)
}

var readUserEnvFn func() map[string]string

func readPlatformUserEnv(useHostRegistry bool) map[string]string {
	if readUserEnvFn != nil {
		return readUserEnvFn()
	}
	if !useHostRegistry {
		return nil
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	names, err := k.ReadValueNames(0)
	if err != nil || len(names) == 0 {
		return nil
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		if strings.EqualFold(strings.TrimSpace(name), "Path") {
			continue
		}
		val, valType, vErr := k.GetStringValue(name)
		if vErr != nil {
			continue
		}
		if valType == registry.EXPAND_SZ {
			if expanded, eErr := registry.ExpandString(val); eErr == nil {
				val = expanded
			}
		}
		out[name] = val
	}
	return out
}

func readPlatformUserPath() (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer k.Close()
	val, valType, err := k.GetStringValue("Path")
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, valType == registry.EXPAND_SZ, nil
}

func formatPowerShellLaunchCommand(targetBin string, args []string) string {
	parts := []string{"&", cmdutil.QuotePowerShellLiteral(targetBin)}
	for _, a := range args {
		parts = append(parts, cmdutil.QuotePowerShellLiteral(a))
	}
	return strings.Join(parts, " ")
}

func resolveWindowsLaunchShell(
	appHome string,
	lookPath func(string) (string, error),
	statFn func(string) (os.FileInfo, error),
	resolveSysExe func(rel string) string,
) (kind string, exePath string) {
	if statFn == nil {
		statFn = os.Stat
	}
	if managedPwsh := install.PwshExePath(appHome); managedPwsh != "" {
		if info, err := statFn(managedPwsh); err == nil && !info.IsDir() {
			return "pwsh", managedPwsh
		}
	}
	if lookPath != nil {
		if found, err := lookPath("pwsh.exe"); err == nil && strings.TrimSpace(found) != "" {
			return "pwsh", filepath.Clean(strings.TrimSpace(found))
		}
	}
	if resolveSysExe != nil {
		if sysPS := strings.TrimSpace(resolveSysExe(`WindowsPowerShell\v1.0\powershell.exe`)); sysPS != "" {
			if info, err := statFn(sysPS); err == nil && !info.IsDir() {
				return "powershell", sysPS
			}
		}
	}
	if lookPath != nil {
		if found, err := lookPath("powershell.exe"); err == nil && strings.TrimSpace(found) != "" {
			return "powershell", filepath.Clean(strings.TrimSpace(found))
		}
	}
	if resolveSysExe != nil {
		if cmdExe := strings.TrimSpace(resolveSysExe("cmd.exe")); cmdExe != "" {
			return "cmd", cmdExe
		}
	}
	return "cmd", "cmd.exe"
}

const maxInlinePowerShellPathLen = 6144

func extractEnvValue(env []string, key string) string {
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && strings.EqualFold(strings.TrimSpace(k), key) {
			return v
		}
	}
	return ""
}

func buildPowerShellBootstrapScript(req WorkspaceLaunchRequest, targetBin string) string {
	var lines []string
	if mergedPath := strings.TrimSpace(extractEnvValue(req.MergedEnv, "PATH")); mergedPath != "" && len(mergedPath) <= maxInlinePowerShellPathLen {
		lines = append(lines, fmt.Sprintf("$env:PATH = %s", cmdutil.QuotePowerShellLiteral(mergedPath)))
	} else {
		var cleanPaths []string
		for _, p := range req.ExtraPaths {
			if t := strings.TrimSpace(p); t != "" {
				cleanPaths = append(cleanPaths, t)
			}
		}
		if len(mergedPath) > maxInlinePowerShellPathLen || len(cleanPaths) > 0 {
			var sources []string
			if len(cleanPaths) > 0 {
				sources = append(sources, cmdutil.QuotePowerShellLiteral(strings.Join(cleanPaths, ";")))
			}
			sources = append(sources,
				"[Environment]::GetEnvironmentVariable('Path','Machine')",
				"[Environment]::GetEnvironmentVariable('Path','User')",
				"$env:PATH",
			)
			lines = append(lines, fmt.Sprintf(
				"$_s = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::OrdinalIgnoreCase); $env:PATH = (@(%s) -join ';' -split ';' | ForEach-Object { $_.Trim() } | Where-Object { $_ -and $_s.Add($_) }) -join ';'",
				strings.Join(sources, ", "),
			))
		}
	}
	seenUnset := map[string]struct{}{}
	for _, k := range append([]string{"NODE_OPTIONS"}, req.UnsetEnv...) {
		tk := strings.TrimSpace(k)
		if tk == "" {
			continue
		}
		low := strings.ToLower(tk)
		if _, dup := seenUnset[low]; dup {
			continue
		}
		seenUnset[low] = struct{}{}
		lines = append(lines, fmt.Sprintf("Remove-Item -Path ('Env:' + %s) -ErrorAction SilentlyContinue", cmdutil.QuotePowerShellLiteral(tk)))
	}
	lines = append(lines, formatPowerShellLaunchCommand(targetBin, req.Args))
	return strings.Join(lines, "\n")
}

func encodePowerShellUTF16LEBase64(script string) string {
	u16 := utf16.Encode([]rune(script))
	buf := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(buf[i*2:], v)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func buildPowerShellShellArgs(targetBin, encodedCmd string) []string {
	args := []string{"-NoLogo", "-NoProfile", "-NoExit"}
	if strings.EqualFold(filepath.Ext(strings.TrimSpace(targetBin)), ".ps1") {
		args = append(args, "-ExecutionPolicy", "Bypass")
	}
	return append(args, "-EncodedCommand", encodedCmd)
}

func buildPowerShellCmdLine(shellExe, targetBin, encodedCmd string) string {
	return syscall.EscapeArg(shellExe) + " " + strings.Join(buildPowerShellShellArgs(targetBin, encodedCmd), " ")
}

func buildWTLaunchArgs(workspaceDir, shellExe, targetBin, encodedCmd string) ([]string, bool) {
	d := strings.TrimSpace(workspaceDir)
	if strings.ContainsRune(d, ';') {
		return nil, false
	}
	args := []string{"-w", "new"}
	if d != "" {
		args = append(args, "-d", d)
	}
	args = append(args, "--", shellExe)
	return append(args, buildPowerShellShellArgs(targetBin, encodedCmd)...), true
}

func quoteCmdArg(arg string) (string, error) {
	if strings.ContainsAny(arg, "\r\n\x00") {
		return "", errors.New(i18n.T("启动参数包含非法换行或空字符", "launch argument contains illegal newline or NUL byte"))
	}
	var b strings.Builder
	b.Grow(len(arg) + 8)
	b.WriteByte('"')
	bsCount := 0
	for i := 0; i < len(arg); i++ {
		switch c := arg[i]; c {
		case '\\':
			bsCount++
		case '"':
			for j := 0; j < bsCount*2; j++ {
				b.WriteByte('\\')
			}
			bsCount = 0
			b.WriteString(`""`)
		case '%':
			for j := 0; j < bsCount*2; j++ {
				b.WriteByte('\\')
			}
			bsCount = 0
			b.WriteString(`"^%"`)
		default:
			for j := 0; j < bsCount; j++ {
				b.WriteByte('\\')
			}
			bsCount = 0
			b.WriteByte(c)
		}
	}
	for j := 0; j < bsCount*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String(), nil
}

func formatCmdLaunchCommandLine(cmdExe, targetBin string, args []string) (string, error) {
	quotedExe, err := quoteCmdArg(cmdExe)
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(args)+1)
	quotedBin, err := quoteCmdArg(targetBin)
	if err != nil {
		return "", err
	}
	parts = append(parts, quotedBin)
	for _, a := range args {
		qa, aErr := quoteCmdArg(a)
		if aErr != nil {
			return "", aErr
		}
		parts = append(parts, qa)
	}
	return quotedExe + ` /d /s /k "` + strings.Join(parts, " ") + `"`, nil
}

func defaultLaunchWorkspace(req WorkspaceLaunchRequest) error {
	targetBin := strings.TrimSpace(req.BinaryPath)
	if targetBin == "" {
		targetBin = strings.TrimSpace(req.BinaryName)
	}
	if targetBin == "" {
		targetBin = "codex"
	}

	shellKind, shellExe := resolveWindowsLaunchShell(
		req.AppHome,
		exec.LookPath,
		os.Stat,
		func(rel string) string { return cmdutil.ResolveSystemExe(nil, rel) },
	)

	if shellKind == "pwsh" || shellKind == "powershell" {
		encoded := encodePowerShellUTF16LEBase64(buildPowerShellBootstrapScript(req, targetBin))
		if len(req.ExtraEnv) == 0 {
			if wtArgs, ok := buildWTLaunchArgs(req.WorkspaceDir, shellExe, targetBin, encoded); ok {
				if wtExe := detect.FindWindowsTerminalExe(); wtExe != "" {
					wtCmd := exec.Command(wtExe, wtArgs...)
					wtCmd.Dir, wtCmd.Env = req.WorkspaceDir, req.MergedEnv
					if err := startDetachedTerminal(wtCmd); err == nil {
						return nil
					}
				}
			}
		}
		return startDetachedConsoleProcess(shellExe, buildPowerShellCmdLine(shellExe, targetBin, encoded), req.WorkspaceDir, req.MergedEnv)
	}

	if shellExe == "" {
		shellExe = cmdutil.ResolveSystemExe(nil, "cmd.exe")
	}
	cmdLine, err := formatCmdLaunchCommandLine(shellExe, targetBin, req.Args)
	if err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	return startDetachedConsoleProcess(shellExe, cmdLine, req.WorkspaceDir, req.MergedEnv)
}

func buildUnicodeEnvBlock(env []string) ([]uint16, error) {
	if len(env) == 0 {
		return nil, nil
	}
	var block []uint16
	for _, entry := range env {
		if strings.IndexByte(entry, 0) >= 0 {
			return nil, errors.New("environment entry contains NUL byte")
		}
		block = append(block, utf16.Encode([]rune(entry))...)
		block = append(block, 0)
	}
	block = append(block, 0)
	return block, nil
}

// startDetachedConsoleProcess spawns a console shell in a fresh console window without
// binding Go's os.DevNull handles (which causes -NoExit shells and interactive CLIs to see immediate EOF).
func startDetachedConsoleProcess(exePath, cmdLine, workDir string, env []string) error {
	appPtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	cmdPtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	var dirPtr *uint16
	if d := strings.TrimSpace(workDir); d != "" {
		if dirPtr, err = windows.UTF16PtrFromString(d); err != nil {
			return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
		}
	}
	envBlock, err := buildUnicodeEnvBlock(env)
	if err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	var envPtr *uint16
	flags := uint32(windows.CREATE_NEW_CONSOLE)
	if len(envBlock) > 0 {
		envPtr = &envBlock[0]
		flags |= windows.CREATE_UNICODE_ENVIRONMENT
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(appPtr, cmdPtr, nil, nil, false, flags, envPtr, dirPtr, &si, &pi); err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	_ = windows.CloseHandle(pi.Thread)
	_ = windows.CloseHandle(pi.Process)
	return nil
}

func startDetachedTerminal(c *exec.Cmd) error {
	if err := c.Start(); err != nil {
		return fmt.Errorf(i18n.T("启动终端进程失败：%w", "failed to start terminal process: %w"), err)
	}
	if c.Process != nil {
		_ = c.Process.Release()
	}
	return nil
}
