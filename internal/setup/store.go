package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (r *Runner) installStoreAppComponent(ctx context.Context, componentID string) (ComponentInstallResult, error) {
	spec, ok := catalog.GetComponent(componentID)
	if !ok {
		err := fmt.Errorf("unknown store component: %s", componentID)
		return ComponentInstallResult{ID: componentID, DisplayName: componentID, Success: false, Detail: err.Error()}, err
	}
	displayName := spec.DisplayName

	var beforePr ComponentProbe
	var installedVer string
	if r.ProbeComponentFn != nil {
		beforePr = r.ProbeComponentFn(ctx, componentID)
		if beforePr.Installed {
			installedVer = strings.TrimSpace(beforePr.Version)
		}
	}
	wasExternal := beforePr.Installed && !beforePr.Managed

	var customFn func(context.Context) (string, string, error)
	if r.StoreAppInstallerFn != nil {
		customFn = func(ctx context.Context) (string, string, error) {
			return r.StoreAppInstallerFn(ctx, componentID)
		}
	} else if componentID == catalog.ComponentCodexApp && r.CodexAppInstallerFn != nil {
		customFn = r.CodexAppInstallerFn
	}
	if customFn != nil {
		channel, detail, err := customFn(ctx)
		if err != nil {
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: channel, Detail: err.Error()}, err
		}
		if !wasExternal {
			if saveErr := r.recordManagedStoreApp(ctx, componentID, channel, ""); saveErr != nil {
				if r.UI != nil {
					r.UI.Warn(saveErr.Error())
				}
				return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: channel, Detail: saveErr.Error()}, saveErr
			}
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Channel: channel, Detail: detail}, nil
	}

	proxyCfg := r.resolveProxy(ctx)
	r.emitProxy(proxyCfg)
	dlClient := r.httpClientFor(0, proxyCfg)

	base := msstore.StoreAppInstaller{
		AppHome: r.AppHome, TargetOS: r.targetOS(nil), TargetArch: r.targetArch(),
		InstalledVersion: installedVer,
		HTTPClient:       dlClient, Runner: r.CmdRunner,
		Progress: r.progressLogger(i18n.Tf("%s 下载进度", "%s download progress", displayName)),
		LogInfo:  func(msg string) { r.UI.Info(msg) }, LogWarn: func(msg string) { r.UI.Warn(msg) },
	}

	var inst *msstore.StoreAppInstaller
	var manualGuide []string
	switch componentID {
	case catalog.ComponentWT:
		inst = msstore.NewWindowsTerminalInstaller(base)
		manualGuide = []string{
			i18n.T("请打开 Microsoft Store 搜索 Windows Terminal（9N0DX20HK701）安装。", "Open Microsoft Store and install Windows Terminal (9N0DX20HK701)."),
		}
	default:
		base.CustomMSIXURL = strings.TrimSpace(os.Getenv("AGENT_ONBOARD_CODEX_APP_URL"))
		inst = msstore.NewCodexAppInstaller(base)
		manualGuide = codex.CodexAppManualGuide()
	}

	if beforePr.Installed && strings.TrimSpace(base.CustomMSIXURL) == "" {
		if info, lErr := inst.ResolveLatestVersion(ctx); lErr == nil {
			if _, avail := msstore.EvaluateStoreUpdate(beforePr.Version, beforePr.BundleVersion, info); !avail {
				ver := catalog.NormalizeVersion(installedVer)
				detail := i18n.T("已是最新版本", "Already up to date")
				if ver != "" {
					detail = i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
				}
				r.UI.OK(displayName + ": " + detail)
				return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Skipped: true, Detail: detail}, nil
			}
		}
	}

	res, err := inst.Install(ctx)
	if err != nil {
		if errors.Is(err, install.ErrElevationCanceled) {
			ue := &ui.UserError{
				Title: i18n.Tf("已取消 Windows 管理员授权，未完成 %s 安装/更新", "Windows administrator elevation canceled; %s install/update did not complete", displayName),
				Cause: i18n.T("你在系统管理员权限确认窗口中点击了「取消」（安装包已保留在本地缓存，再次点击即可直接安装，无需重新下载）。", "You canceled the Windows administrator elevation prompt (the installer package is kept in local cache; click again to install immediately without re-downloading)."),
				Err:   install.ErrElevationCanceled,
			}
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Detail: ue.Error()}, ue
		}
		ue := &ui.UserError{Title: i18n.Tf("安装 %s 未完成", "%s installation did not complete", displayName), Cause: err.Error(), Fix: manualGuide, Err: err}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Detail: ue.Error()}, ue
	}
	if res.Skipped {
		r.UI.OK(displayName + ": " + res.Detail)
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Skipped: true, Channel: string(res.Channel), Detail: res.Detail}, nil
	}
	var afterLoc string
	if installedVer != "" && r.ProbeComponentFn != nil {
		afterPr := r.ProbeComponentFn(ctx, componentID)
		afterLoc = afterPr.Location
		afterVer := strings.TrimSpace(afterPr.Version)
		archUpgraded := catalog.IsUpdateAvailable(installedVer, afterVer)
		bundleUpgraded := strings.TrimSpace(beforePr.BundleVersion) != "" &&
			strings.TrimSpace(afterPr.BundleVersion) != "" &&
			catalog.IsUpdateAvailable(beforePr.BundleVersion, afterPr.BundleVersion)
		if !afterPr.Installed || (!archUpgraded && !bundleUpgraded) {
			shownAfter := afterVer
			if shownAfter == "" {
				shownAfter = i18n.T("未知", "unknown")
			}
			ue := &ui.UserError{
				Title: i18n.Tf("%s 升级未生效（版本未变化）", "%s upgrade did not take effect (version unchanged)", displayName),
				Cause: i18n.Tf("安装通道（%s）执行完成，但本机版本仍为 %s（未高于升级前的 %s）。微软商店或 CDN 可能尚未放量最新安装包。", "Channel (%s) completed, but the local version is still %s (not newer than %s). The Store or CDN may not have rolled out a newer package yet.", res.Channel, shownAfter, installedVer),
				Fix:   manualGuide,
			}
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: string(res.Channel), Detail: ue.Error()}, ue
		}
	}
	if !wasExternal {
		if saveErr := r.recordManagedStoreApp(ctx, componentID, string(res.Channel), afterLoc); saveErr != nil {
			if r.UI != nil {
				r.UI.Warn(saveErr.Error())
			}
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: string(res.Channel), Detail: saveErr.Error()}, saveErr
		}
	}
	if r.UI != nil {
		r.UI.OK(res.Detail)
	}
	return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Channel: string(res.Channel), Detail: res.Detail}, nil
}

func extractStorePackageName(location string) string {
	inner, ok := catalog.ExtractStorePackageInner(location)
	if !ok {
		return ""
	}
	pkgName, _, _ := strings.Cut(inner, "_")
	return strings.TrimSpace(pkgName)
}

func isSafeStoreAppxPackageName(componentID, pkgName string) bool {
	pkg := strings.TrimSpace(pkgName)
	if pkg == "" {
		return false
	}
	for i := 0; i < len(pkg); i++ {
		c := pkg[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_') {
			return false
		}
	}
	low := strings.ToLower(pkg)
	switch componentID {
	case catalog.ComponentCodexApp:
		return strings.Contains(low, "codex")
	case catalog.ComponentWT:
		return strings.EqualFold(pkg, catalog.AppxNameWT)
	default:
		return false
	}
}

func (r *Runner) recordManagedStoreApp(ctx context.Context, componentID, channel, probedLocation string) error {
	if strings.TrimSpace(r.AppHome) == "" {
		return nil
	}
	spec, ok := catalog.GetComponent(componentID)
	if !ok {
		return nil
	}
	pkgName := spec.AppxPackageName
	loc := strings.TrimSpace(probedLocation)
	if loc == "" && r.ProbeComponentFn != nil {
		if pr := r.ProbeComponentFn(ctx, componentID); pr.Installed {
			loc = pr.Location
		}
	}
	if detectedPkg := extractStorePackageName(loc); detectedPkg != "" && isSafeStoreAppxPackageName(componentID, detectedPkg) {
		pkgName = detectedPkg
	}
	if !isSafeStoreAppxPackageName(componentID, pkgName) {
		return nil
	}
	st, err := r.loadOrRecoverState()
	if err != nil {
		return install.StateSaveAfterInstallErr(spec.DisplayName, err)
	}
	now := time.Now().UTC()
	if r.NowFn != nil {
		now = r.NowFn().UTC()
	}

	if componentID == catalog.ComponentCodexApp {
		tg := st.EnsureTarget(catalog.ComponentCodexApp)
		tg.AuthScope = catalog.AuthScopeCodex
		tg.InstallKind = state.InstallKindMSStore
		tg.ManagedInstall = true
		tg.PackageName = pkgName
		tg.Channel = strings.TrimSpace(channel)
		if tg.InstalledAt.IsZero() {
			tg.InstalledAt = now
		}
		if a, ok := r.registry().Get(catalog.ComponentCodexApp); ok && a != nil && tg.ConfigHome == "" {
			deps := r.installDeps(a, nil, nil, "windows")
			if cfgHome, hErr := a.ConfigHome(deps); hErr == nil && cfgHome != "" {
				tg.ConfigHome = cfgHome
			}
		}
		st.MarkTargetStep(catalog.ComponentCodexApp, "install")
	} else {
		rt := st.EnsureRuntime(componentID)
		rt.InstallKind = state.InstallKindMSStore
		rt.PackageName = pkgName
		if rt.InstalledAt.IsZero() {
			rt.InstalledAt = now
		}
	}
	if err := state.Save(r.AppHome, st); err != nil {
		return install.StateSaveAfterInstallErr(spec.DisplayName, err)
	}
	return nil
}

func buildRemoveStoreAppxCommand(pkgName string) string {
	return fmt.Sprintf(
		"$ErrorActionPreference='Stop'; $pkgs = @(Get-AppxPackage | Where-Object { -not $_.IsFramework -and $_.Name -eq '%s' }); foreach ($p in $pkgs) { Remove-AppxPackage -Package $p.PackageFullName }",
		pkgName,
	)
}

// UninstallManagedStoreApp validates allowlist/platform and removes a managed Microsoft Store Appx package.
func (r *Runner) UninstallManagedStoreApp(ctx context.Context, componentID, pkgName string) error {
	spec, _ := catalog.GetComponent(componentID)
	displayName := spec.DisplayName
	if displayName == "" {
		displayName = componentID
	}
	targetOS := strings.ToLower(strings.TrimSpace(r.targetOS(nil)))
	if targetOS != "windows" {
		return &ui.UserError{
			Title: i18n.Tf("当前系统不支持自动卸载 %s", "Automatic %s uninstall is not supported on this OS", displayName),
			Cause: i18n.Tf("%s 自动卸载仅支持 Windows（当前系统：%s）。", "Automatic %s uninstall is only supported on Windows (current OS: %s).", displayName, targetOS),
			Fix:   []string{i18n.Tf("请通过系统应用管理手动卸载 %s。", "Uninstall %s manually via your OS app manager.", displayName)},
		}
	}
	pkg := strings.TrimSpace(pkgName)
	if pkg == "" {
		pkg = spec.AppxPackageName
	}
	if !isSafeStoreAppxPackageName(componentID, pkg) {
		return &ui.UserError{
			Title: i18n.Tf("拒绝卸载非白名单应用包：%s", "Refused to uninstall non-allowlisted package: %s", pkg),
			Cause: i18n.Tf("包名 %q 不符合 %s 安全白名单，已中止操作。", "Package %q does not match the %s safety allowlist; aborted.", pkg, displayName),
			Fix:   []string{i18n.T("如需移除其他桌面应用，请在 Windows「设置 -> 应用」中手动卸载。", "Uninstall other desktop apps manually in Windows Settings -> Apps.")},
		}
	}
	out, err := r.execRemoveStoreAppx(ctx, displayName, pkg)
	if err != nil {
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			return fmt.Errorf(i18n.T("卸载 %s（%s）失败：%w (%s)", "failed to uninstall %s (%s): %w (%s)"), displayName, pkg, err, trimmed)
		}
		return fmt.Errorf(i18n.T("卸载 %s（%s）失败：%w", "failed to uninstall %s (%s): %w"), displayName, pkg, err)
	}
	return nil
}
