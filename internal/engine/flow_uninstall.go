package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// RunUninstall restores agent configuration backups and cleans up managed Node/CLI/PATH/bin entries.
func (e *Engine) RunUninstall(ctx context.Context, opts UninstallOptions) error {
	return e.withInstanceLockExt(func(markUnlinkLock func()) error {
		targetID := strings.ToLower(strings.TrimSpace(opts.Target))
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
					i18n.Tf("按助手卸载：agent-onboard uninstall --agent %s", "Uninstall by agent: agent-onboard uninstall --agent %s", e.defaultAgentIDForHint()),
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

		// Interactive zero-flag `agent-onboard uninstall` uses the symmetric component-level
		// InstalledEnv selector so CLI users get the exact same per-component experience as GUI.
		if !opts.All && explicit == "" && !opts.Yes && e.UI.IsTTY() {
			pickedOpts, ok, _ := e.promptInstalledEnvUninstall(ctx)
			if !ok {
				e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
				return nil
			}
			if pickedTarget := strings.ToLower(strings.TrimSpace(pickedOpts.Target)); pickedTarget != "" {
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
				examples = append(examples, "--agent "+a.Meta().ID+" --yes")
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

		otherManaged := 0
		if !uninstallAll && singleAdapter != nil {
			for _, a := range managed {
				if a.Meta().ID != singleAdapter.Meta().ID {
					otherManaged++
				}
			}
		}

		if !opts.Yes {
			confirmPrompt := i18n.T(
				"将还原配置备份并移除由 agent-onboard 安装的便携 Node/CLI 与用户 PATH，确认继续？(y/N): ",
				"This will restore config backups and remove managed portable Node/CLI and user PATH entries. Continue? (y/N): ",
			)
			if !uninstallAll && singleAdapter != nil && otherManaged > 0 {
				if sharedNodeWillStay(st, singleAdapter.Meta().ID) {
					confirmPrompt = i18n.Tf(
						"将还原 %s 配置备份并移除其托管 CLI 与独占 PATH（共享的便携 Node.js 因另一个助手仍在使用，将自动保留），确认继续？(y/N): ",
						"Restore %s config backup and remove its managed CLI & PATH (shared portable Node.js will be kept for another assistant). Continue? (y/N): ",
						singleAdapter.Meta().DisplayName,
					)
				} else {
					confirmPrompt = i18n.Tf(
						"将还原 %s 配置备份并移除其托管 CLI 与独占 PATH，确认继续？(y/N): ",
						"Restore %s config backup and remove its managed CLI & PATH. Continue? (y/N): ",
						singleAdapter.Meta().DisplayName,
					)
				}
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

		otherVariantInstalled := false
		if !uninstallAll && singleAdapter != nil {
			if summary, sErr := e.InspectDevice(ctx); sErr == nil {
				otherVariantInstalled = hasOtherInstalledClientVariant(summary, explicit, explicit)
			}
		}

		if uninstallAll || !otherVariantInstalled {
			if err := e.restoreAdaptersBackups(targetAdapters, st, config.RestoreOptions{Force: opts.Force}); err != nil {
				return err
			}
		} else if singleAdapter != nil {
			e.cleanupPrivateNetworkSidecar(singleAdapter)
		}

		installOpts := install.UninstallOptions{
			PathStore:          e.PathStore,
			CurrentExe:         e.resolveCurrentExe(),
			DeferredSelfDelete: e.DeferredSelfDeleteFn,
		}

		if uninstallAll {
			if comp := st.Companions[ComponentIDCodexApp]; comp != nil {
				if err := e.uninstallManagedCodexApp(ctx, comp.PackageName); err != nil {
					return err
				}
				st.RemoveCompanion(ComponentIDCodexApp)
				e.UI.OK(i18n.T("已卸载受管 Codex App（桌面端）。", "Uninstalled managed Codex App (Desktop)."))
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

		willFullTeardown := !hasOtherAgentInState(st, explicit) && !hasAnyCompanionInState(st)
		if willFullTeardown {
			e.UI.CloseLogger()
		}
		fullTeardown, err := install.UninstallAgent(ctx, e.AppHome, explicit, st, installOpts)
		if err != nil {
			return err
		}
		if fullTeardown {
			markUnlinkLock()
			if opts.FullTeardown != nil {
				*opts.FullTeardown = true
			}
			e.UI.OK(i18n.T("卸载完成：已清理 agent-onboard 托管的工具与用户级 PATH。", "Uninstall complete: removed managed tools and user PATH entries."))
			return nil
		}

		if otherVariantInstalled {
			e.UI.OK(i18n.Tf("已卸载 %s（同助手另一客户端形态仍在机，共享配置已保留）。", "Uninstalled %s (shared config preserved because another client variant is installed).", singleAdapter.Meta().DisplayName))
		} else if rt := st.Runtimes["node"]; rt != nil && len(rt.UsedBy) > 0 {
			usedByNames := make([]string, 0, len(rt.UsedBy))
			for _, id := range rt.UsedBy {
				usedByNames = append(usedByNames, e.agentDisplayName(id))
			}
			e.UI.OK(i18n.Tf("已卸载 %s（共享的便携 Node.js 因 %s 仍在使用，已自动保留）。", "Uninstalled %s (shared portable Node.js kept because %s still uses it).", singleAdapter.Meta().DisplayName, strings.Join(usedByNames, i18n.T("、", ", "))))
		} else {
			e.UI.OK(i18n.Tf("已卸载 %s 并清理其独占用户级 PATH。", "Uninstalled %s and cleaned up its user PATH entry.", singleAdapter.Meta().DisplayName))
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
		toRestore = append(toRestore, restoreTarget{adapter: a, writer: w})
	}

	for _, item := range toRestore {
		if err := item.writer.Restore(restoreOpts); err != nil {
			return err
		}
		e.syncManagedAgentLauncherProxy(item.adapter)
		e.UI.OK(i18n.Tf("已还原 %s 配置文件至安装前状态。", "Restored %s config files to their pre-install state.", item.adapter.Meta().DisplayName))
	}
	return nil
}

func (e *Engine) runUninstallTargetLocked(ctx context.Context, st *state.State, targetID string, opts UninstallOptions) error {
	var (
		kind        string // "cli", "companion", "runtime"
		displayName string
		cliAdapter  agent.Adapter
		compAdapter agent.Adapter
		runtimeID   string
		fallbackDir string
		fallbackPth []string
	)

	switch targetID {
	case "node":
		kind = "runtime"
		runtimeID = "node"
		displayName = "Node.js"
		fallbackDir = install.RuntimeDir(e.AppHome, "node")
		fallbackPth = []string{fallbackDir}
	case "git-bash":
		kind = "runtime"
		runtimeID = "git"
		displayName = "Git Bash"
		fallbackDir = install.RuntimeDir(e.AppHome, "git")
		fallbackPth = []string{filepath.Join(fallbackDir, "cmd")}
	default:
		if a, ok := e.registry().Get(targetID); ok && a != nil {
			kind = "cli"
			cliAdapter = a
			displayName = a.Meta().DisplayName
		} else if a, comp, ok := e.lookupCompanion(targetID); ok && a != nil && comp != nil {
			kind = "companion"
			compAdapter = a
			displayName = comp.Name
			if displayName == "" {
				displayName = comp.DisplayName
			}
		} else {
			return &ui.UserError{
				Title: i18n.Tf("不支持的卸载目标：%s", "Unsupported uninstall target: %s", targetID),
				Cause: i18n.T("请指定有效的已支持组件标识。", "Specify a valid supported component ID."),
				Fix: []string{
					i18n.T("支持的主程序：codex、codex-app、claude", "Supported clients: codex, codex-app, claude"),
					i18n.T("支持的运行依赖：node、git-bash", "Supported dependencies: node, git-bash"),
				},
			}
		}
	}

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
				Title: i18n.Tf("无法卸载 %s：仍有受管主程序正在使用", "Cannot uninstall %s: still used by managed clients", envItem.Name),
				Cause: i18n.Tf("%s 当前正供 %s 使用中，卸载后会导致对应主程序无法运行。", "%s is currently required by %s; removing it would break those clients.", envItem.Name, strings.Join(envItem.UsedBy, " / ")),
				Fix:   []string{i18n.T("请先卸载正在使用它的主程序，再卸载该运行依赖。", "Uninstall the dependent clients first, then remove this dependency.")},
			}
		}
	} else {
		// Not reported in InstalledEnv: check idempotent disk/state fallback before concluding not installed.
		hasFallback := false
		switch kind {
		case "runtime":
			if fallbackDir != "" {
				if info, sErr := os.Stat(fallbackDir); sErr == nil && info.IsDir() {
					hasFallback = true
				}
			}
			if st != nil && st.Runtimes[runtimeID] != nil {
				hasFallback = true
			}
		case "cli":
			if mdir := e.managedInstallDirForAdapter(cliAdapter); mdir != "" {
				if info, sErr := os.Stat(mdir); sErr == nil && info.IsDir() {
					hasFallback = true
				}
			}
			if st != nil && st.Agents[cliAdapter.Meta().ID] != nil {
				hasFallback = true
			}
		case "companion":
			if st != nil && st.Companions[targetID] != nil {
				st.RemoveCompanion(targetID)
				_ = state.Save(e.AppHome, st)
			}
		}
		if !hasFallback {
			e.UI.Info(i18n.Tf("未检测到已安装的 %s，无需卸载。", "%s is not installed; nothing to uninstall.", displayName))
			return nil
		}
		if kind == "runtime" {
			if usedBy := activeManagedRuntimeUsers(summary, targetID); len(usedBy) > 0 {
				return &ui.UserError{
					Title: i18n.Tf("无法卸载 %s：仍有受管主程序正在使用", "Cannot uninstall %s: still used by managed clients", displayName),
					Cause: i18n.Tf("%s 当前正供 %s 使用中，请先卸载对应主程序。", "%s is currently used by %s; uninstall those clients first.", displayName, strings.Join(usedBy, " / ")),
					Fix:   []string{i18n.T("请先卸载正在使用它的主程序，再卸载该运行依赖。", "Uninstall the dependent clients first, then remove this dependency.")},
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

	switch kind {
	case "cli":
		agentID := cliAdapter.Meta().ID
		otherVariantInstalled := hasOtherInstalledClientVariant(summary, agentID, targetID)
		if !otherVariantInstalled {
			if err := e.restoreAdaptersBackups([]agent.Adapter{cliAdapter}, st, config.RestoreOptions{Force: opts.Force}); err != nil {
				return err
			}
		} else {
			e.cleanupPrivateNetworkSidecar(cliAdapter)
		}
		if mdir := e.managedInstallDirForAdapter(cliAdapter); mdir != "" {
			if info, sErr := os.Stat(mdir); sErr == nil && info.IsDir() {
				ag := st.EnsureAgent(agentID)
				ag.ManagedInstall = true
				if strings.TrimSpace(ag.InstallDir) == "" {
					ag.InstallDir = mdir
				}
			}
		}
		if err := install.UninstallAgentOnly(e.AppHome, agentID, st, installOpts); err != nil {
			return err
		}
		if otherVariantInstalled {
			e.UI.OK(i18n.Tf("已卸载 %s（同助手另一客户端形态仍在机，共享配置已保留）。", "Uninstalled %s (shared config preserved because another client variant is installed).", displayName))
		} else {
			e.UI.OK(i18n.Tf("已卸载 %s 并清理其独占用户级 PATH。", "Uninstalled %s and cleaned up its user PATH entry.", displayName))
		}
		return nil

	case "companion":
		comp := st.Companions[targetID]
		if comp == nil {
			return &ui.UserError{
				Title: i18n.Tf("拒绝卸载非托管组件：%s", "Refused to uninstall unmanaged component: %s", displayName),
				Cause: i18n.T("未在状态文件中找到由 agent-onboard 安装该桌面端的受管记录，已拒绝执行卸载。", "No managed install record found for this desktop app; removal refused."),
				Fix:   []string{i18n.T("如需卸载系统原有桌面应用，请在 Windows「设置 -> 应用」中手动卸载。", "Uninstall pre-existing desktop apps manually in Windows Settings -> Apps.")},
			}
		}
		if err := e.uninstallManagedCodexApp(ctx, comp.PackageName); err != nil {
			return err
		}
		st.RemoveCompanion(targetID)
		if err := state.Save(e.AppHome, st); err != nil {
			return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save state after uninstall: %w"), err)
		}

		agentID := compAdapter.Meta().ID
		otherVariantInstalled := hasOtherInstalledClientVariant(summary, agentID, targetID)
		if !otherVariantInstalled {
			if err := e.restoreAdaptersBackups([]agent.Adapter{compAdapter}, st, config.RestoreOptions{Force: opts.Force}); err != nil {
				return err
			}
			e.UI.OK(i18n.Tf("已卸载受管 %s。", "Uninstalled managed %s.", displayName))
		} else {
			e.UI.OK(i18n.Tf("已卸载受管 %s（同助手 CLI 仍在机，共享配置已保留）。", "Uninstalled managed %s (shared config preserved because the CLI is still installed).", displayName))
		}
		return nil

	case "runtime":
		if err := install.UninstallRuntimeOnly(e.AppHome, runtimeID, fallbackDir, fallbackPth, st, installOpts); err != nil {
			return err
		}
		e.UI.OK(i18n.Tf("已卸载托管运行依赖 %s 并清理其独占用户级 PATH。", "Uninstalled managed dependency %s and cleaned up its user PATH entry.", displayName))
		return nil
	}

	return nil
}

func (e *Engine) cleanupPrivateNetworkSidecar(adapter agent.Adapter) {
	if adapter == nil || adapter.Meta().ID != "codex" {
		return
	}
	deps := e.agentRuntimeDeps(adapter, nil, nil, e.resolvedTargetOS(nil), nil)
	w, err := adapter.Config(deps)
	if err != nil || w == nil {
		return
	}
	if nc, ok := w.(config.NetworkConfigurator); ok {
		_, _ = nc.WriteNetwork(config.NetworkOptions{Mode: config.NetworkModeInherit})
	}
}

func hasOtherInstalledClientVariant(summary *DeviceSummary, agentID, removingClientID string) bool {
	if summary == nil {
		return false
	}
	for _, ag := range summary.Agents {
		if ag.AgentID != agentID {
			continue
		}
		for _, cl := range ag.Clients {
			if cl.ID != removingClientID && cl.Installed {
				return true
			}
		}
	}
	return false
}

func activeManagedRuntimeUsers(summary *DeviceSummary, depID string) []string {
	if summary == nil {
		return nil
	}
	for _, item := range summary.InstalledEnv {
		if item.Category == EnvCategoryDependency && item.ID == depID {
			return append([]string(nil), item.UsedBy...)
		}
	}
	return nil
}

func hasOtherAgentInState(st *state.State, removingID string) bool {
	if st == nil {
		return false
	}
	for id, ag := range st.Agents {
		if ag != nil && id != removingID {
			return true
		}
	}
	return false
}

func hasAnyCompanionInState(st *state.State) bool {
	if st == nil {
		return false
	}
	for _, comp := range st.Companions {
		if comp != nil {
			return true
		}
	}
	return false
}

func sharedNodeWillStay(st *state.State, removingID string) bool {
	if st == nil {
		return false
	}
	rt := st.Runtimes["node"]
	if rt == nil || strings.TrimSpace(rt.InstallDir) == "" {
		return false
	}
	for _, user := range rt.UsedBy {
		if user != removingID {
			return true
		}
	}
	return false
}
