package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// RuntimeDir returns the canonical managed runtime directory (<appHome>/runtimes/<id>).
func RuntimeDir(appHome, runtimeID string) string {
	trimmed := strings.TrimSpace(appHome)
	id := strings.ToLower(strings.TrimSpace(runtimeID))
	if trimmed == "" || id == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(trimmed), "runtimes", id)
}

func resolveMirrors(explicitBase string, configured, defaults []string, fallback string) []string {
	if explicit := strings.TrimRight(strings.TrimSpace(explicitBase), "/"); explicit != "" {
		return []string{explicit}
	}
	source := defaults
	if len(configured) > 0 {
		source = configured
	}
	out := make([]string, 0, len(source))
	for _, m := range source {
		if clean := strings.TrimRight(strings.TrimSpace(m), "/"); clean != "" {
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return []string{fallback}
	}
	return out
}

func validateWindowsArch(targetOS, targetArch, label, nonWinFix string) (string, error) {
	goos := strings.TrimSpace(targetOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(targetArch)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	if !strings.EqualFold(goos, "windows") {
		return "", &ui.UserError{
			Title: fmt.Sprintf("当前平台不支持自动托管 Windows %s", label),
			Cause: fmt.Sprintf("%s 自动托管仅面向 Windows；当前平台为 %s/%s。", label, goos, goarch),
			Fix:   []string{nonWinFix},
		}
	}
	if goarch != "amd64" && goarch != "arm64" {
		return "", &ui.UserError{
			Title:    "不支持的 CPU 架构",
			Cause:    fmt.Sprintf("当前架构 %s 不受 Windows %s 支持。", goarch, label),
			Fix:      []string{"请使用 64 位 Windows（x64 或 arm64）。"},
			ExitCode: ui.ExitEnvBlocked,
		}
	}
	return goarch, nil
}

type managedRuntimePaths struct {
	appHome    string
	runtimeDir string
	stageDir   string
	cacheDir   string
}

func resolveManagedRuntimePaths(appHome, runtimeID, label string) (managedRuntimePaths, error) {
	cleanHome := strings.TrimSpace(appHome)
	if cleanHome == "" {
		return managedRuntimePaths{}, fmt.Errorf("%s: AppHome 不能为空", label)
	}
	p := managedRuntimePaths{
		appHome:    cleanHome,
		runtimeDir: RuntimeDir(cleanHome, runtimeID),
		cacheDir:   filepath.Join(cleanHome, "cache"),
	}
	p.stageDir = p.runtimeDir + ".staging"
	for _, dir := range []string{p.runtimeDir, p.stageDir, p.cacheDir} {
		if _, err := fsutil.EnsureStrictDescendant(cleanHome, dir); err != nil {
			return managedRuntimePaths{}, fmt.Errorf("校验 %s 目录安全边界失败：%w", label, err)
		}
	}
	return p, nil
}

func runBoundedVersionProbe(
	ctx context.Context,
	runner CommandRunner,
	timeout time.Duration,
	binPath string,
	args []string,
	extraEnv []string,
) (string, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if runner != nil {
		out, err := runner(probeCtx, binPath, args, extraEnv)
		if err != nil {
			return out, err
		}
		return cmdutil.FirstVersionLine([]byte(out), nil), nil
	}
	return cmdutil.RunVersionProbe(probeCtx, binPath, args, nil)
}

// replaceDirectoryAtomically swaps stageDir into targetDir without deleting targetDir first.
func replaceDirectoryAtomically(stageDir, targetDir string, renameFn func(oldpath, newpath string) error) error {
	if renameFn == nil {
		renameFn = fsutil.RenameWithRetry
	}
	if err := os.MkdirAll(filepath.Dir(targetDir), 0o755); err != nil {
		return err
	}
	oldDir := targetDir + ".old"
	hadExisting := false
	if _, err := os.Stat(targetDir); err == nil {
		hadExisting = true
		_ = fsutil.RemoveAllWithRetry(oldDir)
		if err := renameFn(targetDir, oldDir); err != nil {
			_ = fsutil.RemoveAllWithRetry(stageDir)
			return fmt.Errorf("备份现有目录失败：%w", err)
		}
	}
	if err := renameFn(stageDir, targetDir); err != nil {
		if hadExisting {
			if rbErr := renameFn(oldDir, targetDir); rbErr != nil {
				_ = fsutil.RenameWithRetry(oldDir, targetDir)
			}
		}
		_ = fsutil.RemoveAllWithRetry(stageDir)
		return err
	}
	if hadExisting {
		_ = fsutil.RemoveAllWithRetry(oldDir)
	}
	return nil
}

type runtimeRegistration struct {
	AppHome     string
	RuntimeID   string
	Label       string
	InstallDir  string
	PathDir     string
	Version     string
	UsedByAgent string
	State       *state.State
	PathStore   PathStore
}

func recordRuntimeInstallAndPath(reg runtimeRegistration) error {
	if reg.State != nil {
		rt := reg.State.EnsureRuntime(reg.RuntimeID)
		rt.InstallDir = reg.InstallDir
		rt.Version = reg.Version
		if agentID := strings.TrimSpace(reg.UsedByAgent); agentID != "" {
			reg.State.AddRuntimeUser(reg.RuntimeID, agentID)
		}
	}

	pathStore := reg.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := AddUserPathEntries(pathStore, []string{reg.PathDir})
	if err != nil {
		if reg.State != nil && reg.AppHome != "" {
			_ = state.Save(reg.AppHome, reg.State)
		}
		return &ui.UserError{
			Title: fmt.Sprintf("写入 %s 用户 PATH 失败", reg.Label),
			Cause: err.Error(),
			Fix:   []string{"请检查安全软件是否拦截了当前用户环境变量修改，或手动将 " + reg.PathDir + " 加入当前用户 PATH。"},
			Err:   err,
		}
	}

	if reg.State != nil {
		for _, p := range added {
			reg.State.AddRuntimePathEntry(reg.RuntimeID, p)
		}
		reg.State.AddRuntimePathEntry(reg.RuntimeID, reg.PathDir)
		if reg.AppHome != "" {
			if err := state.Save(reg.AppHome, reg.State); err != nil {
				return fmt.Errorf("保存 %s 安装状态失败：%w", reg.Label, err)
			}
		}
	}
	return nil
}

func uninstallManagedRuntime(appHome, runtimeID, label string, st *state.State) error {
	cleanHome := strings.TrimSpace(appHome)
	runtimeDir := RuntimeDir(cleanHome, runtimeID)
	if st != nil {
		if rt := st.Runtimes[runtimeID]; rt != nil && strings.TrimSpace(rt.InstallDir) != "" {
			runtimeDir = strings.TrimSpace(rt.InstallDir)
		}
	}
	if err := fsutil.RemoveStrictDescendant(cleanHome, runtimeDir); err != nil {
		return fmt.Errorf("删除托管 %s 目录失败：%w", label, err)
	}
	_ = fsutil.RemoveStrictDescendant(cleanHome, runtimeDir+".old")
	_ = fsutil.RemoveStrictDescendant(cleanHome, runtimeDir+".staging")
	if runtimesRoot := filepath.Join(cleanHome, "runtimes"); runtimesRoot != "" {
		if _, rErr := fsutil.EnsureStrictDescendant(cleanHome, runtimesRoot); rErr == nil {
			_ = os.Remove(runtimesRoot)
		}
	}
	if st != nil {
		st.RemoveRuntime(runtimeID)
	}
	return nil
}
