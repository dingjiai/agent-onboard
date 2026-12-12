package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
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

func (r *Runner) probeExternalLocation(ctx context.Context, componentID string) string {
	if r.ProbeComponentFn == nil {
		return ""
	}
	pr := r.ProbeComponentFn(ctx, componentID)
	if !pr.Installed || pr.Managed {
		return ""
	}
	loc := strings.TrimSpace(pr.Location)
	if loc != "" && strings.TrimSpace(r.AppHome) != "" && fsutil.IsSameOrDescendant(r.AppHome, loc) {
		return ""
	}
	return loc
}

func (r *Runner) uninstallExternalComponent(ctx context.Context, componentID, externalLocation string) error {
	spec, ok := catalog.GetComponent(componentID)
	if !ok {
		return fmt.Errorf("unknown component: %s", componentID)
	}
	var err error
	switch spec.Driver {
	case catalog.DriverMSStore:
		pkgName := extractStorePackageName(externalLocation)
		if pkgName == "" {
			pkgName = spec.AppxPackageName
		}
		err = r.UninstallManagedStoreApp(ctx, componentID, pkgName)
	case catalog.DriverNpm:
		err = install.UninstallExternalNpmPackage(ctx, r.AppHome, spec.NpmPackage, spec.BinaryName, externalLocation, r.targetOS(nil), r.CmdRunner)
	case catalog.DriverAntigravity:
		err = install.UninstallExternalSingleBinary(ctx, r.AppHome, spec.BinaryName, externalLocation, r.targetOS(nil), r.userPathStore())
	case catalog.DriverPortableZip, catalog.DriverPortableGit:
		err = install.UninstallExternalRuntime(ctx, r.AppHome, spec.ID, spec.DisplayName, externalLocation, r.CmdRunner)
	default:
		return fmt.Errorf("unsupported external uninstall driver: %s", spec.Driver)
	}
	if errors.Is(err, install.ErrElevationCanceled) {
		return &ui.UserError{
			Title: i18n.Tf("已取消管理员授权，未卸载 %s", "Administrator authorization canceled; %s was not uninstalled", spec.DisplayName),
			Cause: i18n.T("你在系统管理员权限确认窗口中点击了「取消」，因此未对系统目录执行修改。", "You canceled the OS administrator elevation prompt, so no changes were made."),
			Err:   install.ErrElevationCanceled,
		}
	}
	return err
}

// CleanupExternalCopyBestEffort removes a previously detected external old copy after a managed
// upgrade succeeds. Declined UAC or manual-only paths never fail or roll back the new version.
func (r *Runner) CleanupExternalCopyBestEffort(ctx context.Context, componentID, prevExternalLocation string) (cleaned bool, warning string) {
	loc := strings.TrimSpace(prevExternalLocation)
	if loc == "" || (strings.TrimSpace(r.AppHome) != "" && fsutil.IsSameOrDescendant(r.AppHome, loc)) {
		return false, ""
	}
	spec, ok := catalog.GetComponent(componentID)
	if !ok || spec.Driver == catalog.DriverMSStore {
		return false, ""
	}
	if err := r.uninstallExternalComponent(ctx, componentID, loc); err != nil {
		if errors.Is(err, install.ErrElevationCanceled) {
			msg := i18n.Tf("你取消了管理员授权，旧版 %s（%s）未自动清理，可稍后在「卸载与环境管理」中手动移除。", "Administrator authorization canceled; old %s (%s) was not removed and can be uninstalled later.", spec.DisplayName, loc)
			r.UI.Warn(msg)
			return false, msg
		}
		msg := i18n.Tf("新版已生效，但旧版 %s（%s）未能自动清理：%v", "New version is active, but old %s (%s) could not be removed automatically: %v", spec.DisplayName, loc, err)
		r.UI.Warn(msg)
		return false, msg
	}
	r.UI.OK(i18n.Tf("已自动清理电脑原有的旧版 %s（%s），本机仅保留最新单副本。", "Removed old external %s (%s); only the latest single copy remains.", spec.DisplayName, loc))
	return true, ""
}

// UninstallRuntime removes a single runtime component (managed or external: node, git, pwsh, or Store wt)
// without ever reading or modifying user config files or profile vaults.
func (r *Runner) UninstallRuntime(ctx context.Context, st *state.State, targetID string) error {
	spec, _ := catalog.GetComponent(targetID)
	displayName := spec.DisplayName
	if displayName == "" {
		displayName = targetID
	}

	if spec.Driver == catalog.DriverMSStore {
		pkgName := ""
		if st != nil && st.Runtimes[targetID] != nil {
			pkgName = st.Runtimes[targetID].PackageName
		}
		if pkgName == "" && r.ProbeComponentFn != nil {
			if pr := r.ProbeComponentFn(ctx, targetID); pr.Installed {
				pkgName = extractStorePackageName(pr.Location)
			}
		}
		if err := r.UninstallManagedStoreApp(ctx, targetID, pkgName); err != nil {
			return err
		}
		if st != nil && st.Runtimes[targetID] != nil {
			st.RemoveRuntime(targetID)
			if err := state.Save(r.AppHome, st); err != nil {
				return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save state after uninstall: %w"), err)
			}
		}
		r.UI.OK(i18n.Tf("已卸载 %s。", "Uninstalled %s.", displayName))
		return nil
	}

	fallbackDir := install.RuntimeDir(r.AppHome, targetID)
	managedOnDisk := false
	if fallbackDir != "" {
		if info, err := os.Stat(fallbackDir); err == nil && info.IsDir() {
			managedOnDisk = true
		}
	}
	managedInState := st != nil && st.Runtimes[targetID] != nil
	if managedOnDisk || managedInState {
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

	if extLoc := r.probeExternalLocation(ctx, targetID); extLoc != "" {
		if err := r.uninstallExternalComponent(ctx, targetID, extLoc); err != nil {
			return err
		}
		r.UI.OK(i18n.Tf("已卸载 %s（%s）。", "Uninstalled %s (%s).", displayName, extLoc))
		return nil
	}
	return nil
}

// UninstallTargetBinary removes a single target (managed or external: npm CLI, agy, or Store desktop app)
// and cleans up its exclusive PATH without touching user config files.
func (r *Runner) UninstallTargetBinary(ctx context.Context, st *state.State, targetID string, adapter agent.Adapter, isStoreApp bool) error {
	if isStoreApp {
		pkgName := ""
		if st != nil && st.Targets[targetID] != nil {
			pkgName = st.Targets[targetID].PackageName
		}
		if pkgName == "" && r.ProbeComponentFn != nil {
			if pr := r.ProbeComponentFn(ctx, targetID); pr.Installed {
				pkgName = extractStorePackageName(pr.Location)
			}
		}
		if err := r.UninstallManagedStoreApp(ctx, targetID, pkgName); err != nil {
			return err
		}
		if st != nil && st.Targets[targetID] != nil {
			st.RemoveTarget(targetID)
			if err := state.Save(r.AppHome, st); err != nil {
				return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save state after uninstall: %w"), err)
			}
		}
		return nil
	}

	hasManagedDir := false
	if mdir, ok := r.HasManagedInstallDirOnDisk(adapter); ok {
		hasManagedDir = true
		tg := st.EnsureTarget(targetID)
		tg.ManagedInstall = true
		if strings.TrimSpace(tg.InstallDir) == "" {
			tg.InstallDir = mdir
		}
	}
	if hasManagedDir || (st != nil && st.HasManagedTarget(targetID)) {
		return install.UninstallTargetOnly(r.AppHome, targetID, st, r.uninstallInstallOpts())
	}

	if extLoc := r.probeExternalLocation(ctx, targetID); extLoc != "" {
		return r.uninstallExternalComponent(ctx, targetID, extLoc)
	}
	return nil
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
