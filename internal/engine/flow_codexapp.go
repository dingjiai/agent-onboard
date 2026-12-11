package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (e *Engine) installStoreAppComponent(ctx context.Context, componentID string) (ComponentInstallResult, error) {
	spec, ok := catalog.GetComponent(componentID)
	if !ok {
		err := fmt.Errorf("unknown store component: %s", componentID)
		return ComponentInstallResult{ID: componentID, DisplayName: componentID, Success: false, Detail: err.Error()}, err
	}
	displayName := spec.DisplayName

	if e.StoreAppInstallerFn != nil {
		channel, detail, err := e.StoreAppInstallerFn(ctx, componentID)
		if err != nil {
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: channel, Detail: err.Error()}, err
		}
		if !strings.EqualFold(strings.TrimSpace(channel), "store-launch") {
			e.recordManagedStoreApp(ctx, componentID, channel)
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Channel: channel, Detail: detail}, nil
	}
	if componentID == catalog.ComponentCodexApp && e.CodexAppInstallerFn != nil {
		channel, detail, err := e.CodexAppInstallerFn(ctx)
		if err != nil {
			return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Channel: channel, Detail: err.Error()}, err
		}
		if !strings.EqualFold(strings.TrimSpace(channel), "store-launch") {
			e.recordManagedStoreApp(ctx, componentID, channel)
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: true, Channel: channel, Detail: detail}, nil
	}

	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	dlClient := e.httpClientFor(0, proxyCfg)

	targetOS := e.resolvedTargetOS(nil)
	targetArch := runtime.GOARCH
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOARCH) != "" {
		targetArch = e.DetectOpts.OSOverride.GOARCH
	}

	base := msstore.StoreAppInstaller{
		AppHome:    e.AppHome,
		TargetOS:   targetOS,
		TargetArch: targetArch,
		HTTPClient: dlClient,
		Runner:     e.Runner,
		Progress:   e.progressLogger(i18n.Tf("%s 下载进度", "%s download progress", displayName)),
		LogInfo:    func(msg string) { e.UI.Info(msg) },
		LogWarn:    func(msg string) { e.UI.Warn(msg) },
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

	res, err := inst.Install(ctx)
	if err != nil {
		ue := &ui.UserError{
			Title: i18n.Tf("安装 %s 未完成", "%s installation did not complete", displayName),
			Cause: err.Error(),
			Fix:   manualGuide,
			Err:   err,
		}
		return ComponentInstallResult{ID: componentID, DisplayName: displayName, Success: false, Detail: ue.Error()}, ue
	}

	if res.StoreOpened {
		e.UI.Warn(res.Detail)
	} else {
		e.recordManagedStoreApp(ctx, componentID, string(res.Channel))
		e.UI.OK(res.Detail)
	}
	return ComponentInstallResult{
		ID:          componentID,
		DisplayName: displayName,
		Success:     true,
		Channel:     string(res.Channel),
		Detail:      res.Detail,
	}, nil
}

func extractStorePackageName(location string) string {
	inner, ok := extractStorePackageInner(location)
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

func (e *Engine) recordManagedStoreApp(ctx context.Context, componentID, channel string) {
	if strings.TrimSpace(e.AppHome) == "" {
		return
	}
	spec, ok := catalog.GetComponent(componentID)
	if !ok {
		return
	}
	pkgName := spec.AppxPackageName
	if pr := e.ProbeComponent(ctx, componentID); pr.Installed {
		if detectedPkg := extractStorePackageName(pr.Location); detectedPkg != "" && isSafeStoreAppxPackageName(componentID, detectedPkg) {
			pkgName = detectedPkg
		}
	}
	if !isSafeStoreAppxPackageName(componentID, pkgName) {
		return
	}
	st, err := e.loadOrRecoverState()
	if err != nil || st == nil {
		return
	}
	now := time.Now().UTC()
	if e.NowFn != nil {
		now = e.NowFn().UTC()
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
		if a, ok := e.registry().Get(catalog.ComponentCodexApp); ok && a != nil && tg.ConfigHome == "" {
			deps := e.agentRuntimeDeps(a, nil, nil, "windows", nil)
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
	_ = state.Save(e.AppHome, st)
}

func buildRemoveStoreAppxCommand(pkgName string) string {
	return fmt.Sprintf(
		"$ErrorActionPreference='Stop'; $pkgs = @(Get-AppxPackage | Where-Object { -not $_.IsFramework -and $_.Name -eq '%s' }); foreach ($p in $pkgs) { Remove-AppxPackage -Package $p.PackageFullName }",
		pkgName,
	)
}

func (e *Engine) uninstallManagedStoreApp(ctx context.Context, componentID, pkgName string) error {
	spec, _ := catalog.GetComponent(componentID)
	displayName := spec.DisplayName
	if displayName == "" {
		displayName = componentID
	}
	targetOS := strings.ToLower(strings.TrimSpace(e.resolvedTargetOS(nil)))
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

	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	psArgs := []string{"-NoProfile", "-NonInteractive", "-Command", buildRemoveStoreAppxCommand(pkg)}

	if e.Runner != nil {
		out, err := e.Runner(ctx, psExe, psArgs, nil)
		if err != nil {
			if trimmed := strings.TrimSpace(out); trimmed != "" {
				return fmt.Errorf(i18n.T("卸载 %s（%s）失败：%w (%s)", "failed to uninstall %s (%s): %w (%s)"), displayName, pkg, err, trimmed)
			}
			return fmt.Errorf(i18n.T("卸载 %s（%s）失败：%w", "failed to uninstall %s (%s): %w"), displayName, pkg, err)
		}
		return nil
	}

	cmd, err := cmdutil.PrepareCommand(ctx, psExe, psArgs, nil)
	if err != nil {
		return fmt.Errorf(i18n.T("准备卸载 %s 命令失败：%w", "failed to prepare %s uninstall command: %w"), displayName, err)
	}
	out, err := cmdutil.Output(cmd)
	if err != nil {
		if trimmed := strings.TrimSpace(string(out)); trimmed != "" {
			return fmt.Errorf(i18n.T("卸载 %s（%s）失败：%w (%s)", "failed to uninstall %s (%s): %w (%s)"), displayName, pkg, err, trimmed)
		}
		return fmt.Errorf(i18n.T("卸载 %s（%s）失败：%w", "failed to uninstall %s (%s): %w"), displayName, pkg, err)
	}
	return nil
}
