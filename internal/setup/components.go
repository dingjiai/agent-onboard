package setup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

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

// RunInstallTarget installs or updates a first-class Target together with its RequiredDeps.
func (r *Runner) RunInstallTarget(ctx context.Context, targetID string) (*InstallComponentsResult, error) {
	return r.runInstallComponentsWithPolicy(ctx, []string{targetID}, npmInstallPolicy{
		manageNodeDep: true, upgradeManagedNode: true,
	})
}

// RunInstallSingleComponent installs or updates a single component without auto-installing Node.js for CLIs.
func (r *Runner) RunInstallSingleComponent(ctx context.Context, componentID string) (*InstallComponentsResult, error) {
	return r.runInstallComponentsWithPolicy(ctx, []string{componentID}, npmInstallPolicy{})
}

func (r *Runner) RunInstallWithDependencies(ctx context.Context, componentID string) (*InstallComponentsResult, error) {
	return r.runInstallComponentsWithPolicy(ctx, []string{componentID}, npmInstallPolicy{
		manageNodeDep: true,
	})
}

func (r *Runner) RunInstallExternalTakeover(ctx context.Context, componentID, location, version string) (*InstallComponentsResult, error) {
	spec, ok := catalog.GetComponent(componentID)
	if !ok || spec.Driver != catalog.DriverNpm {
		return &InstallComponentsResult{}, &ui.UserError{
			Title: i18n.T("该组件不支持另装并切换", "This component does not support install-and-switch"),
			Cause: i18n.T("只能对外部安装的 npm 助手使用此操作。", "This operation is only available for externally installed npm assistants."),
		}
	}
	return r.runInstallComponentsWithPolicy(ctx, []string{componentID}, npmInstallPolicy{
		takeover: &ComponentProbe{Location: location, Version: version},
	})
}

// RunInstallComponentVersion installs a specific historical version for a supported npm CLI
// component without auto-mutating Node.js.
func (r *Runner) RunInstallComponentVersion(ctx context.Context, componentID, targetVersion string, takeover *ComponentProbe) (*InstallComponentsResult, error) {
	cleanVer, err := validateVersionTarget(componentID, targetVersion)
	if err != nil {
		return &InstallComponentsResult{}, err
	}
	return r.runInstallComponentsWithPolicy(ctx, []string{catalog.ResolveAlias(componentID)}, npmInstallPolicy{
		targetVersion: cleanVer,
		takeover:      takeover,
	})
}

// RunInstallComponents installs or updates the selected component IDs under one instance lock.
func (r *Runner) RunInstallComponents(ctx context.Context, componentIDs []string) (*InstallComponentsResult, error) {
	return r.runInstallComponentsWithPolicy(ctx, componentIDs, npmInstallPolicy{})
}

func (r *Runner) runInstallComponentsWithPolicy(ctx context.Context, componentIDs []string, policy npmInstallPolicy) (*InstallComponentsResult, error) {
	if len(componentIDs) == 0 {
		return &InstallComponentsResult{}, &ui.UserError{Title: i18n.T("未选择任何要安装的组件", "No components selected"), Cause: i18n.T("请至少勾选一个组件后再开始安装。", "Select at least one component before installing.")}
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
		return &InstallComponentsResult{}, &ui.UserError{Title: i18n.T("未选择任何有效组件", "No valid components selected"), Cause: i18n.T("请至少勾选一个有效组件。", "Select at least one valid component.")}
	}

	out := &InstallComponentsResult{}
	var firstErr error

	lockErr := r.withLock(func() error {
		var hostRep *detect.Report
		var allDets map[string]*agent.DetectResult

		ensurePreflight := func(targetID string) (*detect.Report, *agent.DetectResult, error) {
			if hostRep == nil || allDets[targetID] == nil {
				if r.PreflightFn == nil {
					return nil, nil, errors.New("preflight callback not configured")
				}
				rep, dets, err := r.PreflightFn(ctx, targetID, false)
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
				if allDets == nil {
					allDets = dets
				} else {
					for id, det := range dets {
						allDets[id] = det
					}
				}
			}
			return hostRep, allDets[targetID], nil
		}

		for _, id := range ordered {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			res, updatedRep, updatedDet, err := r.installComponentLocked(ctx, id, policy, ensurePreflight)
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

func (r *Runner) installComponentLocked(
	ctx context.Context,
	id string,
	policy npmInstallPolicy,
	ensurePreflight func(targetID string) (*detect.Report, *agent.DetectResult, error),
) (ComponentInstallResult, *detect.Report, *agent.DetectResult, error) {
	if spec, ok := catalog.GetComponent(id); ok {
		switch spec.EffectiveDriver(r.targetOS(nil)) {
		case catalog.DriverMSStore:
			res, err := r.installStoreAppComponent(ctx, id)
			return res, nil, nil, err
		case catalog.DriverMacApp:
			res, err := r.installMacAppComponent(ctx, id)
			return res, nil, nil, err
		case catalog.DriverPortableGit:
			res, err := r.installManagedGitLocked(ctx)
			return res, nil, nil, err
		case catalog.DriverPortableZip:
			if id == catalog.ComponentPwsh {
				res, err := r.installManagedPwshLocked(ctx)
				return res, nil, nil, err
			}
			res, err := r.installStandaloneNodeLocked(ctx)
			return res, nil, nil, err
		case catalog.DriverAntigravity:
			res, err := r.installAntigravityCLILocked(ctx)
			return res, nil, nil, err
		}
	}

	adapter, err := r.lookupAgent(id)
	if err != nil {
		return ComponentInstallResult{ID: id, DisplayName: id, Success: false, Detail: i18n.T("不支持的组件标识", "Unsupported component ID")}, nil, nil, err
	}

	rep, det, dErr := ensurePreflight(adapter.Meta().ID)
	if dErr != nil {
		return ComponentInstallResult{ID: id, DisplayName: adapter.Meta().DisplayName, Success: false, Detail: dErr.Error()}, nil, nil, dErr
	}

	updatedRep, updatedDet, detail, skipped, iErr := r.installNpmTargetLocked(ctx, adapter, rep, det, policy)
	if iErr != nil {
		return ComponentInstallResult{ID: id, DisplayName: adapter.Meta().DisplayName, Success: false, Detail: iErr.Error()}, updatedRep, updatedDet, iErr
	}
	return ComponentInstallResult{ID: id, DisplayName: adapter.Meta().DisplayName, Success: true, Skipped: skipped, Detail: detail}, updatedRep, updatedDet, nil
}

func (r *Runner) installStandaloneNodeLocked(ctx context.Context) (ComponentInstallResult, error) {
	st, err := r.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: false, Detail: err.Error()}, err
	}
	node, err := r.probeNodeForInstall(ctx, nil)
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Detail: err.Error()}, err
	}
	proxyCfg := r.resolveProxy(ctx)
	r.emitProxy(proxyCfg)
	client, closeClient := r.scopedHTTPClient(0, proxyCfg)
	defer closeClient()
	targetOS, targetArch := r.targetOS(nil), r.targetArch()
	expectedNode := install.NodeBinaryPath(install.RuntimeDir(r.AppHome, catalog.ComponentNode), targetOS)
	if _, parsedOK := catalog.ParseVersion(node.Version); node.Installed && node.Managed && fsutil.SamePath(expectedNode, node.Location) && parsedOK {
		if nodeSpec, ok := catalog.GetComponent(catalog.ComponentNode); ok {
			checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			targetVer, checkErr := install.FetchLatestNodeLTSVersion(checkCtx, client, r.NodeMirrorBase, nodeSpec.Mirrors, targetOS, targetArch)
			cancel()
			if ctx.Err() != nil {
				return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: false, Detail: ctx.Err().Error()}, ctx.Err()
			}
			if checkErr == nil && targetVer != "" && !catalog.IsUpdateAvailable(node.Version, targetVer) {
				ver := catalog.NormalizeVersion(node.Version)
				managedDir := install.RuntimeDir(r.AppHome, catalog.ComponentNode)
				if err := install.FinalizeManagedNode(r.AppHome, managedDir, targetOS, "v"+ver, st, r.userPathStore()); err != nil {
					return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: false, Detail: err.Error()}, err
				}
				r.warnNodeShadowing(install.NodeBinDir(managedDir, targetOS), r.machinePathStore(), r.userPathStore())
				detail := i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
				r.UI.OK("Node.js: " + detail)
				return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: true, Skipped: true, Detail: detail}, nil
			}
		}
	}
	if err := r.ensureManagedNodeLocked(ctx, st, node, managedNodeReq{
		client: client, proxyCfg: proxyCfg,
		targetOS: targetOS, targetArch: targetArch,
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
	r.UI.OK("Node.js: " + detail)
	return ComponentInstallResult{ID: catalog.ComponentNode, DisplayName: "Node.js", Success: true, Detail: detail}, nil
}

func externalInPlaceUpdateErr(displayName string) error {
	return &ui.UserError{
		Title: i18n.Tf("无法原地更新这份 %s", "Cannot update this %s installation in place", displayName),
		Cause: i18n.Tf("请通过原安装方式更新 %s。", "Update %s using its original installation method.", displayName),
	}
}

func (r *Runner) installAntigravityCLILocked(ctx context.Context) (ComponentInstallResult, error) {
	st, err := r.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentAntigravityCLI, DisplayName: "Antigravity CLI", Success: false, Detail: err.Error()}, err
	}
	var beforePr ComponentProbe
	if r.ProbeComponentFn != nil {
		beforePr = r.ProbeComponentFn(ctx, catalog.ComponentAntigravityCLI)
		if beforePr.Installed && !beforePr.Managed {
			err := externalInPlaceUpdateErr("Antigravity CLI")
			return ComponentInstallResult{ID: catalog.ComponentAntigravityCLI, DisplayName: "Antigravity CLI", Success: false, Detail: err.Error()}, err
		}
	}
	proxyCfg := r.resolveProxy(ctx)
	r.emitProxy(proxyCfg)
	dlClient, closeClient := r.scopedHTTPClient(0, proxyCfg)
	defer closeClient()
	isMusl := install.DetectLinuxMusl()
	if beforePr.Installed {
		checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		m, mErr := install.FetchAntigravityManifest(checkCtx, dlClient, "", r.targetOS(nil), r.targetArch(), isMusl)
		cancel()
		if mErr == nil && m != nil && !catalog.IsUpdateAvailable(beforePr.Version, m.Version) {
			managedDir, fErr := install.FinalizeManagedAntigravityCLI(r.AppHome, st, r.userPathStore())
			if fErr != nil {
				return ComponentInstallResult{ID: catalog.ComponentAntigravityCLI, DisplayName: "Antigravity CLI", Success: false, Detail: fErr.Error()}, fErr
			}
			r.warnBinaryShadowing("agy", managedDir, r.machinePathStore(), r.userPathStore())
			ver := catalog.NormalizeVersion(beforePr.Version)
			detail := i18n.T("已是最新版本", "Already up to date")
			if ver != "" {
				detail = i18n.Tf("已是最新版本（%s）", "Already up to date (%s)", ver)
			}
			r.UI.OK("Antigravity CLI: " + detail)
			return ComponentInstallResult{ID: catalog.ComponentAntigravityCLI, DisplayName: "Antigravity CLI", Success: true, Skipped: true, Detail: detail}, nil
		}
	}
	r.UI.Info(i18n.T("正在下载并校验 Antigravity CLI (agy)...", "Downloading and verifying Antigravity CLI (agy)..."))
	res, err := install.InstallAntigravityCLI(ctx, st, install.AntigravityInstallOptions{
		AppHome:    r.AppHome,
		TargetOS:   r.targetOS(nil),
		TargetArch: r.targetArch(),
		IsMusl:     isMusl,
		HTTPClient: dlClient,
		PathStore:  r.userPathStore(),
		StatusLog:  r.UI.Info,
		Progress: r.progressLoggerWithSlowHint(
			i18n.T("Antigravity CLI 下载进度", "Antigravity CLI download progress"),
			i18n.T("当前下载速度较慢，如需加速可检查网络或开启代理/VPN 后重试。", "Download is slow; check your network or enable a proxy/VPN and retry for faster speeds."),
		),
	})
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentAntigravityCLI, DisplayName: "Antigravity CLI", Success: false, Detail: err.Error()}, err
	}
	r.warnBinaryShadowing("agy", res.InstallDir, r.machinePathStore(), r.userPathStore())
	detail := i18n.Tf("就绪（%s）", "Ready (%s)", res.Version)
	r.UI.OK("Antigravity CLI: " + detail)
	return ComponentInstallResult{ID: catalog.ComponentAntigravityCLI, DisplayName: "Antigravity CLI", Success: true, Detail: detail}, nil
}

func (r *Runner) installManagedGitLocked(ctx context.Context) (ComponentInstallResult, error) {
	st, err := r.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: false, Detail: err.Error()}, err
	}
	if r.ProbeComponentFn != nil {
		pr := r.ProbeComponentFn(ctx, catalog.ComponentGit)
		if pr.Installed && !pr.Managed {
			err := externalInPlaceUpdateErr("Git")
			return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: false, Detail: err.Error()}, err
		}
		if pr.Installed && pr.Managed &&
			catalog.NormalizeVersion(pr.Version) == catalog.NormalizeVersion(catalog.PinnedGitVersion) {
			ver, gitDir, cmdDir := catalog.NormalizeVersion(pr.Version), install.RuntimeDir(r.AppHome, catalog.ComponentGit), install.GitCmdDir(r.AppHome)
			if err := install.ReconcileManagedRuntime(r.AppHome, catalog.ComponentGit, state.InstallKindPortableGit, i18n.T("便携版 Git", "Portable Git"), gitDir, cmdDir, ver, st, r.userPathStore()); err != nil {
				return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: false, Detail: err.Error()}, err
			}
			detail := i18n.Tf("便携版 Git 已是最新版本（%s）", "Portable Git is already up to date (%s)", ver)
			r.warnBinaryShadowing("git", cmdDir, r.MachinePathStore, r.userPathStore())
			r.UI.OK(detail)
			return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: true, Skipped: true, Detail: detail}, nil
		}
	}
	proxyCfg := r.resolveProxy(ctx)
	r.emitProxy(proxyCfg)
	gitClient, closeGitClient := r.scopedHTTPClient(0, proxyCfg)
	defer closeGitClient()
	gitInst := &install.GitInstaller{
		AppHome: r.AppHome, State: st, MirrorBaseURL: r.GitMirrorBase, ExpectedSHA256: r.GitSHA256Override,
		HTTPClient: gitClient, ProxyConfig: &proxyCfg, PathStore: r.userPathStore(),
		Runner: r.CmdRunner, ExtractFn: r.GitExtractFn, TargetOS: r.targetOS(nil), TargetArch: r.targetArch(),
		Progress: r.progressLogger(i18n.T("Git 下载进度", "Git download progress")),
	}
	if err := gitInst.Install(ctx); err != nil {
		return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: false, Detail: err.Error()}, err
	}
	r.warnBinaryShadowing("git", install.GitCmdDir(r.AppHome), r.MachinePathStore, r.userPathStore())
	ver := catalog.PinnedGitVersion
	if rt := st.Runtimes[catalog.ComponentGit]; rt != nil && strings.TrimSpace(rt.Version) != "" {
		ver = rt.Version
	}
	detail := i18n.Tf("便携版 Git 已就绪（%s）", "Portable Git ready (%s)", ver)
	r.UI.OK(detail)
	return ComponentInstallResult{ID: catalog.ComponentGit, DisplayName: "Git", Success: true, Detail: detail}, nil
}

func (r *Runner) installManagedPwshLocked(ctx context.Context) (ComponentInstallResult, error) {
	st, err := r.loadOrRecoverState()
	if err != nil {
		return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: false, Detail: err.Error()}, err
	}
	if r.ProbeComponentFn != nil {
		pr := r.ProbeComponentFn(ctx, catalog.ComponentPwsh)
		if pr.Installed && !pr.Managed {
			err := externalInPlaceUpdateErr("PowerShell 7")
			return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: false, Detail: err.Error()}, err
		}
		if pr.Installed && pr.Managed &&
			catalog.NormalizeVersion(pr.Version) == catalog.NormalizeVersion(install.PinnedPwshVersion) {
			ver, pwshDir := catalog.NormalizeVersion(pr.Version), install.RuntimeDir(r.AppHome, catalog.ComponentPwsh)
			if err := install.ReconcileManagedRuntime(r.AppHome, catalog.ComponentPwsh, state.InstallKindPortableZip, "PowerShell 7", pwshDir, pwshDir, ver, st, r.userPathStore()); err != nil {
				return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: false, Detail: err.Error()}, err
			}
			detail := i18n.Tf("便携版 PowerShell 7 已是最新版本（%s）", "Portable PowerShell 7 is already up to date (%s)", ver)
			r.warnBinaryShadowing("pwsh", pwshDir, r.MachinePathStore, r.userPathStore())
			r.UI.OK(detail)
			return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: true, Skipped: true, Detail: detail}, nil
		}
	}
	proxyCfg := r.resolveProxy(ctx)
	r.emitProxy(proxyCfg)
	pwshClient, closePwshClient := r.scopedHTTPClient(0, proxyCfg)
	defer closePwshClient()
	pwshInst := &install.PwshInstaller{
		AppHome: r.AppHome, State: st, MirrorBaseURL: r.PwshMirrorBase, ExpectedSHA256: r.PwshSHA256Override,
		HTTPClient: pwshClient, ProxyConfig: &proxyCfg, PathStore: r.userPathStore(),
		Runner: r.CmdRunner, TargetOS: r.targetOS(nil), TargetArch: r.targetArch(),
		Progress: r.progressLogger(i18n.T("PowerShell 7 下载进度", "PowerShell 7 download progress")),
	}
	if err := pwshInst.Install(ctx); err != nil {
		return ComponentInstallResult{ID: catalog.ComponentPwsh, DisplayName: "PowerShell 7", Success: false, Detail: err.Error()}, err
	}
	r.warnBinaryShadowing("pwsh", install.RuntimeDir(r.AppHome, "pwsh"), r.MachinePathStore, r.userPathStore())
	ver := install.PinnedPwshVersion
	if rt := st.Runtimes[catalog.ComponentPwsh]; rt != nil && strings.TrimSpace(rt.Version) != "" {
		ver = rt.Version
	}
	detail := i18n.Tf("便携版 PowerShell 7 已就绪（%s）", "Portable PowerShell 7 ready (%s)", ver)
	r.UI.OK(detail)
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
