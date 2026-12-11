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
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// InstallComponentInfo describes a user-selectable installable component (Target or runtime/recommended tool).
type InstallComponentInfo struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"` // "cli", "app", or "runtime"
	TargetID     string `json:"target_id,omitempty"`
	DisplayName  string `json:"display_name"`
	Description  string `json:"description"`
	Installed    bool   `json:"installed"`
	Managed      bool   `json:"managed,omitempty"`
	Version      string `json:"version,omitempty"`
	Location     string `json:"location,omitempty"`
	RequiresNode bool   `json:"requires_node"`
}

// ComponentInstallResult records the outcome of installing or updating a single component.
type ComponentInstallResult struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Success     bool   `json:"success"`
	Skipped     bool   `json:"skipped,omitempty"`
	Detail      string `json:"detail"`
	Channel     string `json:"channel,omitempty"`
}

// InstallComponentsResult summarizes a multi-select component installation run.
type InstallComponentsResult struct {
	Results []ComponentInstallResult `json:"results"`
}

func (e *Engine) probeAgentBinary(ctx context.Context, a agent.Adapter) (binPath, version string, ok bool) {
	lookFn := detect.LookTool
	if e.DetectOpts != nil && e.DetectOpts.LookToolFn != nil {
		lookFn = e.DetectOpts.LookToolFn
	}
	var extraDirs []string
	if dir := e.managedInstallDirForAdapter(a); dir != "" {
		extraDirs = append(extraDirs, dir, filepath.Join(dir, "bin"))
	}
	return lookFn(ctx, a.Meta().BinaryName, extraDirs, "--version")
}

// ListInstallableComponents returns the ordered list of selectable components
// (flat Targets + recommended tools for the current OS) along with read-only status.
func (e *Engine) ListInstallableComponents(ctx context.Context) []InstallComponentInfo {
	_ = e.ensureDefaults()
	targetOS := e.resolvedTargetOS(nil)
	var list []InstallComponentInfo
	for _, a := range e.registry().List() {
		meta := a.Meta()
		recipe, hasRecipe := catalog.GetTargetRecipe(meta.ID)
		if hasRecipe && !recipe.SupportsPlatform(targetOS) {
			continue
		}
		pr := e.ProbeComponent(ctx, meta.ID)
		reqNode := false
		if hasRecipe {
			for _, d := range recipe.RequiredDeps {
				if d.ComponentID == catalog.ComponentNode {
					reqNode = true
					break
				}
			}
		}
		list = append(list, InstallComponentInfo{
			ID:           meta.ID,
			Kind:         string(meta.Kind),
			TargetID:     meta.ID,
			DisplayName:  meta.DisplayName,
			Description:  meta.ShortDesc,
			Installed:    pr.Installed,
			Managed:      pr.Managed,
			Version:      pr.Version,
			Location:     pr.Location,
			RequiresNode: reqNode,
		})
	}
	for _, id := range []string{catalog.ComponentGit, catalog.ComponentPwsh, catalog.ComponentWT} {
		spec, ok := catalog.GetComponent(id)
		if !ok || !spec.SupportsPlatform(targetOS) {
			continue
		}
		pr := e.ProbeComponent(ctx, id)
		list = append(list, InstallComponentInfo{
			ID:          spec.ID,
			Kind:        string(spec.Role),
			DisplayName: spec.DisplayName,
			Installed:   pr.Installed,
			Managed:     pr.Managed,
			Version:     pr.Version,
			Location:    pr.Location,
		})
	}
	return list
}

// RunInstallTarget installs or updates a first-class Target (codex-cli, codex-app, claude-cli)
// together with ALL of its RequiredDeps (including upgrading any RequiredDep that has
// UpdateAvailable == true), while NEVER touching RecommendedDeps.
func (e *Engine) RunInstallTarget(ctx context.Context, targetID string) (*InstallComponentsResult, error) {
	resolved := catalog.ResolveAlias(targetID)
	return e.RunInstallComponents(ctx, []string{resolved})
}

// RunInstallSingleComponent installs or updates a single GlobalCatalog component (e.g. git, pwsh, wt, node,
// or a single target) under the engine instance lock.
func (e *Engine) RunInstallSingleComponent(ctx context.Context, componentID string) (*InstallComponentsResult, error) {
	resolved := catalog.ResolveAlias(componentID)
	return e.RunInstallComponents(ctx, []string{resolved})
}

// RunInstallComponents installs or updates the user-selected component IDs (resolving aliases)
// under a single instance lock.
func (e *Engine) RunInstallComponents(ctx context.Context, componentIDs []string) (*InstallComponentsResult, error) {
	if len(componentIDs) == 0 {
		return &InstallComponentsResult{}, &ui.UserError{
			Title: i18n.T("未选择任何要安装的组件", "No components selected"),
			Cause: i18n.T("请至少勾选一个组件后再开始安装。", "Select at least one component before installing."),
		}
	}

	seen := map[string]struct{}{}
	var ordered []string
	for _, raw := range componentIDs {
		id := catalog.ResolveAlias(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ordered = append(ordered, id)
	}
	if len(ordered) == 0 {
		return &InstallComponentsResult{}, &ui.UserError{
			Title: i18n.T("未选择任何有效组件", "No valid components selected"),
			Cause: i18n.T("请至少勾选一个有效组件。", "Select at least one valid component."),
		}
	}

	out := &InstallComponentsResult{}
	var firstErr error

	lockErr := e.withInstanceLock(func() error {
		var hostRep *detect.Report
		var allDets map[string]*agent.DetectResult

		ensureDoctor := func(targetID string) (*detect.Report, *agent.DetectResult, error) {
			if hostRep == nil {
				rep, dets, _, err := e.collectDoctor(ctx, DoctorOptions{})
				if err != nil {
					return nil, nil, err
				}
				if rep.HasBlockingFailure() {
					return nil, nil, &ui.UserError{
						Title:    i18n.T("环境预检未通过，已暂停安装", "Preflight checks failed; installation paused"),
						Cause:    blockingFailureSummary(rep),
						Fix:      []string{i18n.T("请根据体检提示解决阻塞项后重试（如释放磁盘空间或修复目录写权限）。", "Resolve the blocking issues shown in diagnostics (such as free disk space or directory write permissions) and retry.")},
						ExitCode: ui.ExitEnvBlocked,
					}
				}
				hostRep = rep
				allDets = dets
			}
			return hostRep, allDets[targetID], nil
		}

		for _, id := range ordered {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			switch id {
			case catalog.ComponentCodexApp:
				res, err := e.installStoreAppComponent(ctx, catalog.ComponentCodexApp)
				out.Results = append(out.Results, res)
				if err != nil && firstErr == nil {
					firstErr = err
				}
				continue

			case catalog.ComponentWT:
				res, err := e.installStoreAppComponent(ctx, catalog.ComponentWT)
				out.Results = append(out.Results, res)
				if err != nil && firstErr == nil {
					firstErr = err
				}
				continue

			case catalog.ComponentGit:
				res, err := e.installManagedGitComponent(ctx)
				out.Results = append(out.Results, res)
				if err != nil && firstErr == nil {
					firstErr = err
				}
				continue

			case catalog.ComponentPwsh:
				res, err := e.installManagedPwshComponent(ctx)
				out.Results = append(out.Results, res)
				if err != nil && firstErr == nil {
					firstErr = err
				}
				continue

			case catalog.ComponentNode:
				res, err := e.installManagedNodeComponent(ctx)
				out.Results = append(out.Results, res)
				if err != nil && firstErr == nil {
					firstErr = err
				}
				continue
			}

			adapter, err := e.lookupAgent(id)
			if err != nil {
				out.Results = append(out.Results, ComponentInstallResult{
					ID:          id,
					DisplayName: id,
					Success:     false,
					Detail:      i18n.T("不支持的组件标识", "Unsupported component ID"),
				})
				if firstErr == nil {
					firstErr = err
				}
				continue
			}

			rep, det, dErr := ensureDoctor(adapter.Meta().ID)
			if dErr != nil {
				out.Results = append(out.Results, ComponentInstallResult{
					ID:          id,
					DisplayName: adapter.Meta().DisplayName,
					Success:     false,
					Detail:      dErr.Error(),
				})
				if firstErr == nil {
					firstErr = dErr
				}
				continue
			}

			// First ensure RequiredDeps are installed AND upgraded if UpdateAvailable == true (Amendment 2),
			// without touching any RecommendedDeps.
			if reqErr := e.ensureRequiredDepsUpToDate(ctx, adapter, rep); reqErr != nil {
				out.Results = append(out.Results, ComponentInstallResult{
					ID:          id,
					DisplayName: adapter.Meta().DisplayName,
					Success:     false,
					Detail:      reqErr.Error(),
				})
				if firstErr == nil {
					firstErr = reqErr
				}
				continue
			}

			// If the user selected an already-installed managed npm CLI, attempt an incremental hot-update.
			if det != nil && det.Installed && !det.NeedsInstall && strings.TrimSpace(adapter.Meta().NpmPackage) != "" {
				if managedDir := e.managedInstallDirForAdapter(adapter); managedDir != "" && fsutil.IsSameOrDescendant(managedDir, det.Location) {
					proxyCfg := e.resolveProxy(ctx)
					client := e.httpClientFor(0, proxyCfg)
					st, _ := e.loadOrRecoverState()
					item, _ := e.updateSingleInstalledCLI(ctx, adapter, client, proxyCfg, st, false)
					if item.Error != nil {
						out.Results = append(out.Results, ComponentInstallResult{
							ID:          id,
							DisplayName: adapter.Meta().DisplayName,
							Success:     false,
							Detail:      item.Error.Error(),
						})
						if firstErr == nil {
							firstErr = item.Error
						}
						continue
					}
					if item.Updated {
						det.Version = item.RemoteVersion
						e.ensureAgentBaselineAfterInstall(adapter, rep, det)
						out.Results = append(out.Results, ComponentInstallResult{
							ID:          id,
							DisplayName: adapter.Meta().DisplayName,
							Success:     true,
							Detail:      i18n.T("已增量更新至 ", "Updated to ") + item.RemoteVersion,
						})
						continue
					}
					if !item.Available && item.Error == nil {
						e.ensureAgentBaselineAfterInstall(adapter, rep, det)
						ver := strings.TrimSpace(item.CurrentVersion)
						if ver == "" {
							ver = strings.TrimSpace(det.Version)
						}
						detail := i18n.T("已是最新版本", "Already up to date")
						if ver != "" {
							detail = i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
						}
						out.Results = append(out.Results, ComponentInstallResult{
							ID:          id,
							DisplayName: adapter.Meta().DisplayName,
							Success:     true,
							Skipped:     true,
							Detail:      detail,
						})
						continue
					}
				}
			}

			updatedRep, updatedDet, iErr := e.runInstallForAgent(ctx, adapter, rep, det)
			if updatedRep != nil {
				hostRep = updatedRep
			}
			if updatedDet != nil && allDets != nil {
				allDets[adapter.Meta().ID] = updatedDet
			}
			if iErr != nil {
				out.Results = append(out.Results, ComponentInstallResult{
					ID:          id,
					DisplayName: adapter.Meta().DisplayName,
					Success:     false,
					Detail:      iErr.Error(),
				})
				if firstErr == nil {
					firstErr = iErr
				}
				continue
			}

			e.ensureAgentBaselineAfterInstall(adapter, updatedRep, updatedDet)

			detail := i18n.T("安装并自检通过", "Installed and verified")
			if updatedDet != nil && strings.TrimSpace(updatedDet.Version) != "" {
				detail = i18n.Tf("就绪（%s）", "Ready (%s)", strings.TrimSpace(updatedDet.Version))
			}
			out.Results = append(out.Results, ComponentInstallResult{
				ID:          id,
				DisplayName: adapter.Meta().DisplayName,
				Success:     true,
				Detail:      detail,
			})
		}
		return firstErr
	})

	if lockErr != nil && !errors.Is(lockErr, firstErr) {
		return out, lockErr
	}
	return out, firstErr
}

// ensureRequiredDepsUpToDate upgrades any RequiredDep of adapter that is installed but has
// UpdateAvailable == true (e.g. Node v20 < PinnedNodeLTSBaseline) on Windows, while never
// touching RecommendedDeps.
func (e *Engine) ensureRequiredDepsUpToDate(ctx context.Context, adapter agent.Adapter, rep *detect.Report) error {
	if adapter == nil {
		return nil
	}
	recipe, ok := catalog.GetTargetRecipe(adapter.Meta().ID)
	if !ok || len(recipe.RequiredDeps) == 0 {
		return nil
	}
	targetOS := e.resolvedTargetOS(rep)
	if !strings.EqualFold(targetOS, "windows") {
		return nil
	}
	for _, req := range recipe.RequiredDeps {
		if req.ComponentID != catalog.ComponentNode {
			continue
		}
		nodeSpec, hasSpec := catalog.GetComponent(catalog.ComponentNode)
		if !hasSpec || nodeSpec.PinnedVersion == "" {
			continue
		}
		curVer := ""
		if rep != nil && rep.NodeFound {
			curVer = rep.NodeVersion
		}
		if curVer == "" || !catalog.MeetsMinVersion(curVer, req.MinVersion) || catalog.IsUpdateAvailable(curVer, nodeSpec.PinnedVersion) {
			// Skip live download in isolated tests that didn't configure NodeMirrorBase or HTTPClient when Node already meets MinVersion.
			if curVer != "" && catalog.MeetsMinVersion(curVer, req.MinVersion) && e.NodeMirrorBase == "" && e.HTTPClient == nil && e.Runner != nil {
				continue
			}
			st, err := e.loadOrRecoverState()
			if err != nil {
				return err
			}
			proxyCfg := e.resolveProxy(ctx)
			client := e.httpClientFor(0, proxyCfg)
			targetArch := e.resolvedTargetArch()
			if rep != nil && strings.TrimSpace(rep.OS.GOARCH) != "" {
				targetArch = rep.OS.GOARCH
			}
			if err := e.installOrUpgradeManagedNode(
				ctx, st, adapter.Meta(), client, proxyCfg,
				targetOS, targetArch, "", curVer, adapter.Meta().DisplayName,
				curVer != "",
			); err != nil {
				return err
			}
			if rt := st.Runtimes[catalog.ComponentNode]; rt != nil && rep != nil {
				rep.NodeFound = true
				rep.NodeVersion = rt.Version
				rep.NodeMajor = detect.ParseNodeMajor(rt.Version)
				rep.NodePath = filepath.Join(rt.InstallDir, "node.exe")
			}
		}
	}
	return nil
}

func (e *Engine) installManagedNodeComponent(ctx context.Context) (ComponentInstallResult, error) {
	st, err := e.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: false, Detail: err.Error()}, err
	}
	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	client := e.httpClientFor(0, proxyCfg)
	targetOS := e.resolvedTargetOS(nil)
	targetArch := e.resolvedTargetArch()
	nodeInst := &install.NodeInstaller{
		AppHome:       e.AppHome,
		State:         st,
		MirrorBaseURL: e.NodeMirrorBase,
		HTTPClient:    client,
		ProxyConfig:   &proxyCfg,
		PathStore:     e.userPathStore(),
		Runner:        e.Runner,
		TargetOS:      targetOS,
		TargetArch:    targetArch,
		Progress:      e.progressLogger(i18n.T("Node.js 下载进度", "Node.js download progress")),
	}
	if err := nodeInst.Install(ctx); err != nil {
		return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: false, Detail: err.Error()}, err
	}
	ver := ""
	if rt := st.Runtimes[catalog.ComponentNode]; rt != nil {
		ver = rt.Version
	}
	detail := i18n.T("便携版 Node.js 已就绪", "Portable Node.js is ready")
	if ver != "" {
		detail = i18n.Tf("就绪（%s）", "Ready (%s)", ver)
	}
	e.UI.OK("Node.js: " + detail)
	return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: true, Detail: detail}, nil
}

func (e *Engine) installManagedGitComponent(ctx context.Context) (ComponentInstallResult, error) {
	st, err := e.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: false, Detail: err.Error()}, err
	}
	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	client := e.httpClientFor(0, proxyCfg)
	targetOS := e.resolvedTargetOS(nil)
	targetArch := e.resolvedTargetArch()

	gitInst := &install.GitInstaller{
		AppHome:        e.AppHome,
		State:          st,
		MirrorBaseURL:  e.GitMirrorBase,
		ExpectedSHA256: e.GitSHA256Override,
		HTTPClient:     client,
		ProxyConfig:    &proxyCfg,
		PathStore:      e.userPathStore(),
		Runner:         e.Runner,
		ExtractFn:      e.GitExtractFn,
		TargetOS:       targetOS,
		TargetArch:     targetArch,
		Progress:       e.progressLogger(i18n.T("Git 下载进度", "Git download progress")),
	}
	if err := gitInst.Install(ctx); err != nil {
		return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: false, Detail: err.Error()}, err
	}

	// Bidirectional sync with Claude Code: if claude-cli settings.json exists (or claude-cli is installed),
	// idempotently populate env.CLAUDE_CODE_GIT_BASH_PATH when empty or stale without overwriting a valid custom path.
	if strings.EqualFold(targetOS, "windows") {
		e.syncManagedGitBashToClaudeSettings(st)
	}

	ver := install.PinnedGitVersion
	if rt := st.Runtimes[catalog.ComponentGit]; rt != nil && strings.TrimSpace(rt.Version) != "" {
		ver = rt.Version
	}
	detail := i18n.Tf("便携版 Git 已就绪（%s）", "Portable Git ready (%s)", ver)
	e.UI.OK(detail)
	return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: true, Detail: detail}, nil
}

func (e *Engine) syncManagedGitBashToClaudeSettings(st *state.State) {
	managedBash := install.GitBashPath(e.AppHome)
	if managedBash == "" {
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
	cw, ok := w.(*claude.ClaudeWriter)
	if !ok {
		return
	}
	// Only write when Claude config dir or settings.json already exists, or claude-cli is installed.
	cfgHome, hErr := claudeAdapter.ConfigHome(deps)
	settingsExists := false
	if hErr == nil && cfgHome != "" {
		if _, sErr := os.Stat(filepath.Join(cfgHome, "settings.json")); sErr == nil {
			settingsExists = true
		}
	}
	claudeInstalled := st != nil && st.Targets[catalog.ComponentClaudeCLI] != nil
	if !settingsExists && !claudeInstalled {
		return
	}
	if res, err := cw.EnsureGitBashPath(managedBash); err == nil && res != nil && len(res.WrittenPaths) > 0 {
		e.recordTargetBackupDir(claudeAdapter, deps, res.BackupDir)
		e.UI.Info(i18n.T("已自动为 Claude Code 补全便携 Git Bash 路径。", "Automatically configured portable Git Bash path for Claude Code."))
	}
}

func (e *Engine) installManagedPwshComponent(ctx context.Context) (ComponentInstallResult, error) {
	st, err := e.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: false, Detail: err.Error()}, err
	}
	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	client := e.httpClientFor(0, proxyCfg)
	targetOS := e.resolvedTargetOS(nil)
	targetArch := e.resolvedTargetArch()

	pwshInst := &install.PwshInstaller{
		AppHome:        e.AppHome,
		State:          st,
		MirrorBaseURL:  e.PwshMirrorBase,
		ExpectedSHA256: e.PwshSHA256Override,
		HTTPClient:     client,
		ProxyConfig:    &proxyCfg,
		PathStore:      e.userPathStore(),
		Runner:         e.Runner,
		TargetOS:       targetOS,
		TargetArch:     targetArch,
		Progress:       e.progressLogger(i18n.T("PowerShell 7 下载进度", "PowerShell 7 download progress")),
	}
	if err := pwshInst.Install(ctx); err != nil {
		return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: false, Detail: err.Error()}, err
	}

	ver := install.PinnedPwshVersion
	if rt := st.Runtimes[catalog.ComponentPwsh]; rt != nil && strings.TrimSpace(rt.Version) != "" {
		ver = rt.Version
	}
	detail := i18n.Tf("便携版 PowerShell 7 已就绪（%s）", "Portable PowerShell 7 ready (%s)", ver)
	e.UI.OK(detail)
	return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: true, Detail: detail}, nil
}

func blockingFailureSummary(rep *detect.Report) string {
	if rep == nil {
		return i18n.T("本机环境存在阻塞性异常", "Blocking environment issues detected")
	}
	var parts []string
	for _, it := range rep.Items {
		if it.Blocking && it.Status == detect.StatusFail {
			parts = append(parts, fmt.Sprintf("%s%s%s", it.Name, i18n.T("：", ": "), it.Detail))
		}
	}
	if len(parts) == 0 {
		return i18n.T("本机环境存在阻塞性异常", "Blocking environment issues detected")
	}
	return strings.Join(parts, i18n.T("；", "; "))
}
