package diagbundle

import (
	"archive/zip"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/redact"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// replaceFileFn is a package-internal hook so unit tests can deterministically
// verify .part cleanup on atomic replacement failures.
var replaceFileFn = fsutil.ReplaceFile

type outputCandidate struct {
	label        string
	dir          string
	mustPreExist bool
	isDesktop    bool
}

func checkOutputTargetSafe(targetPath string) error {
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return err
	}
	absDir := filepath.Dir(absTarget)

	if dirInfo, lErr := lstatFn(absDir); lErr == nil {
		if dirInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return fmt.Errorf("%w: 输出目录 %q 为符号链接或重解析点", fsutil.ErrContainmentViolation, absDir)
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return lErr
	}

	if fileInfo, lErr := lstatFn(absTarget); lErr == nil {
		if fileInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return fmt.Errorf("%w: 输出路径 %q 为符号链接或重解析点", fsutil.ErrContainmentViolation, absTarget)
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return lErr
	}

	return fsutil.CheckNoSymlinkAncestors(absTarget, absDir)
}

func writeExplicitOutput(
	explicit, defaultFilename string,
	allEntries []bundleEntry,
	includedNames, truncatedLogs, warnings []string,
	now time.Time,
	opts Options,
) (Result, error) {
	targetPath := filepath.Clean(explicit)
	if linfo, err := lstatFn(targetPath); err == nil {
		if linfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return Result{}, fmt.Errorf("拒绝写入符号链接或重解析点输出路径：%s", targetPath)
		}
		if linfo.IsDir() {
			targetPath = filepath.Join(targetPath, defaultFilename)
		}
	}
	if err := checkOutputTargetSafe(targetPath); err != nil {
		return Result{}, fmt.Errorf("校验诊断包输出路径安全性失败：%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o700); err != nil {
		return Result{}, fmt.Errorf("创建诊断包输出目录失败：%w", err)
	}
	if err := checkOutputTargetSafe(targetPath); err != nil {
		return Result{}, fmt.Errorf("校验诊断包输出路径安全性失败：%w", err)
	}
	written, err := writeZipAtomic(targetPath, allEntries, now, opts.ExtraDeniedFiles, opts.ExtraExcludedDirs)
	if err != nil {
		return Result{}, fmt.Errorf("写入诊断包失败：%w", err)
	}
	return Result{
		Path:          targetPath,
		FilesIncluded: includedNames,
		TruncatedLogs: truncatedLogs,
		Warnings:      warnings,
		BytesWritten:  written,
	}, nil
}

func writeFallbackOutput(
	defaultFilename string,
	allEntries []bundleEntry,
	includedNames, truncatedLogs, warnings []string,
	now time.Time,
	masker *redact.PathMasker,
	secrets []string,
	opts Options,
) (Result, error) {
	candidates, candWarnings := resolveOutputCandidates(opts, masker, secrets)
	warnings = append(warnings, candWarnings...)
	if len(candidates) == 0 {
		return Result{}, errors.New("无法定位任何可用的诊断包输出目录")
	}

	var lastErr error
	for _, cand := range candidates {
		if cand.mustPreExist {
			info, err := lstatFn(cand.dir)
			if err != nil || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !info.IsDir() {
				if err == nil {
					if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
						err = errors.New("目标目录为符号链接或重解析点")
					} else {
						err = errors.New("目标路径不是目录")
					}
				}
				warnings = append(warnings, formatFallbackWarning(cand, err, secrets))
				lastErr = err
				continue
			}
		} else {
			if err := os.MkdirAll(cand.dir, 0o700); err != nil {
				warnings = append(warnings, formatFallbackWarning(cand, err, secrets))
				lastErr = err
				continue
			}
		}

		targetPath := filepath.Join(cand.dir, defaultFilename)
		if err := checkOutputTargetSafe(targetPath); err != nil {
			warnings = append(warnings, formatFallbackWarning(cand, err, secrets))
			lastErr = err
			continue
		}
		written, err := writeZipAtomic(targetPath, allEntries, now, opts.ExtraDeniedFiles, opts.ExtraExcludedDirs)
		if err == nil {
			return Result{
				Path:          targetPath,
				FilesIncluded: includedNames,
				TruncatedLogs: truncatedLogs,
				Warnings:      warnings,
				BytesWritten:  written,
			}, nil
		}
		warnings = append(warnings, formatFallbackWarning(cand, err, secrets))
		lastErr = err
	}

	return Result{}, fmt.Errorf("所有候选目录均无法写入诊断包：%w", lastErr)
}

func formatFallbackWarning(cand outputCandidate, err error, secrets []string) string {
	errMsg := ui.ScrubLogText(err.Error(), secrets...)
	if cand.isDesktop {
		return fmt.Sprintf("无法写入%s（可能受 Windows Defender 文件夹保护或权限限制：%s），已自动尝试其他输出目录", cand.label, errMsg)
	}
	return fmt.Sprintf("无法写入%s（%s），已自动尝试其他输出目录", cand.label, errMsg)
}

func resolveOutputCandidates(opts Options, masker *redact.PathMasker, secrets []string) ([]outputCandidate, []string) {
	var (
		cands    []outputCandidate
		warnings []string
		seen     = make(map[string]struct{})
	)
	addCand := func(label, dir string, mustPreExist, isDesktop bool) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		cands = append(cands, outputCandidate{
			label:        label,
			dir:          clean,
			mustPreExist: mustPreExist,
			isDesktop:    isDesktop,
		})
	}

	// 1. Known Desktop folder
	desktopFn := opts.DesktopDirFn
	if desktopFn == nil {
		desktopFn = defaultDesktopDir
	}
	if dir, err := desktopFn(); err == nil && strings.TrimSpace(dir) != "" {
		addCand("桌面目录", dir, true, true)
	} else if err != nil {
		warnings = append(warnings, fmt.Sprintf("无法获取桌面目录（%s），将尝试其他输出位置", scrubBundleText(err.Error(), masker, secrets)))
	}

	// 2. %USERPROFILE%\Desktop (deduped).
	// When opts.DesktopDirFn is explicitly injected in tests without UserHomeDirFn,
	// skip querying the host OS user home so tests never spill onto the host Desktop.
	if opts.UserHomeDirFn != nil {
		if home, err := opts.UserHomeDirFn(); err == nil && strings.TrimSpace(home) != "" {
			addCand("用户桌面目录", filepath.Join(home, "Desktop"), true, true)
		}
	} else if opts.DesktopDirFn == nil {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			addCand("用户桌面目录", filepath.Join(home, "Desktop"), true, true)
		}
	}

	// 3. Current working directory
	cwdFn := opts.CwdFn
	if cwdFn == nil {
		cwdFn = os.Getwd
	}
	if dir, err := cwdFn(); err == nil && strings.TrimSpace(dir) != "" {
		addCand("当前工作目录", dir, false, false)
	}

	// 4. Temp directory
	tempFn := opts.TempDirFn
	if tempFn == nil {
		tempFn = os.TempDir
	}
	if dir := tempFn(); strings.TrimSpace(dir) != "" {
		addCand("临时目录", dir, false, false)
	}

	return cands, warnings
}

func writeZipAtomic(targetPath string, entries []bundleEntry, modTime time.Time, extraDeniedFiles, extraExcludedDirs []string) (int64, error) {
	f, err := os.CreateTemp(filepath.Dir(targetPath), filepath.Base(targetPath)+".*.part")
	if err != nil {
		return 0, err
	}
	partPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = fsutil.RemoveAllWithRetry(partPath)
		}
	}()

	zw := zip.NewWriter(f)
	for _, e := range entries {
		if isDeniedNameWithExtras(e.name, extraDeniedFiles, extraExcludedDirs) {
			_ = zw.Close()
			_ = f.Close()
			return 0, fmt.Errorf("拒绝将敏感文件写入诊断包：%s", e.name)
		}
		hdr := &zip.FileHeader{
			Name:     e.name,
			Method:   zip.Deflate,
			Modified: modTime.UTC(),
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			_ = f.Close()
			return 0, err
		}
		if _, err := w.Write(e.data); err != nil {
			_ = zw.Close()
			_ = f.Close()
			return 0, err
		}
	}

	if err := zw.Close(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return 0, err
	}
	size := info.Size()
	if err := f.Close(); err != nil {
		return 0, err
	}
	if err := replaceFileFn(partPath, targetPath); err != nil {
		return 0, err
	}
	cleanup = false
	return size, nil
}
