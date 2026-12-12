package download

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
)

const (
	DefaultMaxExtractTotalBytes int64 = 2 << 30   // 2 GiB
	DefaultMaxExtractFileBytes  int64 = 512 << 20 // 512 MiB
	DefaultMaxExtractEntries    int   = 50000
)

// ExtractOptions configures quota- and path-guarded archive extraction.
type ExtractOptions struct {
	StripTopDir   bool
	MaxTotalBytes int64
	MaxFileBytes  int64
	MaxEntries    int
}

func (o ExtractOptions) withDefaults() (maxTotal, maxFile int64, maxEntries int) {
	maxTotal, maxFile, maxEntries = o.MaxTotalBytes, o.MaxFileBytes, o.MaxEntries
	if maxTotal <= 0 {
		maxTotal = DefaultMaxExtractTotalBytes
	}
	if maxFile <= 0 {
		maxFile = DefaultMaxExtractFileBytes
	}
	if maxEntries <= 0 {
		maxEntries = DefaultMaxExtractEntries
	}
	return
}

func prepareExtractDest(destDir string) (string, error) {
	if strings.TrimSpace(destDir) == "" {
		return "", errors.New(i18n.T("解压目标目录不能为空", "extraction destination directory cannot be empty"))
	}
	absDest, err := filepath.Abs(filepath.Clean(destDir))
	if err != nil {
		return "", fmt.Errorf(i18n.T("解析解压目录绝对路径失败：%w", "failed to resolve absolute extraction directory path: %w"), err)
	}
	if err := fsutil.RetryFileOp(func() error { return os.MkdirAll(absDest, 0o755) }); err != nil {
		return "", err
	}
	return absDest, nil
}

// ExtractZip safely extracts zipPath into destDir with Zip-Slip, symlink, and quota protection.
func ExtractZip(zipPath, destDir string, stripTopDir bool) error {
	return ExtractZipWithOptions(zipPath, destDir, ExtractOptions{StripTopDir: stripTopDir})
}

// ExtractZipWithOptions safely extracts zipPath into destDir enforcing entry and byte quotas.
func ExtractZipWithOptions(zipPath, destDir string, opts ExtractOptions) error {
	maxTotal, maxFile, maxEntries := opts.withDefaults()
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf(i18n.T("打开压缩包失败：%w", "failed to open archive: %w"), err)
	}
	defer r.Close()

	if len(r.File) > maxEntries {
		return fmt.Errorf(i18n.T("压缩包条目数量（%d）超过安全上限（%d）", "archive entry count (%d) exceeds safety limit (%d)"), len(r.File), maxEntries)
	}

	entries := make([]string, len(r.File))
	sharedTop, allHaveTop, sawAny := "", true, false
	for i, f := range r.File {
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf(i18n.T("压缩包包含不安全的符号链接条目：%s", "archive contains unsafe symlink entry: %s"), f.Name)
		}
		if mode&(os.ModeDevice|os.ModeNamedPipe|os.ModeSocket|os.ModeCharDevice|os.ModeIrregular) != 0 {
			return fmt.Errorf(i18n.T("压缩包包含不安全的特殊文件条目：%s", "archive contains unsafe special file entry: %s"), f.Name)
		}
		if !f.FileInfo().IsDir() && f.UncompressedSize64 > uint64(maxFile) {
			return fmt.Errorf(i18n.T("压缩包单文件体积超过安全上限（%d 字节）：%s", "archive file size exceeds safety limit (%d bytes): %s"), maxFile, f.Name)
		}
		rel, err := cleanZipEntryName(f.Name)
		if err != nil {
			return err
		}
		entries[i] = rel
		if rel == "" {
			continue
		}
		sawAny = true
		if opts.StripTopDir {
			top, _, hasSlash := strings.Cut(rel, "/")
			if (!hasSlash && !f.FileInfo().IsDir()) || top == "" || (sharedTop != "" && sharedTop != top) {
				allHaveTop = false
			} else if sharedTop == "" {
				sharedTop = top
			}
		}
	}
	if opts.StripTopDir && sawAny && !allHaveTop {
		return errors.New(i18n.T("压缩包顶层结构不一致：包含多个不同的顶层目录或散落根文件，已拒绝剥离解压", "inconsistent archive top-level structure: contains multiple top-level directories or loose root files; strip extraction refused"))
	}

	absDest, err := prepareExtractDest(destDir)
	if err != nil {
		return err
	}

	var totalExtracted int64
	for i, f := range r.File {
		rel := entries[i]
		if opts.StripTopDir && sharedTop != "" {
			if rel == sharedTop {
				continue
			}
			rel = strings.TrimPrefix(rel, sharedTop+"/")
		}
		if rel == "" {
			continue
		}
		target := filepath.Join(absDest, filepath.FromSlash(rel))
		if _, err := fsutil.EnsureStrictDescendant(absDest, target); err != nil {
			return fmt.Errorf(i18n.T("压缩包包含非法路径：%s", "archive contains illegal path: %s"), f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := fsutil.RetryFileOp(func() error { return os.MkdirAll(target, 0o755) }); err != nil {
				return err
			}
			continue
		}
		if err := fsutil.RetryFileOp(func() error { return os.MkdirAll(filepath.Dir(target), 0o755) }); err != nil {
			return err
		}
		if totalExtracted > maxTotal {
			return fmt.Errorf(i18n.T("压缩包总解压体积超过安全上限（%d 字节）", "total extracted archive size exceeds safety limit (%d bytes)"), maxTotal)
		}
		var n int64
		if err := fsutil.RetryFileOp(func() error {
			rc, oErr := f.Open()
			if oErr != nil {
				return oErr
			}
			defer rc.Close()
			written, wErr := writeBoundedFile(rc, target, f.Name, f.Mode().Perm(), maxFile, maxTotal-totalExtracted, false)
			n = written
			return wErr
		}); err != nil {
			return err
		}
		totalExtracted += n
	}
	return nil
}

// ExtractTarGz safely extracts a .tar.gz archive into destDir in a single streaming pass.
func ExtractTarGz(tarGzPath, destDir string, stripTopDir bool) error {
	return ExtractTarGzWithOptions(tarGzPath, destDir, ExtractOptions{StripTopDir: stripTopDir})
}

// ExtractTarGzWithOptions extracts a .tar.gz archive in a single streaming pass with quota,
// executable-mode, relative-symlink containment, and symlink-parent traversal protection.
func ExtractTarGzWithOptions(tarGzPath, destDir string, opts ExtractOptions) error {
	maxTotal, maxFile, maxEntries := opts.withDefaults()
	absDest, err := prepareExtractDest(destDir)
	if err != nil {
		return err
	}
	f, err := os.Open(tarGzPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	tr, sharedTop, entryCount, totalExtracted := tar.NewReader(gz), "", 0, int64(0)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		if entryCount++; entryCount > maxEntries {
			return fmt.Errorf("archive entry count (%d) exceeds safety limit (%d)", entryCount, maxEntries)
		}
		rel, err := cleanZipEntryName(hdr.Name)
		if err != nil || rel == "" {
			if err != nil {
				return err
			}
			continue
		}
		if opts.StripTopDir {
			top, rest, hasSlash := strings.Cut(rel, "/")
			if (!hasSlash && hdr.Typeflag != tar.TypeDir) || top == "" || (sharedTop != "" && sharedTop != top) {
				return errors.New("inconsistent archive top-level structure; strip extraction refused")
			}
			sharedTop = top
			if !hasSlash || rest == "" {
				continue
			}
			rel = rest
		}
		target := filepath.Join(absDest, filepath.FromSlash(rel))
		if _, err := fsutil.EnsureStrictDescendant(absDest, target); err != nil {
			return fmt.Errorf("archive contains illegal path: %s", hdr.Name)
		}
		if err := ensureNoSymlinkParent(absDest, filepath.Dir(target)); err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > maxFile {
				return fmt.Errorf("archive file size exceeds limit: %s", hdr.Name)
			}
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				var n int64
				n, err = writeBoundedFile(tr, target, hdr.Name, os.FileMode(hdr.Mode).Perm(), maxFile, maxTotal-totalExtracted, true)
				totalExtracted += n
			}
		case tar.TypeSymlink:
			link := strings.ReplaceAll(hdr.Linkname, `\`, "/")
			if link == "" || strings.ContainsRune(link, 0) || strings.HasPrefix(link, "/") || strings.Contains(link, ":") || filepath.IsAbs(hdr.Linkname) {
				return fmt.Errorf("unsafe symlink entry: %s", hdr.Name)
			}
			if _, err = fsutil.EnsureStrictDescendant(absDest, filepath.Clean(filepath.Join(filepath.Dir(target), filepath.FromSlash(link)))); err != nil {
				return fmt.Errorf("out-of-bounds symlink entry: %s", hdr.Name)
			}
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				_ = os.Remove(target)
				err = os.Symlink(filepath.FromSlash(link), target)
			}
		default:
			return fmt.Errorf("unsafe special archive entry: %s", hdr.Name)
		}
		if err != nil {
			return err
		}
	}
}

func cleanZipEntryName(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf(i18n.T("压缩包包含非法空字节路径：%q", "archive contains illegal NUL-byte path: %q"), raw)
	}
	slashed := strings.ReplaceAll(raw, `\`, "/")
	if strings.HasPrefix(slashed, "/") || strings.Contains(slashed, ":") {
		return "", fmt.Errorf(i18n.T("压缩包包含非法路径：%s", "archive contains illegal path: %s"), raw)
	}
	trimmed := strings.TrimSuffix(slashed, "/")
	if trimmed == "" {
		return "", nil
	}
	var parts []string
	for _, seg := range strings.Split(trimmed, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", fmt.Errorf(i18n.T("压缩包包含非法上级跳转路径：%s", "archive contains illegal parent-traversal path: %s"), raw)
		default:
			parts = append(parts, seg)
		}
	}
	return strings.Join(parts, "/"), nil
}

func ensureNoSymlinkParent(absDest, dir string) error {
	rel, err := filepath.Rel(absDest, dir)
	if err != nil || rel == "." {
		return nil
	}
	cur := absDest
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write through symlinked directory: %s", cur)
		}
	}
	return nil
}

func writeBoundedFile(r io.Reader, targetPath, entryName string, perm os.FileMode, maxFile, remainingTotal int64, forceChmod bool) (int64, error) {
	if info, err := os.Lstat(targetPath); err == nil {
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return 0, fmt.Errorf(i18n.T("拒绝覆盖目标符号链接或特殊文件：%s", "refusing to overwrite target symlink or special file: %s"), targetPath)
		}
		if info.Mode().Perm()&0o200 == 0 {
			_ = os.Chmod(targetPath, 0o644)
		}
	}
	if perm == 0 {
		perm = 0o644
	}
	out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm|0o200)
	if err != nil {
		return 0, err
	}
	limit, hitTotal := maxFile, false
	if remainingTotal < limit {
		limit, hitTotal = remainingTotal, true
	}
	written, copyErr := io.Copy(out, io.LimitReader(r, limit+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || written > limit {
		_ = os.Remove(targetPath)
		if copyErr != nil {
			return 0, copyErr
		}
		if written > limit {
			if hitTotal {
				return 0, fmt.Errorf(i18n.T("压缩包总解压体积超过安全上限：%s", "total extracted archive size exceeds safety limit: %s"), entryName)
			}
			return 0, fmt.Errorf(i18n.T("压缩包单文件解压体积超过安全上限（%d 字节）：%s", "extracted file size exceeds safety limit (%d bytes): %s"), maxFile, entryName)
		}
		return 0, closeErr
	}
	if forceChmod {
		_ = os.Chmod(targetPath, perm|0o200)
	}
	return written, nil
}
