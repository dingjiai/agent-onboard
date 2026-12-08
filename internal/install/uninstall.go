package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/state"
)

var (
	deferredExitMu       sync.Mutex
	deferredExitRegister func(fn func())
	pendingSelfDeleteFn  func()
)

// SetDeferredExitHook registers an optional process-exit callback collector
// (intended for cmd/agent-onboard/main.go) so the detached Windows `.exe`
// self-delete reaper is spawned AFTER interactive `PauseBeforeExit` completes
// rather than racing a 60s timer while the user reads the exit screen (RT-NEW-1).
// Passing nil clears the collector and restores immediate reaper execution.
func SetDeferredExitHook(register func(fn func())) {
	deferredExitMu.Lock()
	deferredExitRegister = register
	if register == nil {
		pendingSelfDeleteFn = nil
	}
	deferredExitMu.Unlock()
}

// TakePendingSelfDelete pops and returns any queued post-pause self-delete
// reaper closure (or nil if none is pending). The returned function is wrapped
// in sync.OnceFunc so invoking both a registered SetDeferredExitHook callback
// and TakePendingSelfDelete executes the reaper at most once.
func TakePendingSelfDelete() func() {
	deferredExitMu.Lock()
	fn := pendingSelfDeleteFn
	pendingSelfDeleteFn = nil
	deferredExitMu.Unlock()
	return fn
}

func queueOrRunSelfDelete(spawnFn func() error) error {
	if spawnFn == nil {
		return nil
	}
	deferredExitMu.Lock()
	reg := deferredExitRegister
	if reg == nil {
		deferredExitMu.Unlock()
		return spawnFn()
	}
	onceFn := sync.OnceFunc(func() {
		deferredExitMu.Lock()
		pendingSelfDeleteFn = nil
		deferredExitMu.Unlock()
		_ = spawnFn()
	})
	pendingSelfDeleteFn = onceFn
	deferredExitMu.Unlock()
	reg(onceFn)
	return nil
}

// UninstallOptions customizes CleanUninstallWithOptions and UninstallAgent, allowing tests to inject
// a mock PathStore, CurrentExe, and DeferredSelfDelete handler without touching the host.
type UninstallOptions struct {
	PathStore          PathStore
	CurrentExe         string
	DeferredSelfDelete func(exePath, binDir, appHome string) error
}

// CleanUninstall removes only managed tools and user PATH entries recorded in st.
func CleanUninstall(ctx context.Context, appHome string, st *state.State, pathStore PathStore) error {
	return CleanUninstallWithOptions(ctx, appHome, st, UninstallOptions{
		PathStore: pathStore,
	})
}

// UninstallAgent removes a single managed agent's binary prefix and exclusive PATH entries,
// then safely garbage-collects shared runtimes (such as portable Node.js) only when their
// UsedBy set becomes empty. When no managed agents remain, it performs a full zero-trace
// teardown via CleanUninstallWithOptions and returns fullTeardown=true.
func UninstallAgent(ctx context.Context, appHome, agentID string, st *state.State, opts UninstallOptions) (fullTeardown bool, err error) {
	if st == nil {
		return false, nil
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return false, fmt.Errorf("未指定要卸载的 Agent ID")
	}

	// Pre-validate managed target paths against appHome BEFORE mutating user PATH
	// so corrupt/out-of-bounds state.json entries fail closed without side effects (INS-P0-1).
	if ag := st.Agents[agentID]; ag != nil && ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(ag.InstallDir)); err != nil {
			return false, fmt.Errorf("拒绝删除越界托管 %s 目录：%w", agentID, err)
		}
	} else if len(st.Agents) == 0 && strings.TrimSpace(st.ManagedNpmDir) != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(st.ManagedNpmDir)); err != nil {
			return false, fmt.Errorf("拒绝删除越界托管 npm 目录：%w", err)
		}
	}

	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}

	// 1. Delete this agent's managed install directory if owned by agent-onboard.
	var candidateRuntimes []string
	if ag := st.Agents[agentID]; ag != nil {
		if ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) != "" {
			targetDir := strings.TrimSpace(ag.InstallDir)
			if err := fsutil.RemoveStrictDescendant(appHome, targetDir); err != nil {
				return false, fmt.Errorf("删除托管 %s 目录失败：%w", agentID, err)
			}
			// Best-effort cleanup of empty parent dirs strictly under <appHome>/agents/<id>.
			parentDir := filepath.Dir(targetDir)
			if _, pErr := fsutil.EnsureStrictDescendant(appHome, parentDir); pErr == nil {
				_ = os.Remove(parentDir)
			}
			agentsRoot := filepath.Join(appHome, "agents")
			if _, aErr := fsutil.EnsureStrictDescendant(appHome, agentsRoot); aErr == nil {
				_ = os.Remove(agentsRoot)
			}
		}
		candidateRuntimes = append(candidateRuntimes, ag.RequiredRuntimes...)
	} else if len(st.Agents) == 0 && (st.ManagedCodex || strings.TrimSpace(st.ManagedNpmDir) != "") {
		legacyInst := &NpmPackageInstaller{
			AppHome:            appHome,
			State:              st,
			LegacyCompatFields: true,
		}
		if err := legacyInst.Uninstall(ctx); err != nil {
			return false, err
		}
	}

	// 2. Remove PATH entries owned exclusively by this agent.
	exclusiveAgentPaths := st.ExclusivePathEntriesForAgent(agentID)
	if len(exclusiveAgentPaths) > 0 {
		if err := RemoveUserPathEntries(pathStore, exclusiveAgentPaths); err != nil {
			return false, fmt.Errorf("清理 %s 独占用户级 PATH 失败：%w", agentID, err)
		}
		st.RemoveTrackedPathEntries(exclusiveAgentPaths)
	}

	// Collect any runtime whose UsedBy references this agent.
	seenRT := map[string]struct{}{}
	for _, rtID := range candidateRuntimes {
		seenRT[rtID] = struct{}{}
	}
	for rtID, rt := range st.Runtimes {
		if rt == nil {
			continue
		}
		for _, user := range rt.UsedBy {
			if user == agentID {
				if _, ok := seenRT[rtID]; !ok {
					seenRT[rtID] = struct{}{}
					candidateRuntimes = append(candidateRuntimes, rtID)
				}
				break
			}
		}
	}

	// 3. Remove the agent entry from state.
	st.RemoveAgent(agentID)

	// 4. Safe runtime GC: only remove a runtime when its UsedBy set becomes empty.
	for _, rtID := range candidateRuntimes {
		rt := st.Runtimes[rtID]
		if rt == nil {
			continue
		}
		if remaining := st.RemoveRuntimeUser(rtID, agentID); remaining > 0 {
			continue
		}
		if strings.TrimSpace(rt.InstallDir) != "" {
			rtDir := strings.TrimSpace(rt.InstallDir)
			if err := fsutil.RemoveStrictDescendant(appHome, rtDir); err != nil {
				return false, fmt.Errorf("删除托管运行时 %s 目录失败：%w", rtID, err)
			}
			_ = fsutil.RemoveStrictDescendant(appHome, rtDir+".old")
			_ = fsutil.RemoveStrictDescendant(appHome, rtDir+".staging")
		}
		exclusiveRTPaths := st.ExclusivePathEntriesForRuntime(rtID)
		if len(exclusiveRTPaths) > 0 {
			if err := RemoveUserPathEntries(pathStore, exclusiveRTPaths); err != nil {
				return false, fmt.Errorf("清理运行时 %s 独占用户级 PATH 失败：%w", rtID, err)
			}
			st.RemoveTrackedPathEntries(exclusiveRTPaths)
		}
		st.RemoveRuntime(rtID)
	}

	// 5. If no managed agents remain, run full zero-trace teardown (including self bin & state.json).
	if len(st.Agents) == 0 && !st.ManagedCodex && strings.TrimSpace(st.ManagedNpmDir) == "" {
		if err := CleanUninstallWithOptions(ctx, appHome, st, opts); err != nil {
			return false, err
		}
		return true, nil
	}

	// Other agents remain: persist updated state.json.
	if err := state.Save(appHome, st); err != nil {
		return false, fmt.Errorf("保存卸载后状态失败：%w", err)
	}
	return false, nil
}

func validateCleanUninstallTargets(appHome string, st *state.State, binDir string) error {
	if _, err := fsutil.EnsureStrictDescendant(appHome, binDir); err != nil {
		return fmt.Errorf("拒绝清理越界托管 bin 目录：%w", err)
	}
	for id, ag := range st.Agents {
		if ag != nil && ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) != "" {
			if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(ag.InstallDir)); err != nil {
				return fmt.Errorf("拒绝删除越界托管 %s 目录：%w", id, err)
			}
		}
	}
	if strings.TrimSpace(st.ManagedNpmDir) != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(st.ManagedNpmDir)); err != nil {
			return fmt.Errorf("拒绝删除越界托管 npm 目录：%w", err)
		}
	}
	for id, rt := range st.Runtimes {
		if rt != nil && strings.TrimSpace(rt.InstallDir) != "" {
			if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(rt.InstallDir)); err != nil {
				return fmt.Errorf("拒绝删除越界托管运行时 %s 目录：%w", id, err)
			}
		}
	}
	if strings.TrimSpace(st.ManagedNodeDir) != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(st.ManagedNodeDir)); err != nil {
			return fmt.Errorf("拒绝删除越界托管 Node.js 目录：%w", err)
		}
	}
	return nil
}

// CleanUninstallWithOptions removes all managed agents, runtimes, PATH entries, cache/logs/state,
// and the self-installed bin directory (using deferred cleanup when running from inside binDir on Windows).
func CleanUninstallWithOptions(ctx context.Context, appHome string, st *state.State, opts UninstallOptions) error {
	if st == nil {
		return nil
	}
	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}

	binDir := filepath.Join(appHome, "bin")
	if strings.TrimSpace(st.ManagedBinDir) != "" {
		binDir = strings.TrimSpace(st.ManagedBinDir)
	}

	// Enforce strict appHome containment BEFORE mutating PATH or deleting directories (INS-P0-1, UCI-8).
	if err := validateCleanUninstallTargets(appHome, st, binDir); err != nil {
		return err
	}

	pathEntries := st.AllTrackedPathEntries()
	if strings.TrimSpace(st.ManagedBinDir) != "" && !containsPath(pathEntries, st.ManagedBinDir) {
		pathEntries = append(pathEntries, st.ManagedBinDir)
	}
	if len(pathEntries) > 0 {
		if err := RemoveUserPathEntries(pathStore, pathEntries); err != nil {
			return fmt.Errorf("清理用户级 PATH 失败：%w", err)
		}
		st.AddedPathEntries = nil
		st.SelfPathEntries = nil
	}

	// Remove all v2 managed agent install directories.
	for id, ag := range st.Agents {
		if ag != nil && ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) != "" {
			if err := fsutil.RemoveStrictDescendant(appHome, strings.TrimSpace(ag.InstallDir)); err != nil {
				return fmt.Errorf("删除托管 %s 目录失败：%w", id, err)
			}
		}
		st.RemoveAgent(id)
	}

	if st.ManagedCodex || strings.TrimSpace(st.ManagedNpmDir) != "" {
		legacyInst := &NpmPackageInstaller{
			AppHome:            appHome,
			State:              st,
			LegacyCompatFields: true,
		}
		if err := legacyInst.Uninstall(ctx); err != nil {
			return err
		}
	}

	// Remove all v2 managed runtimes.
	for id, rt := range st.Runtimes {
		if rt != nil && strings.TrimSpace(rt.InstallDir) != "" {
			rtDir := strings.TrimSpace(rt.InstallDir)
			if err := fsutil.RemoveStrictDescendant(appHome, rtDir); err != nil {
				return fmt.Errorf("删除托管运行时 %s 目录失败：%w", id, err)
			}
			_ = fsutil.RemoveStrictDescendant(appHome, rtDir+".old")
			_ = fsutil.RemoveStrictDescendant(appHome, rtDir+".staging")
		}
		st.RemoveRuntime(id)
	}

	if st.ManagedNodeDir != "" {
		nodeInst := &NodeInstaller{AppHome: appHome, State: st}
		if err := nodeInst.Uninstall(ctx); err != nil {
			return err
		}
	}

	for _, rel := range []string{
		"agents",
		"cache",
		"logs",
		"node.old",
		"node.staging",
		"state.json",
		"state.json.corrupt",
	} {
		_ = fsutil.RemoveStrictDescendant(appHome, filepath.Join(appHome, rel))
	}

	// Sweep any stale `.old`, `.new`, `.new.part`, `.part`, `.tmp.*`, `.stage-*` files in binDir (RT-NEW-6).
	sweepStaleManagedBinDir(appHome, binDir)

	currentExe := strings.TrimSpace(opts.CurrentExe)
	if currentExe == "" {
		if exe, err := os.Executable(); err == nil {
			currentExe = exe
		}
	}

	runningFromBinDir := currentExe != "" && sameDirPath(normalizeDirPath(filepath.Dir(currentExe)), normalizeDirPath(binDir))
	st.ManagedBinDir = ""

	if runningFromBinDir && (runtime.GOOS == "windows" || opts.DeferredSelfDelete != nil) {
		deferredFn := opts.DeferredSelfDelete
		if deferredFn == nil {
			deferredFn = defaultDeferredSelfDelete
		}
		if err := deferredFn(filepath.Clean(currentExe), filepath.Clean(binDir), filepath.Clean(appHome)); err != nil {
			return fmt.Errorf("安排延迟清理程序目录失败：%w", err)
		}
		return nil
	}

	if err := fsutil.RemoveStrictDescendant(appHome, binDir); err != nil {
		return fmt.Errorf("清理托管程序目录失败：%w", err)
	}
	_ = os.Remove(appHome) // removes appHome if now empty
	return nil
}
