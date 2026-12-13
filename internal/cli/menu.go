package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func menuRegistry(eng *engine.Engine) *agent.Registry {
	if eng != nil && eng.Registry != nil {
		return eng.Registry
	}
	return agent.NewRegistry()
}

// promptRetry prompts up to 3 times until handle returns done=true, the user cancels
// with empty/"0", or stdin hits EOF.
func promptRetry(p *ui.Printer, prompt string, handle func(trimmed string) (done bool, warn string)) (eof bool) {
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := p.PromptLine(prompt)
		if err != nil {
			return true
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "0" {
			return false
		}
		done, warn := handle(trimmed)
		if done {
			return false
		}
		if warn != "" {
			p.Warn(warn)
		}
	}
	return false
}

func promptNumberChoice(p *ui.Printer, prompt string, maxChoice int) (choice int, eof bool) {
	eof = promptRetry(p, prompt, func(trimmed string) (bool, string) {
		if idx, err := strconv.Atoi(trimmed); err == nil && idx >= 1 && idx <= maxChoice {
			choice = idx
			return true, ""
		}
		return false, i18n.Tf("请输入 0 到 %d 之间的数字编号。", "Please enter a number between 0 and %d.", maxChoice)
	})
	return choice, eof
}

func quickMenuAgentLabel(a agent.Adapter) string {
	if a == nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(a.Meta().DisplayName, " CLI"))
}

// RunInteractiveMenu handles zero-argument invocation: in an interactive terminal it opens
// the decoupled modular main menu; in non-TTY scripts it prompts the caller to use
// explicit subcommands (doctor, install, configure, verify, login, workspace, uninstall).
func RunInteractiveMenu(ctx context.Context, eng *engine.Engine) error {
	if err := eng.EnsureDefaults(); err != nil {
		return err
	}
	if !eng.UI.IsTTY() {
		return &ui.UserError{
			Title: i18n.T("非交互终端请使用明确子命令", "Use an explicit subcommand in non-interactive mode"),
			Cause: i18n.T("当前标准输入不是交互式终端，无法打开交互主菜单。", "Standard input is not a TTY; interactive menu cannot be displayed."),
			Fix:   []string{i18n.T("运行 agent-onboard --help 查看所有独立子命令（doctor / install / configure / verify / login / workspace / uninstall）。", "Run `agent-onboard --help` to see all subcommands (doctor / install / configure / verify / login / workspace / uninstall).")},
		}
	}
	return runModularMenu(ctx, eng)
}

func printModularMenu(eng *engine.Engine, configured []agent.Adapter) {
	var configuredLabels []string
	for _, a := range configured {
		configuredLabels = append(configuredLabels, quickMenuAgentLabel(a))
	}
	subtitle := i18n.Tf("版本 %s | 纯开源 · 免管理员 · 模块化按需使用", "Version %s | Open Source · No Admin · Modular", eng.Version)
	if len(configuredLabels) > 0 {
		subtitle = i18n.Tf("版本 %s | 已配置：%s", "Version %s | Configured: %s", eng.Version, strings.Join(configuredLabels, i18n.T("、", ", ")))
	}

	items := []ui.MenuItem{
		{Key: "1", Title: i18n.T("检测设备", "Inspect Device"), Desc: i18n.T("纯只读查看系统 / Node / Codex / Claude / Antigravity / 配置与密钥", "Read-only check of OS, Node, Codex, Claude, Antigravity, and config/keys"), Tier: ui.MenuTierSecondary},
		{Key: "2", Title: i18n.T("安装组件", "Install Components"), Desc: i18n.T("按需勾选 Codex CLI / Codex App / Claude Code / Antigravity CLI", "Select Codex CLI / Codex App / Claude Code / Antigravity CLI to install or update")},
		{Key: "3", Title: i18n.T("配置密钥", "Configure API Key"), Desc: i18n.T("工具代配（URL + Key）或自行配置 / 还原备份", "Guided setup (URL + Key), manual paths, or restore backup"), SpaceBefore: true},
		{Key: "4", Title: i18n.T("官方登录", "Official Login"), Desc: i18n.T("自动清理第三方 Key 冲突并登录 ChatGPT / Claude / Antigravity 官方账号", "Auto-clear third-party key conflicts and sign in to official ChatGPT / Claude / Antigravity")},
		{Key: "5", Title: i18n.T("检测连通", "Test Connectivity"), Desc: i18n.T("测本地已保存配置，或输入临时 URL + Key 纯内存诊断（不改配置）", "Test saved config or run in-memory check with temporary URL + Key"), Tier: ui.MenuTierSecondary},
		{Key: "6", Title: i18n.T("打开终端", "Launch Workspace"), Desc: i18n.T("在桌面 AI-Workspace 目录新开终端并启动已装助手", "Open a new terminal in Desktop/AI-Workspace and start an assistant"), SpaceBefore: true, Tier: ui.MenuTierPrimary},
		{Key: "7", Title: i18n.T("维护工具", "Maintenance"), Desc: i18n.T("导出脱敏诊断包 / 检查更新 / 卸载组件（单项保留配置，全量清理还原配置）", "Export diagnostic bundle / check updates / uninstall (single keeps config, full teardown restores)"), DividerBefore: true, Tier: ui.MenuTierMuted},
		{Key: "0", Title: i18n.T("退出", "Exit"), Desc: i18n.T("关闭工具", "Close agent-onboard"), Tier: ui.MenuTierMuted},
	}
	eng.UI.Menu(i18n.T("agent-onboard — AI 编程助手工作台", "agent-onboard — AI Coding Assistant Workbench"), subtitle, items)
}

func printModularMenuReturnHint(eng *engine.Engine) {
	eng.UI.Info(i18n.T(
		"已返回主菜单（1检测 2安装 3配置 4官方登录 5验活 6打开终端 7维护 0退出）。",
		"Returned to main menu (1 Inspect · 2 Install · 3 Configure · 4 Login · 5 Verify · 6 Workspace · 7 Maintenance · 0 Exit).",
	))
}

func runModularMenu(ctx context.Context, eng *engine.Engine) error {
	eng.UI.ClearScreen()
	printModularMenu(eng, eng.AuthenticatedAgents())

	invalidAttempts := 0
	needRedraw := false
	for invalidAttempts < 3 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if needRedraw && eng.UI.CanClearScreen() {
			eng.UI.ClearScreen()
			printModularMenu(eng, eng.AuthenticatedAgents())
			needRedraw = false
		}
		choice, err := eng.UI.PromptLine(i18n.T("\n请输入功能编号并按回车（0-7）：", "\nEnter option number (0-7): "))
		if err != nil {
			return nil
		}
		var (
			needPause  bool
			eof        bool
			shouldExit bool
			opErr      error
		)
		switch strings.TrimSpace(choice) {
		case "1":
			needPause, eof, opErr = runMenuInspect(ctx, eng)
		case "2":
			var acted bool
			acted, eof, opErr = runMenuInstall(ctx, eng)
			needPause = acted
			if !eof && opErr == nil && acted {
				eng.UI.Info(i18n.T("安装步骤已完成。如需写入接口与密钥，请在主菜单选择 [3] 配置密钥。", "Installation finished. Select [3] Configure API Key from the main menu to set up your endpoint and key."))
			}
		case "3":
			needPause, eof, opErr = runMenuConfigure(ctx, eng)
		case "4":
			needPause, eof, opErr = runMenuOfficialLogin(ctx, eng)
		case "5":
			needPause, eof, opErr = runMenuVerify(ctx, eng, false)
		case "6":
			needPause, eof, opErr = runMenuWorkspace(ctx, eng)
		case "7":
			shouldExit, needPause, eof, opErr = runMenuMaintenance(ctx, eng)
		case "0", "", "q", "Q", "quit":
			eng.UI.Info(i18n.T("已退出。", "Exited."))
			return nil
		default:
			invalidAttempts++
			eng.UI.Warn(i18n.T("请输入 0 到 7 之间的数字编号。", "Please enter a number between 0 and 7."))
			continue
		}
		invalidAttempts = 0
		if eof {
			return nil
		}
		if opErr != nil {
			eng.UI.RenderError(opErr)
			needPause = true
		}
		if shouldExit {
			return nil
		}
		if eng.UI.CanClearScreen() {
			if needPause {
				if _, pErr := eng.UI.PromptLine(i18n.T("\n按回车键返回主菜单...", "\nPress Enter to return to main menu...")); pErr != nil {
					return nil
				}
			}
			needRedraw = true
		} else {
			printModularMenuReturnHint(eng)
		}
	}
	eng.UI.Info(i18n.T("多次输入无效，已退出。", "Too many invalid inputs; exiting."))
	return nil
}

func runMenuOfficialLogin(ctx context.Context, eng *engine.Engine) (needPause bool, eof bool, err error) {
	eng.UI.ClearScreen()
	all := menuRegistry(eng).List()
	if len(all) == 0 {
		return true, false, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	adapter := all[0]
	if len(all) >= 2 {
		parts := make([]string, len(all)+1)
		for i, a := range all {
			parts[i] = fmt.Sprintf("[%d] %s", i+1, a.Meta().DisplayName)
		}
		parts[len(all)] = i18n.T("[0] 返回", "[0] Back")
		eng.UI.Println(i18n.T("\n请选择目标助手：", "\nSelect target assistant: ") + strings.Join(parts, "   "))
		idx, isEOF := promptNumberChoice(eng.UI, i18n.Tf("请输入数字编号（0-%d）：", "Enter option number (0-%d): ", len(all)), len(all))
		if isEOF || idx == 0 {
			return false, isEOF, nil
		}
		adapter = all[idx-1]
	}

	targetID := adapter.Meta().ID
	if st, ok := eng.InspectAuth(adapter); ok && st.OAuthPresent {
		if st.State == config.CredOfficialOAuth {
			eng.UI.Info(i18n.Tf("%s 当前已处于官方账号登录状态。", "%s is already signed in with an official account.", adapter.Meta().DisplayName))
			relogin, cErr := eng.UI.Confirm(i18n.T("是否重新登录或切换其他官方账号？(y/N): ", "Sign in again or switch official account? (y/N): "))
			if errors.Is(cErr, io.EOF) {
				return false, true, nil
			}
			if cErr != nil {
				return true, false, cErr
			}
			if !relogin {
				return false, false, nil
			}
			return eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID, Relogin: true})
		}
		eng.UI.Println(i18n.Tf(
			"\n检测到本地已有 %s 官方账号凭证，请选择操作：\n  [1] 直接秒切回本地已登录官方账号（推荐，无需重新登录，原 API Key 自动存入保险箱）\n  [2] 重新登录 / 切换其他官方账号（将进行连通性检测并打开登录流程）\n  [0] 返回",
			"\nExisting local %s official OAuth session detected:\n  [1] Switch back immediately (recommended, no re-login; current API Key saved to vault)\n  [2] Re-login / switch official account (checks connectivity and launches login)\n  [0] Back",
			adapter.Meta().DisplayName,
		))
		raw, pErr := eng.UI.PromptLine(i18n.T("请输入选项（回车默认 1）：", "Enter choice (Enter for 1): "))
		if pErr != nil {
			return false, true, nil
		}
		switch strings.TrimSpace(raw) {
		case "0":
			return false, false, nil
		case "2":
			return eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID, Relogin: true})
		default:
			return eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID})
		}
	}
	return eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID})
}

func runMenuWorkspace(ctx context.Context, eng *engine.Engine) (needPause bool, eof bool, err error) {
	eng.UI.ClearScreen()
	type launchChoice struct {
		agentID  string
		clientID string
		kind     catalog.TargetKind
		name     string
	}
	var choices []launchChoice
	for _, a := range menuRegistry(eng).List() {
		meta := a.Meta()
		if pr := eng.ProbeComponent(ctx, meta.ID); pr.Installed {
			choices = append(choices, launchChoice{
				agentID:  meta.ID,
				clientID: meta.ID,
				kind:     meta.Kind,
				name:     meta.DisplayName,
			})
		}
	}
	if len(choices) == 0 {
		eng.UI.Warn(i18n.T("当前尚未检测到已安装的 AI 助手，请先在主菜单选择 [2] 安装组件。", "No installed AI assistants detected. Select [2] Install Components from the main menu first."))
		return true, false, nil
	}
	picked := choices[0]
	if len(choices) > 1 {
		var parts []string
		for i, c := range choices {
			parts = append(parts, fmt.Sprintf("[%d] %s", i+1, c.name))
		}
		parts = append(parts, i18n.T("[0] 返回", "[0] Back"))
		eng.UI.Println(i18n.T("\n请选择要启动的客户端：", "\nSelect a client to launch: ") + strings.Join(parts, "   "))
		idx, isEOF := promptNumberChoice(eng.UI, i18n.Tf("请输入数字编号（0-%d）：", "Enter option number (0-%d): ", len(choices)), len(choices))
		if isEOF || idx == 0 {
			return false, isEOF, nil
		}
		picked = choices[idx-1]
	}
	dir, launchErr := eng.LaunchClient(ctx, picked.agentID, picked.clientID)
	if launchErr != nil {
		return true, false, launchErr
	}
	if picked.kind == catalog.TargetKindApp {
		eng.UI.OK(i18n.Tf("已为你启动 %s 桌面客户端。", "Launched %s desktop app.", picked.name))
	} else {
		eng.UI.OK(i18n.Tf("已为你打开 %s 终端并进入工作目录：%s", "Opened %s terminal in workspace: %s", picked.name, dir))
	}
	return true, false, nil
}

func runMenuInspect(ctx context.Context, eng *engine.Engine) (needPause bool, eof bool, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在检测设备与运行环境...", "Inspecting device and runtime environment..."))
	summary, err := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{CheckUpdates: true})
	if err != nil {
		eng.UI.ClearScreen()
		return true, false, err
	}
	eng.UI.ClearScreen()
	eng.RenderDeviceSummary(summary, false)
	if len(summary.AdvancedItems) == 0 {
		return true, false, nil
	}
	ans, pErr := eng.UI.PromptLine(i18n.T("\n输入 d 展开高级详情，直接按回车返回主菜单：", "\nPress d to expand advanced details, or Enter to return to main menu: "))
	if pErr != nil {
		return false, true, nil
	}
	if strings.EqualFold(strings.TrimSpace(ans), "d") {
		eng.UI.ClearScreen()
		eng.RenderDeviceSummary(summary, true)
		return true, false, nil
	}
	return false, false, nil
}

func runMenuVerify(ctx context.Context, eng *engine.Engine, forceTemp bool) (needPause bool, eof bool, err error) {
	eng.UI.ClearScreen()
	if !forceTemp {
		configured := eng.ConfiguredAgents()
		if len(configured) == 1 {
			err := eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: configured[0].Meta().ID})
			eng.UI.Muted(i18n.T(
				"提示：如需纯内存检测临时 URL + Key（不改本地配置），可在主菜单选择 [5] 或运行 agent-onboard verify --base-url <URL>。",
				"Tip: To test a temporary URL + Key in memory without changing local config, run `agent-onboard verify --base-url <URL>`.",
			))
			return true, false, err
		}
		if len(configured) >= 2 {
			var parts []string
			for i, a := range configured {
				parts = append(parts, fmt.Sprintf("[%d] %s", i+1, a.Meta().DisplayName))
			}
			parts = append(parts, i18n.T("[T] 检测临时 URL+Key", "[T] Test temporary URL+Key"), i18n.T("[0] 返回", "[0] Back"))
			eng.UI.Println(i18n.T("\n请选择要操作的助手：", "\nSelect an assistant: ") + strings.Join(parts, "   "))
			var verifyIdx int
			isEOF := promptRetry(eng.UI, i18n.Tf("请输入数字编号（0-%d）或 T：", "Enter number (0-%d) or T: ", len(configured)), func(trimmed string) (bool, string) {
				if strings.EqualFold(trimmed, "t") {
					forceTemp = true
					return true, ""
				}
				if idx, parseErr := strconv.Atoi(trimmed); parseErr == nil && idx >= 1 && idx <= len(configured) {
					verifyIdx = idx
					return true, ""
				}
				return false, i18n.Tf("请输入 0 到 %d 之间的数字编号，或输入 T 检测临时 URL+Key。", "Enter a number between 0 and %d, or T to test a temporary URL+Key.", len(configured))
			})
			if isEOF {
				return false, true, nil
			}
			if verifyIdx > 0 {
				return true, false, eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: configured[verifyIdx-1].Meta().ID})
			}
			if !forceTemp {
				return false, false, nil
			}
			eng.UI.ClearScreen()
		}
	}

	target, isEOF, pErr := promptMenuAdapter(eng, i18n.T("纯内存临时检测 — 请选择助手协议", "In-Memory Test — Select Assistant Protocol"), false)
	if pErr != nil || isEOF || target == nil {
		return pErr != nil, isEOF, pErr
	}

	rawBase, bErr := eng.UI.PromptLine(i18n.T("请输入待测接口地址（BaseURL，纯内存检测不落盘）：", "Enter Base URL to test (in-memory, not saved): "))
	if bErr != nil {
		return false, true, nil
	}
	rawBase = strings.TrimSpace(rawBase)
	if rawBase == "" {
		eng.UI.Info(i18n.T("已取消检测。", "Test canceled."))
		return false, false, nil
	}
	rawKey, kErr := eng.UI.PromptSecret(i18n.T("请输入待测 API Key（输入已关闭回显，回车确认）：", "Enter API Key to test (input hidden, press Enter): "))
	if kErr != nil {
		return false, true, nil
	}
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		eng.UI.Info(i18n.T("已取消检测。", "Test canceled."))
		return false, false, nil
	}
	eng.UI.RegisterSecret(rawKey)
	rawModel, mErr := eng.UI.PromptLine(i18n.T("可选：指定模型 ID（直接回车自动挑选）：", "Optional: Model ID (press Enter to auto-select): "))
	if mErr != nil {
		return false, true, nil
	}
	res, err := eng.TestConfigDirect(ctx, engine.DirectConfigureOptions{Agent: target.Meta().ID, BaseURL: rawBase, APIKey: rawKey, Model: strings.TrimSpace(rawModel)})
	if err != nil {
		return true, false, err
	}
	eng.RenderTestConfigResult(res)
	return true, false, nil
}

func runMenuInstall(ctx context.Context, eng *engine.Engine) (acted bool, eof bool, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在读取组件状态...", "Checking component status..."))
	summary, sErr := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{CheckUpdates: true})
	var components []engine.InstallComponentInfo
	var items []ui.MenuItem

	if sErr == nil && summary != nil && len(summary.Targets) > 0 {
		rich := eng.UI.RichStyle()
		for idx, tg := range summary.Targets {
			components = append(components, engine.InstallComponentInfo{
				ID: tg.TargetID, Kind: tg.Kind, TargetID: tg.TargetID, DisplayName: tg.DisplayName,
				Installed: tg.Installed, Managed: tg.Managed, Version: tg.Version, Location: tg.Location,
			})
			badge, badgeSt := targetMenuBadge(tg)
			items = append(items, ui.MenuItem{Key: strconv.Itoa(idx + 1), Title: tg.DisplayName, Desc: inspect.FormatTargetDepsSummary(tg.RequiredDeps, rich), Badge: badge, BadgeStatus: badgeSt})
		}
	} else {
		components = eng.ListInstallableComponents(ctx)
		for i, c := range components {
			badge, badgeSt := i18n.T("未安装", "Not installed"), ui.StatusMuted
			if c.Installed {
				badge, badgeSt = i18n.T("已安装", "Installed"), ui.StatusOK
				if c.Version != "" {
					badge = i18n.T("已安装 ", "Installed ") + c.Version
				}
			}
			items = append(items, ui.MenuItem{Key: strconv.Itoa(i + 1), Title: c.DisplayName, Desc: c.Description, Badge: badge, BadgeStatus: badgeSt})
		}
	}
	if len(components) == 0 {
		eng.UI.ClearScreen()
		return false, false, errors.New(i18n.T("当前没有可安装的组件", "no installable components available"))
	}

	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")})
	eng.UI.ClearScreen()
	eng.UI.Menu(
		i18n.T("安装或更新组件（支持多选，用逗号或空格分隔）", "Install or Update Components (multi-select with comma or space)"),
		i18n.T("仅处理你勾选的组件；CLI 所需的便携运行依赖会自动按需补齐与复用", "Only selected components are processed; portable dependencies are managed automatically"),
		items,
	)

	var selectedIDs []string
	isEOF := promptRetry(eng.UI, i18n.T("\n请输入要安装的编号（如 1 或 1,2，输入 0 返回）：", "\nEnter numbers to install (e.g. 1 or 1,2; 0 to go back): "), func(trimmed string) (bool, string) {
		ids, parseOK := parseComponentSelection(trimmed, components)
		if parseOK && len(ids) > 0 {
			selectedIDs = ids
			return true, ""
		}
		return false, i18n.Tf(
			"输入格式无效，请输入 1 到 %d 之间的编号（支持逗号或空格多选，如 1,2）。",
			"Invalid selection. Enter numbers between 1 and %d (comma or space separated, e.g. 1,2).",
			len(components),
		)
	})
	if isEOF || len(selectedIDs) == 0 {
		return false, isEOF, nil
	}

	res, runErr := eng.RunInstallComponents(ctx, selectedIDs)
	if res != nil {
		sep := i18n.T("：", ": ")
		for _, item := range res.Results {
			if item.Success {
				eng.UI.OK(fmt.Sprintf("%s%s%s", item.DisplayName, sep, item.Detail))
			} else {
				eng.UI.Fail(fmt.Sprintf("%s%s%s", item.DisplayName, sep, item.Detail))
			}
		}
	}
	return true, false, runErr
}

func targetMenuBadge(tg engine.TargetStatus) (string, ui.StatusKind) {
	ver := strings.TrimSpace(tg.Version)
	switch tg.EnvState {
	case engine.EnvStateOutdated:
		if tg.UpdateAvailable && tg.LatestVersion != "" {
			return i18n.T("↑ 可更新至 ", "↑ Update to ") + tg.LatestVersion, ui.StatusWarn
		}
		if ver != "" {
			return ver + i18n.T(" · 依赖可升", " · Dep update"), ui.StatusWarn
		}
		return i18n.T("依赖可升", "Dep update"), ui.StatusWarn
	case engine.EnvStateLatest:
		if ver != "" {
			return i18n.T("已安装 ", "Installed ") + ver, ui.StatusOK
		}
		return i18n.T("已安装", "Installed"), ui.StatusOK
	default:
		if tg.Installed {
			return i18n.T("缺必需依赖", "Missing dep"), ui.StatusWarn
		}
		return i18n.T("未安装", "Not installed"), ui.StatusMuted
	}
}

func parseComponentSelection(raw string, components []engine.InstallComponentInfo) ([]string, bool) {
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

func promptMenuAdapter(eng *engine.Engine, title string, showConfigBadge bool) (agent.Adapter, bool, error) {
	allAgents := menuRegistry(eng).List()
	if len(allAgents) == 0 {
		return nil, false, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	if len(allAgents) == 1 {
		return allAgents[0], false, nil
	}
	items := make([]ui.MenuItem, 0, len(allAgents)+1)
	for i, a := range allAgents {
		it := ui.MenuItem{Key: strconv.Itoa(i + 1), Title: a.Meta().DisplayName, Desc: a.Meta().ShortDesc}
		if showConfigBadge {
			it.Badge, it.BadgeStatus = i18n.T("未配置", "Not configured"), ui.StatusMuted
			if st, ok := eng.InspectAuth(a); ok && (st.State == config.CredAPIKey || st.State == config.CredOfficialOAuth) {
				it.Badge, it.BadgeStatus = i18n.T("已配置", "Configured"), ui.StatusOK
			}
		}
		items = append(items, it)
	}
	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")})
	eng.UI.Menu(title, "", items)
	idx, isEOF := promptNumberChoice(eng.UI, i18n.Tf("\n请输入数字编号（0-%d）：", "\nEnter option number (0-%d): ", len(allAgents)), len(allAgents))
	if isEOF || idx == 0 {
		return nil, isEOF, nil
	}
	return allAgents[idx-1], false, nil
}

func runMenuConfigure(ctx context.Context, eng *engine.Engine) (acted bool, eof bool, err error) {
	eng.UI.ClearScreen()
	target, isEOF, pErr := promptMenuAdapter(eng, i18n.T("配置接口与密钥 — 请选择助手", "Configure API & Key — Select Assistant"), true)
	if pErr != nil || isEOF || target == nil {
		return false, isEOF, pErr
	}

	meta := target.Meta()
	modeItems := []ui.MenuItem{
		{Key: "1", Title: i18n.T("工具帮我配置", "Guided Setup"), Desc: i18n.T("输入 BaseURL 与 API Key，离线备份后原样安全写入（不发网络请求）", "Enter Base URL and API Key; offline backup and verbatim save (no network requests)"), Badge: i18n.T("推荐", "Recommended"), BadgeStatus: ui.StatusOK},
		{Key: "2", Title: i18n.T("自行配置（跳过）", "Manual Setup (Skip)"), Desc: i18n.T("仅展示配置文件所在路径，不做任何写入", "Show config file paths only without writing anything")},
		{Key: "3", Title: i18n.T("还原配置备份", "Restore Backup"), Desc: i18n.T("恢复到首次写入前的原始配置", "Restore original config files saved before first write")},
		{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")},
	}
	eng.UI.ClearScreen()
	eng.UI.Menu(i18n.Tf("配置 %s — 选择方式", "Configure %s — Choose Mode", meta.DisplayName), "", modeItems)

	mode, isEOF := promptNumberChoice(eng.UI, i18n.T("\n请输入数字编号（0-3）：", "\nEnter option number (0-3): "), 3)
	if isEOF {
		return false, true, nil
	}
	switch mode {
	case 1:
		return true, false, eng.RunConfigure(ctx, engine.ConfigureOptions{Agent: meta.ID})
	case 2:
		PrintManualConfigPaths(eng, target)
		return true, false, nil
	case 3:
		return true, false, eng.RunConfigure(ctx, engine.ConfigureOptions{Agent: meta.ID, Restore: true})
	default:
		return false, false, nil
	}
}

// PrintManualConfigPaths prints the read-only configuration file paths for the
// selected adapter when the user opts to configure manually (skipping tool writes).
func PrintManualConfigPaths(eng *engine.Engine, adapter agent.Adapter) {
	if eng == nil || adapter == nil || eng.UI == nil {
		return
	}
	meta := adapter.Meta()
	paths := eng.ConfigPaths(adapter)

	eng.UI.CardStart(i18n.Tf("%s 配置文件路径（已跳过自动配置）", "%s Config Paths (Auto-Setup Skipped)", meta.DisplayName))
	for _, p := range paths {
		eng.UI.CardLine(p)
	}
	eng.UI.CardMuted(i18n.T(
		"你可以按上述路径自行编辑保存，完成后可随时回到主菜单使用 [5] 对话验活。",
		"Edit and save these files manually, then use [5] Test Connectivity from the main menu anytime.",
	))
	eng.UI.CardEnd()
}

func runMenuMaintenance(ctx context.Context, eng *engine.Engine) (shouldExit bool, needPause bool, eof bool, err error) {
	eng.UI.ClearScreen()
	items := []ui.MenuItem{
		{Key: "1", Title: i18n.T("导出脱敏诊断包", "Export Diagnostic Bundle"), Desc: i18n.T("在桌面生成 ZIP 诊断包，方便发给客服排障", "Generate a redacted ZIP diagnostic bundle on your Desktop")},
		{Key: "2", Title: i18n.T("检查工具更新", "Check for Updates"), Desc: i18n.T("检查并升级 agent-onboard 到最新版本", "Check and update agent-onboard to the latest version")},
		{Key: "3", Title: i18n.T("卸载与清理", "Uninstall & Cleanup"), Desc: i18n.T("单项卸载主程序或依赖（保留配置），或全量清理并还原初始配置", "Uninstall single clients/dependencies (keeps config) or full teardown & restore")},
		{Key: "0", Title: i18n.T("返回主菜单", "Back to Main Menu")},
	}
	eng.UI.Menu(i18n.T("维护工具箱", "Maintenance Tools"), "", items)

	choice, isEOF := promptNumberChoice(eng.UI, i18n.T("\n请输入数字编号（0-3）：", "\nEnter option number (0-3): "), 3)
	if isEOF {
		return false, false, true, nil
	}
	switch choice {
	case 1:
		_, bErr := eng.RunDoctorWithOptions(ctx, engine.DoctorOptions{Bundle: true})
		return false, true, false, bErr
	case 2:
		return false, true, false, eng.RunUpdate(ctx, engine.UpdateOptions{})
	case 3:
		eng.UI.ClearScreen()
		eng.UI.Muted(i18n.T("正在检测已安装组件...", "Inspecting installed components..."))
		uOpts, ok, np, isEOF := eng.PromptInstalledEnvUninstall(ctx)
		if isEOF {
			return false, false, true, nil
		}
		if !ok {
			return false, np, false, nil
		}
		var fullTeardown bool
		uOpts.FullTeardown = &fullTeardown
		if uErr := eng.RunUninstall(ctx, uOpts); uErr != nil {
			return false, true, false, uErr
		}
		// Only exit the menu loop after a full teardown so single-component uninstalls stay in menu.
		return fullTeardown, !fullTeardown, false, nil
	default:
		return false, false, false, nil
	}
}
