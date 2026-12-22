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
	"github.com/dingjiai/agent-onboard/internal/i18n"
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
			Title: i18n.Tf("当前平台不支持自动托管 Windows %s", "Managed Windows %s is not supported on this platform", label),
			Cause: i18n.Tf("%s 自动托管仅面向 Windows；当前平台为 %s/%s。", "Managed %s is only supported on Windows; current platform is %s/%s.", label, goos, goarch),
			Fix:   []string{nonWinFix},
		}
	}
	if goarch != "amd64" && goarch != "arm64" {
		return "", &ui.UserError{
			Title:    i18n.T("不支持的 CPU 架构", "Unsupported CPU architecture"),
			Cause:    i18n.Tf("当前架构 %s 不受 Windows %s 支持。", "Architecture %s is not supported for Windows %s.", goarch, label),
			Fix:      []string{i18n.T("请使用 64 位 Windows（x64 或 arm64）。", "Please use 64-bit Windows (x64 or arm64).")},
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
		return managedRuntimePaths{}, fmt.Errorf(i18n.T("%s: AppHome 不能为空", "%s: AppHome cannot be empty"), label)
	}
	p := managedRuntimePaths{
		appHome:    cleanHome,
		runtimeDir: RuntimeDir(cleanHome, runtimeID),
		cacheDir:   filepath.Join(cleanHome, "cache"),
	}
	p.stageDir = p.runtimeDir + ".staging"
	for _, dir := range []string{p.runtimeDir, p.stageDir, p.cacheDir} {
		if _, err := fsutil.EnsureStrictDescendant(cleanHome, dir); err != nil {
			return managedRuntimePaths{}, fmt.Errorf(i18n.T("校验 %s 目录安全边界失败：%w", "failed to verify %s directory safety boundary: %w"), label, err)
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
	return cmdutil.RunVersionProbe(probeCtx, binPath, args, extraEnv)
}

// replaceDirectoryAtomically swaps stageDir into targetDir without deleting targetDir first.
func replaceDirectoryAtomically(stageDir, targetDir string, renameFn func(oldpath, newpath string) error) error {
	if renameFn == nil {
		renameFn = fsutil.RenameDirWithRetry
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
			return fmt.Errorf(i18n.T("备份现有目录失败：%w", "failed to back up existing directory: %w"), err)
		}
	}
	if err := renameFn(stageDir, targetDir); err != nil {
		if hadExisting {
			if rbErr := renameFn(oldDir, targetDir); rbErr != nil {
				_ = fsutil.RenameDirWithRetry(oldDir, targetDir)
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
	InstallKind string
	Label       string
	InstallDir  string
	PathDir     string
	Version     string
	State       *state.State
	PathStore   PathStore
}

// ReconcileManagedRuntime idempotently promotes pathDir in user PATH and persists runtime state.
func ReconcileManagedRuntime(appHome, id, kind, label, installDir, pathDir, version string, st *state.State, ps PathStore) error {
	return recordRuntimeInstallAndPath(runtimeRegistration{
		AppHome: appHome, RuntimeID: id, InstallKind: kind, Label: label,
		InstallDir: installDir, PathDir: pathDir, Version: strings.TrimSpace(version), State: st, PathStore: ps,
	})
}

func recordRuntimeInstallAndPath(reg runtimeRegistration) error {
	if reg.State != nil {
		rt := reg.State.EnsureRuntime(reg.RuntimeID)
		rt.InstallDir = reg.InstallDir
		if v := strings.TrimSpace(reg.Version); v != "" {
			rt.Version = v
		}
		if strings.TrimSpace(reg.InstallKind) != "" {
			rt.InstallKind = strings.TrimSpace(reg.InstallKind)
		}
		if rt.InstalledAt.IsZero() {
			rt.InstalledAt = time.Now().UTC()
		}
	}

	pathStore := reg.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := PromoteUserPathEntries(pathStore, []string{reg.PathDir})
	if err != nil {
		if reg.State != nil && reg.AppHome != "" {
			_ = state.Save(reg.AppHome, reg.State)
		}
		return &ui.UserError{
			Title: i18n.Tf("写入 %s 用户 PATH 失败", "Failed to add %s to user PATH", reg.Label),
			Cause: err.Error(),
			Fix:   []string{i18n.Tf("请检查安全软件是否拦截了当前用户环境变量修改，或手动将 %s 加入当前用户 PATH。", "Check whether security software blocked modifying user environment variables, or manually add %s to your user PATH.", reg.PathDir)},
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
				return StateSaveAfterInstallErr(reg.Label, err)
			}
		}
	}
	return nil
}

// StateSaveAfterInstallErr returns an honest partial-success error when a program
// finished installing or updating, but persisting state.json failed.
func StateSaveAfterInstallErr(displayName string, err error) *ui.UserError {
	return &ui.UserError{
		Title: i18n.Tf("%s 已安装完成，但保存托管记录失败", "%s was installed, but saving its state record failed", displayName),
		Cause: i18n.Tf("程序本身已安装或更新成功，但写入 state.json 失败（%v）。程序可正常使用，但工具可能无法将其识别为托管安装。", "The program was installed or updated, but writing state.json failed (%v). The program is usable, though this tool may not recognize it as a managed installation.", err),
		Fix:   []string{i18n.T("请检查应用数据目录权限或磁盘空间。", "Check permissions and free disk space for the app data directory.")},
		Err:   err,
	}
}
