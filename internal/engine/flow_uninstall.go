package engine

import (
	"context"
	"os"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/setup"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (e *Engine) RunUninstall(ctx context.Context, opts UninstallOptions) error {
	targetID := catalog.ResolveAlias(opts.Target)
	agentID := catalog.ResolveAlias(opts.Agent)
	if opts.All || (targetID == "" && agentID == "" && (opts.Yes || !e.UI.IsTTY())) {
		title := i18n.T("请明确指定要卸载的程序", "Specify the program to uninstall")
		if opts.All {
			title = i18n.T("已取消批量卸载，uninstall 不再支持 --all 或 --force", "Bulk uninstall was removed; uninstall no longer accepts --all or --force")
		}
		return &ui.UserError{
			Title: title,
			Cause: i18n.T("单项卸载：agent-onboard uninstall --target <id>。如需还原配置，请单独运行 agent-onboard configure --agent <id> --restore。", "Remove one program: agent-onboard uninstall --target <id>. To restore configuration separately, run agent-onboard configure --agent <id> --restore."),
		}
	}
	if agentID != "" {
		if targetID != "" {
			return &ui.UserError{Title: i18n.T("--target 与 --agent 不能同时使用", "--target and --agent cannot be combined")}
		}
		adapter, err := e.lookupAgent(agentID)
		if err != nil {
			return err
		}
		targetID = adapter.Meta().ID
	}
	if targetID == "" {
		picked, ok, _, _ := e.PromptInstalledEnvUninstall(ctx)
		if !ok {
			return nil
		}
		opts, targetID = picked, picked.Target
	}
	return e.withInstanceLockExt(func(markUnlinkLock func()) error {
		st, err := e.loadOrRecoverState()
		if err != nil {
			return err
		}
		if targetID != "self" && targetID != "agent-onboard" {
			return e.runUninstallTargetLocked(ctx, st, targetID, opts)
		}
		if !opts.Yes {
			ok, err := e.confirmUninstallSelf()
			if err != nil || !ok {
				return err
			}
		}
		if err := e.setupRunner().UninstallSelf(st); err != nil {
			return err
		}
		markUnlinkLock()
		e.UI.OK(i18n.T("已卸载 agent-onboard 工具本体（已装组件、配置与密钥均已保留）。", "Uninstalled agent-onboard (installed components, configs, and keys were preserved)."))
		return nil
	})
}

func (e *Engine) confirmUninstallSelf() (bool, error) {
	return e.UI.Confirm(i18n.T(
		"确认仅卸载 agent-onboard 工具本体？（已安装的助手、运行依赖、本机配置与密钥均会保留）(y/N): ",
		"Confirm uninstall of agent-onboard only? (Installed assistants, dependencies, local configs, and keys will be preserved) (y/N): ",
	))
}

func (e *Engine) runUninstallTargetLocked(ctx context.Context, st *state.State, targetID string, opts UninstallOptions) error {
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
	for index := range summary.InstalledEnv {
		if summary.InstalledEnv[index].ID == targetID {
			envItem = &summary.InstalledEnv[index]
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
			dir := install.RuntimeDir(e.AppHome, targetID)
			info, statErr := os.Stat(dir)
			hasFallback = (dir != "" && statErr == nil && info.IsDir()) || (st != nil && st.Runtimes[targetID] != nil)
		case isStoreApp:
			hasFallback = st != nil && st.HasManagedTarget(targetID)
		case hasAdapter:
			_, hasDir := sr.HasManagedInstallDirOnDisk(adapter)
			hasFallback = hasDir || (st != nil && st.HasManagedTarget(targetID))
		}
		if !hasFallback {
			e.UI.Info(i18n.Tf("未检测到已安装的 %s，无需卸载。", "%s is not installed; nothing to uninstall.", displayName))
			return nil
		}
	} else if expected == nil {
		probe := ComponentStatusProbe(summary.Components[targetID])
		expected = &probe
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
		if !isRuntime {
			notes = append(notes, i18n.T("保留配置、密钥和运行依赖", "keeps configs, keys, and dependencies"))
		}
		suffix := ""
		if len(notes) > 0 {
			suffix = "（" + strings.Join(notes, "；") + "）"
		}
		ok, err := e.UI.Confirm(i18n.Tf("确认卸载 %s%s？(y/N): ", "Confirm uninstall of %s%s? (y/N): ", displayName, suffix))
		if err != nil {
			return err
		}
		if !ok {
			e.UI.Info(i18n.T("已取消卸载。", "Uninstall canceled."))
			return nil
		}
	}

	if isRuntime {
		return sr.UninstallRuntime(ctx, st, targetID, expected)
	}
	if err := sr.UninstallTargetBinary(ctx, st, targetID, adapter, isStoreApp, expected); err != nil {
		return err
	}
	e.UI.OK(i18n.Tf("已卸载 %s，配置、密钥和运行依赖均已保留。", "Uninstalled %s. Configs, keys, and dependencies were preserved.", displayName))
	return nil
}
