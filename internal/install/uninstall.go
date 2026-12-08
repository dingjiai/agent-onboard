package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/state"
)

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

	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}

	// 1. Remove PATH entries owned exclusively by this agent.
	exclusiveAgentPaths := st.ExclusivePathEntriesForAgent(agentID)
	if len(exclusiveAgentPaths) > 0 {
		if err := RemoveUserPathEntries(pathStore, exclusiveAgentPaths); err != nil {
			return false, fmt.Errorf("清理 %s 独占用户级 PATH 失败：%w", agentID, err)
		}
		st.RemoveTrackedPathEntries(exclusiveAgentPaths)
	}

	// 2. Delete this agent's managed install directory if owned by agent-onboard.
	var candidateRuntimes []string
	if ag := st.Agents[agentID]; ag != nil {
		if ag.ManagedInstall && strings.TrimSpace(ag.InstallDir) != "" {
			if err := state.RemoveAllWithRetry(ag.InstallDir); err != nil {
				return false, fmt.Errorf("删除托管 %s 目录失败：%w", agentID, err)
			}
			// Best-effort cleanup of empty parent dirs under <appHome>/agents/<id>.
			_ = os.Remove(filepath.Dir(ag.InstallDir))
			_ = os.Remove(filepath.Join(appHome, "agents"))
		}
		candidateRuntimes = append(candidateRuntimes, ag.RequiredRuntimes...)
	} else if agentID == "codex" && (st.ManagedCodex || strings.TrimSpace(st.ManagedNpmDir) != "") {
		codexInst := &CodexCLIInstaller{AppHome: appHome, State: st}
		if err := codexInst.Uninstall(ctx); err != nil {
			return false, err
		}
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
		exclusiveRTPaths := st.ExclusivePathEntriesForRuntime(rtID)
		if len(exclusiveRTPaths) > 0 {
			if err := RemoveUserPathEntries(pathStore, exclusiveRTPaths); err != nil {
				return false, fmt.Errorf("清理运行时 %s 独占用户级 PATH 失败：%w", rtID, err)
			}
			st.RemoveTrackedPathEntries(exclusiveRTPaths)
		}
		if strings.TrimSpace(rt.InstallDir) != "" {
			if err := state.RemoveAllWithRetry(rt.InstallDir); err != nil {
				return false, fmt.Errorf("删除托管运行时 %s 目录失败：%w", rtID, err)
			}
			_ = state.RemoveAllWithRetry(rt.InstallDir + ".old")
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
		binDir = st.ManagedBinDir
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
			if err := state.RemoveAllWithRetry(ag.InstallDir); err != nil {
				return fmt.Errorf("删除托管 %s 目录失败：%w", id, err)
			}
		}
		st.RemoveAgent(id)
	}

	if st.ManagedCodex || st.ManagedNpmDir != "" {
		codexInst := &CodexCLIInstaller{AppHome: appHome, State: st}
		if err := codexInst.Uninstall(ctx); err != nil {
			return err
		}
	}

	// Remove all v2 managed runtimes.
	for id, rt := range st.Runtimes {
		if rt != nil && strings.TrimSpace(rt.InstallDir) != "" {
			if err := state.RemoveAllWithRetry(rt.InstallDir); err != nil {
				return fmt.Errorf("删除托管运行时 %s 目录失败：%w", id, err)
			}
			_ = state.RemoveAllWithRetry(rt.InstallDir + ".old")
		}
		st.RemoveRuntime(id)
	}

	if st.ManagedNodeDir != "" {
		nodeInst := &NodeInstaller{AppHome: appHome, State: st}
		if err := nodeInst.Uninstall(ctx); err != nil {
			return err
		}
	}

	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "agents"))
	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "cache"))
	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "logs"))
	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "node.old"))
	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "state.json"))
	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "state.json.corrupt"))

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

	_ = state.RemoveAllWithRetry(binDir)
	_ = os.Remove(appHome) // removes appHome if now empty
	return nil
}
