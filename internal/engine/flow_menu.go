package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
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
		e.UI.Warn(i18n.Tf("请输入 0 到 %d 之间的数字编号。", "Please enter a number between 0 and %d.", maxChoice))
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
	subtitle := i18n.Tf("版本 %s | 纯开源 · 免管理员 · 模块化按需使用", "Version %s | Open Source · No Admin · Modular", e.Version)
	if len(configuredLabels) > 0 {
		subtitle = i18n.Tf("版本 %s | 已配置：%s", "Version %s | Configured: %s", e.Version, strings.Join(configuredLabels, i18n.T("、", ", ")))
	}

	items := []ui.MenuItem{
		{Key: "1", Title: i18n.T("检测设备", "Inspect Device"), Desc: i18n.T("纯只读查看系统 / Node / Codex / Claude / 配置与密钥", "Read-only check of OS, Node, Codex, Claude, and config/keys"), Badge: i18n.T("只读", "Read-Only"), BadgeStatus: ui.StatusOK},
		{Key: "2", Title: i18n.T("安装组件", "Install Components"), Desc: i18n.T("按需勾选 Codex CLI / Codex App / Claude Code", "Select Codex CLI / Codex App / Claude Code to install or update")},
		{Key: "3", Title: i18n.T("配置密钥", "Configure API Key"), Desc: i18n.T("工具代配（URL + Key）或自行配置 / 还原备份", "Guided setup (URL + Key), manual paths, or restore backup")},
		{Key: "4", Title: i18n.T("检测连通", "Test Connectivity"), Desc: i18n.T("测本地已保存配置，或输入临时 URL + Key 纯内存诊断（不改配置）", "Test saved config or run in-memory check with temporary URL + Key")},
		{Key: "5", Title: i18n.T("打开终端", "Launch Workspace"), Desc: i18n.T("在桌面 AI-Workspace 目录新开终端并启动已装助手", "Open a new terminal in Desktop/AI-Workspace and start an assistant")},
		{Key: "6", Title: i18n.T("维护工具", "Maintenance"), Desc: i18n.T("导出脱敏诊断包 / 检查更新 / 还原并卸载", "Export diagnostic bundle / check updates / restore & uninstall")},
		{Key: "7", Title: i18n.T("一键向导", "Quick Wizard"), Desc: i18n.T("新手全自动流程（体检 → 安装 → 配置）", "All-in-one guided flow (Inspect -> Install -> Configure)"), Badge: i18n.T("可选", "Optional"), BadgeStatus: ui.StatusMuted},
		{Key: "8", Title: i18n.T("官方登录", "Official Login"), Desc: i18n.T("自动清理第三方 Key 冲突并登录 ChatGPT / Claude 官方账号", "Auto-clear third-party key conflicts and sign in to official ChatGPT / Claude")},
		{Key: "0", Title: i18n.T("退出", "Exit"), Desc: i18n.T("关闭工具", "Close agent-onboard")},
	}
	e.UI.Menu(i18n.T("agent-onboard — AI 编程助手工作台", "agent-onboard — AI Coding Assistant Workbench"), subtitle, items)
}

func (e *Engine) printModularMenuReturnHint() {
	e.UI.Info(i18n.T(
		"已返回主菜单（1检测 2安装 3配置 4验活 5打开终端 6维护 7向导 8官方登录 0退出）。",
		"Returned to main menu (1 Inspect · 2 Install · 3 Configure · 4 Verify · 5 Workspace · 6 Maintenance · 7 Wizard · 8 Login · 0 Exit).",
	))
}

func (e *Engine) runModularMenu(ctx context.Context) error {
	e.printModularMenu(e.configuredAgents())

	invalidAttempts := 0
	for invalidAttempts < 3 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		choice, err := e.UI.PromptLine(i18n.T("\n请输入功能编号并按回车（0-8）：", "\nEnter option number (0-8): "))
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
				e.UI.Info(i18n.T(
					"安装步骤已完成。如需写入接口与密钥，请在主菜单选择 [3] 配置密钥。",
					"Installation finished. Select [3] Configure API Key from the main menu to set up your endpoint and key.",
				))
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

		case "8":
			invalidAttempts = 0
			if err := e.runMenuOfficialLogin(ctx); err != nil {
				ui.RenderError(e.UI.Err, err, e.UI.Secrets()...)
			}
			e.printModularMenuReturnHint()

		case "0", "", "q", "Q", "quit":
			e.UI.Info(i18n.T("已退出。", "Exited."))
			return nil

		default:
			invalidAttempts++
			e.UI.Warn(i18n.T("请输入 0 到 8 之间的数字编号。", "Please enter a number between 0 and 8."))
		}
	}
	e.UI.Info(i18n.T("多次输入无效，已退出。", "Too many invalid inputs; exiting."))
	return nil
}

func (e *Engine) runMenuOfficialLogin(ctx context.Context) error {
	targetID, ok, err := e.resolveCLIAgentOrPrompt("", false)
	if err != nil || !ok {
		return err
	}
	if adapter, aErr := e.resolveLoginAdapter(targetID); aErr == nil && adapter != nil {
		deps := e.agentRuntimeDeps(adapter, nil, nil, e.resolvedTargetOS(nil), nil)
		if w, wErr := adapter.Config(deps); wErr == nil && w != nil {
			if insp, ok := w.(config.AuthInspector); ok {
				if st, iErr := insp.InspectAuth(); iErr == nil && st.OAuthPresent {
					if st.State == config.CredOfficialOAuth {
						e.UI.Info(i18n.Tf("%s 当前已处于官方账号登录状态。", "%s is already signed in with an official account.", adapter.Meta().DisplayName))
						relogin, cErr := e.UI.Confirm(i18n.T("是否重新登录或切换其他官方账号？(y/N): ", "Sign in again or switch official account? (y/N): "))
						if cErr != nil || !relogin {
							return cErr
						}
						return e.RunLoginCLI(ctx, OfficialLoginOptions{AgentID: targetID, Relogin: true})
					}
					e.UI.Println(i18n.Tf(
						"\n检测到本地已有 %s 官方账号凭证，请选择操作：\n  [1] 直接秒切回本地已登录官方账号（推荐，无需重新登录，原 API Key 自动存入保险箱）\n  [2] 重新登录 / 切换其他官方账号（将进行连通性检测并打开登录流程）\n  [0] 返回",
						"\nExisting local %s official OAuth session detected:\n  [1] Switch back immediately (recommended, no re-login; current API Key saved to vault)\n  [2] Re-login / switch official account (checks connectivity and launches login)\n  [0] Back",
						adapter.Meta().DisplayName,
					))
					raw, pErr := e.UI.PromptLine(i18n.T("请输入选项（回车默认 1）：", "Enter choice (Enter for 1): "))
					if pErr != nil {
						return nil
					}
					switch strings.TrimSpace(raw) {
					case "0":
						return nil
					case "2":
						return e.RunLoginCLI(ctx, OfficialLoginOptions{AgentID: targetID, Relogin: true})
					default:
						if _, swErr := e.ActivateOfficialAuth(ctx, targetID); swErr != nil {
							return swErr
						}
						e.UI.OK(i18n.Tf("已自动保存原 API Key 并秒切至本地 %s 官方账号。", "Saved your API Key and switched to the local %s official account.", adapter.Meta().DisplayName))
						return nil
					}
				}
			}
		}
	}
	return e.RunLoginCLI(ctx, OfficialLoginOptions{AgentID: targetID})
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
		e.UI.Warn(i18n.T("当前尚未检测到已安装的 AI 助手，请先在主菜单选择 [2] 安装组件。", "No installed AI assistants detected. Select [2] Install Components from the main menu first."))
		return false, nil
	}
	picked := choices[0]
	if len(choices) > 1 {
		var parts []string
		for i, c := range choices {
			parts = append(parts, fmt.Sprintf("[%d] %s", i+1, c.name))
		}
		parts = append(parts, i18n.T("[0] 返回", "[0] Back"))
		e.UI.Println(i18n.T("\n请选择要启动的客户端：", "\nSelect a client to launch: ") + strings.Join(parts, "   "))
		idx, _, isEOF := e.promptNumberChoice(i18n.Tf("请输入数字编号（0-%d）：", "Enter option number (0-%d): ", len(choices)), len(choices))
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
		e.UI.OK(i18n.Tf("已为你启动 %s 桌面客户端。", "Launched %s desktop app.", picked.name))
	} else {
		e.UI.OK(i18n.Tf("已为你打开 %s 终端并进入工作目录：%s", "Opened %s terminal in workspace: %s", picked.name, dir))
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
	ans, pErr := e.UI.PromptLine(i18n.T("\n输入 d 展开高级详情，直接按回车返回主菜单：", "\nPress d to expand advanced details, or Enter to return to main menu: "))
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
			e.UI.Muted(i18n.T(
				"提示：如需纯内存检测临时 URL + Key（不改本地配置），可在主菜单选择 [4] 或运行 agent-onboard verify --base-url <URL>。",
				"Tip: To test a temporary URL + Key in memory without changing local config, run `agent-onboard verify --base-url <URL>`.",
			))
			return false, err
		}
		if len(configured) >= 2 {
			var parts []string
			for i, a := range configured {
				parts = append(parts, fmt.Sprintf("[%d] %s", i+1, a.Meta().DisplayName))
			}
			parts = append(parts, i18n.T("[T] 检测临时 URL+Key", "[T] Test temporary URL+Key"), i18n.T("[0] 返回", "[0] Back"))
			e.UI.Println(i18n.T("\n请选择要操作的助手：", "\nSelect an assistant: ") + strings.Join(parts, "   "))
			for attempt := 1; attempt <= 3; attempt++ {
				raw, pErr := e.UI.PromptLine(i18n.Tf("请输入数字编号（0-%d）或 T：", "Enter number (0-%d) or T: ", len(configured)))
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
				e.UI.Warn(i18n.Tf("请输入 0 到 %d 之间的数字编号，或输入 T 检测临时 URL+Key。", "Enter a number between 0 and %d, or T to test a temporary URL+Key.", len(configured)))
			}
			if !forceTemp {
				return false, nil
			}
		}
	}

	allAgents := e.registry().List()
	if len(allAgents) == 0 {
		return false, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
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
		items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")})
		e.UI.Menu(i18n.T("纯内存临时检测 — 请选择助手协议", "In-Memory Test — Select Assistant Protocol"), "", items)
		idx, _, isEOF := e.promptNumberChoice(i18n.Tf("\n请输入数字编号（0-%d）：", "\nEnter option number (0-%d): ", len(allAgents)), len(allAgents))
		if isEOF {
			return true, nil
		}
		if idx == 0 {
			return false, nil
		}
		target = allAgents[idx-1]
	}

	rawBase, bErr := e.UI.PromptLine(i18n.T("请输入待测接口地址（BaseURL，纯内存检测不落盘）：", "Enter Base URL to test (in-memory, not saved): "))
	if bErr != nil {
		return true, nil
	}
	rawBase = strings.TrimSpace(rawBase)
	if rawBase == "" {
		e.UI.Info(i18n.T("已取消检测。", "Test canceled."))
		return false, nil
	}
	rawKey, kErr := e.UI.PromptSecret(i18n.T("请输入待测 API Key（输入已关闭回显，回车确认）：", "Enter API Key to test (input hidden, press Enter): "))
	if kErr != nil {
		return true, nil
	}
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		e.UI.Info(i18n.T("已取消检测。", "Test canceled."))
		return false, nil
	}
	e.UI.RegisterSecret(rawKey)
	rawModel, mErr := e.UI.PromptLine(i18n.T("可选：指定模型 ID（直接回车自动挑选）：", "Optional: Model ID (press Enter to auto-select): "))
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
			badge := i18n.T("未安装", "Not installed")
			badgeSt := ui.StatusMuted
			if c.Installed {
				badge = i18n.T("已安装", "Installed")
				if c.Version != "" {
					badge = i18n.T("已安装 ", "Installed ") + c.Version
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
		return false, false, errors.New(i18n.T("当前没有可安装的组件", "no installable components available"))
	}

	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")})
	e.UI.Menu(
		i18n.T("安装或更新组件（支持多选，用逗号或空格分隔）", "Install or Update Components (multi-select with comma or space)"),
		i18n.T("仅处理你勾选的组件；CLI 所需的便携运行依赖会自动按需补齐与复用", "Only selected components are processed; portable dependencies are managed automatically"),
		items,
	)

	for attempt := 1; attempt <= 3; attempt++ {
		raw, pErr := e.UI.PromptLine(i18n.T("\n请输入要安装的编号（如 1 或 1,2，输入 0 返回）：", "\nEnter numbers to install (e.g. 1 or 1,2; 0 to go back): "))
		if pErr != nil {
			return false, true, nil
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "0" {
			return false, false, nil
		}
		selectedIDs, parseOK := parseComponentSelection(trimmed, components)
		if !parseOK || len(selectedIDs) == 0 {
			e.UI.Warn(i18n.Tf(
				"输入格式无效，请输入 1 到 %d 之间的编号（支持逗号或空格多选，如 1,2）。",
				"Invalid selection. Enter numbers between 1 and %d (comma or space separated, e.g. 1,2).",
				len(components),
			))
			continue
		}
		res, runErr := e.RunInstallComponents(ctx, selectedIDs)
		if res != nil {
			sep := i18n.T("：", ": ")
			for _, item := range res.Results {
				if item.Success {
					e.UI.OK(fmt.Sprintf("%s%s%s", item.DisplayName, sep, item.Detail))
				} else {
					e.UI.Fail(fmt.Sprintf("%s%s%s", item.DisplayName, sep, item.Detail))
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
			return i18n.T("↑ 可更新至 ", "↑ Update to ") + cl.LatestVersion, ui.StatusWarn
		}
		if ver != "" {
			return ver + i18n.T(" · 依赖需升级", " · Dep update"), ui.StatusWarn
		}
		return i18n.T("依赖需升级", "Dep update"), ui.StatusWarn
	case EnvStateLatest:
		if !cl.Managed && cl.UpdateAvailable && cl.LatestVersion != "" {
			if ver != "" {
				return i18n.Tf("%s（新版 %s）", "%s (new %s)", ver, cl.LatestVersion), ui.StatusWarn
			}
			return i18n.T("新版 ", "New ") + cl.LatestVersion, ui.StatusWarn
		}
		if ver != "" {
			return i18n.T("已安装 ", "Installed ") + ver, ui.StatusOK
		}
		return i18n.T("已安装", "Installed"), ui.StatusOK
	default:
		if cl.Installed {
			return i18n.T("缺必需依赖", "Missing dep"), ui.StatusWarn
		}
		return i18n.T("未安装", "Not installed"), ui.StatusMuted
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
		return false, false, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}

	var target agent.Adapter
	if len(allAgents) == 1 {
		target = allAgents[0]
	} else {
		var items []ui.MenuItem
		for i, a := range allAgents {
			badge := i18n.T("未配置", "Not configured")
			st := ui.StatusMuted
			if e.isAgentConfigured(a) {
				badge = i18n.T("已配置", "Configured")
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
		items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")})
		e.UI.Menu(i18n.T("配置接口与密钥 — 请选择助手", "Configure API & Key — Select Assistant"), "", items)
		idx, _, isEOF := e.promptNumberChoice(i18n.Tf("\n请输入数字编号（0-%d）：", "\nEnter option number (0-%d): ", len(allAgents)), len(allAgents))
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
		{Key: "1", Title: i18n.T("工具帮我配置", "Guided Setup"), Desc: i18n.T("输入 BaseURL 与 API Key，免费校验后安全写入", "Enter Base URL and API Key; free validation before saving"), Badge: i18n.T("推荐", "Recommended"), BadgeStatus: ui.StatusOK},
		{Key: "2", Title: i18n.T("自行配置（跳过）", "Manual Setup (Skip)"), Desc: i18n.T("仅展示配置文件所在路径，不做任何写入", "Show config file paths only without writing anything")},
		{Key: "3", Title: i18n.T("还原配置备份", "Restore Backup"), Desc: i18n.T("恢复到首次写入前的原始配置", "Restore original config files saved before first write")},
		{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")},
	}
	e.UI.Menu(i18n.Tf("配置 %s — 选择方式", "Configure %s — Choose Mode", meta.DisplayName), "", modeItems)

	mode, _, isEOF := e.promptNumberChoice(i18n.T("\n请输入数字编号（0-3）：", "\nEnter option number (0-3): "), 3)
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

	e.UI.CardStart(i18n.Tf("%s 配置文件路径（已跳过自动配置）", "%s Config Paths (Auto-Setup Skipped)", meta.DisplayName))
	for _, p := range paths {
		e.UI.CardLine(p)
	}
	e.UI.CardMuted(i18n.T(
		"你可以按上述路径自行编辑保存，完成后可随时回到主菜单使用 [4] 对话验活。",
		"Edit and save these files manually, then use [4] Test Connectivity from the main menu anytime.",
	))
	e.UI.CardEnd()
}

func (e *Engine) runMenuMaintenance(ctx context.Context) (shouldExit bool, eof bool, err error) {
	items := []ui.MenuItem{
		{Key: "1", Title: i18n.T("导出脱敏诊断包", "Export Diagnostic Bundle"), Desc: i18n.T("在桌面生成 ZIP 诊断包，方便发给客服排障", "Generate a redacted ZIP diagnostic bundle on your Desktop")},
		{Key: "2", Title: i18n.T("检查工具更新", "Check for Updates"), Desc: i18n.T("检查并升级 agent-onboard 到最新版本", "Check and update agent-onboard and installed CLIs")},
		{Key: "3", Title: i18n.T("还原配置并卸载", "Restore & Uninstall"), Desc: i18n.T("还原原始配置并清理托管运行环境", "Restore original configs and remove managed components")},
		{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")},
	}
	e.UI.Menu(i18n.T("维护工具箱", "Maintenance Tools"), "", items)

	choice, _, isEOF := e.promptNumberChoice(i18n.T("\n请输入数字编号（0-3）：", "\nEnter option number (0-3): "), 3)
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

func (e *Engine) promptInstalledEnvUninstall(ctx context.Context) (opts UninstallOptions, ok bool, eof bool) {
	summary, err := e.InspectDevice(ctx)
	if err != nil {
		e.UI.Warn(i18n.T("检测本机已装环境失败：", "Failed to inspect installed components: ") + err.Error())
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
		e.UI.Info(i18n.T("当前本机未检测到已安装的运行环境或受管足迹，无需卸载。", "No installed components or managed state found; nothing to uninstall."))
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
					Desc:        sectionTitle + i18n.T(" · 本工具托管，可单项卸载（不自删本体）", " · Managed; can uninstall individually"),
					Badge:       i18n.T("可卸载", "Removable"),
					BadgeStatus: ui.StatusOK,
				})
			} else {
				reason := strings.TrimSpace(it.BlockReason)
				if reason == "" {
					reason = i18n.T("不可单卸", "Protected")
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

	appendSection(i18n.T("主程序", "Client"), clients)
	appendSection(i18n.T("运行依赖", "Dependency"), deps)

	if summary.CanFullUninstall {
		actionChoices = append(actionChoices, UninstallOptions{All: true})
		menuItems = append(menuItems, ui.MenuItem{
			Key:         strconv.Itoa(len(actionChoices)),
			Title:       i18n.T("一键卸载全部受管环境并退出", "Uninstall All Managed Components & Exit"),
			Desc:        i18n.T("还原全部配置备份，移除全部受管主程序、依赖与工具本体", "Restore all backups and remove all managed clients, dependencies, and agent-onboard"),
			Badge:       i18n.T("全量清理", "Full Wipe"),
			BadgeStatus: ui.StatusFail,
		})
	}
	menuItems = append(menuItems, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back")})

	e.UI.Menu(
		i18n.T("卸载与环境管理（按组件单项卸载或全量清理）", "Uninstall & Environment Management"),
		i18n.T("仅受管且未被占用的组件可单项卸载；单项卸载不会删除工具本体", "Only unused managed components can be removed individually; agent-onboard stays installed"),
		menuItems,
	)

	if len(actionChoices) == 0 {
		e.UI.Info(i18n.T("当前没有可由本工具卸载的托管项。", "No removable managed items found."))
		return UninstallOptions{}, false, false
	}

	idx, _, isEOF := e.promptNumberChoice(i18n.Tf("\n请输入数字编号（0-%d）：", "\nEnter option number (0-%d): ", len(actionChoices)), len(actionChoices))
	if isEOF {
		return UninstallOptions{}, false, true
	}
	if idx == 0 {
		return UninstallOptions{}, false, false
	}
	return actionChoices[idx-1], true, false
}

func (e *Engine) quickAgentStatus(ctx context.Context, a agent.Adapter) (string, ui.StatusKind) {
	if e.isAgentConfigured(a) {
		return i18n.T("已配置", "Configured"), ui.StatusOK
	}
	if _, _, ok := e.probeAgentBinary(ctx, a); ok {
		return i18n.T("已安装", "Installed"), ui.StatusOK
	}
	return i18n.T("未安装", "Not installed"), ui.StatusMuted
}

func (e *Engine) selectAgentForOnboarding(ctx context.Context, showBanner bool) (selected agent.Adapter, cancelled bool, err error) {
	adapters := e.registry().List()
	if len(adapters) == 0 {
		return nil, false, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	if len(adapters) == 1 {
		return adapters[0], false, nil
	}

	if showBanner {
		e.UI.Banner(
			i18n.T("agent-onboard — AI 编程助手一键上手工具", "agent-onboard — AI Coding Assistant Onboarding"),
			i18n.Tf("版本 %s | 纯开源 · 免管理员 · 智能优选高速源", "Version %s | Open Source · No Admin", e.Version),
		)
		e.UI.Info(i18n.T("接下来将自动完成：环境体检 → 安装运行环境与所选助手 → 写入配置。", "Next steps: Environment check -> Install runtime & assistant -> Write config."))
		e.UI.Info(i18n.T("全程不需要管理员权限、不修改系统目录，API Key 仅保存在本机，绝不上传。", "No admin privileges required. Your API Key stays local and is never uploaded."))
	}
	var items []ui.MenuItem
	for i, a := range adapters {
		meta := a.Meta()
		statusTag, st := e.quickAgentStatus(ctx, a)
		items = append(items, ui.MenuItem{
			Key:         strconv.Itoa(i + 1),
			Title:       meta.DisplayName,
			Desc:        meta.ShortDesc,
			Badge:       statusTag,
			BadgeStatus: st,
		})
	}
	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back")})
	e.UI.Menu(
		i18n.T("请选择本次要安装或配置的 AI 助手", "Select an AI Coding Assistant"),
		i18n.T("便携 Node.js 会自动复用", "Portable Node.js is reused automatically"),
		items,
	)

	idx, exhausted, isEOF := e.promptNumberChoice(i18n.Tf("\n请输入数字编号并按回车（0-%d）：", "\nEnter option number (0-%d): ", len(adapters)), len(adapters))
	if isEOF {
		return nil, true, nil
	}
	if idx == 0 {
		if exhausted {
			e.UI.Info(i18n.T("多次输入无效，已退出。", "Too many invalid inputs; exiting."))
		} else {
			e.UI.Info(i18n.T("已退出。", "Exited."))
		}
		return nil, true, nil
	}
	return adapters[idx-1], false, nil
}
