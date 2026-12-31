package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

// ErrContainmentViolation is returned when a target path is empty, relative,
// contains ".." segments, or equals/escapes rootDir.
var ErrContainmentViolation = i18n.NewError("路径超出安全目录边界", "path outside safe directory boundary")

// EnsureStrictDescendant verifies that targetPath is a strict descendant of rootDir
// using resolved filesystem boundaries when prefixes exist (compatible with OneDrive,
// Dev Drive, and symlinked roots while rejecting symlink/junction escapes and dangling links).
func EnsureStrictDescendant(rootDir, targetPath string) (exists bool, err error) {
	cleanTarget, err := resolveStrictDescendant(rootDir, targetPath, true)
	if err != nil {
		return false, err
	}
	_, statErr := os.Stat(fixLongPlatformPath(cleanTarget))
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return false, nil
		}
		return false, statErr
	}
	return true, nil
}

// RemoveStrictDescendant verifies that targetPath's resolved parent keeps targetPath
// strictly inside rootDir (allowing removal of a leaf symlink/junction itself without
// following it or traversing escaped intermediate directories) and removes it if present.
func RemoveStrictDescendant(rootDir, targetPath string) error {
	cleanTarget, err := resolveStrictDescendant(rootDir, targetPath, false)
	if err != nil {
		return err
	}
	if _, statErr := os.Lstat(fixLongPlatformPath(cleanTarget)); errors.Is(statErr, os.ErrNotExist) {
		return nil
	}
	return RemoveAllWithRetry(cleanTarget)
}

// SamePath reports whether two paths refer to the same location (case-insensitively on Windows,
// and accounting for OS directory symlinks such as macOS /var -> /private/var when present).
func SamePath(a, b string) bool {
	na := NormalizePath(a)
	nb := NormalizePath(b)
	if na == "" || nb == "" {
		return false
	}
	if samePathFold(na, nb) {
		return true
	}
	ia, errA := os.Stat(fixLongPlatformPath(na))
	ib, errB := os.Stat(fixLongPlatformPath(nb))
	if errA == nil && errB == nil && os.SameFile(ia, ib) {
		return true
	}
	return samePathFold(evalExistingPrefix(na), evalExistingPrefix(nb))
}

// NormalizePath trims whitespace, strips Windows extended \\?\ prefixes, and cleans the path.
func NormalizePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(stripWinExtendedPrefix(trimmed))
}

// IsSameOrDescendant reports whether targetPath equals rootDir or lies strictly inside it.
func IsSameOrDescendant(rootDir, targetPath string) bool {
	if err := validateInputPath(rootDir, i18n.T("根目录", "root directory")); err != nil {
		return false
	}
	if err := validateInputPath(targetPath, i18n.T("目标路径", "target path")); err != nil {
		return false
	}
	if SamePath(rootDir, targetPath) {
		return true
	}
	_, err := resolveStrictDescendant(rootDir, targetPath, true)
	return err == nil
}

func resolveStrictDescendant(rootDir, targetPath string, followLeaf bool) (string, error) {
	if err := validateInputPath(rootDir, i18n.T("根目录", "root directory")); err != nil {
		return "", err
	}
	if err := validateInputPath(targetPath, i18n.T("目标路径", "target path")); err != nil {
		return "", err
	}
	rootEval, err := evalStrictExistingPrefix(NormalizePath(rootDir))
	if err != nil {
		return "", err
	}
	targetNorm := NormalizePath(targetPath)
	var targetEval string
	if followLeaf {
		targetEval, err = evalStrictExistingPrefix(targetNorm)
	} else {
		var parentEval string
		parentEval, err = evalStrictExistingPrefix(filepath.Dir(targetNorm))
		targetEval = filepath.Join(parentEval, filepath.Base(targetNorm))
	}
	if err != nil {
		return "", err
	}
	if isStrictRel(rootEval, targetEval) {
		return targetEval, nil
	}
	return "", fmt.Errorf(i18n.T("%w: 目标路径 %q 不在根目录 %q 内", "%w: target path %q is not inside root directory %q"), ErrContainmentViolation, targetPath, rootDir)
}

func validateInputPath(raw, label string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(raw, 0) {
		return fmt.Errorf(i18n.T("%w: %s为空或包含非法字符", "%w: %s is empty or contains invalid characters"), ErrContainmentViolation, label)
	}
	lowerTrimmed := strings.ToLower(trimmed)
	if strings.HasPrefix(lowerTrimmed, `\\.\`) || strings.HasPrefix(lowerTrimmed, `//./`) || strings.HasPrefix(lowerTrimmed, `//?/`) {
		return fmt.Errorf(i18n.T("%w: %s必须为绝对路径: %q", "%w: %s must be an absolute path: %q"), ErrContainmentViolation, label, raw)
	}
	if strings.HasPrefix(lowerTrimmed, `\\?\`) {
		rest := trimmed[4:]
		validUNC := strings.HasPrefix(strings.ToLower(rest), `unc\`) && isValidUNCPath(`\\`+rest[4:])
		if !validUNC && !isDriveAbsPath(rest) {
			return fmt.Errorf(i18n.T("%w: %s必须为绝对路径: %q", "%w: %s must be an absolute path: %q"), ErrContainmentViolation, label, raw)
		}
	}
	stripped := stripWinExtendedPrefix(trimmed)
	for _, seg := range strings.FieldsFunc(stripped, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return fmt.Errorf(i18n.T("%w: %s包含上级跳转段 \"..\": %q", "%w: %s contains parent traversal \"..\": %q"), ErrContainmentViolation, label, raw)
		}
	}
	if isDrivePath(stripped) && !isDriveAbsPath(stripped) {
		return fmt.Errorf(i18n.T("%w: %s必须为绝对路径: %q", "%w: %s must be an absolute path: %q"), ErrContainmentViolation, label, raw)
	}
	if strings.HasPrefix(stripped, `\\`) {
		if !isValidUNCPath(stripped) {
			return fmt.Errorf(i18n.T("%w: %s必须为绝对路径: %q", "%w: %s must be an absolute path: %q"), ErrContainmentViolation, label, raw)
		}
	} else if !filepath.IsAbs(stripped) && !isDriveAbsPath(stripped) {
		return fmt.Errorf(i18n.T("%w: %s必须为绝对路径: %q", "%w: %s must be an absolute path: %q"), ErrContainmentViolation, label, raw)
	}
	return nil
}

// isValidUNCPath reports whether p is a well-formed \\<server>\<share>[...] UNC path
// with non-empty server and share segments (rejecting bare \\, \\server, \\\share, etc.).
func isValidUNCPath(p string) bool {
	if !strings.HasPrefix(p, `\\`) || len(p) <= 2 || p[2] == '\\' || p[2] == '/' {
		return false
	}
	rest := strings.ReplaceAll(p[2:], "/", `\`)
	idx := strings.IndexByte(rest, '\\')
	if idx <= 0 {
		return false
	}
	server := rest[:idx]
	afterServer := rest[idx+1:]
	if server == "." || server == ".." || afterServer == "" || afterServer[0] == '\\' {
		return false
	}
	share := afterServer
	if next := strings.IndexByte(afterServer, '\\'); next >= 0 {
		share = afterServer[:next]
	}
	return share != "" && share != "." && share != ".."
}

func isStrictRel(root, target string) bool {
	rComp, tComp := root, target
	if runtime.GOOS == "windows" || isDrivePath(root) || isDrivePath(target) {
		rComp = strings.ToLower(strings.ReplaceAll(root, "/", `\`))
		tComp = strings.ToLower(strings.ReplaceAll(target, "/", `\`))
	}
	if rComp == tComp {
		return false
	}
	rel, err := filepath.Rel(rComp, tComp)
	if err != nil || rel == "" || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}

func stripWinExtendedPrefix(p string) string {
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, `\\?\unc\`) {
		return `\\` + p[8:]
	}
	if strings.HasPrefix(lower, `\\?\`) && isDriveAbsPath(p[4:]) {
		return p[4:]
	}
	return p
}

func isDrivePath(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':'
}

func isDriveAbsPath(p string) bool {
	return isDrivePath(p) && len(p) >= 3 && (p[2] == '\\' || p[2] == '/')
}

func samePathFold(a, b string) bool {
	if runtime.GOOS == "windows" || isDrivePath(a) || isDrivePath(b) {
		return strings.EqualFold(strings.ReplaceAll(a, "/", `\`), strings.ReplaceAll(b, "/", `\`))
	}
	return a == b
}

func evalExistingPrefix(cleanPath string) string {
	cur := cleanPath
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil && resolved != "" {
			out := resolved
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return filepath.Clean(out)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleanPath
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// evalStrictExistingPrefix peels trailing components only when os.Lstat reports os.ErrNotExist;
// dangling symlinks, symlink loops, and unreadable intermediates fail closed with ErrContainmentViolation.
func evalStrictExistingPrefix(cleanPath string) (string, error) {
	cur := cleanPath
	var tail []string
	for {
		_, lstatErr := os.Lstat(fixLongPlatformPath(cur))
		if lstatErr == nil {
			resolved, err := resolveStrictExistingPath(fixLongPlatformPath(cur))
			if err != nil {
				return "", fmt.Errorf("%w: %w", ErrContainmentViolation, err)
			}
			out := resolved
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return NormalizePath(out), nil
		}
		if !errors.Is(lstatErr, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %w", ErrContainmentViolation, lstatErr)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleanPath, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// IsUNCOrDevicePath reports whether p uses a UNC network share prefix (\\server\share
// or //server/share) or a Windows NT device namespace prefix (\??\ or /??/).
func IsUNCOrDevicePath(p string) bool {
	s := strings.TrimSpace(p)
	if len(s) < 2 {
		return false
	}
	isSlash := func(b byte) bool { return b == '\\' || b == '/' }
	return (isSlash(s[0]) && isSlash(s[1])) || (len(s) >= 4 && isSlash(s[0]) && s[1] == '?' && s[2] == '?' && isSlash(s[3]))
}
