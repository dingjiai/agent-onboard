package setup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (r *Runner) uninstallInstallOpts() install.UninstallOptions {
	return install.UninstallOptions{
		PathStore:          r.PathStore,
		CurrentExe:         r.resolveCurrentExe(),
		DeferredSelfDelete: r.DeferredSelfDeleteFn,
	}
}

// HasManagedInstallDirOnDisk reports whether adapter's managed npm directory exists on disk.
func (r *Runner) HasManagedInstallDirOnDisk(a agent.Adapter) (string, bool) {
	if mdir := r.ManagedInstallDirForAdapter(a); mdir != "" {
		if info, err := os.Stat(mdir); err == nil && info.IsDir() {
			return mdir, true
		}
	}
	return "", false
}

// UninstallRuntime removes a single managed runtime component (node, git, pwsh, or Store wt)
// without ever reading or modifying user config files or profile vaults.
func (r *Runner) UninstallRuntime(ctx context.Context, st *state.State, targetID string) error {
	spec, _ := catalog.GetComponent(targetID)
	displayName := spec.DisplayName
	if displayName == "" {
		displayName = targetID
	}

	if spec.Driver == catalog.DriverMSStore {
		rt := st.Runtimes[targetID]
		if rt == nil {
			return &ui.UserError{
				Title: i18n.Tf("拒绝卸载电脑原有组件：%s", "Refused to uninstall existing PC component: %s", displayName),
				Cause: i18n.T("该组件并非由本软件安装，已拒绝卸载。", "This component was not installed by this app; removal refused."),
			}
		}
		if err := r.UninstallManagedStoreApp(ctx, targetID, rt.PackageName); err != nil {
			return err
		}
		st.RemoveRuntime(targetID)
		if err := state.Save(r.AppHome, st); err != nil {
			return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save state after uninstall: %w"), err)
		}
		r.UI.OK(i18n.Tf("已卸载受管 %s。", "Uninstalled managed %s.", displayName))
		return nil
	}

	fallbackDir := install.RuntimeDir(r.AppHome, targetID)
	var fallbackPaths []string
	if targetID == catalog.ComponentNode && fallbackDir != "" {
		fallbackPaths = []string{install.NodeBinDir(fallbackDir, r.targetOS(nil))}
	} else if spec.PathSubdir != "" && fallbackDir != "" {
		fallbackPaths = []string{filepath.Join(fallbackDir, spec.PathSubdir)}
	} else if fallbackDir != "" {
		fallbackPaths = []string{fallbackDir}
	}
	if err := install.UninstallRuntimeOnly(r.AppHome, targetID, fallbackDir, fallbackPaths, st, r.uninstallInstallOpts()); err != nil {
		return err
	}
	r.UI.OK(i18n.Tf("已卸载托管组件 %s 并清理其独占用户级 PATH。", "Uninstalled managed component %s and cleaned up its user PATH entry.", displayName))
	return nil
}

// UninstallTargetBinary removes a single managed target (npm CLI or Store desktop app)
// and cleans up its exclusive PATH without touching user config files.
func (r *Runner) UninstallTargetBinary(ctx context.Context, st *state.State, targetID string, adapter agent.Adapter, isStoreApp bool) error {
	if isStoreApp {
		spec, _ := catalog.GetComponent(targetID)
		displayName := spec.DisplayName
		if displayName == "" && adapter != nil {
			displayName = adapter.Meta().DisplayName
		}
		tg := st.Targets[targetID]
		if tg == nil || !tg.ManagedInstall {
			return &ui.UserError{
				Title: i18n.Tf("拒绝卸载电脑原有组件：%s", "Refused to uninstall existing PC component: %s", displayName),
				Cause: i18n.T("该桌面端并非由本软件安装，已拒绝执行卸载。", "This desktop app was not installed by this app; removal refused."),
				Fix:   []string{i18n.T("如需卸载系统原有桌面应用，请在 Windows「设置 -> 应用」中手动卸载。", "Uninstall pre-existing desktop apps manually in Windows Settings -> Apps.")},
			}
		}
		if err := r.UninstallManagedStoreApp(ctx, targetID, tg.PackageName); err != nil {
			return err
		}
		st.RemoveTarget(targetID)
		if err := state.Save(r.AppHome, st); err != nil {
			return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save state after uninstall: %w"), err)
		}
		return nil
	}

	if mdir, ok := r.HasManagedInstallDirOnDisk(adapter); ok {
		tg := st.EnsureTarget(targetID)
		tg.ManagedInstall = true
		if strings.TrimSpace(tg.InstallDir) == "" {
			tg.InstallDir = mdir
		}
	}
	return install.UninstallTargetOnly(r.AppHome, targetID, st, r.uninstallInstallOpts())
}

// UninstallAgentTargetWithTeardown removes a target and tears down AppHome if no other targets remain.
func (r *Runner) UninstallAgentTargetWithTeardown(ctx context.Context, st *state.State, targetID string, adapter agent.Adapter) (bool, error) {
	if adapter != nil && adapter.Meta().Kind == catalog.TargetKindApp {
		if tg := st.Targets[targetID]; tg != nil && tg.ManagedInstall {
			if err := r.UninstallManagedStoreApp(ctx, targetID, tg.PackageName); err != nil {
				return false, err
			}
		}
	}
	willFullTeardown := !HasOtherTargetInState(st, targetID)
	if willFullTeardown && r.UI != nil {
		r.UI.CloseLogger()
	}
	return install.UninstallTarget(ctx, r.AppHome, targetID, st, r.uninstallInstallOpts())
}

// CleanTeardownAll removes all managed Store apps, runtimes, CLIs, AppHome, and user PATH entries.
func (r *Runner) CleanTeardownAll(ctx context.Context, st *state.State) error {
	if tg := st.Targets[catalog.ComponentCodexApp]; tg != nil && tg.ManagedInstall {
		if err := r.UninstallManagedStoreApp(ctx, catalog.ComponentCodexApp, tg.PackageName); err != nil {
			return err
		}
		st.RemoveTarget(catalog.ComponentCodexApp)
		r.UI.OK(i18n.T("已卸载受管 Codex App（桌面端）。", "Uninstalled managed Codex App (Desktop)."))
	}
	if rt := st.Runtimes[catalog.ComponentWT]; rt != nil {
		if err := r.UninstallManagedStoreApp(ctx, catalog.ComponentWT, rt.PackageName); err != nil {
			return err
		}
		st.RemoveRuntime(catalog.ComponentWT)
		r.UI.OK(i18n.T("已卸载受管 Windows Terminal。", "Uninstalled managed Windows Terminal."))
	}
	if r.UI != nil {
		r.UI.CloseLogger()
	}
	return install.CleanUninstallWithOptions(ctx, r.AppHome, st, r.uninstallInstallOpts())
}

// PreserveSiblingAuthScopeBackup migrates BackupDir and ConfigHome metadata in state.json
// from a target being uninstalled to any remaining managed sibling sharing the same AuthScope.
func PreserveSiblingAuthScopeBackup(st *state.State, removingTargetID, authScope string) {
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
			if rec, ok := catalog.GetTargetRecipe(id); ok {
				sibScope = rec.AuthScope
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

// HasOtherTargetInState reports whether any managed target other than removingID remains in state.
func HasOtherTargetInState(st *state.State, removingID string) bool {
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
