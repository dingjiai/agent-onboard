//go:build windows

package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"golang.org/x/sys/windows/registry"
)

const appModelPackagesSubkey = `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`

// DetectCodexApp performs a read-only check for OpenAI Codex / ChatGPT Desktop on Windows.
func DetectCodexApp(ctx context.Context) (bool, string) {
	candidates := codexAppFileCandidates(os.Getenv("LOCALAPPDATA"), os.Getenv("ProgramFiles"))
	for _, p := range candidates {
		if !filepath.IsAbs(p) {
			continue
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return true, p
		}
	}

	// Fast (<5ms) read-only AppModel registry lookup; only fall back to PowerShell
	// if opening/enumerating the AppModel registry key fails.
	listSubkeys := func() ([]string, error) {
		k, err := registry.OpenKey(
			registry.CURRENT_USER,
			appModelPackagesSubkey,
			registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE,
		)
		if err != nil {
			return nil, err
		}
		defer k.Close()
		return k.ReadSubKeyNames(-1)
	}
	readRoot := func(subkey string) string {
		return readCodexRegistryStringValue(
			registry.CURRENT_USER,
			appModelPackagesSubkey+`\`+subkey,
			"PackageRootFolder",
		)
	}
	if pkg, found, err := detectCodexAppFromAppModel(listSubkeys, readRoot, os.Stat); err == nil {
		if found {
			return true, "Microsoft Store (" + pkg + ")"
		}
		return false, ""
	}

	// Fallback: check Microsoft Store AppX packages read-only with a short timeout.
	qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	psArgs := []string{
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		"Get-AppxPackage | Where-Object { -not $_.IsFramework -and ($_.Name -like '*OpenAI*' -or $_.Name -like '*ChatGPT*' -or $_.Name -like '*Codex*') } | Select-Object -First 1 -ExpandProperty PackageFullName",
	}
	baseEnv := sanitizePowerShellBaseEnv(os.Environ(), func(p string) bool {
		info, err := os.Stat(p)
		return err == nil && info.IsDir()
	})
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(qCtx, windowsPowerShellPath(), psArgs, baseEnv, nil)
	if err == nil {
		out, err := cmdutil.Output(cmd)
		if err == nil {
			if pkg := strings.TrimSpace(string(out)); pkg != "" {
				return true, "Microsoft Store (" + pkg + ")"
			}
		}
	}
	return false, ""
}

func readCodexRegistryStringValue(root registry.Key, subkey, name string) string {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	val, valType, err := k.GetStringValue(name)
	if err != nil {
		return ""
	}
	if valType == registry.EXPAND_SZ {
		if expanded, expErr := registry.ExpandString(val); expErr == nil {
			val = expanded
		}
	}
	return strings.TrimSpace(val)
}

func codexAppFileCandidates(localAppData, progFiles string) []string {
	var candidates []string
	if base := strings.TrimSpace(localAppData); base != "" && filepath.IsAbs(base) {
		candidates = append(candidates,
			filepath.Join(base, "Programs", "Codex", "Codex.exe"),
			filepath.Join(base, "OpenAI", "Codex", "Codex.exe"),
			filepath.Join(base, "Programs", "ChatGPT", "ChatGPT.exe"),
		)
	}
	if base := strings.TrimSpace(progFiles); base != "" && filepath.IsAbs(base) {
		candidates = append(candidates,
			filepath.Join(base, "ChatGPT", "ChatGPT.exe"),
			filepath.Join(base, "Codex", "Codex.exe"),
		)
	}
	return candidates
}

func detectCodexAppFromAppModel(
	listSubkeys func() ([]string, error),
	readRoot func(string) string,
	statFn func(string) (os.FileInfo, error),
) (pkg string, found bool, err error) {
	if listSubkeys == nil {
		return "", false, errors.New("appmodel subkey lister is nil")
	}
	subkeys, err := listSubkeys()
	if err != nil {
		return "", false, err
	}
	var fallbackPkg string
	for _, rawSubkey := range subkeys {
		subkey := strings.TrimSpace(rawSubkey)
		if subkey == "" {
			continue
		}
		pkgName, _, _ := strings.Cut(subkey, "_")
		lowerPkgName := strings.ToLower(pkgName)
		isCodex := strings.Contains(lowerPkgName, "codex")
		if !isCodex &&
			!strings.Contains(lowerPkgName, "openai") &&
			!strings.Contains(lowerPkgName, "chatgpt") {
			continue
		}
		if strings.Contains(lowerPkgName, "runtime") {
			continue
		}
		if readRoot == nil || statFn == nil {
			continue
		}
		root := strings.TrimSpace(readRoot(subkey))
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		info, statErr := statFn(root)
		if statErr != nil {
			if !errors.Is(statErr, os.ErrPermission) {
				continue
			}
		} else if info == nil || !info.IsDir() {
			continue
		}
		if isCodex {
			return subkey, true, nil
		}
		if fallbackPkg == "" {
			fallbackPkg = subkey
		}
	}
	if fallbackPkg != "" {
		return fallbackPkg, true, nil
	}
	return "", false, nil
}

func sanitizePowerShellBaseEnv(base []string, isDir func(string) bool) []string {
	sysRoot := lookupWindowsEnvValue(base, "SystemRoot")
	if sysRoot == "" {
		sysRoot = lookupWindowsEnvValue(base, "WINDIR")
	}
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	cleaned := cmdutil.UnsetEnv(base, "PSModulePath")
	modulesDir := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "Modules")
	if isDir != nil && isDir(modulesDir) {
		cleaned = cmdutil.MergeEnv(cleaned, []string{"PSModulePath=" + modulesDir})
	}
	return cleaned
}

func lookupWindowsEnvValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		entry := env[i]
		if entry == "" || entry[0] == '=' {
			continue
		}
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		if strings.EqualFold(entry[:idx], name) {
			if trimmed := strings.TrimSpace(entry[idx+1:]); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func windowsPowerShellPath() string {
	return resolveWindowsPowerShellPath(os.Getenv("SystemRoot"), func(p string) bool {
		info, err := os.Stat(p)
		return err == nil && !info.IsDir()
	})
}

func resolveWindowsPowerShellPath(systemRoot string, exists func(string) bool) string {
	root := strings.TrimSpace(systemRoot)
	if root == "" {
		root = `C:\Windows`
	}
	candidate := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if exists != nil && exists(candidate) {
		return candidate
	}
	return "powershell"
}
