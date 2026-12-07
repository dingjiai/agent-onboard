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

// UninstallOptions customizes CleanUninstallWithOptions, allowing tests to inject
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

// CleanUninstallWithOptions removes managed tools, PATH entries, cache/logs/state,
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

	pathEntries := append([]string{}, st.AddedPathEntries...)
	if strings.TrimSpace(st.ManagedBinDir) != "" && !containsPath(pathEntries, st.ManagedBinDir) {
		pathEntries = append(pathEntries, st.ManagedBinDir)
	}
	if len(pathEntries) > 0 {
		if err := RemoveUserPathEntries(pathStore, pathEntries); err != nil {
			return fmt.Errorf("清理用户级 PATH 失败：%w", err)
		}
		st.AddedPathEntries = nil
	}

	if st.ManagedCodex || st.ManagedNpmDir != "" {
		codexInst := &CodexCLIInstaller{AppHome: appHome, State: st}
		if err := codexInst.Uninstall(ctx); err != nil {
			return err
		}
	}

	if st.ManagedNodeDir != "" {
		nodeInst := &NodeInstaller{AppHome: appHome, State: st}
		if err := nodeInst.Uninstall(ctx); err != nil {
			return err
		}
	}

	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "cache"))
	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "logs"))
	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "node.old"))
	_ = state.RemoveAllWithRetry(filepath.Join(appHome, "state.json"))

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
