package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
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
	dlClient, closeClient := r.scopedHTTPClient(0, proxyCfg)
	defer closeClient()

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
				Cause: i18n.T("你在系统管理员权限确认窗口中点击了「取消」（支持服务端摘要校验的通道将复用本地缓存，否则重试时会重新下载校验）。", "You canceled the Windows administrator elevation prompt (channels with server-digest verification will reuse local cache; otherwise retrying will re-download and verify the package)."),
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

func isSafeStoreAppxChars(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func isSafeStoreAppxPackageName(componentID, pkgName string) bool {
	pkg := strings.TrimSpace(pkgName)
	if !isSafeStoreAppxChars(pkg) || strings.Contains(pkg, "_") {
		return false
	}
	low := strings.ToLower(pkg)
	switch componentID {
	case catalog.ComponentCodexApp:
		return strings.Contains(low, "codex") && !strings.Contains(low, "runtime")
	case catalog.ComponentWT:
		return strings.EqualFold(pkg, catalog.AppxNameWT)
	default:
		return false
	}
}

func isSafeStoreAppxPackageFullName(componentID, fullName string) bool {
	full := strings.TrimSpace(fullName)
	if !isSafeStoreAppxChars(full) {
		return false
	}
	parts := strings.Split(full, "_")
	if len(parts) < 5 || parts[0] == "" || parts[1] == "" || parts[len(parts)-1] == "" {
		return false
	}
	return isSafeStoreAppxPackageName(componentID, parts[0])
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

func buildRemoveStoreAppxCommand(pkgRef string) string {
	field := "Name"
	if strings.Contains(pkgRef, "_") {
		field = "PackageFullName"
	}
	return fmt.Sprintf(
		"$ErrorActionPreference='Stop'; $pkgs = @(Get-AppxPackage | Where-Object { -not $_.IsFramework -and $_.%s -eq '%s' }); foreach ($p in $pkgs) { Remove-AppxPackage -Package $p.PackageFullName }",
		field, pkgRef,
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
	if !isSafeStoreAppxPackageName(componentID, pkg) && !isSafeStoreAppxPackageFullName(componentID, pkg) {
		return &ui.UserError{
			Title: i18n.Tf("拒绝卸载非白名单应用包：%s", "Refused to uninstall non-allowlisted package: %s", pkg),
			Cause: i18n.Tf("包名 %q 不符合 %s 安全白名单，已中止操作。", "Package %q does not match the %s safety allowlist; aborted.", pkg, displayName),
			Fix:   []string{i18n.T("如需移除其他桌面应用，请在 Windows「设置 -> 应用」中手动卸载。", "Uninstall other desktop apps manually in Windows Settings -> Apps.")},
		}
	}
	target := pkg
	if !strings.Contains(target, "_") && r.ProbeComponentFn != nil {
		if pr := r.ProbeComponentFn(ctx, componentID); pr.Installed {
			full := strings.TrimSpace(pr.PackageFullName)
			if full == "" {
				full, _ = catalog.ExtractStorePackageInner(pr.Location)
			}
			base, _, hasVer := strings.Cut(full, "_")
			if hasVer && strings.EqualFold(base, pkg) && isSafeStoreAppxPackageFullName(componentID, full) {
				target = full
			}
		}
	}
	out, err := r.execRemoveStoreAppx(ctx, displayName, target)
	if err != nil {
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			return fmt.Errorf(i18n.T("卸载 %s（%s）失败：%w (%s)", "failed to uninstall %s (%s): %w (%s)"), displayName, pkg, err, trimmed)
		}
		return fmt.Errorf(i18n.T("卸载 %s（%s）失败：%w", "failed to uninstall %s (%s): %w"), displayName, pkg, err)
	}
	return nil
}

func (r *Runner) resolvedOSVersion() string {
	if r.DetectOpts != nil && r.DetectOpts.OSOverride != nil {
		o := r.DetectOpts.OSOverride
		if o.Major > 0 {
			prefix := strconv.Itoa(o.Major) + "."
			for _, field := range strings.Fields(o.Display) {
				tok := strings.Trim(field, "(),;")
				if strings.HasPrefix(tok, prefix) {
					return tok
				}
			}
			return strconv.Itoa(o.Major)
		}
		return ""
	}
	if strings.EqualFold(r.targetOS(nil), "darwin") {
		return detect.MacOSProductVersion()
	}
	return ""
}

func (r *Runner) isEmulatedArm64Mac(targetOS string) bool {
	if !strings.EqualFold(targetOS, "darwin") {
		return false
	}
	var osInfo detect.OSInfo
	if r.DetectOpts != nil && r.DetectOpts.OSOverride != nil {
		osInfo = *r.DetectOpts.OSOverride
	} else if runtime.GOOS == "darwin" {
		osInfo = detect.DetectOS()
	}
	return osInfo.Emulated && strings.EqualFold(strings.TrimSpace(osInfo.HostArch), "arm64")
}

func (r *Runner) installMacAppComponent(ctx context.Context, componentID string) (ComponentInstallResult, error) {
	spec, ok := catalog.GetComponent(componentID)
	if !ok || spec.MacApp == nil {
		err := fmt.Errorf("unknown macOS app component: %s", componentID)
		return ComponentInstallResult{ID: componentID, DisplayName: componentID, Success: false, Detail: err.Error()}, err
	}
	displayName := spec.DisplayName
	targetOS := r.targetOS(nil)
	targetArch := r.targetArch()
	userHome := r.resolvedUserHome()

	var customFn func(context.Context) (string, string, error)
	if r.StoreAppInstallerFn != nil {
		customFn = func(ctx context.Context) (string, string, error) {
			return r.StoreAppInstallerFn(ctx, componentID)
		}
	} else if componentID == catalog.ComponentCodexApp && r.CodexAppInstallerFn != nil {
		customFn = r.CodexAppInstallerFn
	}

	if customFn == nil && !spec.SupportsTarget(targetOS, targetArch) {
		var err *ui.UserError
		if r.isEmulatedArm64Mac(targetOS) {
			err = &ui.UserError{
				Title: i18n.Tf("当前正在 Rosetta 2 下运行，请改用原生 arm64 版 agent-onboard 安装 %s", "Running under Rosetta 2; use native arm64 agent-onboard to install %s", displayName),
				Cause: i18n.Tf("当前进程架构为 %s/%s，但宿主机为 Apple Silicon（arm64）。请切换至原生 darwin/arm64 版本的 agent-onboard 后再安装 %s。", "Current binary architecture is %s/%s on an Apple Silicon (arm64) Mac. Switch to the native darwin/arm64 build of agent-onboard to install %s.", targetOS, targetArch, displayName),
				Fix:   []string{i18n.T("请重新运行安装脚本安装原生 arm64 版本，或下载 darwin/arm64 版 agent-onboard。", "Re-run the installer script or download the native darwin/arm64 build of agent-onboard.")},
			}
		} else {
			err = &ui.UserError{
				Title: i18n.Tf("macOS 版 %s 仅支持 Apple Silicon（arm64）", "%s on macOS requires Apple Silicon (arm64)", displayName),
				Cause: i18n.Tf("当前设备平台为 %s/%s，%s macOS 桌面端仅提供 Apple Silicon（arm64）安装包。", "Current platform is %s/%s; %s for macOS is only distributed for Apple Silicon (arm64).", targetOS, targetArch, displayName),
				Fix:   []string{i18n.T("如需在 Intel Mac 上使用，请改用对应终端 CLI 版本。", "On Intel Macs, install the corresponding CLI target instead.")},
			}
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Detail: err.Error()}, err
	}

	var beforePr ComponentProbe
	if r.ProbeComponentFn != nil {
		beforePr = r.ProbeComponentFn(ctx, componentID)
	} else if info, found := detect.ProbeMacApp(userHome, detect.MacAppMatchOptionsFromSpec(spec)); found {
		beforePr = ComponentProbe{
			Installed:       true,
			Version:         catalog.NormalizeVersion(info.Version),
			Location:        info.Path,
			PackageFullName: info.BundleID,
			BundleVersion:   info.BuildVersion,
		}
		if st, sErr := state.LoadReadOnly(r.AppHome, r.Version); sErr == nil && st != nil && st.HasManagedTarget(componentID) {
			if tg := st.Targets[componentID]; tg != nil && tg.InstallKind == state.InstallKindMacApp && tg.InstallDir != "" {
				beforePr.Managed = fsutil.SamePath(strings.TrimSpace(tg.InstallDir), strings.TrimSpace(info.Path))
			}
		}
	}

	if beforePr.Installed && !beforePr.Managed {
		err := &ui.UserError{
			Title: i18n.Tf("已检测到外部安装的 %s，未自动覆盖或另装第二份", "External %s detected; skipping automatic overwrite or duplicate install", displayName),
			Cause: i18n.Tf("检测到电脑上已存在非本工具托管的 %s（%s）。为避免多副本冲突或权限风险，请通过原安装方式或在应用内检查更新。", "An externally installed %s already exists at %s. To avoid duplicate bundles or permission issues, update it via its original method or in-app updater.", displayName, strings.TrimSpace(beforePr.Location)),
			Fix:   []string{i18n.Tf("如需改由本工具托管安装，请先卸载现有 %s 后再重新安装。", "To switch to a managed install, uninstall the existing %s first, then run install again.", displayName)},
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Detail: err.Error()}, err
	}

	if customFn != nil {
		channel, detail, err := customFn(ctx)
		if err != nil {
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: channel, Detail: err.Error()}, err
		}
		installDir := strings.TrimSpace(beforePr.Location)
		if installDir == "" && userHome != "" && len(spec.MacApp.AppNames) > 0 {
			installDir = filepath.Join(userHome, "Applications", spec.MacApp.AppNames[0])
		}
		if saveErr := r.recordManagedMacApp(spec, install.MacAppInstallResult{
			BundleID:   spec.MacApp.BundleID,
			InstallDir: installDir,
			Channel:    channel,
		}); saveErr != nil {
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: channel, Detail: saveErr.Error()}, saveErr
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Channel: channel, Detail: detail}, nil
	}

	proxyCfg := r.resolveProxy(ctx)
	r.emitProxy(proxyCfg)
	dlClient, closeClient := r.scopedHTTPClient(0, proxyCfg)
	defer closeClient()

	var prefetched *install.MacAppRelease
	if beforePr.Installed && beforePr.Managed {
		rel, rErr := install.FetchLatestMacApp(ctx, dlClient, spec, "", targetArch)
		if rErr != nil {
			var fix []string
			if componentID == catalog.ComponentCodexApp {
				fix = codex.CodexAppManualGuideForOS("darwin")
			}
			wrapped := &ui.UserError{
				Title: i18n.Tf("检查 %s 更新失败", "Failed to check %s updates", displayName),
				Cause: rErr.Error(),
				Fix:   fix,
				Err:   rErr,
			}
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Detail: wrapped.Error()}, wrapped
		}
		if !install.EvaluateMacAppUpdate(beforePr.Version, beforePr.BundleVersion, rel.Version, rel.BuildVersion) {
			ver := catalog.NormalizeVersion(beforePr.Version)
			detail := i18n.T("已是最新版本", "Already up to date")
			if ver != "" {
				detail = i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
			}
			if r.UI != nil {
				r.UI.OK(displayName + ": " + detail)
			}
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Skipped: true, Detail: detail}, nil
		}
		prefetched = &rel
	}

	existingManagedDir := ""
	if beforePr.Installed && beforePr.Managed {
		existingManagedDir = strings.TrimSpace(beforePr.Location)
	}
	res, err := install.InstallMacApp(ctx, install.MacAppInstallOptions{
		Spec:               spec,
		AppHome:            r.AppHome,
		UserHome:           userHome,
		TargetArch:         targetArch,
		OSVersion:          r.resolvedOSVersion(),
		ExistingManagedDir: existingManagedDir,
		PrefetchedRelease:  prefetched,
		HTTPClient:         dlClient,
		Progress:           r.progressLogger(i18n.Tf("%s 下载进度", "%s download progress", displayName)),
	})
	if err != nil {
		var ue *ui.UserError
		if errors.As(err, &ue) {
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Detail: ue.Error()}, ue
		}
		var fix []string
		if componentID == catalog.ComponentCodexApp {
			fix = codex.CodexAppManualGuideForOS("darwin")
		}
		wrapped := &ui.UserError{
			Title: i18n.Tf("自动安装 %s 失败", "Automatic %s installation failed", displayName),
			Cause: err.Error(),
			Fix:   fix,
			Err:   err,
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Detail: wrapped.Error()}, wrapped
	}

	if saveErr := r.recordManagedMacApp(spec, res); saveErr != nil {
		if r.UI != nil {
			r.UI.Warn(saveErr.Error())
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: res.Channel, Detail: saveErr.Error()}, saveErr
	}
	detail := i18n.Tf("已安装 %s（%s）", "Installed %s (%s)", res.Version, res.InstallDir)
	if r.UI != nil {
		r.UI.OK(displayName + ": " + detail)
	}
	return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Channel: res.Channel, Detail: detail}, nil
}

func (r *Runner) recordManagedMacApp(spec catalog.ComponentSpec, res install.MacAppInstallResult) error {
	if strings.TrimSpace(r.AppHome) == "" {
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
	tg := st.EnsureTarget(spec.ID)
	if recipe, ok := catalog.GetTargetRecipe(spec.ID); ok && strings.TrimSpace(recipe.AuthScope) != "" {
		tg.AuthScope = recipe.AuthScope
	}
	tg.InstallKind = state.InstallKindMacApp
	tg.ManagedInstall = true
	if strings.TrimSpace(res.BundleID) != "" {
		tg.PackageName = strings.TrimSpace(res.BundleID)
	} else if spec.MacApp != nil {
		tg.PackageName = spec.MacApp.BundleID
	}
	if strings.TrimSpace(res.InstallDir) != "" {
		tg.InstallDir = strings.TrimSpace(res.InstallDir)
	}
	if strings.TrimSpace(res.Channel) != "" {
		tg.Channel = strings.TrimSpace(res.Channel)
	}
	if tg.InstalledAt.IsZero() {
		tg.InstalledAt = now
	}
	if a, ok := r.registry().Get(spec.ID); ok && a != nil && tg.ConfigHome == "" {
		deps := r.installDeps(a, nil, nil, "darwin")
		if cfgHome, hErr := a.ConfigHome(deps); hErr == nil && cfgHome != "" {
			tg.ConfigHome = cfgHome
		}
	}
	st.MarkTargetStep(spec.ID, "install")
	if err := state.Save(r.AppHome, st); err != nil {
		return install.StateSaveAfterInstallErr(spec.DisplayName, err)
	}
	return nil
}
