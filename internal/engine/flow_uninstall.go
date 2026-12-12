package engine

import (
	"context"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/inspect"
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
			return e.runUninstallTargetLocked(ctx, st, targetID, opts)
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
				return e.runUninstallTargetLocked(ctx, st, pickedTarget, opts)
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

func (e *Engine) runUninstallTargetLocked(ctx context.Context, st *state.State, targetID string, opts UninstallOptions) error {
	targetID = catalog.ResolveAlias(targetID)
	spec, hasSpec := catalog.GetComponent(targetID)
	adapter, hasAdapter := e.registry().Get(targetID)
	if !hasSpec && !hasAdapter {
		return &ui.UserError{
			Title: i18n.Tf("不支持的卸载目标：%s", "Unsupported uninstall target: %s", targetID),
			Cause: i18n.T("请指定有效的已支持组件标识。", "Specify a valid supported component ID."),
			Fix: []string{
				i18n.T("支持的主程序：codex-cli、codex-app、claude-cli、antigravity-cli", "Supported targets: codex-cli, codex-app, claude-cli, antigravity-cli"),
				i18n.T("支持的运行/推荐组件：node、git、pwsh、wt", "Supported runtime/recommended components: node, git, pwsh, wt"),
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
	if envItem != nil {
		if !envItem.Managed {
			return &ui.UserError{
				Title: i18n.Tf("拒绝卸载电脑原有组件：%s", "Refused to uninstall existing PC component: %s", envItem.Name),
				Cause: i18n.T("该组件为电脑原有软件，并非由本软件安装；为保护电脑原有环境，已拒绝删除。", "This component was already on your PC and not installed by this app; removal refused to protect your environment."),
				Fix:   []string{i18n.T("如需卸载系统原有软件，请通过系统应用管理或对应包管理器自行操作。", "Uninstall pre-existing software via your OS app manager or package manager.")},
			}
		}
		if envItem.Category == EnvCategoryDependency && envItem.Tier == EnvTierRequired && len(envItem.UsedBy) > 0 {
			return &ui.UserError{
				Title: i18n.Tf("无法卸载 %s：仍有受管主程序正在使用", "Cannot uninstall %s: still used by managed targets", envItem.Name),
				Cause: i18n.Tf("%s 当前正供 %s 使用中，卸载后会导致对应主程序无法运行。", "%s is currently required by %s; removing it would break those targets.", envItem.Name, strings.Join(envItem.UsedBy, " / ")),
				Fix:   []string{i18n.T("请先卸载正在使用它的主程序，再卸载该运行依赖。", "Uninstall the dependent targets first, then remove this dependency.")},
			}
		}
	} else {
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
		if isRuntime {
			if usedBy, tier, _, _ := inspect.ComputeRuntimeProtection(targetID, true, summary.Targets); tier == EnvTierRequired && len(usedBy) > 0 {
				return &ui.UserError{
					Title: i18n.Tf("无法卸载 %s：仍有受管主程序正在使用", "Cannot uninstall %s: still used by managed targets", displayName),
					Cause: i18n.Tf("%s 当前正供 %s 使用中，请先卸载对应主程序。", "%s is currently used by %s; uninstall those targets first.", displayName, strings.Join(usedBy, " / ")),
					Fix:   []string{i18n.T("请先卸载正在使用它的主程序，再卸载该运行依赖。", "Uninstall the dependent targets first, then remove this dependency.")},
				}
			}
		}
	}

	if !opts.Yes {
		ok, cErr := e.UI.Confirm(i18n.Tf("将仅卸载受管组件 %s（不移除其他组件与运行依赖，也不卸载工具本体），确认继续？(y/N): ", "Uninstall managed component %s only (other components and agent-onboard remain intact)? (y/N): ", displayName))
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
