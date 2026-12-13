package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const selfUpdateCheckTimeout = 5 * time.Second

func menuRegistry(eng *engine.Engine) *agent.Registry {
	if eng != nil && eng.Registry != nil {
		return eng.Registry
	}
	return agent.NewRegistry()
}

func allowedDigits(maxChoice int) string {
	var b strings.Builder
	b.WriteByte('0')
	for i := 1; i <= maxChoice && i <= 9; i++ {
		b.WriteByte(byte('0' + i))
	}
	return b.String()
}

func promptNumberChoice(p *ui.Printer, prompt string, maxChoice int) (choice int, readErr error) {
	if maxChoice >= 1 && maxChoice <= 9 {
		ch, err := p.PromptKey(prompt, allowedDigits(maxChoice), false)
		if err != nil {
			return 0, err
		}
		if ch >= '1' && ch <= byte('0'+maxChoice) {
			return int(ch - '0'), nil
		}
		return 0, nil
	}
	for attempt := 1; attempt <= 3; attempt++ {
		raw, err := p.PromptLine(prompt)
		if err != nil {
			return 0, err
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || trimmed == "0" {
			return 0, nil
		}
		if idx, err := strconv.Atoi(trimmed); err == nil && idx >= 1 && idx <= maxChoice {
			return idx, nil
		}
		p.Warn(i18n.Tf("请输入 0 到 %d 之间的数字编号。", "Please enter a number between 0 and %d.", maxChoice))
	}
	return 0, nil
}

func waitReturnToMain(p *ui.Printer) error {
	_, err := p.PromptKey(
		i18n.T("\n  按回车或 [0] 返回主菜单...", "\n  Press Enter or [0] to return to main menu..."),
		"0",
		true,
	)
	return err
}

func normalizeMenuExitErr(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return nil
}

// RunInteractiveMenu handles zero-argument invocation: in an interactive terminal it opens
// the minimalist borderless main menu; in non-TTY scripts it prompts the caller to use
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

func formatMenuVersion(ver string) string {
	trimmed := strings.TrimSpace(ver)
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "v") && !strings.HasPrefix(trimmed, "V") {
		return "v" + trimmed
	}
	return trimmed
}

func printModularMenu(ctx context.Context, eng *engine.Engine) {
	installedGroups := eng.InstalledTargetGroupsFast(ctx)
	authenticated := eng.AuthenticatedAgents()

	var statusText string
	if len(installedGroups) > 0 {
		statusText = i18n.Tf("已装: %s", "Installed: %s", strings.Join(installedGroups, ", "))
	} else {
		statusText = i18n.T("尚未安装 AI 助手", "No AI assistants installed")
	}
	subtitle := statusText
	if ver := formatMenuVersion(eng.Version); ver != "" {
		subtitle = ver + "  ·  " + statusText
	}

	installTier := ui.MenuTierDefault
	accountTier := ui.MenuTierMuted
	if len(installedGroups) == 0 {
		installTier = ui.MenuTierPrimary
	} else if len(authenticated) == 0 {
		accountTier = ui.MenuTierPrimary
	}

	items := []ui.MenuItem{
		{Key: "1", Title: i18n.T("安装组件", "Install"), Desc: "Codex / Claude / Antigravity", Tier: installTier},
		{Key: "2", Title: i18n.T("检查升级", "Check Updates"), Desc: i18n.T("已装助手、运行依赖与工具本体", "Installed assistants, runtimes, and CLI tool")},
		{Key: "3", Title: i18n.T("卸载清理", "Uninstall"), Desc: i18n.T("单项移除 / 全量还原", "Remove single component / full restore")},
		{Key: "4", Title: i18n.T("账号配置", "Account Setup"), Desc: i18n.T("API Key / 官方登录 / 测连通", "API Key / Official Login / Test Connection"), SpaceBefore: true, Tier: accountTier},
		{Key: "5", Title: i18n.T("环境体检", "Diagnostics"), Desc: i18n.T("设备状态 / 导出诊断包", "Device status / export diagnostic bundle"), Tier: ui.MenuTierMuted},
		{Key: "0", Title: i18n.T("退出", "Exit"), Tier: ui.MenuTierMuted},
	}
	eng.UI.Menu("agent-onboard", subtitle, items)
}

func printModularMenuReturnHint(eng *engine.Engine) {
	eng.UI.Info(i18n.T(
		"已返回主菜单（1安装 2升级 3卸载 4配置 5体检 0退出）。",
		"Returned to main menu (1 Install · 2 Updates · 3 Uninstall · 4 Account · 5 Diagnostics · 0 Exit).",
	))
}

func runModularMenu(ctx context.Context, eng *engine.Engine) error {
	eng.UI.ClearScreen()
	printModularMenu(ctx, eng)

	needRedraw := false
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if needRedraw && eng.UI.CanClearScreen() {
			eng.UI.ClearScreen()
			printModularMenu(ctx, eng)
			needRedraw = false
		}
		ch, err := eng.UI.PromptKey(i18n.T("\n  请选择 [0-5]: ", "\n  Select [0-5]: "), "012345q", false)
		if err != nil {
			return normalizeMenuExitErr(err)
		}
		if ch == 0 {
			eng.UI.Info(i18n.T("多次输入无效，已退出。", "Too many invalid inputs; exiting."))
			return nil
		}

		var (
			needPause  bool
			shouldExit bool
			readErr    error
			opErr      error
		)
		switch ch {
		case '1':
			var acted bool
			acted, readErr, opErr = runMenuInstall(ctx, eng)
			needPause = acted
			if readErr == nil && opErr == nil && acted {
				eng.UI.Info(i18n.T("安装步骤已完成。如需配置接口与密钥，请在主菜单选择 [4] 账号配置。", "Installation finished. Select [4] Account Setup from the main menu to configure your endpoint and key."))
			}
		case '2':
			needPause, readErr, opErr = runMenuUpgrade(ctx, eng)
		case '3':
			shouldExit, needPause, readErr, opErr = runMenuUninstall(ctx, eng)
		case '4':
			needPause, readErr, opErr = runMenuAccount(ctx, eng)
		case '5':
			needPause, readErr, opErr = runMenuInspect(ctx, eng)
		case '0', 'q':
			eng.UI.Info(i18n.T("已退出。", "Exited."))
			return nil
		}
		if readErr != nil {
			return normalizeMenuExitErr(readErr)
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
				if pErr := waitReturnToMain(eng.UI); pErr != nil {
					return normalizeMenuExitErr(pErr)
				}
			}
			needRedraw = true
		} else {
			printModularMenuReturnHint(eng)
		}
	}
}

func runMenuInstall(ctx context.Context, eng *engine.Engine) (acted bool, readErr error, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在读取组件状态...", "Checking component status..."))
	summary, sErr := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{ComponentsOnly: true})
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
			items = append(items, ui.MenuItem{
				Key: strconv.Itoa(idx + 1), Title: tg.DisplayName,
				Desc: inspect.FormatTargetDepsSummary(tg.RequiredDeps, rich), Badge: badge, BadgeStatus: badgeSt,
			})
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
			items = append(items, ui.MenuItem{
				Key: strconv.Itoa(i + 1), Title: c.DisplayName, Desc: c.Description, Badge: badge, BadgeStatus: badgeSt,
			})
		}
	}
	if len(components) == 0 {
		eng.UI.ClearScreen()
		return false, nil, errors.New(i18n.T("当前没有可安装的组件", "no installable components available"))
	}

	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true})
	eng.UI.ClearScreen()
	eng.UI.Menu(
		i18n.T("安装组件", "Install Components"),
		i18n.T("便携运行依赖将自动按需补齐", "Portable runtimes are managed automatically"),
		items,
	)

	idx, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(components)), len(components))
	if rErr != nil || idx == 0 {
		return false, rErr, nil
	}

	res, runErr := eng.RunInstallComponents(ctx, []string{components[idx-1].ID})
	renderInstallResults(eng, res)
	return true, nil, runErr
}

func renderInstallResults(eng *engine.Engine, res *engine.InstallComponentsResult) {
	if res == nil {
		return
	}
	sep := i18n.T("：", ": ")
	for _, item := range res.Results {
		if item.Success {
			eng.UI.OK(fmt.Sprintf("%s%s%s", item.DisplayName, sep, item.Detail))
		} else {
			eng.UI.Fail(fmt.Sprintf("%s%s%s", item.DisplayName, sep, item.Detail))
		}
	}
}

type upgradeEntry struct {
	kind        string // "target", "runtime", "self"
	id          string
	displayName string
	currentVer  string
	latestVer   string
	extraNote   string
}

func formatUpgradeDesc(it upgradeEntry) string {
	cur := strings.TrimSpace(it.currentVer)
	if cur == "" {
		cur = i18n.T("已安装", "installed")
	}
	desc := fmt.Sprintf("%s → %s", cur, strings.TrimSpace(it.latestVer))
	if it.extraNote != "" {
		desc += "  ·  " + it.extraNote
	}
	return desc
}

func runMenuUpgrade(ctx context.Context, eng *engine.Engine) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在检查组件与工具本体更新...", "Checking component and tool updates..."))

	isDev := selfupdate.IsDevVersion(eng.Version)
	var (
		summary    *engine.DeviceSummary
		inspectErr error
		selfRes    *selfupdate.CheckResult
		selfErr    error
		wg         sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		summary, inspectErr = eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{ComponentsOnly: true, CheckUpdates: true})
	}()
	if !isDev {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sCtx, cancel := context.WithTimeout(ctx, selfUpdateCheckTimeout)
			defer cancel()
			selfRes, selfErr = eng.CheckSelfUpdate(sCtx, engine.UpdateOptions{})
		}()
	}
	wg.Wait()

	var upgrades []upgradeEntry
	var failedChecks []string
	seenID := map[string]struct{}{}
	if inspectErr == nil && summary != nil {
		for _, tg := range summary.Targets {
			if !tg.Installed || !tg.UpdateAvailable {
				continue
			}
			note := ""
			if tg.TargetID == catalog.ComponentCodexApp {
				note = "Microsoft Store"
			}
			seenID[tg.TargetID] = struct{}{}
			upgrades = append(upgrades, upgradeEntry{
				kind: "target", id: tg.TargetID, displayName: tg.DisplayName,
				currentVer: tg.Version, latestVer: tg.LatestVersion, extraNote: note,
			})
		}
		for _, spec := range catalog.AllComponents() {
			if summary.Components[spec.ID].UpdateFailed {
				failedChecks = append(failedChecks, spec.DisplayName)
			}
			if spec.Role != catalog.RoleRuntime {
				continue
			}
			if _, dup := seenID[spec.ID]; dup {
				continue
			}
			c, ok := summary.Components[spec.ID]
			if !ok || !c.Installed || !c.UpdateAvailable {
				continue
			}
			note := i18n.T("运行依赖", "Runtime")
			if spec.Driver == catalog.DriverMSStore {
				note = "Microsoft Store"
			}
			seenID[spec.ID] = struct{}{}
			upgrades = append(upgrades, upgradeEntry{
				kind: "runtime", id: spec.ID, displayName: spec.DisplayName,
				currentVer: c.Version, latestVer: c.LatestVersion, extraNote: note,
			})
		}
	}
	componentCount := len(upgrades)
	if !isDev && selfErr == nil && selfRes != nil && selfRes.UpdateAvailable {
		upgrades = append(upgrades, upgradeEntry{
			kind: "self", id: "self", displayName: "agent-onboard",
			currentVer: eng.Version, latestVer: selfRes.RemoteVersion,
			extraNote: i18n.T("工具本体，单独升级", "Tool, update separately"),
		})
	}

	eng.UI.ClearScreen()
	if len(failedChecks) > 0 {
		eng.UI.Warn(i18n.T("未能检查更新：", "Could not check for updates: ") + strings.Join(failedChecks, ", "))
	}
	if len(upgrades) == 0 {
		eng.UI.CardStart(i18n.T("检查升级", "Check Updates"))
		if inspectErr != nil {
			eng.UI.Warn(i18n.T("组件更新检查未完成：", "Component update check failed: ") + inspectErr.Error())
		}
		if selfErr != nil {
			eng.UI.Warn(i18n.T("工具本体更新检查未完成：", "Self-update check failed: ") + selfErr.Error())
		}
		if inspectErr == nil && len(failedChecks) == 0 && selfErr == nil && !isDev {
			eng.UI.OK(i18n.T("所有已装组件与工具本体均已是最新版本。", "All installed components and agent-onboard are already up to date."))
		} else if inspectErr == nil && len(failedChecks) == 0 {
			eng.UI.OK(i18n.T("已装组件均已是最新版本。", "All installed components are already up to date."))
		}
		if isDev {
			eng.UI.Muted(i18n.Tf("当前为开发版本（%s），已跳过工具本体更新检查。", "Development build (%s); self-update check skipped.", eng.Version))
		}
		eng.UI.CardEnd()
		return true, nil, nil
	}

	items := make([]ui.MenuItem, 0, len(upgrades)+2)
	for i, it := range upgrades {
		items = append(items, ui.MenuItem{
			Key: strconv.Itoa(i + 1), Title: it.displayName, Desc: formatUpgradeDesc(it),
		})
	}
	if componentCount > 0 {
		items = append(items, ui.MenuItem{Key: "A", Title: i18n.T("一键全部升级", "Upgrade All"), Desc: i18n.Tf("共 %d 项组件更新，不含工具本体", "%d component update(s), excluding the tool", componentCount), SpaceBefore: true, Tier: ui.MenuTierPrimary})
	}
	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), Tier: ui.MenuTierMuted})
	eng.UI.Menu(i18n.T("可用升级", "Available Updates"), i18n.Tf("发现 %d 项更新", "%d update(s) found", len(upgrades)), items)
	if isDev {
		eng.UI.Muted(i18n.Tf("当前为开发版本（%s），已跳过工具本体更新检查。", "Development build (%s); self-update check skipped.", eng.Version))
	} else if selfErr != nil {
		eng.UI.Warn(i18n.T("工具本体更新检查未完成：", "Self-update check failed: ") + selfErr.Error())
	}

	var (
		pickIdx int
		pickAll bool
	)
	if componentCount == 0 {
		returnChoice, readErr := promptNumberChoice(eng.UI, i18n.T("\n  请选择 [1 / 0]: ", "\n  Select [1 / 0]: "), 1)
		if readErr != nil || returnChoice == 0 {
			return false, readErr, nil
		}
		pickIdx = returnChoice
	} else if len(upgrades) <= 9 {
		ch, rErr := eng.UI.PromptKey(
			i18n.Tf("\n  请选择 [1-%d / A / 0]: ", "\n  Select [1-%d / A / 0]: ", len(upgrades)),
			allowedDigits(len(upgrades))+"a",
			false,
		)
		if rErr != nil {
			return false, rErr, nil
		}
		switch {
		case ch == 'a':
			pickAll = true
		case ch >= '1' && ch <= byte('0'+len(upgrades)):
			pickIdx = int(ch - '0')
		default:
			return false, nil, nil
		}
	} else {
		for attempt := 1; attempt <= 3; attempt++ {
			raw, rErr := eng.UI.PromptLine(i18n.Tf("\n  请输入编号（1-%d）、A 或 0 返回：", "\n  Enter number (1-%d), A, or 0 to go back: ", len(upgrades)))
			if rErr != nil {
				return false, rErr, nil
			}
			trimmed := strings.ToLower(strings.TrimSpace(raw))
			if trimmed == "" || trimmed == "0" {
				return false, nil, nil
			}
			if trimmed == "a" {
				pickAll = true
				break
			}
			if idx, parseErr := strconv.Atoi(trimmed); parseErr == nil && idx >= 1 && idx <= len(upgrades) {
				pickIdx = idx
				break
			}
			eng.UI.Warn(i18n.T("无效选项，请重新输入。", "Invalid option, please try again."))
		}
		if !pickAll && pickIdx == 0 {
			return false, nil, nil
		}
	}

	if pickAll {
		var firstErr error
		for _, it := range upgrades[:componentCount] {
			if uErr := runSingleUpgrade(ctx, eng, it); uErr != nil && firstErr == nil {
				firstErr = uErr
			}
		}
		return true, nil, firstErr
	}
	return true, nil, runSingleUpgrade(ctx, eng, upgrades[pickIdx-1])
}

func runSingleUpgrade(ctx context.Context, eng *engine.Engine, it upgradeEntry) error {
	switch it.kind {
	case "target":
		res, err := eng.RunInstallTarget(ctx, it.id)
		renderInstallResults(eng, res)
		return err
	case "runtime":
		res, err := eng.RunInstallSingleComponent(ctx, it.id)
		renderInstallResults(eng, res)
		return err
	case "self":
		return eng.RunUpdate(ctx, engine.UpdateOptions{})
	default:
		return nil
	}
}

func runMenuUninstall(ctx context.Context, eng *engine.Engine) (shouldExit bool, needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在检测已安装组件...", "Inspecting installed components..."))
	uOpts, ok, np, isEOF := eng.PromptInstalledEnvUninstall(ctx)
	if isEOF {
		return false, false, io.EOF, nil
	}
	if !ok {
		return false, np, nil, nil
	}
	var fullTeardown bool
	uOpts.FullTeardown = &fullTeardown
	if uErr := eng.RunUninstall(ctx, uOpts); uErr != nil {
		return false, true, nil, uErr
	}
	// Only exit the menu loop after a full teardown so single-component uninstalls stay in menu.
	return fullTeardown, !fullTeardown, nil, nil
}

func runMenuAccount(ctx context.Context, eng *engine.Engine) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	items := []ui.MenuItem{
		{Key: "1", Title: i18n.T("配置密钥", "Configure API Key"), Desc: i18n.T("离线写入 BaseURL 与 Key / 查看路径 / 还原备份", "Offline Base URL & Key setup / paths / restore backup")},
		{Key: "2", Title: i18n.T("官方登录", "Official Login"), Desc: i18n.T("清理第三方冲突并登录 ChatGPT / Claude / Antigravity", "Clear third-party conflicts and sign in officially")},
		{Key: "3", Title: i18n.T("检测连通", "Test Connection"), Desc: i18n.T("纯内存测本地配置或临时 URL + Key（不改配置）", "In-memory test of saved or temporary URL + Key")},
		{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true, Tier: ui.MenuTierMuted},
	}
	eng.UI.Menu(i18n.T("账号配置", "Account Setup"), "", items)

	ch, rErr := eng.UI.PromptKey(i18n.T("\n  请选择 [0-3]: ", "\n  Select [0-3]: "), "0123", false)
	if rErr != nil {
		return false, rErr, nil
	}
	switch ch {
	case '1':
		return runMenuConfigure(ctx, eng)
	case '2':
		return runMenuOfficialLogin(ctx, eng)
	case '3':
		return runMenuVerify(ctx, eng, false)
	default:
		return false, nil, nil
	}
}

func runMenuInspect(ctx context.Context, eng *engine.Engine) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	eng.UI.Muted(i18n.T("正在检测设备与运行环境...", "Inspecting device and runtime environment..."))
	summary, err := eng.InspectDeviceWithOptions(ctx, engine.InspectOptions{Diagnostics: true, CheckUpdates: true})
	if err != nil {
		eng.UI.ClearScreen()
		return true, nil, err
	}
	eng.UI.ClearScreen()
	eng.RenderDeviceSummary(summary, false)

	expanded := false
	for {
		canExpand := !expanded && len(summary.AdvancedItems) > 0
		var (
			prompt  string
			allowed string
		)
		if canExpand {
			prompt = i18n.T("\n  [d] 展开高级详情  [b] 导出诊断包  [0/回车] 返回主菜单: ", "\n  [d] Expand details  [b] Export bundle  [0/Enter] Back: ")
			allowed = "db0"
		} else {
			prompt = i18n.T("\n  [b] 导出诊断包  [0/回车] 返回主菜单: ", "\n  [b] Export bundle  [0/Enter] Back: ")
			allowed = "b0"
		}
		ch, rErr := eng.UI.PromptKey(prompt, allowed, true)
		if rErr != nil {
			return false, rErr, nil
		}
		switch ch {
		case 'd':
			if canExpand {
				expanded = true
				eng.UI.ClearScreen()
				eng.RenderDeviceSummary(summary, true)
				continue
			}
		case 'b':
			_, bErr := eng.RunDoctorWithOptions(ctx, engine.DoctorOptions{Bundle: true})
			return true, nil, bErr
		default:
			return false, nil, nil
		}
	}
}

func runMenuOfficialLogin(ctx context.Context, eng *engine.Engine) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	all := menuRegistry(eng).List()
	if len(all) == 0 {
		return true, nil, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	adapter := all[0]
	if len(all) >= 2 {
		items := make([]ui.MenuItem, 0, len(all)+1)
		for i, a := range all {
			items = append(items, ui.MenuItem{Key: strconv.Itoa(i + 1), Title: a.Meta().DisplayName, Desc: a.Meta().ShortDesc})
		}
		items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true})
		eng.UI.Menu(i18n.T("官方登录 — 请选择助手", "Official Login — Select Assistant"), "", items)
		idx, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(all)), len(all))
		if rErr != nil || idx == 0 {
			return false, rErr, nil
		}
		adapter = all[idx-1]
	}

	targetID := adapter.Meta().ID
	if st, ok := eng.InspectAuth(adapter); ok && st.OAuthPresent {
		if st.State == config.CredOfficialOAuth {
			eng.UI.Info(i18n.Tf("%s 当前已处于官方账号登录状态。", "%s is already signed in with an official account.", adapter.Meta().DisplayName))
			relogin, cErr := eng.UI.Confirm(i18n.T("是否重新登录或切换其他官方账号？(y/N): ", "Sign in again or switch official account? (y/N): "))
			if errors.Is(cErr, io.EOF) {
				return false, io.EOF, nil
			}
			if cErr != nil {
				return true, nil, cErr
			}
			if !relogin {
				return false, nil, nil
			}
			acted, isEOF, lErr := eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID, Relogin: true})
			if isEOF {
				return false, io.EOF, nil
			}
			return acted, nil, lErr
		}
		items := []ui.MenuItem{
			{Key: "1", Title: i18n.T("秒切回本地已登录官方账号", "Switch back to local official session"), Desc: i18n.T("推荐，原 API Key 自动存入保险箱", "Recommended; current API Key saved to vault"), Tier: ui.MenuTierPrimary},
			{Key: "2", Title: i18n.T("重新登录 / 切换其他官方账号", "Re-login / switch official account"), Desc: i18n.T("检测连通并打开官方登录流程", "Check connectivity and launch login")},
			{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true},
		}
		eng.UI.Menu(i18n.Tf("检测到 %s 本地官方凭证", "Local %s Official Session Detected", adapter.Meta().DisplayName), "", items)
		ch, rErr := eng.UI.PromptKey(i18n.T("\n  请选择 [1/2/0，回车默认 1]: ", "\n  Select [1/2/0, Enter for 1]: "), "012", true)
		if rErr != nil {
			return false, rErr, nil
		}
		var acted, isEOF bool
		var lErr error
		switch ch {
		case '0':
			return false, nil, nil
		case '2':
			acted, isEOF, lErr = eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID, Relogin: true})
		default:
			acted, isEOF, lErr = eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID})
		}
		if isEOF {
			return false, io.EOF, nil
		}
		return acted, nil, lErr
	}
	acted, isEOF, lErr := eng.RunLoginCLIFromMenu(ctx, engine.OfficialLoginOptions{AgentID: targetID})
	if isEOF {
		return false, io.EOF, nil
	}
	return acted, nil, lErr
}

func runMenuVerify(ctx context.Context, eng *engine.Engine, forceTemp bool) (needPause bool, readErr error, err error) {
	eng.UI.ClearScreen()
	if !forceTemp {
		configured := eng.ConfiguredAgents()
		if len(configured) == 1 {
			err := eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: configured[0].Meta().ID})
			eng.UI.Muted(i18n.T(
				"提示：如需纯内存检测临时 URL + Key（不改本地配置），可运行 agent-onboard verify --base-url <URL>。",
				"Tip: To test a temporary URL + Key in memory without changing local config, run `agent-onboard verify --base-url <URL>`.",
			))
			return true, nil, err
		}
		if len(configured) >= 2 {
			items := make([]ui.MenuItem, 0, len(configured)+2)
			for i, a := range configured {
				items = append(items, ui.MenuItem{Key: strconv.Itoa(i + 1), Title: a.Meta().DisplayName})
			}
			items = append(items,
				ui.MenuItem{Key: "T", Title: i18n.T("检测临时 URL + Key", "Test temporary URL + Key"), SpaceBefore: true},
				ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), Tier: ui.MenuTierMuted},
			)
			eng.UI.Menu(i18n.T("检测连通 — 请选择助手", "Test Connection — Select Assistant"), "", items)

			if len(configured) <= 9 {
				ch, rErr := eng.UI.PromptKey(
					i18n.Tf("\n  请选择 [1-%d / T / 0]: ", "\n  Select [1-%d / T / 0]: ", len(configured)),
					allowedDigits(len(configured))+"t",
					false,
				)
				if rErr != nil {
					return false, rErr, nil
				}
				switch {
				case ch == 't':
					forceTemp = true
					eng.UI.ClearScreen()
				case ch >= '1' && ch <= byte('0'+len(configured)):
					return true, nil, eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: configured[int(ch-'1')].Meta().ID})
				default:
					return false, nil, nil
				}
			} else {
				idx, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(configured)), len(configured))
				if rErr != nil || idx == 0 {
					return false, rErr, nil
				}
				return true, nil, eng.RunVerifyWithOptions(ctx, engine.VerifyOptions{Agent: configured[idx-1].Meta().ID})
			}
		}
	}

	target, rErr, pErr := promptMenuAdapter(eng, i18n.T("纯内存临时检测 — 请选择助手协议", "In-Memory Test — Select Assistant Protocol"), false)
	if pErr != nil || rErr != nil || target == nil {
		return pErr != nil, rErr, pErr
	}

	rawBase, bErr := eng.UI.PromptLine(i18n.T("请输入待测接口地址（BaseURL，纯内存检测不落盘）：", "Enter Base URL to test (in-memory, not saved): "))
	if bErr != nil {
		return false, bErr, nil
	}
	rawBase = strings.TrimSpace(rawBase)
	if rawBase == "" {
		eng.UI.Info(i18n.T("已取消检测。", "Test canceled."))
		return false, nil, nil
	}
	rawKey, kErr := eng.UI.PromptSecret(i18n.T("请输入待测 API Key（输入已关闭回显，回车确认）：", "Enter API Key to test (input hidden, press Enter): "))
	if kErr != nil {
		return false, kErr, nil
	}
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		eng.UI.Info(i18n.T("已取消检测。", "Test canceled."))
		return false, nil, nil
	}
	eng.UI.RegisterSecret(rawKey)
	rawModel, mErr := eng.UI.PromptLine(i18n.T("可选：指定模型 ID（直接回车自动挑选）：", "Optional: Model ID (press Enter to auto-select): "))
	if mErr != nil {
		return false, mErr, nil
	}
	res, err := eng.TestConfigDirect(ctx, engine.DirectConfigureOptions{Agent: target.Meta().ID, BaseURL: rawBase, APIKey: rawKey, Model: strings.TrimSpace(rawModel)})
	if err != nil {
		return true, nil, err
	}
	eng.RenderTestConfigResult(res)
	return true, nil, nil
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

func promptMenuAdapter(eng *engine.Engine, title string, showConfigBadge bool) (agent.Adapter, error, error) {
	allAgents := menuRegistry(eng).List()
	if len(allAgents) == 0 {
		return nil, nil, errors.New(i18n.T("未注册任何 AI 助手适配器", "no AI assistant adapters registered"))
	}
	if len(allAgents) == 1 {
		return allAgents[0], nil, nil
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
	items = append(items, ui.MenuItem{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true})
	eng.UI.Menu(title, "", items)
	idx, rErr := promptNumberChoice(eng.UI, i18n.Tf("\n  请选择 [0-%d]: ", "\n  Select [0-%d]: ", len(allAgents)), len(allAgents))
	if rErr != nil || idx == 0 {
		return nil, rErr, nil
	}
	return allAgents[idx-1], nil, nil
}

func runMenuConfigure(ctx context.Context, eng *engine.Engine) (acted bool, readErr error, err error) {
	eng.UI.ClearScreen()
	target, rErr, pErr := promptMenuAdapter(eng, i18n.T("配置接口与密钥 — 请选择助手", "Configure API & Key — Select Assistant"), true)
	if pErr != nil || rErr != nil || target == nil {
		return false, rErr, pErr
	}

	meta := target.Meta()
	modeItems := []ui.MenuItem{
		{Key: "1", Title: i18n.T("工具帮我配置", "Guided Setup"), Desc: i18n.T("输入 BaseURL 与 API Key，离线备份后原样安全写入（不发网络请求）", "Enter Base URL and API Key; offline backup and verbatim save (no network requests)"), Badge: i18n.T("推荐", "Recommended"), BadgeStatus: ui.StatusOK},
		{Key: "2", Title: i18n.T("自行配置（跳过）", "Manual Setup (Skip)"), Desc: i18n.T("仅展示配置文件所在路径，不做任何写入", "Show config file paths only without writing anything")},
		{Key: "3", Title: i18n.T("还原配置备份", "Restore Backup"), Desc: i18n.T("恢复到首次写入前的原始配置", "Restore original config files saved before first write")},
		{Key: "0", Title: i18n.T("返回", "Back"), SpaceBefore: true},
	}
	eng.UI.ClearScreen()
	eng.UI.Menu(i18n.Tf("配置 %s — 选择方式", "Configure %s — Choose Mode", meta.DisplayName), "", modeItems)

	mode, rErr := promptNumberChoice(eng.UI, i18n.T("\n  请选择 [0-3]: ", "\n  Select [0-3]: "), 3)
	if rErr != nil {
		return false, rErr, nil
	}
	switch mode {
	case 1:
		return true, nil, eng.RunConfigure(ctx, engine.ConfigureOptions{Agent: meta.ID})
	case 2:
		PrintManualConfigPaths(eng, target)
		return true, nil, nil
	case 3:
		return true, nil, eng.RunConfigure(ctx, engine.ConfigureOptions{Agent: meta.ID, Restore: true})
	default:
		return false, nil, nil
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
		"你可以按上述路径自行编辑保存，完成后可随时在主菜单选择 [4] 账号配置 → [3] 检测连通。",
		"Edit and save these files manually, then use [4] Account Setup -> [3] Test Connection from the main menu anytime.",
	))
	eng.UI.CardEnd()
}
