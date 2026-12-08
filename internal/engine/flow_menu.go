package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func quickMenuAgentLabel(a agent.Adapter) string {
	if a == nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(a.Meta().DisplayName, " CLI"))
}

// RunDefault handles zero-argument invocation: when double-clicked in an independent
// console on a machine where at least one registered AI agent is already configured,
// it presents a concise numeric quick menu so novices can verify, reconfigure, update,
// export diagnostics, install another agent, or uninstall without typing commands.
// Otherwise it runs the standard onboarding wizard.
func (e *Engine) RunDefault(ctx context.Context) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	if e.shouldShowQuickMenu() {
		return e.runQuickMenu(ctx)
	}
	return e.RunOnboarding(ctx, ConfigureOptions{})
}

func (e *Engine) shouldShowQuickMenu() bool {
	if !e.UI.IsTTY() {
		return false
	}
	if strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT")) != "" {
		return false
	}
	dcCheck := e.DoubleClickCheckFn
	if dcCheck == nil {
		dcCheck = ui.ShouldPauseOnExit
	}
	if !dcCheck() {
		return false
	}
	return len(e.configuredAgents()) > 0
}

func (e *Engine) printQuickMenuReturnHint(hasMulti bool) {
	if hasMulti {
		e.UI.Info("已返回快捷管理菜单（1验活 2改配置 3更新 4卸载 5体检 6诊断包 7装新助手 0退出）。")
		return
	}
	e.UI.Info("已返回快捷管理菜单（1验活 2改配置 3更新 4卸载 5体检 6诊断包 0退出）。")
}

func (e *Engine) runQuickMenu(ctx context.Context) error {
	allAgents := e.registry().List()
	configured := e.configuredAgents()

	var configuredLabels []string
	for _, a := range configured {
		configuredLabels = append(configuredLabels, quickMenuAgentLabel(a))
	}
	subtitle := "版本 " + e.Version + " | 已配置：" + strings.Join(configuredLabels, "、")

	e.UI.Banner("agent-onboard — AI 助手快捷管理菜单", subtitle)
	e.UI.Println("  [1] 发一条消息实测对话是否通畅（verify）")
	e.UI.Println("  [2] 修改接口地址 / API Key / 默认模型（configure）")
	e.UI.Println("  [3] 检查并更新工具到最新版本（update）")
	e.UI.Println("  [4] 还原配置并彻底卸载（uninstall）")
	e.UI.Println("  [5] 重新运行完整环境体检与修复")
	e.UI.Println("  [6] 导出脱敏诊断包（桌面 ZIP，方便发给客服排障）")
	maxChoice := 6
	hasMulti := len(allAgents) >= 2
	if hasMulti {
		maxChoice = 7
		var shortNames []string
		for _, a := range allAgents {
			shortNames = append(shortNames, quickMenuAgentLabel(a))
		}
		e.UI.Printf("  [7] 安装或配置其他 AI 助手（%s）\n", strings.Join(shortNames, " / "))
	}
	e.UI.Println("  [0] 退出")

	invalidAttempts := 0
	for invalidAttempts < 3 {
		choice, err := e.UI.PromptLine(fmt.Sprintf("\n请输入数字编号并按回车（0-%d）：", maxChoice))
		if err != nil {
			return nil
		}
		switch strings.TrimSpace(choice) {
		case "1":
			target, ok, eof := e.pickQuickMenuActionTarget(configured)
			if eof {
				return nil
			}
			if !ok {
				e.printQuickMenuReturnHint(hasMulti)
				continue
			}
			return e.RunVerifyWithOptions(ctx, VerifyOptions{Agent: target.Meta().ID})
		case "2":
			target, ok, eof := e.pickQuickMenuActionTarget(configured)
			if eof {
				return nil
			}
			if !ok {
				e.printQuickMenuReturnHint(hasMulti)
				continue
			}
			return e.RunConfigure(ctx, ConfigureOptions{Agent: target.Meta().ID})
		case "3":
			return e.RunUpdate(ctx, UpdateOptions{})
		case "4":
			st, stErr := state.LoadReadOnly(e.AppHome, e.Version)
			if errors.Is(stErr, state.ErrCorruptState) {
				st = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
			}
			targets := e.discoverManagedAgents(st)
			if len(targets) == 0 {
				targets = configured
			}
			if len(targets) <= 1 {
				uOpts := UninstallOptions{}
				if len(targets) == 1 {
					uOpts.Agent = targets[0].Meta().ID
				} else {
					uOpts.All = true
				}
				return e.RunUninstall(ctx, uOpts)
			}
			uOpts, ok, eof := e.promptUninstallScope(targets)
			if eof {
				return nil
			}
			if !ok {
				e.printQuickMenuReturnHint(hasMulti)
				continue
			}
			return e.RunUninstall(ctx, uOpts)
		case "5":
			target, ok, eof := e.pickQuickMenuActionTarget(configured)
			if eof {
				return nil
			}
			if !ok {
				e.printQuickMenuReturnHint(hasMulti)
				continue
			}
			return e.RunOnboarding(ctx, ConfigureOptions{Agent: target.Meta().ID})
		case "6":
			_, err := e.RunDoctorWithOptions(ctx, DoctorOptions{Bundle: true})
			return err
		case "7":
			if !hasMulti {
				invalidAttempts++
				e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", maxChoice))
				continue
			}
			return e.withInstanceLock(func() error {
				selected, cancelled, err := e.selectAgentForOnboarding(ctx, false)
				if err != nil {
					return err
				}
				if cancelled {
					return nil
				}
				return e.runOnboardingForAgentLocked(ctx, selected, ConfigureOptions{Agent: selected.Meta().ID}, true)
			})
		case "0", "":
			e.UI.Info("已退出。")
			return nil
		default:
			invalidAttempts++
			e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", maxChoice))
		}
	}
	e.UI.Info("多次输入无效，已退出。")
	return nil
}

func (e *Engine) pickQuickMenuActionTarget(configured []agent.Adapter) (target agent.Adapter, ok bool, eof bool) {
	if len(configured) == 1 {
		return configured[0], true, false
	}
	if len(configured) == 0 {
		return e.registry().Default(), true, false
	}
	var parts []string
	for i, a := range configured {
		parts = append(parts, fmt.Sprintf("[%d] %s", i+1, a.Meta().DisplayName))
	}
	parts = append(parts, "[0] 返回")
	e.UI.Println("\n请选择要操作的助手：" + strings.Join(parts, "   "))
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := e.UI.PromptLine(fmt.Sprintf("请输入数字编号（0-%d）：", len(configured)))
		if err != nil {
			return nil, false, true
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "0" || trimmed == "" {
			return nil, false, false
		}
		idx, err := strconv.Atoi(trimmed)
		if err == nil && idx >= 1 && idx <= len(configured) {
			return configured[idx-1], true, false
		}
		e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", len(configured)))
	}
	return nil, false, false
}

func (e *Engine) promptUninstallScope(targets []agent.Adapter) (opts UninstallOptions, ok bool, eof bool) {
	allChoice := len(targets) + 1
	var parts []string
	for i, a := range targets {
		parts = append(parts, fmt.Sprintf("[%d] 仅卸载 %s", i+1, a.Meta().DisplayName))
	}
	parts = append(parts, fmt.Sprintf("[%d] 全部还原并彻底卸载", allChoice))
	parts = append(parts, "[0] 返回")
	e.UI.Println("\n请选择要卸载的助手：" + strings.Join(parts, "   "))
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := e.UI.PromptLine(fmt.Sprintf("请输入数字编号（0-%d）：", allChoice))
		if err != nil {
			return UninstallOptions{}, false, true
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "0" || trimmed == "" {
			return UninstallOptions{}, false, false
		}
		idx, err := strconv.Atoi(trimmed)
		if err == nil {
			if idx >= 1 && idx <= len(targets) {
				return UninstallOptions{Agent: targets[idx-1].Meta().ID}, true, false
			}
			if idx == allChoice {
				return UninstallOptions{All: true}, true, false
			}
		}
		e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", allChoice))
	}
	return UninstallOptions{}, false, false
}

func (e *Engine) quickAgentStatusTag(ctx context.Context, a agent.Adapter) string {
	if e.isAgentConfigured(a) {
		return "已配置"
	}
	lookFn := detect.LookTool
	if e.DetectOpts != nil && e.DetectOpts.LookToolFn != nil {
		lookFn = e.DetectOpts.LookToolFn
	}
	var extraDirs []string
	if dir := e.managedInstallDirForAdapter(a); dir != "" {
		extraDirs = append(extraDirs, dir, filepath.Join(dir, "bin"))
	}
	if _, _, ok := lookFn(ctx, a.Meta().BinaryName, extraDirs, "--version"); ok {
		return "已安装"
	}
	return "未安装"
}

func (e *Engine) selectAgentForOnboarding(ctx context.Context, showBanner bool) (selected agent.Adapter, cancelled bool, err error) {
	adapters := e.registry().List()
	if len(adapters) == 0 {
		return nil, false, errors.New("未注册任何 AI 助手适配器")
	}
	if len(adapters) == 1 {
		return adapters[0], false, nil
	}

	if showBanner {
		e.UI.Banner("agent-onboard — AI 编程助手一键上手工具", "版本 "+e.Version+" | 纯开源 · 免管理员 · 国内镜像直连")
		e.UI.Info("接下来将自动完成：环境体检 → 安装运行环境与所选助手 → 写入配置。")
		e.UI.Info("全程不需要管理员权限、不修改系统目录，API Key 仅保存在本机，绝不上传。")
	}
	e.UI.Println("\n请选择本次要安装或配置的 AI 助手（单选，便携 Node.js 会自动复用）：")
	for i, a := range adapters {
		meta := a.Meta()
		statusTag := e.quickAgentStatusTag(ctx, a)
		e.UI.Printf("  [%d] %-12s （%s）   [%s]\n", i+1, meta.DisplayName, meta.ShortDesc, statusTag)
	}
	e.UI.Println("  [0] 退出")

	for attempt := 1; attempt <= 3; attempt++ {
		raw, promptErr := e.UI.PromptLine(fmt.Sprintf("\n请输入数字编号并按回车（0-%d）：", len(adapters)))
		if promptErr != nil {
			return nil, true, nil
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "0" || trimmed == "" {
			e.UI.Info("已退出。")
			return nil, true, nil
		}
		idx, parseErr := strconv.Atoi(trimmed)
		if parseErr == nil && idx >= 1 && idx <= len(adapters) {
			return adapters[idx-1], false, nil
		}
		e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", len(adapters)))
	}
	e.UI.Info("多次输入无效，已退出。")
	return nil, true, nil
}
