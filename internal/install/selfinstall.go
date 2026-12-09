package install

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/selfupdate"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

var probeSelfVersionFn = defaultProbeSelfVersion

func IsGoTestBinary(exePath string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(exePath)))
	return strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe")
}

func EnsureSelfInstalled(appHome, currentExe string, st *state.State, pathStore PathStore) error {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(currentExe) == "" || IsGoTestBinary(currentExe) {
		return nil
	}
	return ensureSelfInstalled(appHome, currentExe, "", st, pathStore)
}

func EnsureSelfInstalledWithVersion(appHome, currentExe, currentVersion string, st *state.State, pathStore PathStore) error {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(currentExe) == "" || IsGoTestBinary(currentExe) {
		return nil
	}
	return ensureSelfInstalled(appHome, currentExe, currentVersion, st, pathStore)
}

func EnsureSelfInstalledExplicit(appHome, currentExe string, st *state.State, pathStore PathStore) error {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(currentExe) == "" {
		return nil
	}
	return ensureSelfInstalled(appHome, currentExe, "", st, pathStore)
}

func ensureSelfInstalled(appHome, currentExe, currentVersion string, st *state.State, pathStore PathStore) error {
	cleanHome := strings.TrimSpace(appHome)
	binDir := filepath.Join(cleanHome, "bin")
	if _, err := fsutil.EnsureStrictDescendant(cleanHome, binDir); err != nil {
		return fmt.Errorf("校验程序安装目录安全边界失败：%w", err)
	}
	exeName := "agent-onboard"
	if runtime.GOOS == "windows" || strings.HasSuffix(strings.ToLower(strings.TrimSpace(currentExe)), ".exe") {
		exeName = "agent-onboard.exe"
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("创建程序安装目录失败：%w", err)
	}

	cleanCur, cleanTarget := filepath.Clean(currentExe), filepath.Join(binDir, exeName)
	if !fsutil.SamePath(cleanCur, cleanTarget) {
		skip := false
		if fi, err := os.Stat(cleanTarget); err == nil && fi.Mode().IsRegular() {
			skip = sameFileSHA256(cleanCur, cleanTarget) || shouldSkipDowngrade(cleanCur, currentVersion, cleanTarget, st)
		}
		if !skip {
			if err := copyAndSwapBinary(cleanCur, cleanTarget); err != nil {
				return &ui.UserError{
					Title: "安装 agent-onboard 本体到用户目录失败",
					Cause: err.Error(),
					Fix:   []string{"请检查安全软件是否拦截了目录：" + binDir},
					Err:   err,
				}
			}
		}
	}

	if st != nil {
		st.SelfBinDir = binDir
	}
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	added, err := AddUserPathEntries(pathStore, []string{binDir})
	if err != nil {
		if st != nil && cleanHome != "" {
			_ = state.Save(cleanHome, st)
		}
		return &ui.UserError{
			Title: "将 agent-onboard 加入用户 PATH 失败",
			Cause: err.Error(),
			Fix:   []string{"请手动将目录加入当前用户 PATH：" + binDir},
			Err:   err,
		}
	}
	if st != nil {
		for _, p := range added {
			st.AddSelfPathEntry(p)
		}
		st.AddSelfPathEntry(binDir)
	}
	return nil
}

func sameFileSHA256(a, b string) bool {
	ia, ea := os.Stat(a)
	ib, eb := os.Stat(b)
	if ea != nil || eb != nil || !ia.Mode().IsRegular() || !ib.Mode().IsRegular() || ia.Size() != ib.Size() {
		return false
	}
	hashFile := func(p string) ([sha256.Size]byte, bool) {
		var z [sha256.Size]byte
		f, err := os.Open(p)
		if err != nil {
			return z, false
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return z, false
		}
		copy(z[:], h.Sum(nil))
		return z, true
	}
	sa, oa := hashFile(a)
	sb, ob := hashFile(b)
	return oa && ob && sa == sb
}

func defaultProbeSelfVersion(exePath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := cmdutil.RunVersionProbe(ctx, exePath, []string{"--version"}, nil)
	if err != nil {
		return ""
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) >= 2 && strings.EqualFold(strings.TrimSuffix(fields[0], ".exe"), "agent-onboard") {
		return fields[1]
	}
	if len(fields) > 0 {
		return fields[0]
	}
	return ""
}

func shouldSkipDowngrade(cleanCur, currentVersion, cleanTarget string, st *state.State) bool {
	srcVer := strings.TrimSpace(currentVersion)
	if srcVer == "" && probeSelfVersionFn != nil {
		srcVer = strings.TrimSpace(probeSelfVersionFn(cleanCur))
	}
	if srcVer == "" {
		return false
	}
	dstVer := ""
	if probeSelfVersionFn != nil {
		dstVer = strings.TrimSpace(probeSelfVersionFn(cleanTarget))
	}
	if dstVer == "" && st != nil {
		dstVer = strings.TrimSpace(st.ToolVersion)
	}
	if dstVer == "" {
		return false
	}
	if srcVer == "dev" {
		if _, err := selfupdate.ParseSemVer(dstVer); err == nil {
			return !strings.HasSuffix(dstVer, "-dev")
		}
		return false
	}
	cmpRes, err := selfupdate.CompareSemVer(srcVer, dstVer)
	return err == nil && cmpRes < 0
}

func copyAndSwapBinary(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("读取当前程序失败：%w", err)
	}
	defer src.Close()

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), filepath.Base(dstPath)+".tmp.*")
	if err != nil {
		return fmt.Errorf("创建临时程序文件失败：%w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = fsutil.RemoveAllWithRetry(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("复制程序文件失败：%w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("同步临时程序文件失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时程序文件失败：%w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmpPath, 0o755)
	}

	oldPath := dstPath + ".old"
	hadExisting := false
	if _, err := os.Stat(dstPath); err == nil {
		hadExisting = true
		_ = fsutil.RemoveAllWithRetry(oldPath)
		if err := fsutil.RenameWithRetry(dstPath, oldPath); err != nil {
			return fmt.Errorf("备份旧版程序失败：%w", err)
		}
	}
	if err := fsutil.ReplaceFile(tmpPath, dstPath); err != nil {
		if hadExisting {
			if fsutil.RenameWithRetry(oldPath, dstPath) != nil {
				_ = fsutil.ReplaceFile(oldPath, dstPath)
			}
		}
		return fmt.Errorf("写入目标程序失败：%w", err)
	}
	cleanup = false
	if hadExisting {
		_ = fsutil.RemoveAllWithRetry(oldPath)
	}
	return nil
}

// CleanupStaleOldBinaries performs best-effort cleanup of leftover .old/.new/.part/.tmp/.stage artifacts.
func CleanupStaleOldBinaries(appHome, currentExe string) {
	if cleanExe := strings.TrimSpace(currentExe); cleanExe != "" {
		p := filepath.Clean(cleanExe)
		sweepStaleDir(filepath.Dir(p), strings.ToLower(filepath.Base(p)))
	}
	if cleanHome := strings.TrimSpace(appHome); cleanHome != "" {
		if nodeDir := RuntimeDir(cleanHome, "node"); nodeDir != "" {
			_ = fsutil.RemoveStrictDescendant(cleanHome, nodeDir+".old")
			_ = fsutil.RemoveStrictDescendant(cleanHome, nodeDir+".staging")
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
