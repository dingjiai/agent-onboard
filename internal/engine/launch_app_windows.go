//go:build windows

package engine

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows/registry"
)

const winAppModelPackagesSubkey = `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`

type appxManifestXML struct {
	Applications struct {
		Apps []struct {
			ID         string `xml:"Id,attr"`
			Executable string `xml:"Executable,attr"`
		} `xml:"Application"`
	} `xml:"Applications"`
}

func packageFamilyNameFromFullName(fullName string) (string, bool) {
	parts := strings.Split(strings.TrimSpace(fullName), "_")
	if len(parts) < 5 {
		return "", false
	}
	name := strings.TrimSpace(parts[0])
	pubID := strings.TrimSpace(parts[len(parts)-1])
	if name == "" || pubID == "" {
		return "", false
	}
	return name + "_" + pubID, true
}

func parseFirstAppIDFromManifest(data []byte) (string, bool) {
	var m appxManifestXML
	if err := xml.Unmarshal(data, &m); err != nil {
		return "", false
	}
	var fallback string
	for _, app := range m.Applications.Apps {
		id := strings.TrimSpace(app.ID)
		if id == "" {
			continue
		}
		if strings.Contains(strings.ToLower(strings.TrimSpace(app.Executable)), "codex.exe") {
			return id, true
		}
		if fallback == "" {
			fallback = id
		}
	}
	if fallback != "" {
		return fallback, true
	}
	return "", false
}

func extractStorePackageFullName(location string) (string, bool) {
	return extractStorePackageInner(location)
}

func resolveStoreAUMIDFromRegistry(pkgFullName string) (string, bool) {
	pfn, ok := packageFamilyNameFromFullName(pkgFullName)
	if !ok {
		return "", false
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, winAppModelPackagesSubkey+`\`+pkgFullName, registry.QUERY_VALUE)
	if err != nil {
		return "", false
	}
	defer k.Close()
	rootFolder, valType, err := k.GetStringValue("PackageRootFolder")
	if err != nil || strings.TrimSpace(rootFolder) == "" {
		return "", false
	}
	if valType == registry.EXPAND_SZ {
		if expanded, expErr := registry.ExpandString(rootFolder); expErr == nil {
			rootFolder = expanded
		}
	}
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(rootFolder), "AppxManifest.xml"))
	if err != nil {
		return "", false
	}
	appID, ok := parseFirstAppIDFromManifest(data)
	if !ok {
		return "", false
	}
	return pfn + "!" + appID, true
}

func resolveStoreAUMIDViaStartApps(ctx context.Context, pkgFullName string) (string, bool) {
	pfn, ok := packageFamilyNameFromFullName(pkgFullName)
	if !ok {
		return "", false
	}
	qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	safePFN := strings.ReplaceAll(pfn, "'", "''")
	psScript := fmt.Sprintf(
		"Get-StartApps | Where-Object { $_.AppID -like '%s!*' } | Select-Object -First 1 -ExpandProperty AppID",
		safePFN,
	)
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	baseEnv := sanitizePSBaseEnv(os.Environ())
	cmd, err := cmdutil.PrepareCommandWithBaseEnv(qCtx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", psScript}, baseEnv, nil)
	if err != nil {
		return "", false
	}
	out, err := cmdutil.Output(cmd)
	if err != nil {
		return "", false
	}
	aumid := strings.TrimSpace(string(out))
	if aumid == "" {
		return "", false
	}
	return aumid, true
}

func defaultLaunchDesktopApp(ctx context.Context, location string) error {
	return defaultLaunchDesktopAppWithEnv(ctx, location, nil)
}

func defaultLaunchDesktopAppWithEnv(ctx context.Context, location string, env []string) error {
	loc := strings.TrimSpace(location)
	if loc == "" {
		return errors.New(i18n.T("未找到桌面应用的安装路径", "desktop application path not found"))
	}

	// 1. Direct local executable path (e.g. %LOCALAPPDATA%\...\Codex.exe).
	if filepath.IsAbs(loc) {
		if info, err := os.Stat(loc); err == nil && !info.IsDir() {
			cmd := exec.Command(loc)
			if len(env) > 0 {
				cmd.Env = env
			}
			if err := cmd.Start(); err != nil {
				return err
			}
			_ = cmd.Process.Release()
			return nil
		}
	}

	// 2. Microsoft Store / MSIX package -> resolve exact AUMID via AppxManifest.xml or Get-StartApps.
	if pkgFullName, ok := extractStorePackageFullName(loc); ok {
		aumid, found := resolveStoreAUMIDFromRegistry(pkgFullName)
		if !found {
			aumid, found = resolveStoreAUMIDViaStartApps(ctx, pkgFullName)
		}
		if !found {
			return fmt.Errorf(i18n.T("无法解析商店应用 %s 的启动入口（AppID）", "failed to resolve Store app launch entry (AppID) for %s"), pkgFullName)
		}
		sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
		if sysRoot == "" {
			sysRoot = strings.TrimSpace(os.Getenv("WINDIR"))
		}
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		explorerPath := filepath.Join(sysRoot, "explorer.exe")
		cmd := exec.Command(explorerPath, `shell:AppsFolder\`+aumid)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		return nil
	}

	return fmt.Errorf(i18n.T("无法识别桌面应用启动路径：%s", "unrecognized desktop app launch path: %s"), loc)
}

func sanitizePSBaseEnv(base []string) []string {
	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = strings.TrimSpace(os.Getenv("WINDIR"))
	}
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	cleaned := cmdutil.UnsetEnv(base, "PSModulePath")
	modulesDir := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "Modules")
	if info, err := os.Stat(modulesDir); err == nil && info.IsDir() {
		cleaned = cmdutil.MergeEnv(cleaned, []string{"PSModulePath=" + modulesDir})
	}
	return cleaned
}
