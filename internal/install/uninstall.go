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
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/state"
)

var (
	deferredExitMu       sync.Mutex
	deferredExitRegister func(fn func())
	pendingSelfDeleteFn  func()
)

// SetDeferredExitHook registers an optional process-exit callback collector
// (intended for cmd/agent-onboard/main.go) so the detached Windows `.exe`
// self-delete reaper is spawned AFTER interactive `PauseBeforeExit` completes.
func SetDeferredExitHook(register func(fn func())) {
	deferredExitMu.Lock()
	deferredExitRegister = register
	if register == nil {
		pendingSelfDeleteFn = nil
	}
	deferredExitMu.Unlock()
}

// TakePendingSelfDelete pops and returns any queued post-pause self-delete reaper closure.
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

// UninstallOptions customizes CleanUninstallWithOptions and UninstallAgent.
type UninstallOptions struct {
	PathStore          PathStore
	CurrentExe         string
	DeferredSelfDelete func(exePath, binDir, appHome string) error
}

func removeManagedRuntimeDir(appHome, runtimeID, rtDir string, tryRemoveParent bool) error {
	rtDir = strings.TrimSpace(rtDir)
	if rtDir == "" {
		return nil
	}
	if err := fsutil.RemoveStrictDescendant(appHome, rtDir); err != nil {
		return fmt.Errorf(i18n.T("删除托管运行时 %s 目录失败：%w", "failed to remove managed runtime %s directory: %w"), runtimeID, err)
	}
	_ = fsutil.RemoveStrictDescendant(appHome, rtDir+".old")
	_ = fsutil.RemoveStrictDescendant(appHome, rtDir+".staging")
	if tryRemoveParent {
		runtimesRoot := filepath.Join(appHome, "runtimes")
		if _, rErr := fsutil.EnsureStrictDescendant(appHome, runtimesRoot); rErr == nil {
			_ = os.Remove(runtimesRoot)
		}
	}
	return nil
}

func uninstallTargetCore(appHome, targetID string, st *state.State, pathStore PathStore) error {
	if tg := st.Targets[targetID]; tg != nil && tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(tg.InstallDir)); err != nil {
			return fmt.Errorf(i18n.T("拒绝删除越界托管 %s 目录：%w", "refusing to delete out-of-bounds managed %s directory: %w"), targetID, err)
		}
	}

	if tg := st.Targets[targetID]; tg != nil {
		if tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) != "" {
			targetDir := strings.TrimSpace(tg.InstallDir)
			if err := fsutil.RemoveStrictDescendant(appHome, targetDir); err != nil {
				return fmt.Errorf(i18n.T("删除托管 %s 目录失败：%w", "failed to remove managed %s directory: %w"), targetID, err)
			}
			parentDir := filepath.Dir(targetDir)
			if _, pErr := fsutil.EnsureStrictDescendant(appHome, parentDir); pErr == nil {
				_ = os.Remove(parentDir)
			}
			agentsRoot := filepath.Join(appHome, "agents")
			if _, aErr := fsutil.EnsureStrictDescendant(appHome, agentsRoot); aErr == nil {
				_ = os.Remove(agentsRoot)
			}
		}
	}

	exclusiveTargetPaths := st.ExclusivePathEntriesForTarget(targetID)
	if len(exclusiveTargetPaths) > 0 {
		if err := RemoveUserPathEntries(pathStore, exclusiveTargetPaths); err != nil {
			return fmt.Errorf(i18n.T("清理 %s 独占用户级 PATH 失败：%w", "failed to clean up exclusive user PATH entries for %s: %w"), targetID, err)
		}
	}
	return nil
}

// UninstallTargetOnly removes only a single managed target's binary prefix and exclusive PATH entries
// without removing shared runtimes or triggering a full self-deleting teardown.
func UninstallTargetOnly(appHome, targetID string, st *state.State, opts UninstallOptions) error {
	if st == nil {
		return nil
	}
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return fmt.Errorf(i18n.T("未指定要卸载的目标 ID", "no target ID specified for uninstall"))
	}
	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	if err := uninstallTargetCore(appHome, targetID, st, pathStore); err != nil {
		return err
	}
	st.RemoveTarget(targetID)
	if err := state.Save(appHome, st); err != nil {
		return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save post-uninstall state: %w"), err)
	}
	return nil
}

// UninstallAgentOnly is an alias for UninstallTargetOnly.
func UninstallAgentOnly(appHome, agentID string, st *state.State, opts UninstallOptions) error {
	return UninstallTargetOnly(appHome, agentID, st, opts)
}

// UninstallRuntimeOnly removes only a single managed runtime directory and its exclusive PATH entries
// without triggering a full self-deleting teardown. When state lacks a record for runtimeID,
// fallbackDir and fallbackPathEntries allow idempotent disk/PATH cleanup under appHome.
func UninstallRuntimeOnly(appHome, runtimeID, fallbackDir string, fallbackPathEntries []string, st *state.State, opts UninstallOptions) error {
	runtimeID = strings.TrimSpace(runtimeID)
	if runtimeID == "" {
		return fmt.Errorf(i18n.T("未指定要卸载的运行时 ID", "no runtime ID specified for uninstall"))
	}

	var rtDir string
	if st != nil {
		if rt := st.Runtimes[runtimeID]; rt != nil {
			rtDir = strings.TrimSpace(rt.InstallDir)
		}
	}
	if rtDir == "" {
		rtDir = strings.TrimSpace(fallbackDir)
	}

	if rtDir != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, rtDir); err != nil {
			return fmt.Errorf(i18n.T("拒绝删除越界托管运行时 %s 目录：%w", "refusing to delete out-of-bounds managed runtime %s directory: %w"), runtimeID, err)
		}
	}

	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}

	if err := removeManagedRuntimeDir(appHome, runtimeID, rtDir, true); err != nil {
		return err
	}

	var exclusivePaths []string
	if st != nil {
		exclusivePaths = st.ExclusivePathEntriesForRuntime(runtimeID)
		if len(exclusivePaths) == 0 && len(fallbackPathEntries) > 0 {
			for _, fp := range fallbackPathEntries {
				if fp = strings.TrimSpace(fp); fp != "" && !containsPath(st.AllTrackedPathEntries(), fp) {
					exclusivePaths = append(exclusivePaths, fp)
				}
			}
		}
	} else {
		for _, fp := range fallbackPathEntries {
			if fp = strings.TrimSpace(fp); fp != "" {
				exclusivePaths = append(exclusivePaths, fp)
			}
		}
	}

	if len(exclusivePaths) > 0 {
		if err := RemoveUserPathEntries(pathStore, exclusivePaths); err != nil {
			return fmt.Errorf(i18n.T("清理运行时 %s 独占用户级 PATH 失败：%w", "failed to clean up exclusive user PATH entries for runtime %s: %w"), runtimeID, err)
		}
	}

	if st != nil {
		st.RemoveRuntime(runtimeID)
		if err := state.Save(appHome, st); err != nil {
			return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save post-uninstall state: %w"), err)
		}
	}
	return nil
}

// UninstallTarget removes a single managed target's binary prefix and exclusive PATH entries.
// When no managed targets remain, it performs a full zero-trace teardown (including runtimes, self bin & state.json).
func UninstallTarget(ctx context.Context, appHome, targetID string, st *state.State, opts UninstallOptions) (fullTeardown bool, err error) {
	if st == nil {
		return false, nil
	}
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return false, fmt.Errorf(i18n.T("未指定要卸载的目标 ID", "no target ID specified for uninstall"))
	}
	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}

	if err := uninstallTargetCore(appHome, targetID, st, pathStore); err != nil {
		return false, err
	}

	st.RemoveTarget(targetID)

	if len(st.Targets) == 0 {
		if err := CleanUninstallWithOptions(ctx, appHome, st, opts); err != nil {
			return false, err
		}
		return true, nil
	}

	if err := state.Save(appHome, st); err != nil {
		return false, fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save post-uninstall state: %w"), err)
	}
	return false, nil
}

// UninstallAgent is an alias for UninstallTarget.
func UninstallAgent(ctx context.Context, appHome, agentID string, st *state.State, opts UninstallOptions) (fullTeardown bool, err error) {
	return UninstallTarget(ctx, appHome, agentID, st, opts)
}

func validateCleanUninstallTargets(appHome string, st *state.State, binDir string) error {
	if _, err := fsutil.EnsureStrictDescendant(appHome, binDir); err != nil {
		return fmt.Errorf(i18n.T("拒绝清理越界托管 bin 目录：%w", "refusing to clean up out-of-bounds managed bin directory: %w"), err)
	}
	for id, tg := range st.Targets {
		if tg != nil && tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) != "" {
			if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(tg.InstallDir)); err != nil {
				return fmt.Errorf(i18n.T("拒绝删除越界托管 %s 目录：%w", "refusing to delete out-of-bounds managed %s directory: %w"), id, err)
			}
		}
	}
	for id, rt := range st.Runtimes {
		if rt != nil && strings.TrimSpace(rt.InstallDir) != "" {
			if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(rt.InstallDir)); err != nil {
				return fmt.Errorf(i18n.T("拒绝删除越界托管运行时 %s 目录：%w", "refusing to delete out-of-bounds managed runtime %s directory: %w"), id, err)
			}
		}
	}
	return nil
}

// CleanUninstallWithOptions removes all managed agents, runtimes, PATH entries, cache/logs/state,
// and the self-installed bin directory.
func CleanUninstallWithOptions(_ context.Context, appHome string, st *state.State, opts UninstallOptions) error {
	if st == nil {
		return nil
	}
	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}

	binDir := filepath.Join(appHome, "bin")
	if strings.TrimSpace(st.SelfBinDir) != "" {
		binDir = strings.TrimSpace(st.SelfBinDir)
	}

	if err := validateCleanUninstallTargets(appHome, st, binDir); err != nil {
		return err
	}

	pathEntries := st.AllTrackedPathEntries()
	if strings.TrimSpace(binDir) != "" && !containsPath(pathEntries, binDir) {
		pathEntries = append(pathEntries, binDir)
	}
	if strings.TrimSpace(st.SelfBinDir) != "" && !containsPath(pathEntries, st.SelfBinDir) {
		pathEntries = append(pathEntries, st.SelfBinDir)
	}
	if len(pathEntries) > 0 {
		if err := RemoveUserPathEntries(pathStore, pathEntries); err != nil {
			return fmt.Errorf(i18n.T("清理用户级 PATH 失败：%w", "failed to clean up user PATH entries: %w"), err)
		}
		st.SelfPathEntries = nil
	}

	for id, tg := range st.Targets {
		if tg != nil && tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) != "" {
			if err := fsutil.RemoveStrictDescendant(appHome, strings.TrimSpace(tg.InstallDir)); err != nil {
				return fmt.Errorf(i18n.T("删除托管 %s 目录失败：%w", "failed to remove managed %s directory: %w"), id, err)
			}
		}
		st.RemoveTarget(id)
	}

	for id, rt := range st.Runtimes {
		if rt != nil {
			if err := removeManagedRuntimeDir(appHome, id, rt.InstallDir, false); err != nil {
				return err
			}
		}
		st.RemoveRuntime(id)
	}

	for _, rel := range []string{
		"agents",
		"runtimes",
		"profiles",
		"cache",
		"logs",
		"state.json",
		"state.json.corrupt",
	} {
		_ = fsutil.RemoveStrictDescendant(appHome, filepath.Join(appHome, rel))
	}
	_ = fsutil.RemoveAllWithRetry(filepath.Join(os.TempDir(), "agent-onboard-wv2"))

	sweepStaleManagedBinDir(appHome, binDir)

	currentExe := strings.TrimSpace(opts.CurrentExe)
	if currentExe == "" {
		if exe, err := os.Executable(); err == nil {
			currentExe = exe
		}
	}

	runningFromBinDir := currentExe != "" && sameDirPath(normalizeDirPath(filepath.Dir(currentExe)), normalizeDirPath(binDir))
	st.SelfBinDir = ""

	if runningFromBinDir && (runtime.GOOS == "windows" || opts.DeferredSelfDelete != nil) {
		deferredFn := opts.DeferredSelfDelete
		if deferredFn == nil {
			deferredFn = defaultDeferredSelfDelete
		}
		if err := deferredFn(filepath.Clean(currentExe), filepath.Clean(binDir), filepath.Clean(appHome)); err != nil {
			return fmt.Errorf(i18n.T("安排延迟清理程序目录失败：%w", "failed to schedule deferred cleanup of application directory: %w"), err)
		}
		return nil
	}

	if err := fsutil.RemoveStrictDescendant(appHome, binDir); err != nil {
		return fmt.Errorf(i18n.T("清理托管程序目录失败：%w", "failed to clean up managed application directory: %w"), err)
	}
	_ = os.Remove(appHome)
	return nil
}

// CleanupStaleOldBinaries performs best-effort cleanup of leftover .old/.new/.part/.tmp/.stage artifacts.
func CleanupStaleOldBinaries(appHome, currentExe string) {
	if cleanExe := strings.TrimSpace(currentExe); cleanExe != "" {
		p := filepath.Clean(cleanExe)
		sweepStaleDir(filepath.Dir(p), strings.ToLower(filepath.Base(p)))
	}
	if cleanHome := strings.TrimSpace(appHome); cleanHome != "" {
		for _, rtID := range []string{"node", "git", "pwsh"} {
			if rtDir := RuntimeDir(cleanHome, rtID); rtDir != "" {
				_ = fsutil.RemoveStrictDescendant(cleanHome, rtDir+".old")
				_ = fsutil.RemoveStrictDescendant(cleanHome, rtDir+".staging")
			}
		}
		sweepStaleManagedBinDir(cleanHome, filepath.Join(cleanHome, "bin"))
	}
}

func sweepStaleManagedBinDir(appHome, binDir string) {
	if exists, err := fsutil.EnsureStrictDescendant(appHome, binDir); err == nil && exists {
		sweepStaleDir(binDir, "agent-onboard.exe")
		sweepStaleDir(binDir, "agent-onboard")
	}
}

func sweepStaleDir(dir, baseLower string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		l := strings.ToLower(e.Name())
		if l == baseLower {
			continue
		}
		isStale := l == baseLower+".old" || l == baseLower+".new" || l == baseLower+".new.part" || l == baseLower+".part" ||
			strings.HasPrefix(l, baseLower+".tmp.") || strings.HasPrefix(l, "."+baseLower+".stage-") || strings.HasPrefix(l, ".agent-onboard-")
		if isStale {
			_ = fsutil.RemoveAllWithRetry(filepath.Join(dir, e.Name()))
		}
	}
}
