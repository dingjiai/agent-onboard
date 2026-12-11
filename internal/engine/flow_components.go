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
			RequiresNode: targetRequiredNodeMinVersion(meta.ID) != "",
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

// RunInstallTarget installs or updates a first-class Target together with ALL of its
// RequiredDeps (including upgrading outdated RequiredDeps), while NEVER touching RecommendedDeps.
func (e *Engine) RunInstallTarget(ctx context.Context, targetID string) (*InstallComponentsResult, error) {
	return e.runInstallComponentsWithPolicy(ctx, []string{catalog.ResolveAlias(targetID)}, true)
}

// RunInstallSingleComponent installs or updates a single GlobalCatalog component under the engine lock.
// For npm CLIs, it NEVER installs or upgrades Node.js automatically; if local Node.js is missing or
// incompatible, it returns a clear UserError directing the user to install/upgrade Node.js first.
func (e *Engine) RunInstallSingleComponent(ctx context.Context, componentID string) (*InstallComponentsResult, error) {
	return e.runInstallComponentsWithPolicy(ctx, []string{catalog.ResolveAlias(componentID)}, false)
}

// RunInstallComponents installs or updates the selected component IDs via the single
// GlobalCatalog-driven installComponentLocked pipeline under one instance lock.
func (e *Engine) RunInstallComponents(ctx context.Context, componentIDs []string) (*InstallComponentsResult, error) {
	return e.runInstallComponentsWithPolicy(ctx, componentIDs, true)
}

func (e *Engine) runInstallComponentsWithPolicy(ctx context.Context, componentIDs []string, manageNodeDep bool) (*InstallComponentsResult, error) {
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
			res, updatedRep, updatedDet, err := e.installComponentLocked(ctx, id, manageNodeDep, ensureDoctor)
			if updatedRep != nil {
				hostRep = updatedRep
			}
			if updatedDet != nil && allDets != nil {
				allDets[id] = updatedDet
			}
			out.Results = append(out.Results, res)
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr
	})

	if lockErr != nil && !errors.Is(lockErr, firstErr) {
		return out, lockErr
	}
	return out, firstErr
}

// installComponentLocked is the single catalog-driven dispatcher for installing or updating
// any component (MSStore app, portable zip runtime, portable Git, or npm/adapter target).
func (e *Engine) installComponentLocked(
	ctx context.Context,
	id string,
	manageNodeDep bool,
	ensureDoctor func(targetID string) (*detect.Report, *agent.DetectResult, error),
) (ComponentInstallResult, *detect.Report, *agent.DetectResult, error) {
	if spec, ok := catalog.GetComponent(id); ok {
		switch spec.Driver {
		case catalog.DriverMSStore:
			res, err := e.installStoreAppComponent(ctx, id)
			return res, nil, nil, err
		case catalog.DriverPortableGit:
			res, err := e.installManagedGitLocked(ctx)
			return res, nil, nil, err
		case catalog.DriverPortableZip:
			if id == catalog.ComponentPwsh {
				res, err := e.installManagedPwshLocked(ctx)
				return res, nil, nil, err
			}
			res, err := e.installStandaloneNodeLocked(ctx)
			return res, nil, nil, err
		}
	}

	adapter, err := e.lookupAgent(id)
	if err != nil {
		return ComponentInstallResult{
			ID:          id,
			DisplayName: id,
			Success:     false,
			Detail:      i18n.T("不支持的组件标识", "Unsupported component ID"),
		}, nil, nil, err
	}

	rep, det, dErr := ensureDoctor(adapter.Meta().ID)
	if dErr != nil {
		return ComponentInstallResult{
			ID:          id,
			DisplayName: adapter.Meta().DisplayName,
			Success:     false,
			Detail:      dErr.Error(),
		}, nil, nil, dErr
	}

	updatedRep, updatedDet, detail, skipped, iErr := e.installNpmTargetLocked(ctx, adapter, rep, det, npmInstallPolicy{
		allowHotUpdate: true,
		manageNodeDep:  manageNodeDep,
	})
	if iErr != nil {
		return ComponentInstallResult{
			ID:          id,
			DisplayName: adapter.Meta().DisplayName,
			Success:     false,
			Detail:      iErr.Error(),
		}, updatedRep, updatedDet, iErr
	}

	e.ensureAgentBaselineAfterInstall(adapter, updatedRep, updatedDet)
	return ComponentInstallResult{
		ID:          id,
		DisplayName: adapter.Meta().DisplayName,
		Success:     true,
		Skipped:     skipped,
		Detail:      detail,
	}, updatedRep, updatedDet, nil
}

func (e *Engine) installStandaloneNodeLocked(ctx context.Context) (ComponentInstallResult, error) {
	st, err := e.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: false, Detail: err.Error()}, err
	}
	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	if err := e.ensureManagedNodeLocked(ctx, st, managedNodeReq{
		client:     e.httpClientFor(0, proxyCfg),
		proxyCfg:   proxyCfg,
		targetOS:   e.resolvedTargetOS(nil),
		targetArch: e.resolvedTargetArch(),
		label:      "Node.js",
	}); err != nil {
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

func (e *Engine) installManagedGitLocked(ctx context.Context) (ComponentInstallResult, error) {
	st, err := e.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: false, Detail: err.Error()}, err
	}
	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)
	targetOS := e.resolvedTargetOS(nil)

	gitInst := &install.GitInstaller{
		AppHome:        e.AppHome,
		State:          st,
		MirrorBaseURL:  e.GitMirrorBase,
		ExpectedSHA256: e.GitSHA256Override,
		HTTPClient:     e.httpClientFor(0, proxyCfg),
		ProxyConfig:    &proxyCfg,
		PathStore:      e.userPathStore(),
		Runner:         e.Runner,
		ExtractFn:      e.GitExtractFn,
		TargetOS:       targetOS,
		TargetArch:     e.resolvedTargetArch(),
		Progress:       e.progressLogger(i18n.T("Git 下载进度", "Git download progress")),
	}
	if err := gitInst.Install(ctx); err != nil {
		return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: false, Detail: err.Error()}, err
	}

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
	cfgHome, hErr := claudeAdapter.ConfigHome(deps)
	settingsExists := false
	if hErr == nil && cfgHome != "" {
		if _, sErr := os.Stat(filepath.Join(cfgHome, "settings.json")); sErr == nil {
			settingsExists = true
		}
	}
	if !settingsExists && (st == nil || st.Targets[catalog.ComponentClaudeCLI] == nil) {
		return
	}
	if res, err := cw.EnsureGitBashPath(managedBash); err == nil && res != nil && len(res.WrittenPaths) > 0 {
		e.recordTargetBackupDir(claudeAdapter, deps, res.BackupDir)
		e.UI.Info(i18n.T("已自动为 Claude Code 补全便携 Git Bash 路径。", "Automatically configured portable Git Bash path for Claude Code."))
	}
}

func (e *Engine) installManagedPwshLocked(ctx context.Context) (ComponentInstallResult, error) {
	st, err := e.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: false, Detail: err.Error()}, err
	}
	proxyCfg := e.resolveProxy(ctx)
	e.emitProxyNoticeOnce(proxyCfg)

	pwshInst := &install.PwshInstaller{
		AppHome:        e.AppHome,
		State:          st,
		MirrorBaseURL:  e.PwshMirrorBase,
		ExpectedSHA256: e.PwshSHA256Override,
		HTTPClient:     e.httpClientFor(0, proxyCfg),
		ProxyConfig:    &proxyCfg,
		PathStore:      e.userPathStore(),
		Runner:         e.Runner,
		TargetOS:       e.resolvedTargetOS(nil),
		TargetArch:     e.resolvedTargetArch(),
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
