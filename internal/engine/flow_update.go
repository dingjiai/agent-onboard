package engine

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
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// updateRetryBaseDelay controls retry backoff for manifest.json fetches;
// synchronized into selfupdate.ManifestRetryBaseDelay for test overrides.
var (
	updateRetryBaseDelay = time.Second
	updateRetryMu        sync.Mutex
)

func (e *Engine) buildSelfUpdateConfig(opts UpdateOptions, client *http.Client) selfupdate.Config {
	return selfupdate.Config{
		CurrentVersion:      e.Version,
		ExplicitManifestURL: opts.ManifestURL,
		UpdateBaseURL:       e.UpdateBaseURL,
		UpdateManifestURL:   e.UpdateManifestURL,
		UpdateBases:         e.UpdateBases,
		AllowLoopbackHTTP:   e.AllowLoopbackHTTP,
		HTTPClient:          client,
		AppHome:             e.AppHome,
		ExePathFunc:         e.ExePathFn,
		OnNewVersion: func(cur, rem string) {
			e.UI.Info(i18n.Tf("发现新版本：%s（当前：%s）", "New version available: %s (current: %s)", rem, cur))
		},
	}
}

func withSyncedManifestRetryDelay[T any](fn func() (T, error)) (T, error) {
	updateRetryMu.Lock()
	customDelay := updateRetryBaseDelay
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

// CanBackgroundSelfUpdate reports whether this binary is eligible for silent
// background self-update staging (valid non-dev SemVer, not in zip-preview, and
// executable directory is writable).
func (e *Engine) CanBackgroundSelfUpdate() bool {
	if selfupdate.IsDevVersion(e.Version) {
		return false
	}
	if _, err := selfupdate.ParseSemVer(e.Version); err != nil {
		return false
	}
	exeFn := e.ExePathFn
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

// StageSelfUpdate checks for a newer agent-onboard release and downloads/verifies
// it into a temporary staging directory without replacing the running binary.
func (e *Engine) StageSelfUpdate(ctx context.Context, opts UpdateOptions) (*selfupdate.StagedUpdate, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	proxyCfg := e.resolveProxy(ctx)
	client := e.httpClientFor(0, proxyCfg)
	cfg := e.buildSelfUpdateConfig(opts, client)
	return withSyncedManifestRetryDelay(func() (*selfupdate.StagedUpdate, error) {
		return selfupdate.Stage(ctx, cfg)
	})
}

// CommitSelfUpdate atomically swaps a previously staged binary into place and
// best-effort syncs <AppHome>/bin/agent-onboard.exe.
func (e *Engine) CommitSelfUpdate(staged *selfupdate.StagedUpdate) (*selfupdate.ApplyResult, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	var res *selfupdate.ApplyResult
	err := e.withInstanceLock(func() error {
		cfg := e.buildSelfUpdateConfig(UpdateOptions{}, nil)
		r, cErr := selfupdate.Commit(staged, cfg)
		if cErr != nil {
			return cErr
		}
		res = r
		e.syncInstalledSelfBinaryBestEffort(r.TargetPath)
		return nil
	})
	return res, err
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

func (e *Engine) resolvedNpmRegistries(ctx context.Context, client *http.Client, proxyCfg netutil.ProxyConfig) []string {
	if explicit := strings.TrimSpace(e.NpmRegistry); explicit != "" {
		return []string{explicit}
	}
	return netutil.RankMirrors(ctx, client, install.DefaultNpmRegistries, nil, netutil.RankOptions{
		CacheKey: proxyCfg.CacheKey(),
	})
}

// UpdateInstalledCLIs checks and (when checkOnly is false) incrementally upgrades
// installed managed npm-backed AI CLIs using npm-cache without redownloading Node/Git.
// External (non-managed) installs are reported with a manual upgrade command only.
func (e *Engine) UpdateInstalledCLIs(ctx context.Context, checkOnly bool) ([]CLIUpdateItem, error) {
	if err := e.ensureDefaults(); err != nil {
		return nil, err
	}
	proxyCfg := e.resolveProxy(ctx)
	client := e.httpClientFor(0, proxyCfg)
	if checkOnly {
		return e.updateInstalledCLIsWithClient(ctx, client, proxyCfg, true)
	}
	var items []CLIUpdateItem
	var cliErr error
	lockErr := e.withInstanceLock(func() error {
		items, cliErr = e.updateInstalledCLIsWithClient(ctx, client, proxyCfg, false)
		return cliErr
	})
	if lockErr != nil && !errors.Is(lockErr, cliErr) {
		return items, lockErr
	}
	return items, cliErr
}

func (e *Engine) updateInstalledCLIsWithClient(ctx context.Context, client *http.Client, proxyCfg netutil.ProxyConfig, checkOnly bool) ([]CLIUpdateItem, error) {
	st, stErr := e.loadOrRecoverState()
	if !checkOnly && errors.Is(stErr, state.ErrFutureSchemaVersion) {
		return nil, stErr
	}
	var items []CLIUpdateItem
	var errs []error
	for _, a := range e.registry().List() {
		item, installed := e.updateSingleInstalledCLI(ctx, a, client, proxyCfg, st, checkOnly, true)
		if !installed {
			continue
		}
		items = append(items, item)
		if item.Error != nil {
			errs = append(errs, item.Error)
		}
	}
	if len(errs) == 1 {
		return items, errs[0]
	}
	return items, errors.Join(errs...)
}

func (e *Engine) probeActiveNodeVersion(ctx context.Context, st *state.State) (nodePath, nodeVer string, found bool) {
	lookFn := detect.LookTool
	if e.DetectOpts != nil && e.DetectOpts.LookToolFn != nil {
		lookFn = e.DetectOpts.LookToolFn
	}
	var extraDirs []string
	var managedNodeDir string
	if st != nil {
		if rt := st.Runtimes["node"]; rt != nil && strings.TrimSpace(rt.InstallDir) != "" {
			managedNodeDir = strings.TrimSpace(rt.InstallDir)
		}
	}
	if managedNodeDir == "" {
		managedNodeDir = install.RuntimeDir(e.AppHome, "node")
	}
	if managedNodeDir != "" {
		extraDirs = append(extraDirs, managedNodeDir, filepath.Join(managedNodeDir, "bin"))
	}
	return lookFn(ctx, "node", extraDirs, "-v")
}

func (e *Engine) resolvedTargetArch() string {
	if e.DetectOpts != nil && e.DetectOpts.OSOverride != nil && strings.TrimSpace(e.DetectOpts.OSOverride.GOARCH) != "" {
		return strings.TrimSpace(e.DetectOpts.OSOverride.GOARCH)
	}
	return runtime.GOARCH
}

func (e *Engine) updateSingleInstalledCLI(
	ctx context.Context,
	a agent.Adapter,
	client *http.Client,
	proxyCfg netutil.ProxyConfig,
	st *state.State,
	checkOnly bool,
	allowNodeUpgrade bool,
) (CLIUpdateItem, bool) {
	meta := a.Meta()
	if strings.TrimSpace(meta.NpmPackage) == "" {
		return CLIUpdateItem{}, false
	}
	pr := e.ProbeComponent(ctx, meta.ID)
	if !pr.Installed {
		return CLIUpdateItem{}, false
	}
	curRawVer := pr.Version
	managedDir := e.managedInstallDirForAdapter(a)
	managed := pr.Managed

	curDisplay := strings.TrimSpace(curRawVer)
	curSemVer, hasCurSemVer := selfupdate.ExtractSemVer(curRawVer)
	if hasCurSemVer {
		curDisplay = curSemVer
	}

	item := CLIUpdateItem{
		AgentID:        meta.ID,
		DisplayName:    meta.DisplayName,
		PackageName:    meta.NpmPackage,
		CurrentVersion: curDisplay,
		Managed:        managed,
	}

	npmMeta, err := install.FetchLatestNpmMeta(ctx, client, e.resolvedNpmRegistries(ctx, client, proxyCfg), meta.NpmPackage)
	if err != nil {
		item.Error = fmt.Errorf(i18n.T("检查 %s 最新版本失败：%w", "failed to check latest version of %s: %w"), meta.DisplayName, err)
		e.UI.Warn(item.Error.Error())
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
		e.UI.OK(i18n.Tf("%s 已是最新版本：%s", "%s is already up to date: %s", meta.DisplayName, curDisplay))
		return item, true
	}

	if !managed {
		item.Skipped = true
		e.UI.Warn(i18n.Tf(
			"%s 发现新版本 %s（当前：%s，外部非托管安装）；请自行运行：npm install -g %s@latest",
			"%s update available: %s (current: %s, external install); run: npm install -g %s@latest",
			meta.DisplayName, remoteVer, curDisplay, meta.NpmPackage,
		))
		return item, true
	}

	if checkOnly {
		e.UI.Info(i18n.Tf("%s 发现新版本：%s（当前：%s）", "%s update available: %s (current: %s)", meta.DisplayName, remoteVer, curDisplay))
		return item, true
	}

	upgradedNode := false
	if requiredEngine := strings.TrimSpace(npmMeta.NodeEngine); requiredEngine != "" {
		if _, curNodeVer, nodeFound := e.probeActiveNodeVersion(ctx, st); nodeFound && strings.TrimSpace(curNodeVer) != "" {
			if matched, parseOK := install.MatchesNodeEngine(requiredEngine, curNodeVer); parseOK && !matched {
				if !allowNodeUpgrade {
					item.Error = &ui.UserError{
						Title: i18n.Tf("当前 Node.js 版本不满足 %s 要求", "Current Node.js version does not satisfy %s requirements", meta.DisplayName),
						Cause: i18n.Tf(
							"%s %s 需要 Node.js %s，但当前本机版本为 %s。",
							"%s %s requires Node.js %s, but local version is %s.",
							meta.DisplayName, remoteVer, requiredEngine, catalog.NormalizeVersion(curNodeVer),
						),
						Fix: []string{
							i18n.T("请先点击「Node.js」胶囊升级后再更新该组件，或点击右上角「一键更新」。", "Upgrade Node.js via its pill first, or use One-Click Update in the top-right corner."),
						},
					}
					e.UI.Warn(item.Error.Error())
					return item, true
				}
				targetOS := e.resolvedTargetOS(nil)
				if strings.EqualFold(targetOS, "windows") {
					e.UI.Info(i18n.Tf(
						"%s %s 要求 Node.js %s（当前为 %s），将先自动升级托管便携版 Node.js，再执行 CLI 热更新...",
						"%s %s requires Node.js %s (current: %s); upgrading managed portable Node.js before updating the CLI...",
						meta.DisplayName, remoteVer, requiredEngine, curNodeVer,
					))
				}
				if st == nil {
					st = state.New(e.Version)
				}
				if err := e.ensureManagedNodeLocked(ctx, st, managedNodeReq{
					client:         client,
					proxyCfg:       proxyCfg,
					targetOS:       targetOS,
					targetArch:     e.resolvedTargetArch(),
					requiredEngine: requiredEngine,
					currentNodeVer: curNodeVer,
					label:          meta.DisplayName + " " + remoteVer,
					upgrade:        true,
				}); err != nil {
					item.Error = err
					e.UI.Warn(item.Error.Error())
					return item, true
				}
				upgradedNode = true
				if rt := st.Runtimes["node"]; rt != nil && rt.Version != "" {
					e.UI.OK(i18n.T("托管便携版 Node.js 已升级至：", "Managed portable Node.js upgraded to: ") + rt.Version)
				}
			}
		}
	}

	if upgradedNode {
		e.UI.Info(i18n.Tf(
			"正在增量热更新 %s：%s → %s（托管 Node.js 已升级，将自动重绑启动脚本并复用 npm 缓存）...",
			"Updating %s: %s -> %s (managed Node.js upgraded; refreshing launcher shims and reusing npm cache)...",
			meta.DisplayName, curDisplay, remoteVer,
		))
	} else {
		e.UI.Info(i18n.Tf(
			"正在增量热更新 %s：%s → %s（复用 npm 缓存，不重下 Node/Git）...",
			"Updating %s: %s -> %s (reusing npm cache)...",
			meta.DisplayName, curDisplay, remoteVer,
		))
	}
	installer := &install.NpmPackageInstaller{
		AppHome:        e.AppHome,
		InstallDir:     managedDir,
		PackageName:    meta.NpmPackage,
		BinaryName:     meta.BinaryName,
		DisplayNameStr: meta.DisplayName,
		AgentID:        meta.ID,
		State:          st,
		NpmRegistry:    e.NpmRegistry,
		HTTPClient:     client,
		ProxyConfig:    &proxyCfg,
		PathStore:      e.PathStore,
		Runner:         e.Runner,
	}
	if err := installer.InstallVersion(ctx, remoteVer); err != nil {
		item.Error = err
		e.UI.Warn(i18n.Tf("%s 增量更新失败：%v", "Failed to update %s: %v", meta.DisplayName, err))
		return item, true
	}
	item.Updated = true
	e.UI.OK(i18n.Tf("%s 已增量热更新至 %s", "Updated %s to %s", meta.DisplayName, remoteVer))
	return item, true
}

// RunUpdate checks or updates both agent-onboard itself and any installed AI
// assistant CLIs, continuing across partial failures and summarizing all targets.
func (e *Engine) RunUpdate(ctx context.Context, opts UpdateOptions) error {
	if opts.CheckOnly {
		if err := e.ensureDefaults(); err != nil {
			return err
		}
		proxyCfg := e.resolveProxy(ctx)
		e.emitProxyNoticeOnce(proxyCfg)
		client := e.httpClientFor(0, proxyCfg)
		cfg := e.buildSelfUpdateConfig(opts, client)

		var errs []error
		res, err := withSyncedManifestRetryDelay(func() (*selfupdate.CheckResult, error) {
			return selfupdate.Check(ctx, cfg)
		})
		if err != nil {
			e.UI.Warn(i18n.T("检查 agent-onboard 本体更新失败：", "Failed to check agent-onboard update: ") + err.Error())
			errs = append(errs, err)
		} else if !res.UpdateAvailable {
			e.UI.OK(i18n.T("当前已是最新版本：", "Already up to date: ") + e.Version)
		} else {
			e.UI.Info(i18n.Tf("发现新版本：%s（当前：%s）", "New version available: %s (current: %s)", res.RemoteVersion, e.Version))
		}

		if _, cliErr := e.updateInstalledCLIsWithClient(ctx, client, proxyCfg, true); cliErr != nil {
			errs = append(errs, cliErr)
		}
		if len(errs) == 1 {
			return errs[0]
		}
		return errors.Join(errs...)
	}

	return e.withInstanceLock(func() error {
		proxyCfg := e.resolveProxy(ctx)
		e.emitProxyNoticeOnce(proxyCfg)
		client := e.httpClientFor(0, proxyCfg)
		cfg := e.buildSelfUpdateConfig(opts, client)

		var errs []error
		res, err := withSyncedManifestRetryDelay(func() (*selfupdate.ApplyResult, error) {
			return selfupdate.Apply(ctx, cfg)
		})
		if err != nil {
			e.UI.Warn(i18n.T("更新 agent-onboard 本体失败：", "Failed to update agent-onboard: ") + err.Error())
			errs = append(errs, err)
		} else if !res.Applied {
			e.UI.OK(i18n.T("当前已是最新版本：", "Already up to date: ") + e.Version)
		} else {
			e.syncInstalledSelfBinaryBestEffort(res.TargetPath)
			e.UI.OK(i18n.Tf("更新完成！下次运行将使用新版本 %s。", "Update complete! Next launch will run %s.", res.RemoteVersion))
		}

		if _, cliErr := e.updateInstalledCLIsWithClient(ctx, client, proxyCfg, false); cliErr != nil {
			errs = append(errs, cliErr)
		}
		if len(errs) == 1 {
			return errs[0]
		}
		return errors.Join(errs...)
	})
}

func (e *Engine) syncInstalledSelfBinaryBestEffort(updatedExePath string) {
	appHome := strings.TrimSpace(e.AppHome)
	srcPath := strings.TrimSpace(updatedExePath)
	if appHome == "" || srcPath == "" {
		return
	}
	binDir := filepath.Join(appHome, "bin")
	installedExe := filepath.Join(binDir, install.SelfBinaryName(e.resolvedTargetOS(nil)))
	exists, err := fsutil.EnsureStrictDescendant(appHome, installedExe)
	if err != nil || !exists || fsutil.SamePath(srcPath, installedExe) {
		return
	}
	info, err := os.Stat(installedExe)
	if err != nil || !info.Mode().IsRegular() {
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
	tmpPath := tmpFile.Name()
	cleanup := true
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
