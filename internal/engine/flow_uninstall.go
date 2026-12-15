package engine

import (
	"context"
	"os"
	"path/filepath"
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
			pickedOpts, ok, _, _ := e.promptInstalledEnvUninstall(ctx)
			if !ok {
				e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
				return nil
			}
			if pickedTarget := catalog.ResolveAlias(pickedOpts.Target); pickedTarget != "" {
				opts.Target = pickedTarget
				opts.Expected = pickedOpts.Expected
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

		switch {
		case opts.All:
			return e.runFullUninstallLocked(ctx, st, opts, markUnlinkLock)
		case singleAdapter != nil:
			return e.runUninstallTargetLocked(ctx, st, singleAdapter.Meta().ID, opts, markUnlinkLock)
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
			return e.runUninstallTargetLocked(ctx, st, managed[0].Meta().ID, opts, markUnlinkLock)
		default:
			return e.runFullUninstallLocked(ctx, st, opts, markUnlinkLock)
		}
	})
}

func (e *Engine) runFullUninstallLocked(ctx context.Context, st *state.State, opts UninstallOptions, markUnlinkLock func()) error {
	if !opts.Yes {
		ok, cErr := e.UI.Confirm(i18n.T("将还原配置备份并移除由 agent-onboard 安装的便携运行环境、CLI 与用户 PATH，确认继续？(y/N): ", "This will restore config backups and remove managed portable runtimes, CLI, and user PATH entries. Continue? (y/N): "))
		if cErr != nil {
			return cErr
		}
		if !ok {
			e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
			return nil
		}
	}
	if err := e.executeFullTeardownLocked(ctx, st, opts, markUnlinkLock); err != nil {
		return err
	}
	e.UI.OK(i18n.T("卸载完成：已清理 agent-onboard 托管的全部工具与用户级 PATH。", "Uninstall complete: removed all managed tools and user PATH entries."))
	return nil
}

func (e *Engine) executeFullTeardownLocked(ctx context.Context, st *state.State, opts UninstallOptions, markUnlinkLock func()) error {
	cfg := e.cfgflowRunner()
	sr := e.setupRunner()
	restoreOpts := config.RestoreOptions{Force: opts.Force}

	// Stage 1: Strictly read-only backup precheck (zero disk writes).
	plan, err := cfg.ValidateBackups(e.registry().List(), st, restoreOpts)
	if err != nil {
		return err
	}
	// Stage 2: Uninstall managed Store apps, agents/* and runtimes/* (preserves state/logs/bin/profiles until Stage 3).
	if err := sr.UninstallAllManagedBinariesAndRuntimes(ctx, st); err != nil {
		return err
	}
	// Stage 3: Restore config backups -> close logger -> finalize clean teardown.
	if err := cfg.RestoreBackups(plan, st, restoreOpts); err != nil {
		return err
	}
	if err := sr.FinalizeCleanTeardown(ctx, st); err != nil {
		return err
	}
	if markUnlinkLock != nil {
		markUnlinkLock()
	}
	if opts.FullTeardown != nil {
		*opts.FullTeardown = true
	}
	return nil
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
	if err := e.executeFullTeardownLocked(ctx, st, opts, markUnlinkLock); err != nil {
		return err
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

	summary, err := e.InspectDeviceWithOptions(ctx, InspectOptions{ComponentsOnly: true})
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
	expected := opts.Expected
	if comp, ok := summary.Components[targetID]; expected != nil && (!ok || !setup.ComponentProbeMatches(ComponentStatusProbe(comp), *expected)) {
		return setup.UninstallCopyChangedError()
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
	} else if expected == nil {
		p := ComponentStatusProbe(summary.Components[targetID])
		expected = &p
	}

	if !opts.Yes {
		var notes []string
		if envItem != nil && strings.TrimSpace(envItem.Location) != "" {
			notes = append(notes, strings.TrimSpace(envItem.Location))
		}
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
		confirmPrompt := i18n.Tf("确认卸载 %s%s？(y/N): ", "Confirm uninstall of %s%s? (y/N): ", displayName, suffix)
		if !isRuntime {
			confirmPrompt = i18n.Tf(
				"确认卸载 %s%s？（仅卸载程序，保留本机配置文件与密钥；如需还原配置请使用「还原初始配置」或 uninstall --all）(y/N): ",
				"Confirm uninstall of %s%s? (Removes binary only and preserves local config/keys; use 'Restore Initial Config' or 'uninstall --all' to restore configs) (y/N): ",
				displayName, suffix,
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

	// Runtime uninstall: 100% pure setup (ZERO cfgflow / user config touches).
	if isRuntime {
		return sr.UninstallRuntime(ctx, st, targetID, expected)
	}

	// Single-target uninstall: 100% pure binary/PATH teardown (ZERO user config or profile vault touches).
	if err := sr.UninstallTargetBinary(ctx, st, targetID, adapter, isStoreApp, expected); err != nil {
		return err
	}

	if isStoreApp {
		e.UI.OK(i18n.Tf(
			"已卸载受管 %s（本机配置文件已保留；如需还原请使用「还原初始配置」或 agent-onboard uninstall --all）。",
			"Uninstalled managed %s (local config preserved; use 'Restore Initial Config' or 'agent-onboard uninstall --all' to restore).",
			displayName,
		))
	} else {
		e.UI.OK(i18n.Tf(
			"已卸载 %s 并清理其独占用户级 PATH（本机配置文件已保留；如需还原请使用「还原初始配置」或 agent-onboard uninstall --all）。",
			"Uninstalled %s and cleaned up its user PATH entry (local config preserved; use 'Restore Initial Config' or 'agent-onboard uninstall --all' to restore).",
			displayName,
		))
	}
	if st != nil && st.Runtimes[catalog.ComponentNode] != nil {
		var nodeUsers []string
		for _, a := range e.registry().List() {
			tid := a.Meta().ID
			if tid == targetID || !st.HasManagedTarget(tid) {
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
			installKind := state.InstallKindNpm
			if spec, ok := catalog.GetComponent(id); ok {
				installKind = state.InstallKindForDriver(spec.Driver)
			}
			tg.InstallKind, tg.ManagedInstall, tg.InstallDir = installKind, true, mdir
			pathEntry := mdir
			isWinPath := (len(mdir) >= 2 && mdir[1] == ':') || strings.Contains(mdir, `\`)
			if installKind == state.InstallKindNpm && e.resolvedTargetOS() != "windows" && !isWinPath {
				pathEntry = filepath.Join(mdir, "bin")
			}
			st.AddTargetPathEntry(id, pathEntry)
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
