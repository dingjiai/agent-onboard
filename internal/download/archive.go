package download

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
)

const (
	// DefaultMaxExtractTotalBytes bounds total uncompressed output across a zip archive (2 GiB).
	DefaultMaxExtractTotalBytes int64 = 2 << 30
	// DefaultMaxExtractFileBytes bounds a single uncompressed entry inside a zip archive (512 MiB).
	DefaultMaxExtractFileBytes int64 = 512 << 20
	// DefaultMaxExtractEntries bounds the maximum number of entries permitted in a zip archive.
	DefaultMaxExtractEntries int = 50000
)

// ExtractOptions configures hardened ZIP extraction (`NS-P0-4`).
type ExtractOptions struct {
	// StripTopDir strips a single shared top-level directory inside the archive when true.
	StripTopDir bool
	// MaxTotalBytes caps total uncompressed bytes written across all entries (<= 0 uses DefaultMaxExtractTotalBytes).
	MaxTotalBytes int64
	// MaxFileBytes caps uncompressed bytes written for any single entry (<= 0 uses DefaultMaxExtractFileBytes).
	MaxFileBytes int64
	// MaxEntries caps total archive entries inspected (<= 0 uses DefaultMaxExtractEntries).
	MaxEntries int
}

// ExtractZip safely extracts zipPath into destDir with Zip Slip, symlink, and zip-bomb protection.
// When stripTopDir is true, a single shared top-level directory inside the zip is stripped.
func ExtractZip(zipPath, destDir string, stripTopDir bool) error {
	return ExtractZipWithOptions(zipPath, destDir, ExtractOptions{
		StripTopDir: stripTopDir,
	})
}

// ExtractZipWithOptions safely extracts zipPath into destDir enforcing configurable
// entry-count, single-file, and total uncompressed byte quotas (`NS-P0-4`).
func ExtractZipWithOptions(zipPath, destDir string, opts ExtractOptions) error {
	if strings.TrimSpace(destDir) == "" {
		return errors.New("解压目标目录不能为空")
	}
	maxTotal := opts.MaxTotalBytes
	if maxTotal <= 0 {
		maxTotal = DefaultMaxExtractTotalBytes
	}
	maxFile := opts.MaxFileBytes
	if maxFile <= 0 {
		maxFile = DefaultMaxExtractFileBytes
	}
	maxEntries := opts.MaxEntries
	if maxEntries <= 0 {
		maxEntries = DefaultMaxExtractEntries
	}

	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("打开压缩包失败：%w", err)
	}
	defer r.Close()

	if len(r.File) > maxEntries {
		return fmt.Errorf("压缩包条目数量（%d）超过安全上限（%d）", len(r.File), maxEntries)
	}

	// Pre-validate every entry's raw path and file mode BEFORE writing any files
	// or stripping top-level prefixes, and determine any shared top-level directory.
	normalizedEntries := make([]string, len(r.File))
	sharedTopDir := ""
	allHaveTopDir := true
	sawAnyEntry := false

	for i, f := range r.File {
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf("压缩包包含不安全的符号链接条目：%s", f.Name)
		}
		if mode&(os.ModeDevice|os.ModeNamedPipe|os.ModeSocket|os.ModeCharDevice|os.ModeIrregular) != 0 {
			return fmt.Errorf("压缩包包含不安全的特殊文件条目：%s", f.Name)
		}
		if !f.FileInfo().IsDir() && f.UncompressedSize64 > uint64(maxFile) {
			return fmt.Errorf("压缩包单文件体积超过安全上限（%d 字节）：%s", maxFile, f.Name)
		}

		cleanRel, err := validateRawZipEntryName(f.Name)
		if err != nil {
			return err
		}
		normalizedEntries[i] = cleanRel
		if cleanRel == "" {
			continue
		}
		sawAnyEntry = true
		if opts.StripTopDir {
			top, _, hasSlash := strings.Cut(cleanRel, "/")
			if !hasSlash && !f.FileInfo().IsDir() {
				allHaveTopDir = false
			} else if top == "" {
				allHaveTopDir = false
			} else if sharedTopDir == "" {
				sharedTopDir = top
			} else if sharedTopDir != top {
				allHaveTopDir = false
			}
		}
	}

	if opts.StripTopDir && sawAnyEntry && !allHaveTopDir {
		return errors.New("压缩包顶层结构不一致：包含多个不同的顶层目录或散落根文件，已拒绝剥离解压")
	}

	absDest, err := filepath.Abs(filepath.Clean(destDir))
	if err != nil {
		return fmt.Errorf("解析解压目录绝对路径失败：%w", err)
	}
	if err := fsutil.RetryFileOp(func() error {
		return os.MkdirAll(absDest, 0o755)
	}); err != nil {
		return err
	}

	var totalExtracted int64
	for i, f := range r.File {
		relName := normalizedEntries[i]
		if relName == "" {
			continue
		}
		if opts.StripTopDir && sharedTopDir != "" {
			if relName == sharedTopDir {
				continue
			}
			relName = strings.TrimPrefix(relName, sharedTopDir+"/")
			if relName == "" {
				continue
			}
		}

		cleanTarget := filepath.Join(absDest, filepath.FromSlash(relName))
		if !isWithinDestDir(absDest, cleanTarget) {
			return fmt.Errorf("压缩包包含非法路径：%s", f.Name)
		}
		if err := fsutil.CheckNoSymlinkAncestors(cleanTarget, absDest); err != nil {
			return fmt.Errorf("解压目标路径存在不安全链接 %s：%w", f.Name, err)
		}

		if f.FileInfo().IsDir() {
			if err := fsutil.RetryFileOp(func() error {
				return os.MkdirAll(cleanTarget, 0o755)
			}); err != nil {
				return err
			}
			continue
		}

		if err := fsutil.RetryFileOp(func() error {
			return os.MkdirAll(filepath.Dir(cleanTarget), 0o755)
		}); err != nil {
			return err
		}

		remainingTotal := maxTotal - totalExtracted
		if remainingTotal < 0 {
			return fmt.Errorf("压缩包总解压体积超过安全上限（%d 字节）", maxTotal)
		}

		var written int64
		if err := fsutil.RetryFileOp(func() error {
			n, err := extractZipFileWithQuota(f, cleanTarget, maxFile, remainingTotal)
			written = n
			return err
		}); err != nil {
			return err
		}
		totalExtracted += written
	}

	return nil
}

// validateRawZipEntryName validates a raw zip header Name BEFORE any StripTopDir
// transformation so malformed entries like "../dir/evil.txt", "/etc/passwd", or
// "C:/evil.txt" are always rejected rather than accidentally sanitized into destDir.
func validateRawZipEntryName(rawName string) (string, error) {
	if strings.ContainsRune(rawName, 0) {
		return "", fmt.Errorf("压缩包包含非法空字节路径：%q", rawName)
	}
	slashed := strings.ReplaceAll(rawName, `\`, "/")
	if strings.HasPrefix(slashed, "/") {
		return "", fmt.Errorf("压缩包包含非法绝对路径：%s", rawName)
	}
	if len(slashed) >= 2 && ((slashed[0] >= 'A' && slashed[0] <= 'Z') || (slashed[0] >= 'a' && slashed[0] <= 'z')) && slashed[1] == ':' {
		return "", fmt.Errorf("压缩包包含非法盘符路径：%s", rawName)
	}

	trimmed := strings.TrimSuffix(slashed, "/")
	if trimmed == "" {
		return "", nil
	}

	parts := strings.Split(trimmed, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, seg := range parts {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", fmt.Errorf("压缩包包含非法上级跳转路径：%s", rawName)
		default:
			if strings.Contains(seg, ":") {
				return "", fmt.Errorf("压缩包路径段包含非法冒号字符：%s", rawName)
			}
			cleanParts = append(cleanParts, seg)
		}
	}
	return strings.Join(cleanParts, "/"), nil
}

// isWithinDestDir verifies via filepath.Rel that cleanTarget is equal to or strictly
// inside cleanDest, handling drive roots such as `C:\` and `/` without double-separator bugs.
func isWithinDestDir(cleanDest, cleanTarget string) bool {
	base := filepath.Clean(cleanDest)
	target := filepath.Clean(cleanTarget)
	if !strings.EqualFold(filepath.VolumeName(base), filepath.VolumeName(target)) {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return false
	}
	return rel != ""
}

func extractZipFileWithQuota(f *zip.File, targetPath string, maxFileBytes, remainingTotalBytes int64) (int64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	// Clear read-only mode on an existing regular target file before O_TRUNC overwrite.
	if info, statErr := os.Lstat(targetPath); statErr == nil {
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return 0, fmt.Errorf("拒绝覆盖目标符号链接或特殊文件：%s", targetPath)
		}
		if info.Mode().Perm()&0o200 == 0 {
			_ = os.Chmod(targetPath, 0o644)
		}
	}

	mode := f.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	mode |= 0o200

	out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, err
	}
	closed := false
	cleanupPartial := false
	defer func() {
		if !closed {
			_ = out.Close()
		}
		if cleanupPartial {
			_ = os.Remove(targetPath)
		}
	}()

	effectiveCap := maxFileBytes
	exceededTotal := false
	if remainingTotalBytes < effectiveCap {
		effectiveCap = remainingTotalBytes
		exceededTotal = true
	}

	limited := io.LimitReader(rc, effectiveCap+1)
	written, copyErr := io.Copy(out, limited)
	if copyErr != nil {
		cleanupPartial = true
		return 0, copyErr
	}
	if written > effectiveCap {
		cleanupPartial = true
		if exceededTotal {
			return 0, fmt.Errorf("压缩包总解压体积超过安全上限：%s", f.Name)
		}
		return 0, fmt.Errorf("压缩包单文件解压体积超过安全上限（%d 字节）：%s", maxFileBytes, f.Name)
	}

	closed = true
	if err := out.Close(); err != nil {
		cleanupPartial = true
		return 0, err
	}
	return written, nil
}
