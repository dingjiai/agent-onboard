package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/install/msstore"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/state"
)

// UpdateOptions controls self-update behavior.
type UpdateOptions struct {
	CheckOnly   bool
	ManifestURL string
}

// CLIUpdateItem records the check/upgrade status of an installed npm-backed AI CLI.
type CLIUpdateItem struct {
	AgentID        string
	DisplayName    string
	PackageName    string
	CurrentVersion string
	RemoteVersion  string
	Managed        bool
	Available      bool
	Updated        bool
	Skipped        bool
	Error          error
}

var (
	UpdateRetryBaseDelay = time.Second
	updateRetryMu        sync.Mutex
)

func (r *Runner) buildSelfUpdateConfig(opts UpdateOptions, client *http.Client) selfupdate.Config {
	return selfupdate.Config{
		CurrentVersion: r.Version, ExplicitManifestURL: opts.ManifestURL, UpdateBaseURL: r.UpdateBaseURL,
		UpdateManifestURL: r.UpdateManifestURL, UpdateBases: r.UpdateBases, AllowLoopbackHTTP: r.AllowLoopbackHTTP,
		HTTPClient: client, AppHome: r.AppHome, ExePathFunc: r.ExePathFn,
		OnNewVersion: func(cur, rem string) {
			r.UI.Info(i18n.Tf("发现新版本：%s（当前：%s）", "New version available: %s (current: %s)", rem, cur))
		},
	}
}

func withSyncedManifestRetryDelay[T any](fn func() (T, error)) (T, error) {
	updateRetryMu.Lock()
	customDelay := UpdateRetryBaseDelay
	orig := selfupdate.ManifestRetryBaseDelay
	if customDelay != time.Second {
		selfupdate.ManifestRetryBaseDelay = customDelay
		defer func() {
			selfupdate.ManifestRetryBaseDelay = orig
			updateRetryMu.Unlock()
		}()
	} else {
		updateRetryMu.Unlock()
	}
	return fn()
}

// CanBackgroundSelfUpdate reports whether this binary is eligible for silent background self-update staging.
func (r *Runner) CanBackgroundSelfUpdate() bool {
	if selfupdate.IsDevVersion(r.Version) {
		return false
	}
	if _, err := selfupdate.ParseSemVer(r.Version); err != nil {
		return false
	}
	exeFn := r.ExePathFn
	if exeFn == nil {
		exeFn = os.Executable
	}
	exePath, err := exeFn()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return false
	}
	if detect.DetectZipPreviewLaunch(exePath, detect.DefaultTempRoots()...).Detected {
		return false
	}
	return selfupdate.IsExecutableDirWritable(exePath)
}

// StageSelfUpdate checks for a newer release and stages it without replacing the running binary.
func (r *Runner) StageSelfUpdate(ctx context.Context, opts UpdateOptions) (*selfupdate.StagedUpdate, error) {
	proxyCfg := r.resolveProxy(ctx)
	client := r.httpClientFor(0, proxyCfg)
	cfg := r.buildSelfUpdateConfig(opts, client)
	return withSyncedManifestRetryDelay(func() (*selfupdate.StagedUpdate, error) {
		return selfupdate.Stage(ctx, cfg)
	})
}

// CommitSelfUpdate atomically swaps a staged binary into place and syncs <AppHome>/bin.
func (r *Runner) CommitSelfUpdate(staged *selfupdate.StagedUpdate) (*selfupdate.ApplyResult, error) {
	var res *selfupdate.ApplyResult
	err := r.withLock(func() error {
		cfg := r.buildSelfUpdateConfig(UpdateOptions{}, nil)
		applied, cErr := selfupdate.Commit(staged, cfg)
		if cErr != nil {
			return cErr
		}
		res = applied
		r.syncInstalledSelfBinaryBestEffort(applied.TargetPath)
		return nil
	})
	return res, err
}

func (r *Runner) resolvedNpmRegistries(ctx context.Context, client *http.Client, proxyCfg netutil.ProxyConfig) []string {
	if explicit := strings.TrimSpace(r.NpmRegistry); explicit != "" {
		return []string{explicit}
	}
	return netutil.RankMirrors(ctx, client, install.DefaultNpmRegistries, nil, netutil.RankOptions{
		CacheKey: proxyCfg.CacheKey(),
	})
}

// UpdateInstalledCLIs checks and optionally upgrades installed managed npm-backed AI CLIs.
func (r *Runner) UpdateInstalledCLIs(ctx context.Context, checkOnly bool) ([]CLIUpdateItem, error) {
	proxyCfg := r.resolveProxy(ctx)
	client := r.httpClientFor(0, proxyCfg)
	if checkOnly {
		return r.updateInstalledCLIsWithClient(ctx, client, proxyCfg, true)
	}
	var items []CLIUpdateItem
	var cliErr error
	lockErr := r.withLock(func() error {
		items, cliErr = r.updateInstalledCLIsWithClient(ctx, client, proxyCfg, false)
		return cliErr
	})
	if lockErr != nil && !errors.Is(lockErr, cliErr) {
		return items, lockErr
	}
	return items, cliErr
}

func (r *Runner) updateInstalledCLIsWithClient(ctx context.Context, client *http.Client, proxyCfg netutil.ProxyConfig, checkOnly bool) ([]CLIUpdateItem, error) {
	st, stErr := r.loadOrRecoverState()
	if !checkOnly && errors.Is(stErr, state.ErrFutureSchemaVersion) {
		return nil, stErr
	}
	var items []CLIUpdateItem
	var errs []error
	for _, a := range r.registry().List() {
		item, installed := r.updateSingleInstalledCLI(ctx, a, client, proxyCfg, st, checkOnly, true)
		if !installed {
			continue
		}
		items = append(items, item)
		if item.Error != nil {
			errs = append(errs, item.Error)
		}
	}
	if appItem, installed := r.updateInstalledCodexApp(ctx, client, st, checkOnly); installed {
		items = append(items, appItem)
		if appItem.Error != nil {
			errs = append(errs, appItem.Error)
		}
	}
	if len(errs) == 1 {
		return items, errs[0]
	}
	return items, errors.Join(errs...)
}

func (r *Runner) updateSingleInstalledCLI(
	ctx context.Context,
	a agent.Adapter,
	client *http.Client,
	proxyCfg netutil.ProxyConfig,
	st *state.State,
	checkOnly bool,
	allowNodeUpgrade bool,
) (CLIUpdateItem, bool) {
	meta := a.Meta()
	if r.ProbeComponentFn == nil {
		return CLIUpdateItem{}, false
	}
	if spec, ok := catalog.GetComponent(meta.ID); ok && spec.Driver == catalog.DriverAntigravity {
		return r.updateInstalledAntigravityCLI(ctx, meta, client, st, checkOnly)
	}
	if strings.TrimSpace(meta.NpmPackage) == "" {
		return CLIUpdateItem{}, false
	}
	pr := r.ProbeComponentFn(ctx, meta.ID)
	if !pr.Installed {
		return CLIUpdateItem{}, false
	}
	managedDir := r.ManagedInstallDirForAdapter(a)

	curDisplay := strings.TrimSpace(pr.Version)
	curSemVer, hasCurSemVer := selfupdate.ExtractSemVer(pr.Version)
	if hasCurSemVer {
		curDisplay = curSemVer
	}

	item := CLIUpdateItem{AgentID: meta.ID, DisplayName: meta.DisplayName, PackageName: meta.NpmPackage, CurrentVersion: curDisplay, Managed: pr.Managed}

	npmMeta, err := install.FetchLatestNpmMeta(ctx, client, r.resolvedNpmRegistries(ctx, client, proxyCfg), meta.NpmPackage)
	if err != nil {
		item.Error = fmt.Errorf(i18n.T("检查 %s 最新版本失败：%w", "failed to check latest version of %s: %w"), meta.DisplayName, err)
		r.UI.Warn(item.Error.Error())
		return item, true
	}
	remoteVer := npmMeta.Version
	item.RemoteVersion = remoteVer

	available := catalog.IsUpdateAvailable(curDisplay, remoteVer)
	if !hasCurSemVer && curDisplay == "" {
		available = strings.TrimSpace(remoteVer) != ""
	}
	item.Available = available

	if !available {
		r.UI.OK(i18n.Tf("%s 已是最新版本：%s", "%s is already up to date: %s", meta.DisplayName, curDisplay))
		return item, true
	}
	if !pr.Managed {
		item.Skipped = true
		r.UI.Warn(i18n.Tf(
			"%s 发现新版本 %s（当前：%s，外部非托管安装）；请自行运行：npm install -g %s@latest",
			"%s update available: %s (current: %s, external install); run: npm install -g %s@latest",
			meta.DisplayName, remoteVer, curDisplay, meta.NpmPackage,
		))
		return item, true
	}
	if checkOnly {
		r.UI.Info(i18n.Tf("%s 发现新版本：%s（当前：%s）", "%s update available: %s (current: %s)", meta.DisplayName, remoteVer, curDisplay))
		return item, true
	}

	upgradedNode := false
	if requiredEngine := strings.TrimSpace(npmMeta.NodeEngine); requiredEngine != "" {
		if nodePr := r.ProbeComponentFn(ctx, catalog.ComponentNode); nodePr.Installed && strings.TrimSpace(nodePr.Version) != "" {
			if matched, parseOK := install.MatchesNodeEngine(requiredEngine, nodePr.Version); parseOK && !matched {
				if !allowNodeUpgrade {
					item.Error = nodeVersionMismatchErr(meta.DisplayName, remoteVer, requiredEngine, nodePr.Version)
					r.UI.Warn(item.Error.Error())
					return item, true
				}
				targetOS := r.targetOS(nil)
				lowOS := strings.ToLower(strings.TrimSpace(targetOS))
				if lowOS == "windows" || lowOS == "darwin" || lowOS == "linux" {
					r.UI.Info(i18n.Tf(
						"%s %s 要求 Node.js %s（当前为 %s），将先自动升级托管便携版 Node.js，再执行 CLI 热更新...",
						"%s %s requires Node.js %s (current: %s); upgrading managed portable Node.js before updating the CLI...",
						meta.DisplayName, remoteVer, requiredEngine, nodePr.Version,
					))
				}
				if st == nil {
					st = state.New(r.Version)
				}
				if err := r.ensureManagedNodeLocked(ctx, st, managedNodeReq{
					client: client, proxyCfg: proxyCfg, targetOS: targetOS, targetArch: r.targetArch(),
					requiredEngine: requiredEngine, currentNodeVer: nodePr.Version,
					label: meta.DisplayName + " " + remoteVer, upgrade: true,
				}); err != nil {
					item.Error = err
					r.UI.Warn(item.Error.Error())
					return item, true
				}
				upgradedNode = true
				if rt := st.Runtimes["node"]; rt != nil && rt.Version != "" {
					r.UI.OK(i18n.T("托管便携版 Node.js 已升级至：", "Managed portable Node.js upgraded to: ") + rt.Version)
				}
			}
		}
	}

	r.UI.Info(i18n.Tf("正在增量热更新 %s：%s → %s...", "Updating %s: %s -> %s...", meta.DisplayName, curDisplay, remoteVer))
	_ = upgradedNode
	installer := &install.NpmPackageInstaller{
		AppHome: r.AppHome, InstallDir: managedDir, PackageName: meta.NpmPackage,
		BinaryName: meta.BinaryName, DisplayNameStr: meta.DisplayName, AgentID: meta.ID,
		State: st, NpmRegistry: r.NpmRegistry, HTTPClient: client, ProxyConfig: &proxyCfg,
		PathStore: r.PathStore, Runner: r.CmdRunner,
	}
	if err := installer.InstallVersion(ctx, remoteVer); err != nil {
		item.Error = err
		r.UI.Warn(i18n.Tf("%s 增量更新失败：%v", "Failed to update %s: %v", meta.DisplayName, err))
		return item, true
	}
	item.Updated = true
	r.UI.OK(i18n.Tf("%s 已增量热更新至 %s", "Updated %s to %s", meta.DisplayName, remoteVer))
	return item, true
}

func (r *Runner) updateInstalledAntigravityCLI(
	ctx context.Context,
	meta agent.Meta,
	client *http.Client,
	st *state.State,
	checkOnly bool,
) (CLIUpdateItem, bool) {
	pr := r.ProbeComponentFn(ctx, meta.ID)
	if !pr.Installed {
		return CLIUpdateItem{}, false
	}
	curVer := catalog.NormalizeVersion(pr.Version)
	item := CLIUpdateItem{AgentID: meta.ID, DisplayName: meta.DisplayName, CurrentVersion: curVer, Managed: pr.Managed}
	m, err := install.FetchAntigravityManifest(ctx, client, "", r.targetOS(nil), r.targetArch(), install.DetectLinuxMusl())
	if err != nil {
		item.Error = fmt.Errorf(i18n.T("检查 %s 最新版本失败：%w", "failed to check latest version of %s: %w"), meta.DisplayName, err)
		r.UI.Warn(item.Error.Error())
		return item, true
	}
	item.RemoteVersion = m.Version
	item.Available = catalog.IsUpdateAvailable(curVer, m.Version)
	if !item.Available {
		r.UI.OK(i18n.Tf("%s 已是最新版本：%s", "%s is already up to date: %s", meta.DisplayName, curVer))
		return item, true
	}
	if !pr.Managed {
		item.Skipped = true
		r.UI.Warn(i18n.Tf(
			"%s 发现新版本 %s（当前：%s，外部非托管安装）；请自行运行：agy update",
			"%s update available: %s (current: %s, external install); run: agy update",
			meta.DisplayName, m.Version, curVer,
		))
		return item, true
	}
	if checkOnly {
		r.UI.Info(i18n.Tf("%s 发现新版本：%s（当前：%s）", "%s update available: %s (current: %s)", meta.DisplayName, m.Version, curVer))
		return item, true
	}
	r.UI.Info(i18n.Tf("正在更新 %s：%s → %s...", "Updating %s: %s -> %s...", meta.DisplayName, curVer, m.Version))
	if _, err := install.InstallAntigravityCLI(ctx, st, install.AntigravityInstallOptions{
		AppHome: r.AppHome, TargetOS: r.targetOS(nil), TargetArch: r.targetArch(), HTTPClient: client, PathStore: r.PathStore,
	}); err != nil {
		item.Error = err
		r.UI.Warn(i18n.Tf("%s 更新失败：%v", "Failed to update %s: %v", meta.DisplayName, err))
		return item, true
	}
	item.Updated = true
	r.UI.OK(i18n.Tf("%s 已更新至 %s", "Updated %s to %s", meta.DisplayName, m.Version))
	return item, true
}

func (r *Runner) updateInstalledCodexApp(
	ctx context.Context,
	client *http.Client,
	st *state.State,
	checkOnly bool,
) (CLIUpdateItem, bool) {
	if !strings.EqualFold(r.targetOS(nil), "windows") || r.ProbeComponentFn == nil {
		return CLIUpdateItem{}, false
	}
	if _, hasCodexApp := r.registry().Get(catalog.ComponentCodexApp); !hasCodexApp {
		return CLIUpdateItem{}, false
	}
	pr := r.ProbeComponentFn(ctx, catalog.ComponentCodexApp)
	if !pr.Installed {
		return CLIUpdateItem{}, false
	}

	managed := pr.Managed || (st != nil && st.HasManagedTarget(catalog.ComponentCodexApp))
	curVer := catalog.NormalizeVersion(pr.Version)
	item := CLIUpdateItem{
		AgentID:        catalog.ComponentCodexApp,
		DisplayName:    "Codex App",
		CurrentVersion: curVer,
		Managed:        managed,
	}

	inst := msstore.NewCodexAppInstaller(msstore.StoreAppInstaller{
		AppHome:    r.AppHome,
		TargetOS:   "windows",
		TargetArch: r.targetArch(),
		HTTPClient: client,
	})
	info, err := inst.ResolveLatestVersion(ctx)
	if err != nil {
		if !managed {
			r.UI.Warn(i18n.Tf("检查电脑原有 Codex App 最新版本失败，已跳过：%v", "Failed to check updates for existing PC Codex App (skipped): %v", err))
			return CLIUpdateItem{}, false
		}
		item.Error = fmt.Errorf(i18n.T("检查 Codex App 最新版本失败：%w", "failed to check latest version of Codex App: %w"), err)
		r.UI.Warn(item.Error.Error())
		return item, true
	}

	remoteVer, avail := msstore.EvaluateStoreUpdate(pr.Version, pr.BundleVersion, info)
	item.RemoteVersion = remoteVer
	item.Available = avail

	if !avail {
		if curVer != "" {
			r.UI.OK(i18n.Tf("Codex App 已是最新版本：%s", "Codex App is already up to date: %s", curVer))
		} else {
			r.UI.OK(i18n.T("Codex App 已是最新版本", "Codex App is already up to date"))
		}
		return item, true
	}
	if !managed {
		item.Skipped = true
		r.UI.Warn(i18n.Tf(
			"Codex App 发现新版本 %s（当前：%s，电脑原有安装）；未自动接管，请在主界面点击 Codex App 更新或通过 Microsoft Store 更新。",
			"Codex App update available: %s (current: %s, existing PC install); skipped automatic takeover—update via the main panel or Microsoft Store.",
			remoteVer, curVer,
		))
		return item, true
	}
	if checkOnly {
		r.UI.Info(i18n.Tf("Codex App 发现新版本：%s（当前：%s）", "Codex App update available: %s (current: %s)", remoteVer, curVer))
		return item, true
	}

	r.UI.Info(i18n.Tf("正在更新托管 Codex App：%s → %s...", "Updating managed Codex App: %s -> %s...", curVer, remoteVer))
	res, err := r.installStoreAppComponent(ctx, catalog.ComponentCodexApp)
	if err != nil {
		item.Error = err
		r.UI.Warn(i18n.Tf("Codex App 更新失败：%v", "Failed to update Codex App: %v", err))
		return item, true
	}
	if strings.EqualFold(strings.TrimSpace(res.Channel), string(msstore.ChannelStoreLaunch)) {
		item.Skipped = true
		return item, true
	}
	item.Updated = true
	return item, true
}

// RunUpdate checks or updates both agent-onboard itself and any installed AI assistant CLIs.
func (r *Runner) RunUpdate(ctx context.Context, opts UpdateOptions) error {
	run := func() error {
		proxyCfg := r.resolveProxy(ctx)
		r.emitProxy(proxyCfg)
		client := r.httpClientFor(0, proxyCfg)
		cfg := r.buildSelfUpdateConfig(opts, client)

		var errs []error
		if opts.CheckOnly {
			res, err := withSyncedManifestRetryDelay(func() (*selfupdate.CheckResult, error) {
				return selfupdate.Check(ctx, cfg)
			})
			if err != nil {
				r.UI.Warn(i18n.T("检查 agent-onboard 本体更新失败：", "Failed to check agent-onboard update: ") + err.Error())
				errs = append(errs, err)
			} else if !res.UpdateAvailable {
				r.UI.OK(i18n.T("当前已是最新版本：", "Already up to date: ") + r.Version)
			} else {
				r.UI.Info(i18n.Tf("发现新版本：%s（当前：%s）", "New version available: %s (current: %s)", res.RemoteVersion, r.Version))
			}
		} else {
			res, err := withSyncedManifestRetryDelay(func() (*selfupdate.ApplyResult, error) {
				return selfupdate.Apply(ctx, cfg)
			})
			if err != nil {
				r.UI.Warn(i18n.T("更新 agent-onboard 本体失败：", "Failed to update agent-onboard: ") + err.Error())
				errs = append(errs, err)
			} else if !res.Applied {
				r.UI.OK(i18n.T("当前已是最新版本：", "Already up to date: ") + r.Version)
			} else {
				r.syncInstalledSelfBinaryBestEffort(res.TargetPath)
				r.UI.OK(i18n.Tf("更新完成！下次运行将使用新版本 %s。", "Update complete! Next launch will run %s.", res.RemoteVersion))
			}
		}
		if _, cliErr := r.updateInstalledCLIsWithClient(ctx, client, proxyCfg, opts.CheckOnly); cliErr != nil {
			errs = append(errs, cliErr)
		}
		if len(errs) == 1 {
			return errs[0]
		}
		return errors.Join(errs...)
	}
	if opts.CheckOnly {
		return run()
	}
	return r.withLock(run)
}

func (r *Runner) syncInstalledSelfBinaryBestEffort(updatedExePath string) {
	appHome, srcPath := strings.TrimSpace(r.AppHome), strings.TrimSpace(updatedExePath)
	if appHome == "" || srcPath == "" {
		return
	}
	binDir := filepath.Join(appHome, "bin")
	installedExe := filepath.Join(binDir, install.SelfBinaryName(r.targetOS(nil)))
	exists, err := fsutil.EnsureStrictDescendant(appHome, installedExe)
	if err != nil || !exists || fsutil.SamePath(srcPath, installedExe) {
		return
	}
	if info, err := os.Stat(installedExe); err != nil || !info.Mode().IsRegular() {
		return
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return
	}
	defer src.Close()
	tmpFile, err := os.CreateTemp(binDir, filepath.Base(installedExe)+".tmp.*")
	if err != nil {
		return
	}
	tmpPath, cleanup := tmpFile.Name(), true
	defer func() {
		if cleanup {
			_ = fsutil.RemoveAllWithRetry(tmpPath)
		}
	}()
	if _, err := io.Copy(tmpFile, src); err != nil {
		_ = tmpFile.Close()
		return
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return
	}
	if err := tmpFile.Close(); err != nil {
		return
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, 0o755)
	}
	if oldPath, err := fsutil.SwapFileWithOld(tmpPath, installedExe, fsutil.RenameWithRetry, fsutil.ReplaceFile, os.Remove); err == nil {
		cleanup = false
		if oldPath != "" {
			_ = os.Remove(oldPath)
		}
	}
}
