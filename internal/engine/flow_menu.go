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

// RunDefault handles zero-argument invocation: in any interactive terminal (whether
// first-time or returning user, via `irm ... | iex` or direct CLI execution), it opens
// the decoupled modular main menu so the user can inspect, install selected components,
// configure (assisted or manual skip), verify, or run maintenance independently.
// Non-TTY / env-pinned invocations retain the scripted onboarding fallback.
func (e *Engine) RunDefault(ctx context.Context) error {
	if err := e.ensureDefaults(); err != nil {
		return err
	}
	if e.shouldShowModularMenu() {
		return e.runModularMenu(ctx)
	}
	return e.RunOnboarding(ctx, ConfigureOptions{})
}

func (e *Engine) shouldShowModularMenu() bool {
	if !e.UI.IsTTY() {
		return false
	}
	if strings.TrimSpace(os.Getenv("AGENT_ONBOARD_AGENT")) != "" {
		return false
	}
	return true
}

func (e *Engine) printModularMenu(configured []agent.Adapter) {
	var configuredLabels []string
	for _, a := range configured {
		configuredLabels = append(configuredLabels, quickMenuAgentLabel(a))
	}
	subtitle := "版本 " + e.Version + " | 纯开源 · 免管理员 · 模块化按需使用"
	if len(configuredLabels) > 0 {
		subtitle = "版本 " + e.Version + " | 已配置：" + strings.Join(configuredLabels, "、")
	}

	items := []ui.MenuItem{
		{Key: "1", Title: "检测设备", Desc: "纯只读查看系统 / Node / Codex / Claude / 配置与密钥", Badge: "只读", BadgeStatus: ui.StatusOK},
		{Key: "2", Title: "安装组件", Desc: "按需勾选 Codex CLI / Codex App / Claude Code"},
		{Key: "3", Title: "配置密钥", Desc: "工具代配（URL + Key）或自行配置 / 还原备份"},
		{Key: "4", Title: "对话验活", Desc: "发一条轻量消息实测对话是否通畅"},
		{Key: "5", Title: "维护工具", Desc: "导出脱敏诊断包 / 检查更新 / 还原并卸载"},
		{Key: "6", Title: "一键向导", Desc: "新手全自动流程（体检 → 安装 → 配置）", Badge: "可选", BadgeStatus: ui.StatusMuted},
		{Key: "0", Title: "退出", Desc: "关闭工具"},
	}
	e.UI.Menu("agent-onboard — AI 编程助手工作台", subtitle, items)
}

func (e *Engine) printModularMenuReturnHint() {
	e.UI.Info("已返回主菜单（1检测 2安装 3配置 4验活 5维护 6一键向导 0退出）。")
}

func (e *Engine) runModularMenu(ctx context.Context) error {
	e.printModularMenu(e.configuredAgents())

	invalidAttempts := 0
	for invalidAttempts < 3 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		choice, err := e.UI.PromptLine("\n请输入功能编号并按回车（0-6）：")
		if err != nil {
			return nil
		}
		switch strings.TrimSpace(choice) {
		case "1":
			invalidAttempts = 0
			if err := e.runMenuInspect(ctx); err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			}
			e.printModularMenuReturnHint()

		case "2":
			invalidAttempts = 0
			acted, eof, err := e.runMenuInstall(ctx)
			if eof {
				return nil
			}
			if err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			} else if acted {
				e.UI.Info("安装步骤已完成。如需写入接口与密钥，请在主菜单选择 [3] 配置密钥。")
			}
			e.printModularMenuReturnHint()

		case "3":
			invalidAttempts = 0
			_, eof, err := e.runMenuConfigure(ctx)
			if eof {
				return nil
			}
			if err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			}
			e.printModularMenuReturnHint()

		case "4":
			invalidAttempts = 0
			configured := e.configuredAgents()
			if len(configured) == 0 {
				e.UI.Warn("当前尚未检测到已配置的 AI 助手，请先在主菜单选择 [3] 配置密钥。")
				e.printModularMenuReturnHint()
				continue
			}
			target, ok, eof := e.pickQuickMenuActionTarget(configured)
			if eof {
				return nil
			}
			if !ok {
				e.printModularMenuReturnHint()
				continue
			}
			if err := e.RunVerifyWithOptions(ctx, VerifyOptions{Agent: target.Meta().ID}); err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			}
			e.printModularMenuReturnHint()

		case "5":
			invalidAttempts = 0
			shouldExit, eof, err := e.runMenuMaintenance(ctx)
			if eof {
				return nil
			}
			if err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			}
			if shouldExit {
				return nil
			}
			e.printModularMenuReturnHint()

		case "6":
			invalidAttempts = 0
			if err := e.RunOnboarding(ctx, ConfigureOptions{}); err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			}
			e.printModularMenuReturnHint()

		case "0", "":
			e.UI.Info("已退出。")
			return nil

		default:
			invalidAttempts++
			e.UI.Warn("请输入 0 到 6 之间的数字编号。")
		}
	}
	e.UI.Info("多次输入无效，已退出。")
	return nil
}

func (e *Engine) runMenuInspect(ctx context.Context) error {
	summary, err := e.InspectDevice(ctx)
	if err != nil {
		return err
	}
	e.RenderDeviceSummary(summary, false)
	if len(summary.AdvancedItems) == 0 {
		return nil
	}
	ans, pErr := e.UI.PromptLine("\n输入 d 展开高级详情，直接按回车返回主菜单：")
	if pErr != nil {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(ans), "d") {
		e.RenderDeviceSummary(summary, true)
	}
	return nil
}

func (e *Engine) runMenuInstall(ctx context.Context) (acted bool, eof bool, err error) {
	components := e.ListInstallableComponents(ctx)
	if len(components) == 0 {
		return false, false, errors.New("当前没有可安装的组件")
	}

	items := make([]ui.MenuItem, 0, len(components)+1)
	for i, c := range components {
		badge := "未安装"
		badgeSt := ui.StatusMuted
		if c.Installed {
			badge = "已安装"
			if c.Version != "" {
				badge = "已安装 " + c.Version
			}
			badgeSt = ui.StatusOK
		}
		items = append(items, ui.MenuItem{
			Key:         strconv.Itoa(i + 1),
			Title:       c.DisplayName,
			Desc:        c.Description,
			Badge:       badge,
			BadgeStatus: badgeSt,
		})
	}
	items = append(items, ui.MenuItem{Key: "0", Title: "返回主菜单"})
	e.UI.Menu("安装组件（支持多选，用逗号或空格分隔）", "仅安装你勾选的组件；CLI 所需的便携 Node.js 会自动按需补齐与复用", items)

	for attempt := 1; attempt <= 3; attempt++ {
		raw, pErr := e.UI.PromptLine(fmt.Sprintf("\n请输入要安装的编号（如 1 或 1,2，输入 0 返回）："))
		if pErr != nil {
			return false, true, nil
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "0" {
			return false, false, nil
		}
		selectedIDs, parseOK := parseComponentSelection(trimmed, components)
		if !parseOK || len(selectedIDs) == 0 {
			e.UI.Warn(fmt.Sprintf("输入格式无效，请输入 1 到 %d 之间的编号（支持逗号或空格多选，如 1,2）。", len(components)))
			continue
		}
		res, runErr := e.RunInstallComponents(ctx, selectedIDs)
		if res != nil {
			for _, item := range res.Results {
				if item.Success {
					e.UI.OK(fmt.Sprintf("%s：%s", item.DisplayName, item.Detail))
				} else {
					e.UI.Fail(fmt.Sprintf("%s：%s", item.DisplayName, item.Detail))
				}
			}
		}
		return true, false, runErr
	}
	return false, false, nil
}

func parseComponentSelection(raw string, components []InstallComponentInfo) ([]string, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "all" || norm == "全部" {
		ids := make([]string, 0, len(components))
		for _, c := range components {
			ids = append(ids, c.ID)
		}
		return ids, true
	}
	replacer := strings.NewReplacer(",", " ", "，", " ", "、", " ", ";", " ", "；", " ")
	fields := strings.Fields(replacer.Replace(norm))
	if len(fields) == 0 {
		return nil, false
	}
	seen := map[string]struct{}{}
	var selected []string
	for _, f := range fields {
		idx, err := strconv.Atoi(f)
		if err != nil || idx < 1 || idx > len(components) {
			return nil, false
		}
		id := components[idx-1].ID
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		selected = append(selected, id)
	}
	return selected, len(selected) > 0
}

func (e *Engine) runMenuConfigure(ctx context.Context) (acted bool, eof bool, err error) {
	allAgents := e.registry().List()
	if len(allAgents) == 0 {
		return false, false, errors.New("未注册任何 AI 助手适配器")
	}

	var target agent.Adapter
	if len(allAgents) == 1 {
		target = allAgents[0]
	} else {
		var items []ui.MenuItem
		for i, a := range allAgents {
			badge := "未配置"
			st := ui.StatusMuted
			if e.isAgentConfigured(a) {
				badge = "已配置"
				st = ui.StatusOK
			}
			items = append(items, ui.MenuItem{
				Key:         strconv.Itoa(i + 1),
				Title:       a.Meta().DisplayName,
				Desc:        a.Meta().ShortDesc,
				Badge:       badge,
				BadgeStatus: st,
			})
		}
		items = append(items, ui.MenuItem{Key: "0", Title: "返回主菜单"})
		e.UI.Menu("配置接口与密钥 — 请选择助手", "", items)

		picked := false
		for attempt := 1; attempt <= 3; attempt++ {
			raw, pErr := e.UI.PromptLine(fmt.Sprintf("\n请输入数字编号（0-%d）：", len(allAgents)))
			if pErr != nil {
				return false, true, nil
			}
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || trimmed == "0" {
				return false, false, nil
			}
			idx, aErr := strconv.Atoi(trimmed)
			if aErr == nil && idx >= 1 && idx <= len(allAgents) {
				target = allAgents[idx-1]
				picked = true
				break
			}
			e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", len(allAgents)))
		}
		if !picked {
			return false, false, nil
		}
	}

	meta := target.Meta()
	modeItems := []ui.MenuItem{
		{Key: "1", Title: "工具帮我配置", Desc: "输入 BaseURL 与 API Key，免费校验后安全写入", Badge: "推荐", BadgeStatus: ui.StatusOK},
		{Key: "2", Title: "自行配置（跳过）", Desc: "仅展示配置文件所在路径，不做任何写入"},
		{Key: "3", Title: "还原配置备份", Desc: "恢复到首次写入前的原始配置"},
		{Key: "0", Title: "返回主菜单"},
	}
	e.UI.Menu(fmt.Sprintf("配置 %s — 选择方式", meta.DisplayName), "", modeItems)

	for attempt := 1; attempt <= 3; attempt++ {
		raw, pErr := e.UI.PromptLine("\n请输入数字编号（0-3）：")
		if pErr != nil {
			return false, true, nil
		}
		switch strings.TrimSpace(raw) {
		case "1":
			return true, false, e.RunConfigure(ctx, ConfigureOptions{Agent: meta.ID})
		case "2":
			e.PrintManualConfigPaths(target)
			return true, false, nil
		case "3":
			return true, false, e.RunConfigure(ctx, ConfigureOptions{Agent: meta.ID, Restore: true})
		case "0", "":
			return false, false, nil
		default:
			e.UI.Warn("请输入 0 到 3 之间的数字编号。")
		}
	}
	return false, false, nil
}

// PrintManualConfigPaths prints the read-only configuration file paths for the
// selected adapter when the user opts to configure manually (skipping tool writes).
func (e *Engine) PrintManualConfigPaths(adapter agent.Adapter) {
	if adapter == nil || e.UI == nil {
		return
	}
	meta := adapter.Meta()
	deps := e.agentRuntimeDeps(adapter, nil, nil, e.resolvedTargetOS(nil), nil)
	var paths []string
	if w, err := adapter.Config(deps); err == nil && w != nil {
		paths = w.TargetPaths()
	}
	if len(paths) == 0 {
		if home, err := adapter.ConfigHome(deps); err == nil && home != "" {
			paths = []string{home}
		}
	}

	e.UI.CardStart(meta.DisplayName + " 配置文件路径（已跳过自动配置）")
	for _, p := range paths {
		e.UI.CardLine(p)
	}
	e.UI.CardMuted("你可以按上述路径自行编辑保存，完成后可随时回到主菜单使用 [4] 对话验活。")
	e.UI.CardEnd()
}

func (e *Engine) runMenuMaintenance(ctx context.Context) (shouldExit bool, eof bool, err error) {
	items := []ui.MenuItem{
		{Key: "1", Title: "导出脱敏诊断包", Desc: "在桌面生成 ZIP 诊断包，方便发给客服排障"},
		{Key: "2", Title: "检查工具更新", Desc: "检查并升级 agent-onboard 到最新版本"},
		{Key: "3", Title: "还原配置并卸载", Desc: "还原原始配置并清理托管运行环境"},
		{Key: "0", Title: "返回主菜单"},
	}
	e.UI.Menu("维护工具箱", "", items)

	for attempt := 1; attempt <= 3; attempt++ {
		raw, pErr := e.UI.PromptLine("\n请输入数字编号（0-3）：")
		if pErr != nil {
			return false, true, nil
		}
		switch strings.TrimSpace(raw) {
		case "1":
			_, bErr := e.RunDoctorWithOptions(ctx, DoctorOptions{Bundle: true})
			return false, false, bErr
		case "2":
			return false, false, e.RunUpdate(ctx, UpdateOptions{})
		case "3":
			st, stErr := state.LoadReadOnly(e.AppHome, e.Version)
			if errors.Is(stErr, state.ErrCorruptState) {
				st = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
			}
			targets := e.discoverManagedAgents(st)
			if len(targets) == 0 {
				targets = e.configuredAgents()
			}
			var uOpts UninstallOptions
			if len(targets) <= 1 {
				if len(targets) == 1 {
					uOpts.Agent = targets[0].Meta().ID
				} else {
					uOpts.All = true
				}
			} else {
				var ok bool
				uOpts, ok, eof = e.promptUninstallScope(targets)
				if eof {
					return false, true, nil
				}
				if !ok {
					return false, false, nil
				}
			}
			uErr := e.RunUninstall(ctx, uOpts)
			if uErr != nil {
				return false, false, uErr
			}
			// Exit the menu loop after uninstall so any scheduled Windows self-delete can proceed cleanly.
			return true, false, nil
		case "0", "":
			return false, false, nil
		default:
			e.UI.Warn("请输入 0 到 3 之间的数字编号。")
		}
	}
	return false, false, nil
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
	var items []ui.MenuItem
	for i, a := range adapters {
		meta := a.Meta()
		statusTag := e.quickAgentStatusTag(ctx, a)
		st := ui.StatusMuted
		if statusTag == "已配置" || statusTag == "已安装" {
			st = ui.StatusOK
		}
		items = append(items, ui.MenuItem{
			Key:         strconv.Itoa(i + 1),
			Title:       meta.DisplayName,
			Desc:        meta.ShortDesc,
			Badge:       statusTag,
			BadgeStatus: st,
		})
	}
	items = append(items, ui.MenuItem{Key: "0", Title: "返回"})
	e.UI.Menu("请选择本次要安装或配置的 AI 助手", "便携 Node.js 会自动复用", items)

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
