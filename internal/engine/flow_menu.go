package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// promptNumberChoice prompts the user up to 3 times for an integer in [1, maxChoice].
// Empty input or "0" cancels (choice=0, exhausted=false, eof=false);
// 3 invalid attempts return (0, true, false); read errors/EOF return (0, false, true).
func (e *Engine) promptNumberChoice(prompt string, maxChoice int) (choice int, exhausted bool, eof bool) {
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := e.UI.PromptLine(prompt)
		if err != nil {
			return 0, false, true
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "0" {
			return 0, false, false
		}
		if idx, parseErr := strconv.Atoi(trimmed); parseErr == nil && idx >= 1 && idx <= maxChoice {
			return idx, false, false
		}
		e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号。", maxChoice))
	}
	return 0, true, false
}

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
		{Key: "4", Title: "检测连通", Desc: "测本地已保存配置，或输入临时 URL + Key 纯内存诊断（不改配置）"},
		{Key: "5", Title: "打开终端", Desc: "在桌面 AI-Workspace 目录新开终端并启动已装助手"},
		{Key: "6", Title: "维护工具", Desc: "导出脱敏诊断包 / 检查更新 / 还原并卸载"},
		{Key: "7", Title: "一键向导", Desc: "新手全自动流程（体检 → 安装 → 配置）", Badge: "可选", BadgeStatus: ui.StatusMuted},
		{Key: "0", Title: "退出", Desc: "关闭工具"},
	}
	e.UI.Menu("agent-onboard — AI 编程助手工作台", subtitle, items)
}

func (e *Engine) printModularMenuReturnHint() {
	e.UI.Info("已返回主菜单（1检测 2安装 3配置 4验活 5打开终端 6维护 7一键向导 0退出）。")
}

func (e *Engine) runModularMenu(ctx context.Context) error {
	e.printModularMenu(e.configuredAgents())

	invalidAttempts := 0
	for invalidAttempts < 3 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		choice, err := e.UI.PromptLine("\n请输入功能编号并按回车（0-7）：")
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
			eof, err := e.runMenuVerify(ctx, false)
			if eof {
				return nil
			}
			if err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			}
			e.printModularMenuReturnHint()

		case "5":
			invalidAttempts = 0
			eof, err := e.runMenuWorkspace(ctx)
			if eof {
				return nil
			}
			if err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			}
			e.printModularMenuReturnHint()

		case "6":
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

		case "7":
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
			e.UI.Warn("请输入 0 到 7 之间的数字编号。")
		}
	}
	e.UI.Info("多次输入无效，已退出。")
	return nil
}

func (e *Engine) runMenuWorkspace(ctx context.Context) (eof bool, err error) {
	type launchChoice struct {
		agentID  string
		clientID string
		kind     string
		name     string
	}
	var choices []launchChoice
	if summary, iErr := e.InspectDevice(ctx); iErr == nil && summary != nil {
		for _, ag := range summary.Agents {
			for _, cl := range ag.Clients {
				if !cl.Installed {
					continue
				}
				choices = append(choices, launchChoice{
					agentID:  ag.AgentID,
					clientID: cl.ID,
					kind:     cl.Kind,
					name:     cl.Name,
				})
			}
		}
	}
	if len(choices) == 0 {
		installed, _ := e.installedAgentsForWorkspace(ctx)
		for _, a := range installed {
			choices = append(choices, launchChoice{
				agentID:  a.Meta().ID,
				clientID: a.Meta().ID,
				kind:     "cli",
				name:     a.Meta().DisplayName,
			})
		}
	}
	if len(choices) == 0 {
		e.UI.Warn("当前尚未检测到已安装的 AI 助手，请先在主菜单选择 [2] 安装组件。")
		return false, nil
	}
	picked := choices[0]
	if len(choices) > 1 {
		var parts []string
		for i, c := range choices {
			parts = append(parts, fmt.Sprintf("[%d] %s", i+1, c.name))
		}
		parts = append(parts, "[0] 返回")
		e.UI.Println("\n请选择要启动的客户端：" + strings.Join(parts, "   "))
		idx, _, isEOF := e.promptNumberChoice(fmt.Sprintf("请输入数字编号（0-%d）：", len(choices)), len(choices))
		if isEOF {
			return true, nil
		}
		if idx == 0 {
			return false, nil
		}
		picked = choices[idx-1]
	}
	dir, launchErr := e.LaunchClient(ctx, picked.agentID, picked.clientID)
	if launchErr != nil {
		return false, launchErr
	}
	if picked.kind == "app" {
		e.UI.OK(fmt.Sprintf("已为你启动 %s 桌面客户端。", picked.name))
	} else {
		e.UI.OK(fmt.Sprintf("已为你打开 %s 终端并进入工作目录：%s", picked.name, dir))
	}
	return false, nil
}

func (e *Engine) runMenuInspect(ctx context.Context) error {
	summary, err := e.InspectDeviceWithOptions(ctx, InspectOptions{CheckUpdates: true})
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

func (e *Engine) runMenuVerify(ctx context.Context, forceTemp bool) (eof bool, err error) {
	if !forceTemp {
		configured := e.configuredAgents()
		if len(configured) == 1 {
			err := e.RunVerifyWithOptions(ctx, VerifyOptions{Agent: configured[0].Meta().ID})
			e.UI.Muted("提示：如需纯内存检测临时 URL + Key（不改本地配置），可在主菜单选择 [4] 或运行 agent-onboard verify --base-url <URL>。")
			return false, err
		}
		if len(configured) >= 2 {
			var parts []string
			for i, a := range configured {
				parts = append(parts, fmt.Sprintf("[%d] %s", i+1, a.Meta().DisplayName))
			}
			parts = append(parts, "[T] 检测临时 URL+Key", "[0] 返回")
			e.UI.Println("\n请选择要操作的助手：" + strings.Join(parts, "   "))
			for attempt := 1; attempt <= 3; attempt++ {
				raw, pErr := e.UI.PromptLine(fmt.Sprintf("请输入数字编号（0-%d）或 T：", len(configured)))
				if pErr != nil {
					return true, nil
				}
				trimmed := strings.TrimSpace(raw)
				if trimmed == "" || trimmed == "0" {
					return false, nil
				}
				if strings.EqualFold(trimmed, "t") {
					forceTemp = true
					break
				}
				if idx, parseErr := strconv.Atoi(trimmed); parseErr == nil && idx >= 1 && idx <= len(configured) {
					return false, e.RunVerifyWithOptions(ctx, VerifyOptions{Agent: configured[idx-1].Meta().ID})
				}
				e.UI.Warn(fmt.Sprintf("请输入 0 到 %d 之间的数字编号，或输入 T 检测临时 URL+Key。", len(configured)))
			}
			if !forceTemp {
				return false, nil
			}
		}
	}

	allAgents := e.registry().List()
	if len(allAgents) == 0 {
		return false, errors.New("未注册任何 AI 助手适配器")
	}
	var target agent.Adapter
	if len(allAgents) == 1 {
		target = allAgents[0]
	} else {
		var items []ui.MenuItem
		for i, a := range allAgents {
			items = append(items, ui.MenuItem{
				Key:   strconv.Itoa(i + 1),
				Title: a.Meta().DisplayName,
				Desc:  a.Meta().ShortDesc,
			})
		}
		items = append(items, ui.MenuItem{Key: "0", Title: "返回主菜单"})
		e.UI.Menu("纯内存临时检测 — 请选择助手协议", "", items)
		idx, _, isEOF := e.promptNumberChoice(fmt.Sprintf("\n请输入数字编号（0-%d）：", len(allAgents)), len(allAgents))
		if isEOF {
			return true, nil
		}
		if idx == 0 {
			return false, nil
		}
		target = allAgents[idx-1]
	}

	rawBase, bErr := e.UI.PromptLine("请输入待测接口地址（BaseURL，纯内存检测不落盘）：")
	if bErr != nil {
		return true, nil
	}
	rawBase = strings.TrimSpace(rawBase)
	if rawBase == "" {
		e.UI.Info("已取消检测。")
		return false, nil
	}
	rawKey, kErr := e.UI.PromptSecret("请输入待测 API Key（输入已关闭回显，回车确认）：")
	if kErr != nil {
		return true, nil
	}
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		e.UI.Info("已取消检测。")
		return false, nil
	}
	e.UI.RegisterSecret(rawKey)
	rawModel, mErr := e.UI.PromptLine("可选：指定模型 ID（直接回车自动挑选）：")
	if mErr != nil {
		return true, nil
	}
	res, err := e.TestConfigDirect(ctx, DirectConfigureOptions{
		Agent:   target.Meta().ID,
		BaseURL: rawBase,
		APIKey:  rawKey,
		Model:   strings.TrimSpace(rawModel),
	})
	if err != nil {
		return false, err
	}
	e.RenderTestConfigResult(res)
	return false, nil
}

func (e *Engine) runMenuInstall(ctx context.Context) (acted bool, eof bool, err error) {
	summary, sErr := e.InspectDeviceWithOptions(ctx, InspectOptions{CheckUpdates: true})
	var components []InstallComponentInfo
	var items []ui.MenuItem

	if sErr == nil && summary != nil && len(summary.Agents) > 0 {
		rich := e.UI.RichStyle()
		idx := 0
		for _, ag := range summary.Agents {
			for _, cl := range ag.Clients {
				idx++
				components = append(components, InstallComponentInfo{
					ID:          cl.ID,
					Kind:        cl.Kind,
					AgentID:     ag.AgentID,
					DisplayName: cl.Name,
					Installed:   cl.Installed,
					Version:     cl.Version,
					Location:    cl.Location,
				})
				badge, badgeSt := clientMenuBadge(cl)
				items = append(items, ui.MenuItem{
					Key:         strconv.Itoa(idx),
					Title:       cl.Name,
					Desc:        formatClientDepsSummary(cl.Dependencies, rich),
					Badge:       badge,
					BadgeStatus: badgeSt,
				})
			}
		}
	} else {
		components = e.ListInstallableComponents(ctx)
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
	}
	if len(components) == 0 {
		return false, false, errors.New("当前没有可安装的组件")
	}

	items = append(items, ui.MenuItem{Key: "0", Title: "返回主菜单"})
	e.UI.Menu("安装或更新组件（支持多选，用逗号或空格分隔）", "仅处理你勾选的组件；CLI 所需的便携运行依赖会自动按需补齐与复用", items)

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

func clientMenuBadge(cl AgentClientStatus) (string, ui.StatusKind) {
	ver := strings.TrimSpace(cl.Version)
	switch cl.EnvState {
	case EnvStateOutdated:
		if cl.Managed && cl.UpdateAvailable && cl.LatestVersion != "" {
			return "↑ 可更新至 " + cl.LatestVersion, ui.StatusWarn
		}
		if ver != "" {
			return ver + " · 依赖需升级", ui.StatusWarn
		}
		return "依赖需升级", ui.StatusWarn
	case EnvStateLatest:
		if !cl.Managed && cl.UpdateAvailable && cl.LatestVersion != "" {
			if ver != "" {
				return ver + "（新版 " + cl.LatestVersion + "）", ui.StatusWarn
			}
			return "新版 " + cl.LatestVersion, ui.StatusWarn
		}
		if ver != "" {
			return "已安装 " + ver, ui.StatusOK
		}
		return "已安装", ui.StatusOK
	default:
		if cl.Installed {
			return "缺必需依赖", ui.StatusWarn
		}
		return "未安装", ui.StatusMuted
	}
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
		idx, _, isEOF := e.promptNumberChoice(fmt.Sprintf("\n请输入数字编号（0-%d）：", len(allAgents)), len(allAgents))
		if isEOF {
			return false, true, nil
		}
		if idx == 0 {
			return false, false, nil
		}
		target = allAgents[idx-1]
	}

	meta := target.Meta()
	modeItems := []ui.MenuItem{
		{Key: "1", Title: "工具帮我配置", Desc: "输入 BaseURL 与 API Key，免费校验后安全写入", Badge: "推荐", BadgeStatus: ui.StatusOK},
		{Key: "2", Title: "自行配置（跳过）", Desc: "仅展示配置文件所在路径，不做任何写入"},
		{Key: "3", Title: "还原配置备份", Desc: "恢复到首次写入前的原始配置"},
		{Key: "0", Title: "返回主菜单"},
	}
	e.UI.Menu(fmt.Sprintf("配置 %s — 选择方式", meta.DisplayName), "", modeItems)

	mode, _, isEOF := e.promptNumberChoice("\n请输入数字编号（0-3）：", 3)
	if isEOF {
		return false, true, nil
	}
	switch mode {
	case 1:
		return true, false, e.RunConfigure(ctx, ConfigureOptions{Agent: meta.ID})
	case 2:
		e.PrintManualConfigPaths(target)
		return true, false, nil
	case 3:
		return true, false, e.RunConfigure(ctx, ConfigureOptions{Agent: meta.ID, Restore: true})
	default:
		return false, false, nil
	}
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

	choice, _, isEOF := e.promptNumberChoice("\n请输入数字编号（0-3）：", 3)
	if isEOF {
		return false, true, nil
	}
	switch choice {
	case 1:
		_, bErr := e.RunDoctorWithOptions(ctx, DoctorOptions{Bundle: true})
		return false, false, bErr
	case 2:
		return false, false, e.RunUpdate(ctx, UpdateOptions{})
	case 3:
		uOpts, ok, isEOF := e.promptInstalledEnvUninstall(ctx)
		if isEOF {
			return false, true, nil
		}
		if !ok {
			return false, false, nil
		}
		var fullTeardown bool
		uOpts.FullTeardown = &fullTeardown
		if uErr := e.RunUninstall(ctx, uOpts); uErr != nil {
			return false, false, uErr
		}
		// Only exit the menu loop after a full teardown so single-component uninstalls stay in menu.
		return fullTeardown, false, nil
	default:
		return false, false, nil
	}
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
	idx, _, isEOF := e.promptNumberChoice(fmt.Sprintf("请输入数字编号（0-%d）：", len(configured)), len(configured))
	if isEOF {
		return nil, false, true
	}
	if idx == 0 {
		return nil, false, false
	}
	return configured[idx-1], true, false
}

func (e *Engine) promptInstalledEnvUninstall(ctx context.Context) (opts UninstallOptions, ok bool, eof bool) {
	summary, err := e.InspectDevice(ctx)
	if err != nil {
		e.UI.Warn("检测本机已装环境失败：" + err.Error())
		return UninstallOptions{}, false, false
	}

	var clients []InstalledEnvItem
	var deps []InstalledEnvItem
	for _, it := range summary.InstalledEnv {
		if it.Category == EnvCategoryDependency {
			deps = append(deps, it)
		} else {
			clients = append(clients, it)
		}
	}

	if len(clients) == 0 && len(deps) == 0 && !summary.CanFullUninstall {
		e.UI.Info("当前本机未检测到已安装的运行环境或受管足迹，无需卸载。")
		return UninstallOptions{}, false, false
	}

	var actionChoices []UninstallOptions
	var menuItems []ui.MenuItem

	appendSection := func(sectionTitle string, list []InstalledEnvItem) {
		if len(list) == 0 {
			return
		}
		for _, it := range list {
			title := it.Name
			if ver := strings.TrimSpace(it.Version); ver != "" {
				title += " " + ver
			}
			if it.CanUninstall {
				actionChoices = append(actionChoices, UninstallOptions{Target: it.ID})
				menuItems = append(menuItems, ui.MenuItem{
					Key:         strconv.Itoa(len(actionChoices)),
					Title:       title,
					Desc:        sectionTitle + " · 本工具托管，可单项卸载（不自删本体）",
					Badge:       "可卸载",
					BadgeStatus: ui.StatusOK,
				})
			} else {
				reason := strings.TrimSpace(it.BlockReason)
				if reason == "" {
					reason = "不可单卸"
				}
				badgeSt := ui.StatusMuted
				if it.Managed {
					badgeSt = ui.StatusWarn
				}
				menuItems = append(menuItems, ui.MenuItem{
					Key:         "-",
					Title:       title,
					Desc:        sectionTitle + " · " + reason,
					Badge:       reason,
					BadgeStatus: badgeSt,
				})
			}
		}
	}

	appendSection("主程序", clients)
	appendSection("运行依赖", deps)

	if summary.CanFullUninstall {
		actionChoices = append(actionChoices, UninstallOptions{All: true})
		menuItems = append(menuItems, ui.MenuItem{
			Key:         strconv.Itoa(len(actionChoices)),
			Title:       "一键卸载全部受管环境并退出",
			Desc:        "还原全部配置备份，移除全部受管主程序、依赖与工具本体",
			Badge:       "全量清理",
			BadgeStatus: ui.StatusFail,
		})
	}
	menuItems = append(menuItems, ui.MenuItem{Key: "0", Title: "返回"})

	e.UI.Menu("卸载与环境管理（按组件单项卸载或全量清理）", "仅受管且未被占用的组件可单项卸载；单项卸载不会删除工具本体", menuItems)

	if len(actionChoices) == 0 {
		e.UI.Info("当前没有可由本工具卸载的托管项。")
		return UninstallOptions{}, false, false
	}

	idx, _, isEOF := e.promptNumberChoice(fmt.Sprintf("\n请输入数字编号（0-%d）：", len(actionChoices)), len(actionChoices))
	if isEOF {
		return UninstallOptions{}, false, true
	}
	if idx == 0 {
		return UninstallOptions{}, false, false
	}
	return actionChoices[idx-1], true, false
}

func (e *Engine) quickAgentStatusTag(ctx context.Context, a agent.Adapter) string {
	if e.isAgentConfigured(a) {
		return "已配置"
	}
	if _, _, ok := e.probeAgentBinary(ctx, a); ok {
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

	idx, exhausted, isEOF := e.promptNumberChoice(fmt.Sprintf("\n请输入数字编号并按回车（0-%d）：", len(adapters)), len(adapters))
	if isEOF {
		return nil, true, nil
	}
	if idx == 0 {
		if exhausted {
			e.UI.Info("多次输入无效，已退出。")
		} else {
			e.UI.Info("已退出。")
		}
		return nil, true, nil
	}
	return adapters[idx-1], false, nil
}
