//go:build windows

package detect

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"golang.org/x/sys/windows/registry"
)

const appModelPackagesSubkey = `Software\Classes\Local Settings\Software\Microsoft\Windows\CurrentVersion\AppModel\Repository\Packages`

// DetectAppxPackageFast performs a strictly zero-subprocess (<2ms) read-only
// AppModel registry lookup for an installed Microsoft Store / MSIX package.
func DetectAppxPackageFast(opts AppxMatchOptions) (AppxPackageInfo, bool) {
	info, found, err := detectAppxFromAppModelRegistry(opts)
	if err != nil {
		return AppxPackageInfo{}, false
	}
	return info, found
}

func detectAppxFromAppModelRegistry(opts AppxMatchOptions) (AppxPackageInfo, bool, error) {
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
		return ReadRegistryStringValue(
			registry.CURRENT_USER,
			appModelPackagesSubkey+`\`+subkey,
			"PackageRootFolder",
		)
	}
	return detectAppxFromAppModel(opts, listSubkeys, readRoot, os.Stat)
}

// DetectAppxPackage performs a fast (<5ms) read-only AppModel registry lookup for
// an installed Microsoft Store / MSIX package, falling back to Get-AppxPackage only
// when the AppModel registry key cannot be opened.
func DetectAppxPackage(ctx context.Context, opts AppxMatchOptions) (AppxPackageInfo, bool) {
	if info, found, err := detectAppxFromAppModelRegistry(opts); err == nil {
		return info, found
	}

	// Fallback: bounded PowerShell Get-AppxPackage lookup.
	filter := buildAppxPSFilter(opts)
	if filter == "" {
		return AppxPackageInfo{}, false
	}
	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	psArgs := []string{
		"-NoProfile",
		"-NonInteractive",
		"-Command",
		filter,
	}
	cmd, err := cmdutil.PrepareCommand(qCtx, psExe, psArgs, nil)
	if err != nil {
		return AppxPackageInfo{}, false
	}
	out, err := cmdutil.Output(cmd)
	if err != nil {
		return AppxPackageInfo{}, false
	}
	fullName := strings.TrimSpace(string(out))
	if fullName == "" {
		return AppxPackageInfo{}, false
	}
	parts := strings.Split(fullName, "_")
	info := AppxPackageInfo{PackageFullName: fullName}
	if len(parts) >= 2 {
		info.PackageName = parts[0]
		info.ArchVersion = parts[1]
	}
	return info, true
}

func buildAppxPSFilter(opts AppxMatchOptions) string {
	var exclClauses []string
	for _, raw := range opts.ExcludeSubstrings {
		if e := strings.TrimSpace(raw); e != "" {
			exclClauses = append(exclClauses, "$_.Name -notlike "+cmdutil.QuotePowerShellLiteral("*"+e+"*"))
		}
	}
	buildWhere := func(baseClauses []string) string {
		all := append(baseClauses, exclClauses...)
		return "Where-Object { " + strings.Join(all, " -and ") + " }"
	}
	if exact := strings.TrimSpace(opts.ExactName); exact != "" {
		where := buildWhere([]string{"-not $_.IsFramework", "$_.Name -eq " + cmdutil.QuotePowerShellLiteral(exact)})
		return "Get-AppxPackage -Name " + cmdutil.QuotePowerShellLiteral(exact) + " | " + where + " | Select-Object -First 1 -ExpandProperty PackageFullName"
	}
	var needles []string
	for _, raw := range opts.NameContains {
		if n := strings.TrimSpace(raw); n != "" {
			needles = append(needles, n)
		}
	}
	if len(needles) == 0 {
		return ""
	}
	likeClauses := make([]string, 0, len(needles))
	for _, n := range needles {
		likeClauses = append(likeClauses, "$_.Name -like "+cmdutil.QuotePowerShellLiteral("*"+n+"*"))
	}
	src := "Get-AppxPackage"
	if len(needles) == 1 {
		src += " -Name " + cmdutil.QuotePowerShellLiteral("*"+needles[0]+"*")
	}
	where := buildWhere([]string{"-not $_.IsFramework", "(" + strings.Join(likeClauses, " -or ") + ")"})
	return src + " | " + where + " | Select-Object -First 1 -ExpandProperty PackageFullName"
}
