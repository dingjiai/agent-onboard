package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const defaultCodexAppxPackageName = "OpenAI.Codex"

func (e *Engine) runDefaultCodexAppInstaller(ctx context.Context) (ComponentInstallResult, error) {
	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	dlClient := e.httpClientFor(0, proxyCfg)

	targetOS := e.resolvedTargetOS(nil)
	targetArch := runtime.GOARCH
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOARCH) != "" {
		targetArch = e.DetectOpts.OSOverride.GOARCH
	}

	displayName := i18n.T("Codex App（桌面端）", "Codex App (Desktop)")
	var manualGuide []string
	if _, comp, ok := e.lookupCompanion(ComponentIDCodexApp); ok {
		if comp.DisplayName != "" {
			displayName = comp.DisplayName
		}
		manualGuide = comp.ManualGuide
	}

	inst := &msstore.CodexAppInstaller{
		AppHome:       e.AppHome,
		ProductID:     msstore.CodexProductID,
		TargetOS:      targetOS,
		TargetArch:    targetArch,
		CustomMSIXURL: strings.TrimSpace(os.Getenv("AGENT_ONBOARD_CODEX_APP_URL")),
		HTTPClient:    dlClient,
		Runner:        e.Runner,
		Progress:      e.progressLogger(i18n.T("Codex App 下载进度", "Codex App download progress")),
		LogInfo:       func(msg string) { e.UI.Info(msg) },
		LogWarn:       func(msg string) { e.UI.Warn(msg) },
	}

	res, err := inst.Install(ctx)
	if err != nil {
		ue := &ui.UserError{
			Title: i18n.T("安装 Codex App 桌面端未完成", "Codex App installation did not complete"),
			Cause: err.Error(),
			Fix:   manualGuide,
			Err:   err,
		}
		return ComponentInstallResult{
			ID:          ComponentIDCodexApp,
			DisplayName: displayName,
			Success:     false,
			Detail:      ue.Error(),
		}, ue
	}

	if res.StoreOpened {
		e.UI.Warn(res.Detail)
	} else {
		e.recordManagedCodexApp(ctx, string(res.Channel))
		e.UI.OK(res.Detail)
	}
	return ComponentInstallResult{
		ID:          ComponentIDCodexApp,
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

func isSafeCodexAppxPackageName(pkgName string) bool {
	pkg := strings.TrimSpace(pkgName)
	if pkg == "" || !strings.Contains(strings.ToLower(pkg), "codex") {
		return false
	}
	for i := 0; i < len(pkg); i++ {
		c := pkg[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (e *Engine) recordManagedCodexApp(ctx context.Context, channel string) {
	if strings.TrimSpace(e.AppHome) == "" {
		return
	}
	pkgName := defaultCodexAppxPackageName
	agentID := "codex"
	if a, _, ok := e.lookupCompanion(ComponentIDCodexApp); ok && a != nil {
		agentID = a.Meta().ID
		if found, loc := detectCompanionForAdapter(ctx, a); found {
			if detectedPkg := extractStorePackageName(loc); detectedPkg != "" {
				pkgName = detectedPkg
			}
		}
	}
	if !isSafeCodexAppxPackageName(pkgName) {
		return
	}
	st, err := e.loadOrRecoverState()
	if err != nil || st == nil {
		return
	}
	comp := st.EnsureCompanion(ComponentIDCodexApp)
	comp.AgentID = agentID
	comp.PackageName = pkgName
	comp.Channel = strings.TrimSpace(channel)
	if comp.InstalledAt.IsZero() {
		now := time.Now().UTC()
		if e.NowFn != nil {
			now = e.NowFn().UTC()
		}
		comp.InstalledAt = now
	}
	_ = state.Save(e.AppHome, st)
}

func buildRemoveCodexAppxCommand(pkgName string) string {
	return fmt.Sprintf(
		"$ErrorActionPreference='Stop'; $pkgs = @(Get-AppxPackage | Where-Object { -not $_.IsFramework -and $_.Name -eq '%s' }); foreach ($p in $pkgs) { Remove-AppxPackage -Package $p.PackageFullName }",
		pkgName,
	)
}

func (e *Engine) uninstallManagedCodexApp(ctx context.Context, pkgName string) error {
	targetOS := strings.ToLower(strings.TrimSpace(e.resolvedTargetOS(nil)))
	if targetOS != "windows" {
		return &ui.UserError{
			Title: i18n.T("当前系统不支持自动卸载 Codex App", "Automatic Codex App uninstall is not supported on this OS"),
			Cause: i18n.Tf("Codex App 桌面端自动卸载目前仅支持 Windows（当前系统：%s）。", "Automatic Codex App uninstall is only supported on Windows (current OS: %s).", targetOS),
			Fix:   []string{i18n.T("请通过系统自带的应用管理功能手动卸载 Codex App。", "Uninstall Codex App manually via your OS app manager.")},
		}
	}
	pkg := strings.TrimSpace(pkgName)
	if pkg == "" {
		pkg = defaultCodexAppxPackageName
	}
	if !isSafeCodexAppxPackageName(pkg) {
		return &ui.UserError{
			Title: i18n.T("拒绝卸载非 Codex 应用包", "Refused to uninstall non-Codex package"),
			Cause: i18n.Tf("检测到待卸载包名 %q 不符合 Codex App 安全白名单要求，为防止误删系统或其他应用已中止操作。", "Package %q does not match the Codex App safety allowlist; aborted to protect other apps.", pkg),
			Fix:   []string{i18n.T("如需移除其他桌面应用，请在 Windows「设置 -> 应用」中手动卸载。", "Uninstall other desktop apps manually in Windows Settings -> Apps.")},
		}
	}

	psExe := cmdutil.ResolveSystemExe(nil, `WindowsPowerShell\v1.0\powershell.exe`)
	psArgs := []string{"-NoProfile", "-NonInteractive", "-Command", buildRemoveCodexAppxCommand(pkg)}

	if e.Runner != nil {
		out, err := e.Runner(ctx, psExe, psArgs, nil)
		if err != nil {
			if trimmed := strings.TrimSpace(out); trimmed != "" {
				return fmt.Errorf(i18n.T("卸载 Codex App（%s）失败：%w (%s)", "failed to uninstall Codex App (%s): %w (%s)"), pkg, err, trimmed)
			}
			return fmt.Errorf(i18n.T("卸载 Codex App（%s）失败：%w", "failed to uninstall Codex App (%s): %w"), pkg, err)
		}
		return nil
	}

	cmd, err := cmdutil.PrepareCommand(ctx, psExe, psArgs, nil)
	if err != nil {
		return fmt.Errorf(i18n.T("准备卸载 Codex App 命令失败：%w", "failed to prepare Codex App uninstall command: %w"), err)
	}
	out, err := cmdutil.Output(cmd)
	if err != nil {
		if trimmed := strings.TrimSpace(string(out)); trimmed != "" {
			return fmt.Errorf(i18n.T("卸载 Codex App（%s）失败：%w (%s)", "failed to uninstall Codex App (%s): %w (%s)"), pkg, err, trimmed)
		}
		return fmt.Errorf(i18n.T("卸载 Codex App（%s）失败：%w", "failed to uninstall Codex App (%s): %w"), pkg, err)
	}
	return nil
}
