//go:build !windows

package main

import (
	"context"

	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func detachGUIWorker() (bool, error) { return false, nil }

func cleanupStaleOldBinary() {}

func runGUIWorkbench(_ context.Context, _ *engine.Engine) error {
	return &ui.UserError{
		Title: i18n.T("图形工作台仅支持 Windows", "GUI workbench is only supported on Windows"),
		Cause: i18n.T("当前平台为 macOS / Linux，仅支持终端 CLI 模式，无需也不启动图形工作台。", "On macOS / Linux, only terminal CLI mode is supported."),
		Fix:   []string{i18n.T("请直接运行 agent-onboard 进入交互式 CLI 主菜单，或运行 agent-onboard --help 查看子命令。", "Run `agent-onboard` directly for the interactive CLI menu, or `agent-onboard --help` for subcommands.")},
	}
}
