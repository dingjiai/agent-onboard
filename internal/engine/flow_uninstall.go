package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/agent"
	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/install"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// RunUninstall restores agent configuration backups and cleans up managed Node/CLI/PATH/bin entries.
// Supports single-agent uninstall (--agent <id>) with shared runtime reference-count GC and
// full zero-trace teardown (--all). Fails closed when >=2 agents are managed and neither
// --agent nor --all is specified in non-interactive or --yes mode, and runs two-phase
// cross-agent restore pre-checks before mutating any configuration file or binary.
func (e *Engine) RunUninstall(ctx context.Context, opts UninstallOptions) error {
	return e.withInstanceLockExt(func(markUnlinkLock func()) error {
		if opts.All && strings.TrimSpace(opts.Agent) != "" {
			return &ui.UserError{
				Title: "参数冲突：--agent 与 --all 不能同时使用",
				Cause: "不能同时指定单个助手和全部卸载。",
				Fix: []string{
					fmt.Sprintf("仅卸载单个助手：agent-onboard uninstall --agent %s", e.defaultAgentIDForHint()),
					"全部还原并彻底卸载：agent-onboard uninstall --all",
				},
			}
		}

		explicit := ""
		if !opts.All {
			explicit = resolveExplicitAgent(opts.Agent)
		}

		var singleAdapter agent.Adapter
		if explicit != "" {
			a, err := e.lookupAgent(explicit)
			if err != nil {
				return err
			}
			singleAdapter = a
		}

		st, err := state.Load(e.AppHome, e.Version)
		if err != nil {
			if errors.Is(err, state.ErrCorruptState) {
				e.UI.Warn("检测到状态文件 state.json 已损坏，已按磁盘现状回退重建卸载范围。")
				st = state.FallbackFromDisk(e.AppHome, e.Version, e.registry().IDs())
			} else {
				return err
			}
		}

		// ENG-P1-3 + A-NEW-3: Hydrate any on-disk managed backups / install dirs for
		// registered adapters into st so single-agent uninstall never falsely assumes
		// 0 agents remain and wipes shared runtimes/bin/state.json.
		e.syncDiscoveredAgentsIntoState(st)

		managed := e.discoverManagedAgents(st)
		uninstallAll := opts.All
		var targetAdapters []agent.Adapter

		switch {
		case uninstallAll:
			targetAdapters = e.registry().List()
		case singleAdapter != nil:
			targetAdapters = []agent.Adapter{singleAdapter}
		case len(managed) >= 2:
			if opts.Yes || !e.UI.IsTTY() {
				var names []string
				var examples []string
				for _, a := range managed {
					names = append(names, a.Meta().DisplayName)
					examples = append(examples, "--agent "+a.Meta().ID+" --yes")
				}
				return &ui.UserError{
					Title: "检测到本机已托管多个 AI 助手，已拒绝模糊卸载",
					Cause: fmt.Sprintf("当前本机同时托管了 %s；为防止误删其他助手的配置或共享运行环境，--yes 非交互模式下必须明确指定卸载范围。", strings.Join(names, "、")),
					Fix: []string{
						fmt.Sprintf("仅卸载单个助手：agent-onboard uninstall %s", strings.Join(examples, "（或 ")+strings.Repeat("）", len(examples)-1)),
						"全部还原并彻底卸载：agent-onboard uninstall --all --yes",
					},
					ExitCode: ui.ExitGeneral,
				}
			}
			pickedOpts, ok, _ := e.promptUninstallScope(managed)
			if !ok {
				e.UI.Info("已取消卸载。")
				return nil
			}
			if pickedOpts.All {
				uninstallAll = true
				targetAdapters = e.registry().List()
			} else {
				a, lErr := e.lookupAgent(pickedOpts.Agent)
				if lErr != nil {
					return lErr
				}
				singleAdapter = a
				explicit = a.Meta().ID
				targetAdapters = []agent.Adapter{a}
			}
		case len(managed) == 1:
			singleAdapter = managed[0]
			explicit = singleAdapter.Meta().ID
			targetAdapters = []agent.Adapter{singleAdapter}
		default:
			uninstallAll = true
			targetAdapters = e.registry().List()
		}

		otherManaged := 0
		if !uninstallAll && singleAdapter != nil {
			for _, a := range managed {
				if a.Meta().ID != singleAdapter.Meta().ID {
					otherManaged++
				}
			}
		}

		if !opts.Yes {
			confirmPrompt := "将还原配置备份并移除由 agent-onboard 安装的便携 Node/CLI 与用户 PATH，确认继续？(y/N): "
			if !uninstallAll && singleAdapter != nil && otherManaged > 0 {
				if sharedNodeWillStay(st, singleAdapter.Meta().ID) {
					confirmPrompt = fmt.Sprintf("将还原 %s 配置备份并移除其托管 CLI 与独占 PATH（共享的便携 Node.js 因另一个助手仍在使用，将自动保留），确认继续？(y/N): ", singleAdapter.Meta().DisplayName)
				} else {
					confirmPrompt = fmt.Sprintf("将还原 %s 配置备份并移除其托管 CLI 与独占 PATH，确认继续？(y/N): ", singleAdapter.Meta().DisplayName)
				}
			}
			ok, cErr := e.UI.Confirm(confirmPrompt)
			if cErr != nil {
				return cErr
			}
			if !ok {
				e.UI.Info("已取消卸载。")
				return nil
			}
		}

		// Phase 1 (ENG-P1-2, A-NEW-2): Fail-closed cross-agent restore planning BEFORE
		// mutating any config file, backup directory, binary, runtime, PATH entry, or state.json.
		type plannedRestore struct {
			adapter agent.Adapter
			staged  *config.StagedRestorePlan
			execFn  func() error
		}
		var planned []plannedRestore
		restoreOpts := config.RestoreOptions{Force: opts.Force}
		for _, a := range targetAdapters {
			deps := e.agentRuntimeDeps(a, nil, nil, e.resolvedTargetOS(nil), nil)
			w, wErr := a.Config(deps)
			if wErr != nil {
				return fmt.Errorf("初始化 %s 配置还原器失败：%w", a.Meta().DisplayName, wErr)
			}
			if w == nil {
				return fmt.Errorf("初始化 %s 配置还原器失败：返回空 Writer", a.Meta().DisplayName)
			}
			bdir := strings.TrimSpace(w.BackupDir())
			if bdir == "" {
				bdir = e.agentBackupDir(a, st)
			}
			if bdir == "" {
				return fmt.Errorf("无法定位 %s 的配置备份目录", a.Meta().DisplayName)
			}
			manifestPath := filepath.Join(bdir, config.ManifestFile)
			if _, statErr := os.Stat(manifestPath); statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					continue
				}
				return fmt.Errorf("读取 %s 配置备份清单失败：%w", a.Meta().DisplayName, statErr)
			}
			if sr, ok := w.(config.StagedRestorer); ok {
				sp, pErr := sr.PlanStagedRestore(restoreOpts)
				if pErr != nil {
					return pErr
				}
				planned = append(planned, plannedRestore{
					adapter: a,
					staged:  sp,
				})
				continue
			}
			execFn, pErr := w.PlanRestore(restoreOpts)
			if pErr != nil {
				return pErr
			}
			planned = append(planned, plannedRestore{
				adapter: a,
				execFn:  execFn,
			})
		}

		// Phase 2A (A-NEW-2, UCI-3): Two-step cross-agent config restoration under a continuous commit guard.
		// Step 1 restores target files across all agents while keeping every backupDir intact;
		// if any agent fails mid-write, all earlier agents roll back their target files cleanly.
		if len(planned) > 0 {
			if err := func() error {
				releaseGuard := config.EnterCommitGuard()
				defer releaseGuard()

				var appliedRollbacks []func()
				rollbackAllApplied := func() {
					for i := len(appliedRollbacks) - 1; i >= 0; i-- {
						if appliedRollbacks[i] != nil {
							appliedRollbacks[i]()
						}
					}
				}
				for _, item := range planned {
					if item.staged != nil {
						rb, rErr := item.staged.ApplyFiles()
						if rErr != nil {
							rollbackAllApplied()
							return rErr
						}
						appliedRollbacks = append(appliedRollbacks, rb)
					} else if item.execFn != nil {
						if rErr := item.execFn(); rErr != nil {
							rollbackAllApplied()
							return rErr
						}
					}
				}
				// Step 2 finalizes manifest unlink & backupDir cleanup across all agents.
				unlinkedAny := false
				for _, item := range planned {
					if item.staged != nil {
						if uErr := item.staged.UnlinkManifest(); uErr != nil {
							if !unlinkedAny {
								rollbackAllApplied()
							}
							return uErr
						}
						unlinkedAny = true
						if rmErr := item.staged.RemoveBackupDir(); rmErr != nil {
							return rmErr
						}
					}
					e.UI.OK(fmt.Sprintf("已还原 %s 配置文件至安装前状态。", item.adapter.Meta().DisplayName))
				}
				return nil
			}(); err != nil {
				return err
			}
		}

		installOpts := install.UninstallOptions{
			PathStore:          e.PathStore,
			CurrentExe:         e.resolveCurrentExe(),
			DeferredSelfDelete: e.DeferredSelfDeleteFn,
		}

		// Phase 2B: Clean up binaries, shared runtimes (with UsedBy GC), user PATH, and state.
		if uninstallAll {
			e.UI.CloseLogger()
			if err := install.CleanUninstallWithOptions(ctx, e.AppHome, st, installOpts); err != nil {
				return err
			}
			markUnlinkLock()
			e.UI.OK("卸载完成：已清理 agent-onboard 托管的全部工具与用户级 PATH。")
			return nil
		}

		willFullTeardown := !hasOtherAgentInState(st, explicit)
		if willFullTeardown {
			e.UI.CloseLogger()
		}
		fullTeardown, err := install.UninstallAgent(ctx, e.AppHome, explicit, st, installOpts)
		if err != nil {
			return err
		}
		if fullTeardown {
			markUnlinkLock()
			e.UI.OK("卸载完成：已清理 agent-onboard 托管的工具与用户级 PATH。")
			return nil
		}

		if rt := st.Runtimes["node"]; rt != nil && len(rt.UsedBy) > 0 {
			usedByNames := make([]string, 0, len(rt.UsedBy))
			for _, id := range rt.UsedBy {
				usedByNames = append(usedByNames, e.agentDisplayName(id))
			}
			e.UI.OK(fmt.Sprintf("已卸载 %s（共享的便携 Node.js 因 %s 仍在使用，已自动保留）。", singleAdapter.Meta().DisplayName, strings.Join(usedByNames, "、")))
		} else {
			e.UI.OK(fmt.Sprintf("已卸载 %s 并清理其独占用户级 PATH。", singleAdapter.Meta().DisplayName))
		}
		return nil
	})
}

func hasOtherAgentInState(st *state.State, removingID string) bool {
	if st == nil {
		return false
	}
	for id, ag := range st.Agents {
		if ag != nil && id != removingID {
			return true
		}
	}
	if removingID != "codex" && (st.ManagedCodex || strings.TrimSpace(st.ManagedNpmDir) != "") {
		return true
	}
	return false
}

func sharedNodeWillStay(st *state.State, removingID string) bool {
	if st == nil {
		return false
	}
	rt := st.Runtimes["node"]
	if rt == nil || strings.TrimSpace(rt.InstallDir) == "" {
		return false
	}
	for _, user := range rt.UsedBy {
		if user != removingID {
			return true
		}
	}
	return false
}
