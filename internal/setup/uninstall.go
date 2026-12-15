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
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func (r *Runner) uninstallInstallOpts() install.UninstallOptions {
	return install.UninstallOptions{
		PathStore:          r.PathStore,
		CurrentExe:         r.resolveCurrentExe(),
		TargetOS:           r.targetOS(nil),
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

// UninstallCopyChangedError returns a user-facing error when the detected component
// copy no longer matches the copy confirmed by the user.
func UninstallCopyChangedError() error {
	return &ui.UserError{
		Title: i18n.T("组件状态已变化", "Component status changed"),
		Cause: i18n.T("请刷新后重新选择要卸载的副本。", "Refresh and select the installation to uninstall again."),
	}
}

// ComponentProbeMatches reports whether a live probe matches the expected installed snapshot.
func ComponentProbeMatches(cur, exp ComponentProbe) bool {
	return exp.Installed &&
		cur.Installed &&
		cur.Managed == exp.Managed &&
		catalog.NormalizeVersion(cur.Version) == catalog.NormalizeVersion(exp.Version) &&
		strings.TrimSpace(cur.Location) == strings.TrimSpace(exp.Location) &&
		strings.TrimSpace(cur.PackageFullName) == strings.TrimSpace(exp.PackageFullName) &&
		strings.TrimSpace(cur.BundleVersion) == strings.TrimSpace(exp.BundleVersion)
}

func (r *Runner) verifyExpectedUninstallCopy(ctx context.Context, componentID string, expected *ComponentProbe) error {
	if expected == nil {
		return nil
	}
	if r.ProbeComponentFn == nil || !ComponentProbeMatches(r.ProbeComponentFn(ctx, componentID), *expected) {
		return UninstallCopyChangedError()
	}
	return nil
}

func (r *Runner) uninstallStoreComponent(ctx context.Context, st *state.State, componentID, fallbackLoc string, isRuntime, saveState bool) error {
	pkgName := ""
	if fallbackLoc != "" {
		pkgName = extractStorePackageName(fallbackLoc)
	}
	if pkgName == "" && st != nil {
		if isRuntime && st.Runtimes[componentID] != nil {
			pkgName = st.Runtimes[componentID].PackageName
		} else if !isRuntime && st.Targets[componentID] != nil {
			pkgName = st.Targets[componentID].PackageName
		}
	}
	if pkgName == "" && r.ProbeComponentFn != nil {
		if pr := r.ProbeComponentFn(ctx, componentID); pr.Installed {
			pkgName = extractStorePackageName(pr.Location)
		}
	}
	if err := r.UninstallManagedStoreApp(ctx, componentID, pkgName); err != nil {
		return err
	}
	if st != nil {
		changed := false
		if isRuntime && st.Runtimes[componentID] != nil {
			st.RemoveRuntime(componentID)
			changed = true
		} else if !isRuntime && st.Targets[componentID] != nil {
			st.RemoveTarget(componentID)
			changed = true
		}
		if saveState && changed {
			if err := state.Save(r.AppHome, st); err != nil {
				return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save state after uninstall: %w"), err)
			}
		}
	}
	return nil
}

func (r *Runner) uninstallExternalComponent(ctx context.Context, componentID, externalLocation string) error {
	spec, ok := catalog.GetComponent(componentID)
	if !ok {
		return fmt.Errorf("unknown component: %s", componentID)
	}
	var err error
	switch spec.Driver {
	case catalog.DriverMSStore:
		return r.uninstallStoreComponent(ctx, nil, componentID, externalLocation, spec.Role == catalog.RoleRuntime, false)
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
	if err != nil {
		return err
	}
	if cleanLoc := strings.TrimSpace(externalLocation); cleanLoc != "" {
		if _, statErr := os.Lstat(cleanLoc); statErr == nil {
			return fmt.Errorf(i18n.T("卸载后文件仍存在于磁盘：%s", "external binary still exists after uninstall: %s"), cleanLoc)
		}
	}
	return nil
}

// UninstallRuntime removes a single runtime component (managed or external: node, git, pwsh, or Store wt)
// without ever reading or modifying user config files or profile vaults.
func (r *Runner) UninstallRuntime(ctx context.Context, st *state.State, targetID string, expected *ComponentProbe) error {
	if err := r.verifyExpectedUninstallCopy(ctx, targetID, expected); err != nil {
		return err
	}
	spec, _ := catalog.GetComponent(targetID)
	displayName := spec.DisplayName
	if displayName == "" {
		displayName = targetID
	}
	if expected != nil && !expected.Managed {
		if err := r.uninstallExternalComponent(ctx, targetID, expected.Location); err != nil {
			return err
		}
		if spec.Driver == catalog.DriverMSStore {
			r.UI.OK(i18n.Tf("已卸载 %s。", "Uninstalled %s.", displayName))
		} else {
			r.UI.OK(i18n.Tf("已卸载 %s（%s）。", "Uninstalled %s (%s).", displayName, strings.TrimSpace(expected.Location)))
		}
		return nil
	}
	if spec.Driver == catalog.DriverMSStore {
		loc := ""
		if expected != nil {
			loc = expected.Location
		}
		if err := r.uninstallStoreComponent(ctx, st, targetID, loc, true, true); err != nil {
			return err
		}
		r.UI.OK(i18n.Tf("已卸载 %s。", "Uninstalled %s.", displayName))
		return nil
	}

	fallbackDir := install.RuntimeDir(r.AppHome, targetID)
	info, statErr := os.Stat(fallbackDir)
	if (fallbackDir != "" && statErr == nil && info.IsDir()) || (st != nil && st.Runtimes[targetID] != nil) {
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
	if expected != nil {
		return UninstallCopyChangedError()
	}
	return nil
}

// UninstallTargetBinary removes a single target (managed or external: npm CLI, agy, or Store desktop app)
// and cleans up its exclusive PATH without touching user config files.
func (r *Runner) UninstallTargetBinary(ctx context.Context, st *state.State, targetID string, adapter agent.Adapter, isStoreApp bool, expected *ComponentProbe) error {
	if err := r.verifyExpectedUninstallCopy(ctx, targetID, expected); err != nil {
		return err
	}
	if expected != nil && !expected.Managed {
		return r.uninstallExternalComponent(ctx, targetID, expected.Location)
	}
	if isStoreApp {
		loc := ""
		if expected != nil {
			loc = expected.Location
		}
		return r.uninstallStoreComponent(ctx, st, targetID, loc, false, true)
	}
	hasManagedDir := false
	if mdir, ok := r.HasManagedInstallDirOnDisk(adapter); ok {
		hasManagedDir = true
		if st != nil {
			tg := st.EnsureTarget(targetID)
			tg.ManagedInstall = true
			if strings.TrimSpace(tg.InstallDir) == "" {
				tg.InstallDir = mdir
			}
		}
	}
	if hasManagedDir || (st != nil && st.HasManagedTarget(targetID)) {
		return install.UninstallTargetOnly(r.AppHome, targetID, st, r.uninstallInstallOpts())
	}
	if expected != nil {
		return UninstallCopyChangedError()
	}
	return nil
}

// UninstallAllManagedBinariesAndRuntimes performs Stage 2 of full teardown:
// validates containment fences, removes managed Store apps, managed agents/* and runtimes/*
// without yet deleting state.json, profiles, logs, bin, or scheduling deferred self-delete.
func (r *Runner) UninstallAllManagedBinariesAndRuntimes(ctx context.Context, st *state.State) error {
	if err := install.ValidateCleanUninstallTargets(r.AppHome, st); err != nil {
		return err
	}
	if st != nil {
		if tg := st.Targets[catalog.ComponentCodexApp]; tg != nil && tg.ManagedInstall {
			if err := r.uninstallStoreComponent(ctx, st, catalog.ComponentCodexApp, "", false, false); err != nil {
				return err
			}
			if r.UI != nil {
				r.UI.OK(i18n.T("已卸载受管 Codex App（桌面端）。", "Uninstalled managed Codex App (Desktop)."))
			}
		}
		if st.Runtimes[catalog.ComponentWT] != nil {
			if err := r.uninstallStoreComponent(ctx, st, catalog.ComponentWT, "", true, false); err != nil {
				return err
			}
			if r.UI != nil {
				r.UI.OK(i18n.T("已卸载受管 Windows Terminal。", "Uninstalled managed Windows Terminal."))
			}
		}
	}
	return install.UninstallAllManagedBinariesAndRuntimes(r.AppHome, st, r.uninstallInstallOpts())
}

// UninstallSelf removes only the agent-onboard binary, its exclusive user PATH, and temporary WebView2 cache
// without touching installed clients, runtimes, user configs, backups, or profile vaults.
func (r *Runner) UninstallSelf(st *state.State) error {
	if r.UI != nil {
		r.UI.CloseLogger()
	}
	return install.UninstallSelfOnly(r.AppHome, st, r.uninstallInstallOpts())
}

// FinalizeCleanTeardown performs Stage 3 of full teardown:
// closes any open diagnostic logger and removes remaining profiles/cache/logs/state.json/PATH/bin
// (or schedules deferred self-deletion when running from managed bin).
func (r *Runner) FinalizeCleanTeardown(ctx context.Context, st *state.State) error {
	if r.UI != nil {
		r.UI.CloseLogger()
	}
	return install.FinalizeCleanTeardown(ctx, r.AppHome, st, r.uninstallInstallOpts())
}
