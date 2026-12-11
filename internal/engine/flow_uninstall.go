package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/claude"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/profile"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// RunUninstall restores configuration backups (when AuthScope reference count reaches 0)
// and cleans up managed targets, runtimes, PATH entries, and self-installed bin directory.
func (e *Engine) RunUninstall(ctx context.Context, opts UninstallOptions) error {
	return e.withInstanceLockExt(func(markUnlinkLock func()) error {
		targetID := catalog.ResolveAlias(opts.Target)
		rawAgentFlag := strings.TrimSpace(opts.Agent)

		conflictCount := 0
		if targetID != "" {
			conflictCount++
		}
		if rawAgentFlag != "" {
			conflictCount++
		}
		if opts.All {
			conflictCount++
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

		var st *state.State
		statePath := filepath.Join(e.AppHome, "state.json")
		if _, statErr := os.Stat(statePath); errors.Is(statErr, os.ErrNotExist) && state.HasManagedDirs(e.AppHome) {
			st = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
		} else {
			var err error
			st, err = state.Load(e.AppHome, e.Version)
			if err != nil {
				if errors.Is(err, state.ErrCorruptState) {
					e.UI.Warn(i18n.T("检测到状态文件 state.json 已损坏，已按磁盘现状回退重建卸载范围。", "state.json is corrupt; reconstructed uninstall scope from disk."))
					st = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
				} else {
					return err
				}
			}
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
			singleAdapter = a
			explicit = a.Meta().ID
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
			var names []string
			var examples []string
			for _, a := range managed {
				names = append(names, a.Meta().DisplayName)
				examples = append(examples, "--target "+a.Meta().ID+" --yes")
			}
			return &ui.UserError{
				Title: i18n.T("检测到本机已托管多个 AI 助手，已拒绝模糊卸载", "Multiple managed AI assistants detected; refused ambiguous uninstall"),
				Cause: i18n.Tf(
					"当前本机同时托管了 %s；为防止误删其他助手的配置或共享运行环境，--yes 非交互模式下必须明确指定卸载范围。",
					"Multiple assistants are managed (%s); specify an explicit uninstall scope in non-interactive --yes mode.",
					strings.Join(names, i18n.T("、", ", ")),
				),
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
			confirmPrompt := i18n.T(
				"将还原配置备份并移除由 agent-onboard 安装的便携运行环境、CLI 与用户 PATH，确认继续？(y/N): ",
				"This will restore config backups and remove managed portable runtimes, CLI, and user PATH entries. Continue? (y/N): ",
			)
			if !uninstallAll && singleAdapter != nil {
				confirmPrompt = i18n.Tf(
					"将卸载 %s 并清理其托管目录与独占用户 PATH，确认继续？(y/N): ",
					"Uninstall %s and remove its managed directory and exclusive user PATH? (y/N): ",
					singleAdapter.Meta().DisplayName,
				)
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

		if uninstallAll || !otherInScope {
			if err := e.restoreAdaptersBackups(targetAdapters, st, config.RestoreOptions{Force: opts.Force}); err != nil {
				return err
			}
			if !uninstallAll && singleAdapter != nil {
				_ = profile.Delete(e.AppHome, authScopeForAdapter(singleAdapter))
			}
		} else if singleAdapter != nil {
			preserveSiblingAuthScopeBackup(st, explicit, authScopeForAdapter(singleAdapter))
		}

		installOpts := install.UninstallOptions{
			PathStore:          e.PathStore,
			CurrentExe:         e.resolveCurrentExe(),
			DeferredSelfDelete: e.DeferredSelfDeleteFn,
		}

		if uninstallAll {
			if tg := st.Targets[catalog.ComponentCodexApp]; tg != nil && tg.ManagedInstall {
				if err := e.uninstallManagedStoreApp(ctx, catalog.ComponentCodexApp, tg.PackageName); err != nil {
					return err
				}
				st.RemoveTarget(catalog.ComponentCodexApp)
				e.UI.OK(i18n.T("已卸载受管 Codex App（桌面端）。", "Uninstalled managed Codex App (Desktop)."))
			}
			if rt := st.Runtimes[catalog.ComponentWT]; rt != nil {
				if err := e.uninstallManagedStoreApp(ctx, catalog.ComponentWT, rt.PackageName); err != nil {
					return err
				}
				st.RemoveRuntime(catalog.ComponentWT)
				e.UI.OK(i18n.T("已卸载受管 Windows Terminal。", "Uninstalled managed Windows Terminal."))
			}
			e.UI.CloseLogger()
			if err := install.CleanUninstallWithOptions(ctx, e.AppHome, st, installOpts); err != nil {
				return err
			}
			markUnlinkLock()
			if opts.FullTeardown != nil {
				*opts.FullTeardown = true
			}
			e.UI.OK(i18n.T("卸载完成：已清理 agent-onboard 托管的全部工具与用户级 PATH。", "Uninstall complete: removed all managed tools and user PATH entries."))
			return nil
		}

		if singleAdapter != nil && singleAdapter.Meta().Kind == catalog.TargetKindApp {
			if tg := st.Targets[explicit]; tg != nil && tg.ManagedInstall {
				if err := e.uninstallManagedStoreApp(ctx, explicit, tg.PackageName); err != nil {
					return err
				}
			}
		}

		willFullTeardown := !hasOtherTargetInState(st, explicit)
		if willFullTeardown {
			e.UI.CloseLogger()
		}
		fullTeardown, err := install.UninstallTarget(ctx, e.AppHome, explicit, st, installOpts)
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

func (e *Engine) restoreAdaptersBackups(adapters []agent.Adapter, st *state.State, restoreOpts config.RestoreOptions) error {
	type restoreTarget struct {
		adapter agent.Adapter
		writer  config.Writer
	}
	var toRestore []restoreTarget
	seenBackupDir := map[string]struct{}{}
	for _, a := range adapters {
		deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
		w, wErr := a.Config(deps)
		if wErr != nil {
			return fmt.Errorf(i18n.T("初始化 %s 配置还原器失败：%w", "failed to initialize config restorer for %s: %w"), a.Meta().DisplayName, wErr)
		}
		if w == nil {
			return fmt.Errorf(i18n.T("初始化 %s 配置还原器失败：返回空 Writer", "failed to initialize config restorer for %s: nil writer"), a.Meta().DisplayName)
		}
		bdir := strings.TrimSpace(w.BackupDir())
		if bdir == "" {
			bdir = e.agentBackupDir(a, st)
		}
		if bdir == "" {
			return fmt.Errorf(i18n.T("无法定位 %s 的配置备份目录", "cannot locate config backup directory for %s"), a.Meta().DisplayName)
		}
		key := normalizePathKey(bdir)
		if _, dup := seenBackupDir[key]; dup {
			continue
		}
		manifestPath := filepath.Join(bdir, config.ManifestFile)
		if _, statErr := os.Stat(manifestPath); statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf(i18n.T("读取 %s 配置备份清单失败：%w", "failed to read config backup manifest for %s: %w"), a.Meta().DisplayName, statErr)
		}
		if err := config.ValidateBackupDir(bdir, a.Meta().DisplayName); err != nil {
			return err
		}
		seenBackupDir[key] = struct{}{}
		toRestore = append(toRestore, restoreTarget{adapter: a, writer: w})
	}

	for _, item := range toRestore {
		if err := item.writer.Restore(restoreOpts); err != nil {
			return err
		}
		e.UI.OK(i18n.Tf("已还原 %s 配置文件至安装前状态。", "Restored %s config files to their pre-install state.", item.adapter.Meta().DisplayName))
	}
	return nil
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
				i18n.T("支持的主程序：codex-cli、codex-app、claude-cli", "Supported targets: codex-cli, codex-app, claude-cli"),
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

	fallbackDir := ""
	var fallbackPaths []string
	if isRuntime && !isStoreApp {
		fallbackDir = install.RuntimeDir(e.AppHome, targetID)
		if spec.PathSubdir != "" {
			fallbackPaths = []string{filepath.Join(fallbackDir, spec.PathSubdir)}
		} else if fallbackDir != "" {
			fallbackPaths = []string{fallbackDir}
		}
	}

	if envItem != nil {
		if !envItem.Managed {
			return &ui.UserError{
				Title: i18n.Tf("拒绝卸载非托管组件：%s", "Refused to uninstall unmanaged component: %s", envItem.Name),
				Cause: i18n.T("该组件为系统已有环境，并非由 agent-onboard 托管安装；为保护本机原有环境，已拒绝删除。", "This component was pre-existing on your system and not installed by agent-onboard; removal refused to protect your environment."),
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
			// Unmanaged WT or missing WT: only proceed if state.Runtimes[wt] exists.
			if st != nil && st.Runtimes[targetID] != nil {
				hasFallback = true
			}
		case isRuntime:
			if fallbackDir != "" {
				if info, sErr := os.Stat(fallbackDir); sErr == nil && info.IsDir() {
					hasFallback = true
				}
			}
			if st != nil && st.Runtimes[targetID] != nil {
				hasFallback = true
			}
		case isStoreApp:
			if st != nil && st.HasManagedTarget(targetID) {
				hasFallback = true
			}
		case hasAdapter:
			if mdir := e.managedInstallDirForAdapter(adapter); mdir != "" {
				if info, sErr := os.Stat(mdir); sErr == nil && info.IsDir() {
					hasFallback = true
				}
			}
			if st != nil && st.Targets[targetID] != nil {
				hasFallback = true
			}
		}
		if !hasFallback {
			e.UI.Info(i18n.Tf("未检测到已安装的 %s，无需卸载。", "%s is not installed; nothing to uninstall.", displayName))
			return nil
		}
		if isRuntime {
			if usedBy, tier, _, _ := computeRuntimeProtection(targetID, true, summary.Targets); tier == EnvTierRequired && len(usedBy) > 0 {
				return &ui.UserError{
					Title: i18n.Tf("无法卸载 %s：仍有受管主程序正在使用", "Cannot uninstall %s: still used by managed targets", displayName),
					Cause: i18n.Tf("%s 当前正供 %s 使用中，请先卸载对应主程序。", "%s is currently used by %s; uninstall those targets first.", displayName, strings.Join(usedBy, " / ")),
					Fix:   []string{i18n.T("请先卸载正在使用它的主程序，再卸载该运行依赖。", "Uninstall the dependent targets first, then remove this dependency.")},
				}
			}
		}
	}

	if !opts.Yes {
		ok, cErr := e.UI.Confirm(i18n.Tf(
			"将仅卸载受管组件 %s（不移除其他组件与运行依赖，也不卸载工具本体），确认继续？(y/N): ",
			"Uninstall managed component %s only (other components and agent-onboard remain intact)? (y/N): ",
			displayName,
		))
		if cErr != nil {
			return cErr
		}
		if !ok {
			e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
			return nil
		}
	}

	installOpts := install.UninstallOptions{
		PathStore:          e.PathStore,
		CurrentExe:         e.resolveCurrentExe(),
		DeferredSelfDelete: e.DeferredSelfDeleteFn,
	}

	switch {
	case isRuntime && isStoreApp:
		// Managed Windows Terminal (wt)
		rt := st.Runtimes[targetID]
		if rt == nil {
			return &ui.UserError{
				Title: i18n.Tf("拒绝卸载非托管组件：%s", "Refused to uninstall unmanaged component: %s", displayName),
				Cause: i18n.T("该组件并非由 agent-onboard 托管安装，已拒绝卸载。", "This component was not installed by agent-onboard; removal refused."),
			}
		}
		if err := e.uninstallManagedStoreApp(ctx, targetID, rt.PackageName); err != nil {
			return err
		}
		st.RemoveRuntime(targetID)
		if err := state.Save(e.AppHome, st); err != nil {
			return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save state after uninstall: %w"), err)
		}
		e.UI.OK(i18n.Tf("已卸载受管 %s。", "Uninstalled managed %s.", displayName))
		return nil

	case isRuntime:
		if err := install.UninstallRuntimeOnly(e.AppHome, targetID, fallbackDir, fallbackPaths, st, installOpts); err != nil {
			return err
		}
		if targetID == catalog.ComponentGit {
			e.clearManagedGitBashFromClaudeSettings()
		}
		e.UI.OK(i18n.Tf("已卸载托管组件 %s 并清理其独占用户级 PATH。", "Uninstalled managed component %s and cleaned up its user PATH entry.", displayName))
		return nil

	case isStoreApp:
		// Managed Codex App
		tg := st.Targets[targetID]
		if tg == nil || !tg.ManagedInstall {
			return &ui.UserError{
				Title: i18n.Tf("拒绝卸载非托管组件：%s", "Refused to uninstall unmanaged component: %s", displayName),
				Cause: i18n.T("未在状态文件中找到由 agent-onboard 安装该桌面端的受管记录，已拒绝执行卸载。", "No managed install record found for this desktop app; removal refused."),
				Fix:   []string{i18n.T("如需卸载系统原有桌面应用，请在 Windows「设置 -> 应用」中手动卸载。", "Uninstall pre-existing desktop apps manually in Windows Settings -> Apps.")},
			}
		}
		if err := e.uninstallManagedStoreApp(ctx, targetID, tg.PackageName); err != nil {
			return err
		}
		otherInScope := hasOtherInstalledTargetInAuthScope(summary, targetID)
		if otherInScope {
			preserveSiblingAuthScopeBackup(st, targetID, authScopeForAdapter(adapter))
		}
		st.RemoveTarget(targetID)
		if err := state.Save(e.AppHome, st); err != nil {
			return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save state after uninstall: %w"), err)
		}
		if !otherInScope && adapter != nil {
			if err := e.restoreAdaptersBackups([]agent.Adapter{adapter}, st, config.RestoreOptions{Force: opts.Force}); err != nil {
				return err
			}
			_ = profile.Delete(e.AppHome, authScopeForAdapter(adapter))
			e.UI.OK(i18n.Tf("已卸载受管 %s。", "Uninstalled managed %s.", displayName))
		} else {
			e.UI.OK(i18n.Tf("已卸载受管 %s（共享同一认证配置的其他目标仍在机，配置已保留）。", "Uninstalled managed %s (shared config preserved because another target in the same auth scope is still installed).", displayName))
		}
		return nil

	default:
		// Managed npm CLI target (codex-cli, claude-cli)
		otherInScope := hasOtherInstalledTargetInAuthScope(summary, targetID)
		if !otherInScope {
			if err := e.restoreAdaptersBackups([]agent.Adapter{adapter}, st, config.RestoreOptions{Force: opts.Force}); err != nil {
				return err
			}
			_ = profile.Delete(e.AppHome, authScopeForAdapter(adapter))
		} else {
			preserveSiblingAuthScopeBackup(st, targetID, authScopeForAdapter(adapter))
		}
		if mdir := e.managedInstallDirForAdapter(adapter); mdir != "" {
			if info, sErr := os.Stat(mdir); sErr == nil && info.IsDir() {
				tg := st.EnsureTarget(targetID)
				tg.ManagedInstall = true
				if strings.TrimSpace(tg.InstallDir) == "" {
					tg.InstallDir = mdir
				}
			}
		}
		if err := install.UninstallTargetOnly(e.AppHome, targetID, st, installOpts); err != nil {
			return err
		}
		if otherInScope {
			e.UI.OK(i18n.Tf("已卸载 %s（共享同一认证配置的其他目标仍在机，配置已保留）。", "Uninstalled %s (shared config preserved because another target in the same auth scope is still installed).", displayName))
		} else {
			e.UI.OK(i18n.Tf("已卸载 %s 并清理其独占用户级 PATH。", "Uninstalled %s and cleaned up its user PATH entry.", displayName))
		}
		return nil
	}
}

func (e *Engine) clearManagedGitBashFromClaudeSettings() {
	managedGitDir := install.RuntimeDir(e.AppHome, catalog.ComponentGit)
	if managedGitDir == "" {
		return
	}
	claudeAdapter, ok := e.registry().Get(catalog.ComponentClaudeCLI)
	if !ok || claudeAdapter == nil {
		return
	}
	deps := e.agentRuntimeDeps(claudeAdapter, nil, nil, "windows", nil)
	w, err := claudeAdapter.Config(deps)
	if err != nil || w == nil {
		return
	}
	if cw, ok := w.(*claude.ClaudeWriter); ok {
		_, _ = cw.ClearManagedGitBashPath(managedGitDir)
	}
}

// hasOtherInstalledTargetInAuthScope checks whether another Target sharing the same
// AuthScope as removingTargetID is still installed on this machine.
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

// preserveSiblingAuthScopeBackup migrates BackupDir and ConfigHome from a target being
// uninstalled to any remaining managed sibling target sharing the same AuthScope so
// step-by-step uninstalls never lose backup metadata.
func preserveSiblingAuthScopeBackup(st *state.State, removingTargetID, authScope string) {
	if st == nil || strings.TrimSpace(authScope) == "" {
		return
	}
	src := st.Targets[removingTargetID]
	if src == nil || (strings.TrimSpace(src.BackupDir) == "" && strings.TrimSpace(src.ConfigHome) == "") {
		return
	}
	for id, sib := range st.Targets {
		if id == removingTargetID || sib == nil {
			continue
		}
		sibScope := strings.TrimSpace(sib.AuthScope)
		if sibScope == "" {
			if r, ok := catalog.GetTargetRecipe(id); ok {
				sibScope = r.AuthScope
			}
		}
		if !strings.EqualFold(sibScope, authScope) {
			continue
		}
		if strings.TrimSpace(sib.BackupDir) == "" && strings.TrimSpace(src.BackupDir) != "" {
			sib.BackupDir = src.BackupDir
		}
		if strings.TrimSpace(sib.ConfigHome) == "" && strings.TrimSpace(src.ConfigHome) != "" {
			sib.ConfigHome = src.ConfigHome
		}
	}
}

func hasOtherTargetInState(st *state.State, removingID string) bool {
	if st == nil {
		return false
	}
	for id, tg := range st.Targets {
		if tg != nil && id != removingID {
			return true
		}
	}
	return false
}
