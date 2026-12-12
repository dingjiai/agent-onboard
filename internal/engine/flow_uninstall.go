package engine

import (
	"context"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/setup"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// RunUninstall orchestrates read-only protection checks (inspect), optional config backup restore
// (cfgflow), and pure binary/runtime/PATH teardown (setup).
func (e *Engine) RunUninstall(ctx context.Context, opts UninstallOptions) error {
	return e.withInstanceLockExt(func(markUnlinkLock func()) error {
		targetID := catalog.ResolveAlias(opts.Target)
		rawAgentFlag := strings.TrimSpace(opts.Agent)

		conflictCount := 0
		for _, set := range []bool{targetID != "", rawAgentFlag != "", opts.All} {
			if set {
				conflictCount++
			}
		}
		if conflictCount > 1 {
			return &ui.UserError{
				Title: i18n.T("参数冲突：--target、--agent 与 --all 不能同时使用", "Conflicting flags: --target, --agent, and --all cannot be combined"),
				Cause: i18n.T("不能同时指定组件级单项卸载、按助手卸载与全部卸载。", "Cannot combine component uninstall, agent uninstall, and full uninstall."),
				Fix: []string{
					i18n.Tf("卸载单个组件：agent-onboard uninstall --target %s", "Uninstall a single component: agent-onboard uninstall --target %s", e.defaultAgentIDForHint()),
					i18n.T("全部还原并彻底卸载：agent-onboard uninstall --all", "Restore all backups and uninstall everything: agent-onboard uninstall --all"),
				},
			}
		}

		st, err := e.loadOrRecoverState()
		if err != nil {
			return err
		}
		e.syncDiscoveredAgentsIntoState(st)

		if targetID != "" {
			return e.runUninstallTargetLocked(ctx, st, targetID, opts, markUnlinkLock)
		}

		explicit := ""
		if !opts.All {
			explicit = resolveExplicitAgent(opts.Agent)
		}
		if !opts.All && explicit == "" && !opts.Yes && e.UI.IsTTY() {
			pickedOpts, ok, _ := e.promptInstalledEnvUninstall(ctx)
			if !ok {
				e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
				return nil
			}
			if pickedTarget := catalog.ResolveAlias(pickedOpts.Target); pickedTarget != "" {
				return e.runUninstallTargetLocked(ctx, st, pickedTarget, opts, markUnlinkLock)
			}
			if pickedOpts.All {
				opts.All = true
			}
		}

		var singleAdapter agent.Adapter
		if explicit != "" && !opts.All {
			a, err := e.lookupAgent(explicit)
			if err != nil {
				return err
			}
			singleAdapter, explicit = a, a.Meta().ID
		}

		managed := e.discoverManagedAgents(st)
		uninstallAll := opts.All
		var targetAdapters []agent.Adapter

		switch {
		case uninstallAll:
			targetAdapters = e.registry().List()
		case singleAdapter != nil:
			targetAdapters = []agent.Adapter{singleAdapter}
		case len(managed) >= 2:
			var names, examples []string
			for _, a := range managed {
				names = append(names, a.Meta().DisplayName)
				examples = append(examples, "--target "+a.Meta().ID+" --yes")
			}
			return &ui.UserError{
				Title: i18n.T("检测到本机已托管多个 AI 助手，已拒绝模糊卸载", "Multiple managed AI assistants detected; refused ambiguous uninstall"),
				Cause: i18n.Tf("当前本机同时托管了 %s；为防止误删其他助手的配置或共享运行环境，--yes 非交互模式下必须明确指定卸载范围。", "Multiple assistants are managed (%s); specify an explicit uninstall scope in non-interactive --yes mode.", strings.Join(names, i18n.T("、", ", "))),
				Fix: []string{
					i18n.Tf("仅卸载单个助手：agent-onboard uninstall %s", "Uninstall one assistant: agent-onboard uninstall %s", strings.Join(examples, i18n.T("（或 ", " (or "))+strings.Repeat(i18n.T("）", ")"), len(examples)-1)),
					i18n.T("全部还原并彻底卸载：agent-onboard uninstall --all --yes", "Restore all and uninstall everything: agent-onboard uninstall --all --yes"),
				},
				ExitCode: ui.ExitGeneral,
			}
		case len(managed) == 1:
			singleAdapter = managed[0]
			explicit = singleAdapter.Meta().ID
			targetAdapters = []agent.Adapter{singleAdapter}
		default:
			uninstallAll = true
			targetAdapters = e.registry().List()
		}

		if !opts.Yes {
			confirmPrompt := i18n.T("将还原配置备份并移除由 agent-onboard 安装的便携运行环境、CLI 与用户 PATH，确认继续？(y/N): ", "This will restore config backups and remove managed portable runtimes, CLI, and user PATH entries. Continue? (y/N): ")
			if !uninstallAll && singleAdapter != nil {
				confirmPrompt = i18n.Tf("将卸载 %s 并清理其托管目录与独占用户 PATH，确认继续？(y/N): ", "Uninstall %s and remove its managed directory and exclusive user PATH? (y/N): ", singleAdapter.Meta().DisplayName)
			}
			ok, cErr := e.UI.Confirm(confirmPrompt)
			if cErr != nil {
				return cErr
			}
			if !ok {
				e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
				return nil
			}
		}

		otherInScope := false
		if !uninstallAll && singleAdapter != nil {
			if summary, sErr := e.InspectDevice(ctx); sErr == nil {
				otherInScope = hasOtherInstalledTargetInAuthScope(summary, explicit)
			}
		}

		// Stage 1: Config backup restore (cfgflow) — only when --all or AuthScope refcount reaches 0.
		if uninstallAll || !otherInScope {
			if err := e.cfgflowRunner().ValidateAndRestoreBackups(targetAdapters, st, config.RestoreOptions{Force: opts.Force}, !uninstallAll); err != nil {
				return err
			}
		} else if singleAdapter != nil {
			setup.PreserveSiblingAuthScopeBackup(st, explicit, authScopeForAdapter(singleAdapter))
		}

		// Stage 2: Pure binary / runtime / PATH teardown (setup).
		sr := e.setupRunner()
		if uninstallAll {
			if err := sr.CleanTeardownAll(ctx, st); err != nil {
				return err
			}
			markUnlinkLock()
			if opts.FullTeardown != nil {
				*opts.FullTeardown = true
			}
			e.UI.OK(i18n.T("卸载完成：已清理 agent-onboard 托管的全部工具与用户级 PATH。", "Uninstall complete: removed all managed tools and user PATH entries."))
			return nil
		}

		fullTeardown, err := sr.UninstallAgentTargetWithTeardown(ctx, st, explicit, singleAdapter)
		if err != nil {
			return err
		}
		if fullTeardown {
			markUnlinkLock()
			if opts.FullTeardown != nil {
				*opts.FullTeardown = true
			}
			e.UI.OK(i18n.T("卸载完成：已清理 agent-onboard 托管的工具与用户级 PATH。", "Uninstall complete: removed all managed tools and user PATH entries."))
			return nil
		}

		if otherInScope {
			e.UI.OK(i18n.Tf("已卸载 %s（共享同一认证配置的其他目标仍在机，配置已保留）。", "Uninstalled %s (shared config preserved because another target in the same auth scope is still installed).", singleAdapter.Meta().DisplayName))
		} else {
			e.UI.OK(i18n.Tf("已卸载 %s 并清理其独占用户级 PATH。", "Uninstalled %s and cleaned up its user PATH entry.", singleAdapter.Meta().DisplayName))
		}
		if st.Runtimes[catalog.ComponentNode] != nil {
			var nodeUsers []string
			for _, a := range e.registry().List() {
				tid := a.Meta().ID
				if tid == explicit || !st.HasManagedTarget(tid) {
					continue
				}
				if recipe, ok := catalog.GetTargetRecipe(tid); ok {
					for _, dep := range recipe.RequiredDeps {
						if dep.ComponentID == catalog.ComponentNode {
							nodeUsers = append(nodeUsers, a.Meta().DisplayName)
							break
						}
					}
				}
			}
			if len(nodeUsers) > 0 {
				e.UI.Info(i18n.Tf("共享便携 Node.js 仍供 %s 使用，已自动保留。", "Shared portable Node.js is still required by %s and has been preserved automatically.", strings.Join(nodeUsers, " / ")))
			}
		}
		return nil
	})
}

func (e *Engine) runUninstallSelfLocked(ctx context.Context, st *state.State, opts UninstallOptions, markUnlinkLock func()) error {
	sr := e.setupRunner()
	var remaining []string
	for _, a := range e.registry().List() {
		id := a.Meta().ID
		_, hasDir := sr.HasManagedInstallDirOnDisk(a)
		if (st != nil && st.HasManagedTarget(id)) || hasDir {
			remaining = append(remaining, a.Meta().DisplayName)
		}
	}
	for _, spec := range catalog.AllComponents() {
		if spec.Role != catalog.RoleRuntime {
			continue
		}
		hasManaged := st != nil && st.Runtimes[spec.ID] != nil
		if !hasManaged && spec.Driver != catalog.DriverMSStore {
			if d := install.RuntimeDir(e.AppHome, spec.ID); d != "" {
				if info, err := os.Stat(d); err == nil && info.IsDir() {
					hasManaged = true
				}
			}
		}
		if hasManaged {
			remaining = append(remaining, spec.DisplayName)
		}
	}
	if len(remaining) > 0 {
		return &ui.UserError{
			Title: i18n.T("请先逐项卸载由本软件安装的组件，再卸载工具本体", "Uninstall managed components individually before removing agent-onboard"),
			Cause: i18n.Tf("当前仍有托管组件在机：%s。为避免连坐批量删除，请先在上方列表中逐项卸载它们。", "Managed components are still installed: %s. Uninstall them individually above first.", strings.Join(remaining, " / ")),
		}
	}
	if !opts.Yes {
		ok, cErr := e.UI.Confirm(i18n.T("将还原剩余配置备份并移除 agent-onboard 工具本体与用户 PATH，确认继续？(y/N): ", "Restore remaining config backups and remove agent-onboard and its user PATH? (y/N): "))
		if cErr != nil {
			return cErr
		}
		if !ok {
			e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
			return nil
		}
	}
	if err := e.cfgflowRunner().ValidateAndRestoreBackups(e.registry().List(), st, config.RestoreOptions{Force: opts.Force}, false); err != nil {
		return err
	}
	if err := sr.CleanTeardownAll(ctx, st); err != nil {
		return err
	}
	if markUnlinkLock != nil {
		markUnlinkLock()
	}
	if opts.FullTeardown != nil {
		*opts.FullTeardown = true
	}
	e.UI.OK(i18n.T("已卸载 agent-onboard 工具本体并清理程序目录与用户级 PATH。", "Uninstalled agent-onboard and cleaned up its directory and user PATH."))
	return nil
}

func (e *Engine) runUninstallTargetLocked(ctx context.Context, st *state.State, targetID string, opts UninstallOptions, markUnlinkLock func()) error {
	targetID = catalog.ResolveAlias(targetID)
	if strings.EqualFold(targetID, "self") || strings.EqualFold(targetID, "agent-onboard") {
		return e.runUninstallSelfLocked(ctx, st, opts, markUnlinkLock)
	}
	spec, hasSpec := catalog.GetComponent(targetID)
	adapter, hasAdapter := e.registry().Get(targetID)
	if !hasSpec && !hasAdapter {
		return &ui.UserError{
			Title: i18n.Tf("不支持的卸载目标：%s", "Unsupported uninstall target: %s", targetID),
			Cause: i18n.T("请指定有效的已支持组件标识。", "Specify a valid supported component ID."),
			Fix: []string{
				i18n.T("支持的主程序：codex-cli、codex-app、claude-cli、antigravity-cli", "Supported targets: codex-cli, codex-app, claude-cli, antigravity-cli"),
				i18n.T("支持的运行/推荐组件：node、git、pwsh、wt、self", "Supported runtime/recommended components: node, git, pwsh, wt, self"),
			},
		}
	}

	displayName := spec.DisplayName
	if displayName == "" && hasAdapter {
		displayName = adapter.Meta().DisplayName
	}
	isRuntime := hasSpec && spec.Role == catalog.RoleRuntime
	isStoreApp := hasSpec && spec.Driver == catalog.DriverMSStore

	summary, err := e.InspectDevice(ctx)
	if err != nil {
		return err
	}
	var envItem *InstalledEnvItem
	for i := range summary.InstalledEnv {
		if summary.InstalledEnv[i].ID == targetID {
			envItem = &summary.InstalledEnv[i]
			break
		}
	}

	sr := e.setupRunner()
	if envItem == nil {
		hasFallback := false
		switch {
		case isRuntime && isStoreApp:
			hasFallback = st != nil && st.Runtimes[targetID] != nil
		case isRuntime:
			d := install.RuntimeDir(e.AppHome, targetID)
			info, sErr := os.Stat(d)
			hasFallback = (d != "" && sErr == nil && info.IsDir()) || (st != nil && st.Runtimes[targetID] != nil)
		case isStoreApp:
			hasFallback = st != nil && st.HasManagedTarget(targetID)
		case hasAdapter:
			_, hasDir := sr.HasManagedInstallDirOnDisk(adapter)
			hasFallback = hasDir || (st != nil && st.Targets[targetID] != nil)
		}
		if !hasFallback {
			e.UI.Info(i18n.Tf("未检测到已安装的 %s，无需卸载。", "%s is not installed; nothing to uninstall.", displayName))
			return nil
		}
	}

	if !opts.Yes {
		var notes []string
		if envItem != nil && len(envItem.UsedBy) > 0 {
			notes = append(notes, i18n.Tf("当前供 %s 使用中", "currently used by %s", strings.Join(envItem.UsedBy, " / ")))
		}
		if envItem != nil && envItem.RequiresAdmin {
			notes = append(notes, i18n.T("位于系统目录，将请求管理员授权", "in system directory, requires admin approval"))
		}
		suffix := ""
		if len(notes) > 0 {
			suffix = "（" + strings.Join(notes, "；") + "）"
		}
		ok, cErr := e.UI.Confirm(i18n.Tf("确认卸载 %s%s？(y/N): ", "Confirm uninstall of %s%s? (y/N): ", displayName, suffix))
		if cErr != nil {
			return cErr
		}
		if !ok {
			e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
			return nil
		}
	}

	// Runtime uninstall: 100% pure setup (ZERO cfgflow / user config touches).
	if isRuntime {
		return sr.UninstallRuntime(ctx, st, targetID)
	}

	// Target uninstall (Store app or npm CLI): coordinate AuthScope refcount with cfgflow + setup.
	otherInScope := hasOtherInstalledTargetInAuthScope(summary, targetID)
	if otherInScope {
		setup.PreserveSiblingAuthScopeBackup(st, targetID, authScopeForAdapter(adapter))
	} else if !isStoreApp && adapter != nil {
		if err := e.cfgflowRunner().ValidateAndRestoreBackups([]agent.Adapter{adapter}, st, config.RestoreOptions{Force: opts.Force}, true); err != nil {
			return err
		}
	}

	if err := sr.UninstallTargetBinary(ctx, st, targetID, adapter, isStoreApp); err != nil {
		return err
	}

	if isStoreApp && !otherInScope && adapter != nil {
		if err := e.cfgflowRunner().ValidateAndRestoreBackups([]agent.Adapter{adapter}, st, config.RestoreOptions{Force: opts.Force}, true); err != nil {
			return err
		}
	}

	if otherInScope {
		e.UI.OK(i18n.Tf("已卸载 %s（共享同一认证配置的其他目标仍在机，配置已保留）。", "Uninstalled %s (shared config preserved because another target in the same auth scope is still installed).", displayName))
	} else if isStoreApp {
		e.UI.OK(i18n.Tf("已卸载受管 %s。", "Uninstalled managed %s.", displayName))
	} else {
		e.UI.OK(i18n.Tf("已卸载 %s 并清理其独占用户级 PATH。", "Uninstalled %s and cleaned up its user PATH entry.", displayName))
	}
	return nil
}

func (e *Engine) discoverManagedAgents(st *state.State) []agent.Adapter {
	var out []agent.Adapter
	cfg, sr := e.cfgflowRunner(), e.setupRunner()
	for _, a := range e.registry().List() {
		id := a.Meta().ID
		if st != nil && st.Targets[id] != nil {
			out = append(out, a)
			continue
		}
		if _, hasInst := sr.HasManagedInstallDirOnDisk(a); hasInst {
			out = append(out, a)
			continue
		}
		if _, hasBak := cfg.HasBackupOnDisk(a, st); hasBak && !hasSiblingInState(st, id, authScopeForAdapter(a)) {
			out = append(out, a)
		}
	}
	return out
}

func (e *Engine) syncDiscoveredAgentsIntoState(st *state.State) {
	if st == nil {
		return
	}
	cfg, sr := e.cfgflowRunner(), e.setupRunner()
	for _, a := range e.registry().List() {
		id := a.Meta().ID
		bdir, hasBak := cfg.HasBackupOnDisk(a, st)
		mdir, hasInst := sr.HasManagedInstallDirOnDisk(a)
		if (!hasBak && !hasInst) || (!hasInst && st.Targets[id] == nil && hasSiblingInState(st, id, authScopeForAdapter(a))) {
			continue
		}
		tg := st.EnsureTarget(id)
		if tg.AuthScope == "" {
			tg.AuthScope = authScopeForAdapter(a)
		}
		if hasBak && strings.TrimSpace(tg.BackupDir) == "" {
			tg.BackupDir = bdir
		}
		if hasInst && !tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) == "" {
			tg.InstallKind, tg.ManagedInstall, tg.InstallDir = state.InstallKindNpm, true, mdir
		}
	}
}

func hasSiblingInState(st *state.State, id, scope string) bool {
	if st == nil {
		return false
	}
	for otherID, otherTG := range st.Targets {
		if otherTG != nil && otherID != id && strings.EqualFold(otherTG.AuthScope, scope) {
			return true
		}
	}
	return false
}

func hasOtherInstalledTargetInAuthScope(summary *DeviceSummary, removingTargetID string) bool {
	if summary == nil {
		return false
	}
	removingTargetID = catalog.ResolveAlias(removingTargetID)
	scope := ""
	if recipe, ok := catalog.GetTargetRecipe(removingTargetID); ok {
		scope = strings.ToLower(strings.TrimSpace(recipe.AuthScope))
	}
	if scope == "" {
		for _, tg := range summary.Targets {
			if tg.TargetID == removingTargetID {
				scope = strings.ToLower(strings.TrimSpace(tg.AuthScope))
				break
			}
		}
	}
	if scope == "" {
		return false
	}
	for _, tg := range summary.Targets {
		if tg.TargetID != removingTargetID && tg.Installed && strings.EqualFold(strings.TrimSpace(tg.AuthScope), scope) {
			return true
		}
	}
	return false
}
