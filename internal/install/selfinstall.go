package install

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// IsGoTestBinary reports whether exePath looks like a `go test` binary (`*.test` or `*.test.exe`).
func IsGoTestBinary(exePath string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(exePath)))
	return strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe")
}

// EnsureSelfInstalled copies currentExe into <appHome>\bin\agent-onboard.exe (if different),
// registers <appHome>\bin in the user's persistent PATH, and records it in st.
// It skips empty paths and Go test binaries (`*.test` / `*.test.exe`).
func EnsureSelfInstalled(appHome, currentExe string, st *state.State, pathStore PathStore) error {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(currentExe) == "" {
		return nil
	}
	if IsGoTestBinary(currentExe) {
		return nil
	}
	return ensureSelfInstalled(appHome, currentExe, st, pathStore)
}

// EnsureSelfInstalledExplicit performs the same self-install as EnsureSelfInstalled
// without skipping Go test binary names (intended for explicit Engine.SelfExePath injection).
func EnsureSelfInstalledExplicit(appHome, currentExe string, st *state.State, pathStore PathStore) error {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(currentExe) == "" {
		return nil
	}
	return ensureSelfInstalled(appHome, currentExe, st, pathStore)
}

func ensureSelfInstalled(appHome, currentExe string, st *state.State, pathStore PathStore) error {
	binDir := filepath.Join(appHome, "bin")
	targetExe := filepath.Join(binDir, "agent-onboard.exe")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("创建程序安装目录失败：%w", err)
	}

	cleanCur := filepath.Clean(currentExe)
	cleanTarget := filepath.Clean(targetExe)
	if !sameFilePath(cleanCur, cleanTarget) {
		if err := copyAndSwapBinary(cleanCur, cleanTarget); err != nil {
			return &ui.UserError{
				Title: "安装 agent-onboard 本体到用户目录失败",
				Cause: err.Error(),
				Fix:   []string{"请检查安全软件是否拦截了目录：" + binDir},
				Err:   err,
			}
		}
	}

	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := AddUserPathEntries(pathStore, []string{binDir})
	if err != nil {
		return &ui.UserError{
			Title: "将 agent-onboard 加入用户 PATH 失败",
			Cause: err.Error(),
			Fix:   []string{"请手动将目录加入当前用户 PATH：" + binDir},
			Err:   err,
		}
	}

	if st != nil {
		st.ManagedBinDir = binDir
		for _, p := range added {
			st.AddPathEntry(p)
		}
		// Always track managed binDir so uninstall cleanly removes it from user PATH
		// even if it had already been added during an earlier interrupted run.
		st.AddPathEntry(binDir)
	}
	return nil
}

func copyAndSwapBinary(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("读取当前程序失败：%w", err)
	}
	defer src.Close()

	dstDir := filepath.Dir(dstPath)
	tmpFile, err := os.CreateTemp(dstDir, "agent-onboard.exe.tmp.*")
	if err != nil {
		return fmt.Errorf("创建临时程序文件失败：%w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = state.RemoveAllWithRetry(tmpPath)
		}
	}()

	if _, err := io.Copy(tmpFile, src); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("复制程序文件失败：%w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("同步临时程序文件失败：%w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("关闭临时程序文件失败：%w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, 0o755)
	}

	hadExisting := false
	oldPath := dstPath + ".old"
	if _, err := os.Stat(dstPath); err == nil {
		hadExisting = true
		_ = state.RemoveAllWithRetry(oldPath)
		if err := state.RenameWithRetry(dstPath, oldPath); err != nil {
			return fmt.Errorf("备份旧版程序失败：%w", err)
		}
	}
	if err := state.RenameWithRetry(tmpPath, dstPath); err != nil {
		if hadExisting {
			_ = state.RenameWithRetry(oldPath, dstPath)
		}
		return fmt.Errorf("写入目标程序失败：%w", err)
	}
	cleanupTmp = false
	if hadExisting {
		_ = state.RemoveAllWithRetry(oldPath)
	}
	return nil
}

// CleanupStaleOldBinaries performs best-effort cleanup of leftover .old binaries
// and directories from previous self-updates or atomic Node swaps.
func CleanupStaleOldBinaries(appHome, currentExe string) {
	var targets []string
	if cleanExe := strings.TrimSpace(currentExe); cleanExe != "" {
		targets = append(targets, cleanExe+".old")
	}
	if cleanHome := strings.TrimSpace(appHome); cleanHome != "" {
		targets = append(targets,
			filepath.Join(cleanHome, "bin", "agent-onboard.exe.old"),
			filepath.Join(cleanHome, "bin", "agent-onboard.old"),
			filepath.Join(cleanHome, "node.old"),
		)
	}
	seen := map[string]struct{}{}
	for _, target := range targets {
		clean := filepath.Clean(target)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if _, err := os.Stat(clean); err == nil {
			_ = state.RemoveAllWithRetry(clean)
		}
	}
}

func sameFilePath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}
