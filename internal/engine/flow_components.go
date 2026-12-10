package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

const ComponentIDCodexApp = "codex-app"

// InstallComponentInfo describes a user-selectable installable component (CLI or desktop app).
type InstallComponentInfo struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"` // "cli" or "app"
	AgentID      string `json:"agent_id"`
	DisplayName  string `json:"display_name"`
	Description  string `json:"description"`
	Installed    bool   `json:"installed"`
	Version      string `json:"version,omitempty"`
	Location     string `json:"location,omitempty"`
	RequiresNode bool   `json:"requires_node"`
}

// ComponentInstallResult records the outcome of installing a single selected component.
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

func detectCompanionForAdapter(ctx context.Context, a agent.Adapter) (bool, string) {
	if d, ok := a.(agent.CompanionDetector); ok && d != nil {
		return d.DetectCompanion(ctx)
	}
	return false, ""
}

func (e *Engine) lookupCompanion(id string) (agent.Adapter, *agent.CompanionMeta, bool) {
	a, ok := e.registry().FindByCompanionID(id)
	if !ok || a == nil {
		return nil, nil, false
	}
	comp := a.Meta().Companion
	if comp == nil {
		return nil, nil, false
	}
	return a, comp, true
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

func appendAgentComponents(
	dst []InstallComponentInfo,
	meta agent.Meta,
	installed bool,
	version, binPath string,
	compFound bool,
	compPath string,
) []InstallComponentInfo {
	dst = append(dst, InstallComponentInfo{
		ID:           meta.ID,
		Kind:         "cli",
		AgentID:      meta.ID,
		DisplayName:  meta.DisplayName,
		Description:  meta.ShortDesc,
		Installed:    installed,
		Version:      version,
		Location:     binPath,
		RequiresNode: meta.MinNodeMajor > 0,
	})
	if comp := meta.Companion; comp != nil {
		dst = append(dst, InstallComponentInfo{
			ID:           comp.ID,
			Kind:         "app",
			AgentID:      meta.ID,
			DisplayName:  comp.DisplayName,
			Description:  comp.Description,
			Installed:    compFound,
			Location:     compPath,
			RequiresNode: false,
		})
	}
	return dst
}

// ListInstallableComponents returns the ordered list of selectable components
// (CLI adapters and companion desktop apps like Codex App) along with read-only status.
func (e *Engine) ListInstallableComponents(ctx context.Context) []InstallComponentInfo {
	_ = e.ensureDefaults()
	var list []InstallComponentInfo
	for _, a := range e.registry().List() {
		meta := a.Meta()
		binPath, ver, ok := e.probeAgentBinary(ctx, a)
		var compFound bool
		var compLoc string
		if meta.Companion != nil {
			compFound, compLoc = detectCompanionForAdapter(ctx, a)
		}
		list = appendAgentComponents(list, meta, ok, ver, binPath, compFound, compLoc)
	}
	return list
}

// RunInstallComponents installs only the user-selected component IDs under a single
// instance lock. Portable Node.js is provisioned only when a selected CLI requires it.
func (e *Engine) RunInstallComponents(ctx context.Context, componentIDs []string) (*InstallComponentsResult, error) {
	if len(componentIDs) == 0 {
		return &InstallComponentsResult{}, &ui.UserError{
			Title: i18n.T("未选择任何要安装的组件", "No components selected"),
			Cause: i18n.T("请至少勾选一个组件后再开始安装。", "Select at least one component before installing."),
		}
	}

	// Normalize & deduplicate requested IDs preserving user order.
	seen := map[string]struct{}{}
	var ordered []string
	for _, raw := range componentIDs {
		id := strings.ToLower(strings.TrimSpace(raw))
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

		ensureDoctor := func(agentID string) (*detect.Report, *agent.DetectResult, error) {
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
			return hostRep, allDets[agentID], nil
		}

		for _, id := range ordered {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if id == ComponentIDCodexApp {
				res, err := e.installCodexAppComponent(ctx)
				out.Results = append(out.Results, res)
				if err != nil && firstErr == nil {
					firstErr = err
				}
				continue
			}

			adapter, err := e.lookupAgent(id)
			if err != nil {
				res := ComponentInstallResult{
					ID:          id,
					DisplayName: id,
					Success:     false,
					Detail:      i18n.T("不支持的组件标识", "Unsupported component ID"),
				}
				out.Results = append(out.Results, res)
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

			// If the user explicitly selected an already-installed managed npm CLI,
			// attempt an incremental hot-update before falling back to idempotent reconciliation.
			if det != nil && det.Installed && !det.NeedsInstall && strings.TrimSpace(adapter.Meta().NpmPackage) != "" {
				if managedDir := e.managedInstallDirForAdapter(adapter); managedDir != "" && fsutil.IsSameOrDescendant(managedDir, det.BinaryPath) {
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
					missingCompanion := strings.EqualFold(e.resolvedTargetOS(rep), "windows") && adapter.Meta().NeedsGitBash && !det.CompanionFound
					missingNode := adapter.Meta().MinNodeMajor > 0 && (!rep.NodeFound || rep.NodeMajor < adapter.Meta().MinNodeMajor)
					if item.Updated {
						det.Version = item.RemoteVersion
						if !missingCompanion && !missingNode {
							e.ensureAgentBaselineAfterInstall(adapter, rep, det)
							out.Results = append(out.Results, ComponentInstallResult{
								ID:          id,
								DisplayName: adapter.Meta().DisplayName,
								Success:     true,
								Detail:      i18n.T("已增量更新至 ", "Updated to ") + item.RemoteVersion,
							})
							continue
						}
					}
					if !item.Available && item.Error == nil && !missingCompanion && !missingNode {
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

// installCodexAppComponent invokes the pluggable Codex App installer (implemented in
// Phase 3 with the 4-tier cascading Microsoft Store CDN / winget / OpenAI / Store pipeline).
func (e *Engine) installCodexAppComponent(ctx context.Context) (ComponentInstallResult, error) {
	displayName := i18n.T("Codex App（桌面端）", "Codex App (Desktop)")
	if a, comp, ok := e.lookupCompanion(ComponentIDCodexApp); ok {
		if comp.DisplayName != "" {
			displayName = comp.DisplayName
		}
		if found, loc := detectCompanionForAdapter(ctx, a); found {
			e.UI.OK(i18n.Tf("本机已安装 %s：%s", "%s is already installed: %s", displayName, loc))
			return ComponentInstallResult{
				ID:          ComponentIDCodexApp,
				DisplayName: displayName,
				Success:     true,
				Skipped:     true,
				Detail:      i18n.Tf("已安装（%s）", "Installed (%s)", loc),
			}, nil
		}
	}

	if e.CodexAppInstallerFn != nil {
		channel, detail, err := e.CodexAppInstallerFn(ctx)
		if err != nil {
			return ComponentInstallResult{
				ID:          ComponentIDCodexApp,
				DisplayName: displayName,
				Success:     false,
				Channel:     channel,
				Detail:      err.Error(),
			}, err
		}
		if !strings.EqualFold(strings.TrimSpace(channel), "store-launch") {
			e.recordManagedCodexApp(ctx, channel)
		}
		return ComponentInstallResult{
			ID:          ComponentIDCodexApp,
			DisplayName: displayName,
			Success:     true,
			Channel:     channel,
			Detail:      detail,
		}, nil
	}

	return e.runDefaultCodexAppInstaller(ctx)
}
