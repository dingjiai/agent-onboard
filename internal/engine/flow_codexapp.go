package engine

import (
	"context"
	"os"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/install/msstore"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (e *Engine) runDefaultCodexAppInstaller(ctx context.Context) (ComponentInstallResult, error) {
	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	dlClient := e.httpClientFor(0, proxyCfg)

	targetOS := e.resolvedTargetOS(nil)
	targetArch := runtime.GOARCH
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOARCH) != "" {
		targetArch = e.DetectOpts.OSOverride.GOARCH
	}

	displayName := "Codex App（桌面端）"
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
		Progress:      e.progressLogger("Codex App 下载进度"),
		LogInfo:       func(msg string) { e.UI.Info(msg) },
		LogWarn:       func(msg string) { e.UI.Warn(msg) },
	}

	res, err := inst.Install(ctx)
	if err != nil {
		ue := &ui.UserError{
			Title: "安装 Codex App 桌面端未完成",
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
