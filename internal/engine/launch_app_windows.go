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
	"golang.org/x/sys/windows/registry"
)

const winAppModelPackagesSubkey = `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`

type appxManifestXML struct {
	Applications struct {
		Apps []struct {
			ID string `xml:"Id,attr"`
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
	for _, app := range m.Applications.Apps {
		if id := strings.TrimSpace(app.ID); id != "" {
			return id, true
		}
	}
	return "", false
}

func extractStorePackageFullName(location string) (string, bool) {
	s := strings.TrimSpace(location)
	if !strings.HasPrefix(s, "Microsoft Store (") || !strings.HasSuffix(s, ")") {
		return "", false
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "Microsoft Store ("), ")"))
	if inner == "" {
		return "", false
	}
	return inner, true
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
	cmd, err := cmdutil.PrepareCommand(qCtx, psExe, []string{"-NoProfile", "-NonInteractive", "-Command", psScript}, nil)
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
	loc := strings.TrimSpace(location)
	if loc == "" {
		return errors.New("未找到桌面应用的安装路径")
	}

	// 1. Direct local executable path (e.g. %LOCALAPPDATA%\...\Codex.exe).
	if filepath.IsAbs(loc) {
		if info, err := os.Stat(loc); err == nil && !info.IsDir() {
			cmd := exec.Command(loc)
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
			return fmt.Errorf("无法解析商店应用 %s 的启动入口（AppID）", pkgFullName)
		}
		cmd := exec.Command("explorer.exe", `shell:AppsFolder\`+aumid)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		return nil
	}

	return fmt.Errorf("无法识别桌面应用启动路径：%s", loc)
}
