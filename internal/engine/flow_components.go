package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/agents/codex"
	"github.com/dingjiai/agent-onboard/internal/detect"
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

func (e *Engine) codexAppDetectFn() func(context.Context) (bool, string) {
	if a, ok := e.registry().Get(codex.AgentID); ok && a != nil {
		if ca, ok := a.(*codex.Adapter); ok && ca != nil && ca.DetectAppFn != nil {
			return ca.DetectAppFn
		}
	}
	return codex.DetectCodexApp
}

// ListInstallableComponents returns the ordered list of selectable components
// (CLI adapters and companion desktop apps like Codex App) along with read-only status.
func (e *Engine) ListInstallableComponents(ctx context.Context) []InstallComponentInfo {
	_ = e.ensureDefaults()
	lookFn := detect.LookTool
	if e.DetectOpts != nil && e.DetectOpts.LookToolFn != nil {
		lookFn = e.DetectOpts.LookToolFn
	}
	detectAppFn := e.codexAppDetectFn()

	var list []InstallComponentInfo
	for _, a := range e.registry().List() {
		meta := a.Meta()
		var extraDirs []string
		if dir := e.managedInstallDirForAdapter(a); dir != "" {
			extraDirs = append(extraDirs, dir, filepath.Join(dir, "bin"))
		}
		binPath, ver, ok := lookFn(ctx, meta.BinaryName, extraDirs, "--version")
		list = append(list, InstallComponentInfo{
			ID:           meta.ID,
			Kind:         "cli",
			AgentID:      meta.ID,
			DisplayName:  meta.DisplayName,
			Description:  meta.ShortDesc,
			Installed:    ok,
			Version:      ver,
			Location:     binPath,
			RequiresNode: meta.MinNodeMajor > 0,
		})

		if meta.ID == codex.AgentID {
			appFound, appLoc := detectAppFn(ctx)
			list = append(list, InstallComponentInfo{
				ID:           ComponentIDCodexApp,
				Kind:         "app",
				AgentID:      codex.AgentID,
				DisplayName:  "Codex App（桌面端）",
				Description:  "OpenAI 官方图形界面桌面端，与 Codex CLI 共用 ~/.codex 配置",
				Installed:    appFound,
				Location:     appLoc,
				RequiresNode: false,
			})
		}
	}
	return list
}

// RunInstallComponents installs only the user-selected component IDs under a single
// instance lock. Portable Node.js is provisioned only when a selected CLI requires it.
func (e *Engine) RunInstallComponents(ctx context.Context, componentIDs []string) (*InstallComponentsResult, error) {
	if len(componentIDs) == 0 {
		return &InstallComponentsResult{}, &ui.UserError{
			Title: "未选择任何要安装的组件",
			Cause: "请至少勾选一个组件后再开始安装。",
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
			Title: "未选择任何有效组件",
			Cause: "请至少勾选一个有效组件。",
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
					Detail:      "不支持的组件标识",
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

			detail := "安装并自检通过"
			if updatedDet != nil && strings.TrimSpace(updatedDet.Version) != "" {
				detail = "就绪（" + strings.TrimSpace(updatedDet.Version) + "）"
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

// installCodexAppComponent invokes the pluggable Codex App installer (implemented in
// Phase 3 with the 4-tier cascading Microsoft Store CDN / winget / OpenAI / Store pipeline).
func (e *Engine) installCodexAppComponent(ctx context.Context) (ComponentInstallResult, error) {
	detectAppFn := e.codexAppDetectFn()
	if found, loc := detectAppFn(ctx); found {
		e.UI.OK("本机已安装 Codex App 桌面端：" + loc)
		return ComponentInstallResult{
			ID:          ComponentIDCodexApp,
			DisplayName: "Codex App（桌面端）",
			Success:     true,
			Skipped:     true,
			Detail:      "已安装（" + loc + "）",
		}, nil
	}

	if e.CodexAppInstallerFn != nil {
		channel, detail, err := e.CodexAppInstallerFn(ctx)
		if err != nil {
			return ComponentInstallResult{
				ID:          ComponentIDCodexApp,
				DisplayName: "Codex App（桌面端）",
				Success:     false,
				Channel:     channel,
				Detail:      err.Error(),
			}, err
		}
		return ComponentInstallResult{
			ID:          ComponentIDCodexApp,
			DisplayName: "Codex App（桌面端）",
			Success:     true,
			Channel:     channel,
			Detail:      detail,
		}, nil
	}

	return e.runDefaultCodexAppInstaller(ctx)
}
