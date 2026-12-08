package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrContainmentViolation is returned when a target path is empty, relative, contains
// parent-traversal ("..") segments, equals or escapes rootDir, or traverses/targets a
// symlink, NTFS junction, or irregular reparse point.
var ErrContainmentViolation = errors.New("路径超出安全目录边界或包含不安全链接")

// EnsureStrictDescendant verifies that targetPath is a strict descendant of rootDir
// with no intermediate or leaf symlink / NTFS junction escape below rootDir.
//
// Semantics:
//   - Rejects empty, relative, NUL-containing, or ".."-containing rootDir / targetPath.
//   - Canonicalizes rootDir via deepest-existing-ancestor EvalSymlinks + Windows
//     \\?\-safe GetLongPathName so user-junctioned parent folders (such as
//     C:\Users\...\AppData\Local -> D:\AppData\Local) and 8.3 short paths work seamlessly.
//   - Rejects targetPath == rootDir (even across 8.3 short-path or junction aliases)
//     and sibling prefix escapes (e.g. C:\ao-evil vs C:\ao).
//   - Walks every existing component strictly below rootDir with os.Lstat, refusing
//     any symlink, NTFS junction, or irregular file/reparse point without following it.
//   - If targetPath (or an ancestor below rootDir, or rootDir itself) does not exist
//     on disk (os.ErrNotExist) while still being a valid strict descendant with no
//     symlink escape in existing components, returns (false, nil) for idempotent teardown.
func EnsureStrictDescendant(rootDir, targetPath string) (exists bool, err error) {
	_, exists, err = inspectStrictDescendant(rootDir, targetPath)
	return exists, err
}

// RemoveStrictDescendant validates targetPath with EnsureStrictDescendant and, if it
// exists on disk, removes its canonical target path via RemoveAllWithRetry. Missing
// targets that pass containment validation are treated as idempotent no-ops.
func RemoveStrictDescendant(rootDir, targetPath string) error {
	canonTarget, exists, err := inspectStrictDescendant(rootDir, targetPath)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	return RemoveAllWithRetry(canonTarget)
}

// CheckNoSymlinkAncestors inspects path and every ancestor directory up to and including
// stopAt (or up to the volume root when stopAt is empty) using os.Lstat, returning an
// ErrContainmentViolation error if any existing component is a symlink, NTFS junction,
// or irregular reparse point, or if stopAt is non-empty and path is not within stopAt.
// Non-existent leaf/child components are skipped while existing ancestors are still checked.
func CheckNoSymlinkAncestors(path, stopAt string) error {
	if err := validateStrictInputPath(path, "目标路径"); err != nil {
		return err
	}
	pathNorm := normalizeComparablePath(path)

	hasStop := strings.TrimSpace(stopAt) != ""
	var stopNorm, stopLong string
	if hasStop {
		if err := validateStrictInputPath(stopAt, "边界目录"); err != nil {
			return err
		}
		stopNorm = normalizeComparablePath(stopAt)
		stopLong, _ = resolveLongOnExistingPrefix(stopNorm)
		if stopLong == "" {
			stopLong = stopNorm
		}
	}

	cur := pathNorm
	for {
		atStop := false
		if hasStop {
			if samePathFold(cur, stopNorm) {
				atStop = true
			} else if curLong, err := resolveLongOnExistingPrefix(cur); err == nil && samePathFold(curLong, stopLong) {
				atStop = true
			}
		}

		info, err := os.Lstat(fixLongPlatformPath(cur))
		if err == nil {
			if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return fmt.Errorf("%w: 检测到符号链接或重解析点 %q", ErrContainmentViolation, cur)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("读取路径元数据失败 %q: %w", cur, err)
		}

		if atStop {
			return nil
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			if hasStop {
				return fmt.Errorf("%w: 路径 %q 不在边界目录 %q 内", ErrContainmentViolation, path, stopAt)
			}
			return nil
		}
		cur = parent
	}
}

// CanonicalizePath canonicalizes an absolute path by resolving symlinks/junctions
// (filepath.EvalSymlinks) and 8.3 short names (\\?\-safe GetLongPathName on Windows)
// on its deepest existing ancestor and re-appending any non-existent trailing segments.
func CanonicalizePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("%w: 路径不能为空或包含非法字符", ErrContainmentViolation)
	}
	if !isStrictAbsPath(path) {
		return "", fmt.Errorf("%w: 路径必须为绝对路径 %q", ErrContainmentViolation, path)
	}
	norm := normalizeComparablePath(path)
	anc, missing, err := splitDeepestExistingAncestor(norm)
	if err != nil {
		return "", err
	}
	canonAnc, err := evalAndLongPath(anc)
	if err != nil {
		return "", err
	}
	return joinSegments(canonAnc, missing), nil
}

// SamePath reports whether two absolute paths refer to the same canonical filesystem
// location (accounting for case-insensitivity, 8.3 short names, and parent junctions on Windows).
func SamePath(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	ca, errA := CanonicalizePath(a)
	cb, errB := CanonicalizePath(b)
	if errA != nil || errB != nil {
		return false
	}
	return samePathFold(ca, cb)
}

func inspectStrictDescendant(rootDir, targetPath string) (canonTarget string, exists bool, err error) {
	if err := validateStrictInputPath(rootDir, "根目录"); err != nil {
		return "", false, err
	}
	if err := validateStrictInputPath(targetPath, "目标路径"); err != nil {
		return "", false, err
	}

	rootNorm := normalizeComparablePath(rootDir)
	targetNorm := normalizeComparablePath(targetPath)

	rootAnc, rootMissing, err := splitDeepestExistingAncestor(rootNorm)
	if err != nil {
		return "", false, fmt.Errorf("检查根目录 %q 失败：%w", rootDir, err)
	}

	longRootAnc := resolveLongPlatformPath(rootAnc)
	longRoot := joinSegments(longRootAnc, rootMissing)

	evalRootAnc, err := evalAndLongPath(rootAnc)
	if err != nil {
		return "", false, fmt.Errorf("规范化根目录 %q 失败：%w", rootDir, err)
	}
	canonRoot := joinSegments(evalRootAnc, rootMissing)

	// Split targetNorm into all strict ancestor prefixes P_0..P_{k-1} and child segments.
	// Searching only strict ancestors (r < len(prefixes)-1) guarantees target != rootDir.
	prefixes, segs := splitPathPrefixesAndSegments(targetNorm)
	matchedIdx := -1
	for r := 0; r < len(segs); r++ {
		pr := prefixes[r]
		if samePathFold(pr, rootNorm) || samePathFold(pr, longRoot) || samePathFold(pr, canonRoot) {
			matchedIdx = r
			break
		}
		if longPr, lErr := resolveLongOnExistingPrefix(pr); lErr == nil {
			if samePathFold(longPr, longRoot) || samePathFold(longPr, canonRoot) {
				matchedIdx = r
				break
			}
		}
		if canonPr, cErr := CanonicalizePath(pr); cErr == nil {
			if samePathFold(canonPr, canonRoot) {
				matchedIdx = r
				break
			}
		}
	}
	if matchedIdx < 0 {
		return "", false, fmt.Errorf("%w: 目标路径 %q 不是根目录 %q 的严格子路径", ErrContainmentViolation, targetPath, rootDir)
	}

	relSegs := segs[matchedIdx:]
	if len(relSegs) == 0 {
		return "", false, fmt.Errorf("%w: 拒绝直接操作根目录本身 %q", ErrContainmentViolation, rootDir)
	}

	// If canonRoot itself does not exist on disk (e.g. repeated uninstall after appHome
	// removal), verify lexical strict descendant and treat as idempotent non-existent target.
	rootInfo, err := os.Lstat(fixLongPlatformPath(canonRoot))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			candidate := joinSegments(canonRoot, relSegs)
			if !isStrictLexicalDescendant(canonRoot, candidate) {
				return "", false, fmt.Errorf("%w: 目标路径 %q 越出根目录 %q", ErrContainmentViolation, targetPath, rootDir)
			}
			return candidate, false, nil
		}
		return "", false, fmt.Errorf("读取根目录元数据失败 %q: %w", canonRoot, err)
	}
	if !rootInfo.IsDir() {
		return "", false, fmt.Errorf("%w: 根目录 %q 不是有效目录", ErrContainmentViolation, rootDir)
	}

	// Walk every segment strictly below canonRoot with os.Lstat so intermediate and
	// leaf symlinks / NTFS junctions / irregular files are caught without traversal.
	cur := canonRoot
	for idx, seg := range relSegs {
		if seg == "" || seg == "." || seg == ".." {
			return "", false, fmt.Errorf("%w: 目标路径 %q 含非法相对段 %q", ErrContainmentViolation, targetPath, seg)
		}
		next := filepath.Join(cur, seg)
		info, err := os.Lstat(fixLongPlatformPath(next))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				candidate := joinSegments(next, relSegs[idx+1:])
				if !isStrictLexicalDescendant(canonRoot, candidate) {
					return "", false, fmt.Errorf("%w: 目标路径 %q 越出根目录 %q", ErrContainmentViolation, targetPath, rootDir)
				}
				return candidate, false, nil
			}
			return "", false, fmt.Errorf("读取路径元数据失败 %q: %w", next, err)
		}

		if isUnsafeLinkOrSpecial(info) {
			return "", false, fmt.Errorf("%w: 拒绝穿越或操作符号链接/重解析点 %q", ErrContainmentViolation, next)
		}
		if idx < len(relSegs)-1 && !info.IsDir() {
			return "", false, fmt.Errorf("%w: 中间路径分量 %q 不是目录", ErrContainmentViolation, next)
		}
		cur = resolveLongPlatformPath(next)
	}

	if !isStrictLexicalDescendant(canonRoot, cur) {
		return "", false, fmt.Errorf("%w: 目标路径 %q 越出根目录 %q", ErrContainmentViolation, targetPath, rootDir)
	}
	return cur, true, nil
}

func validateStrictInputPath(raw, label string) error {
	if raw == "" || strings.TrimSpace(raw) == "" {
		return fmt.Errorf("%w: %s不能为空", ErrContainmentViolation, label)
	}
	if strings.ContainsRune(raw, 0) {
		return fmt.Errorf("%w: %s包含非法空字节", ErrContainmentViolation, label)
	}
	if hasDotDotSegment(raw) {
		return fmt.Errorf("%w: %s不允许包含上级目录跳转段 \"..\": %q", ErrContainmentViolation, label, raw)
	}
	if !isStrictAbsPath(raw) {
		return fmt.Errorf("%w: %s必须为绝对路径: %q", ErrContainmentViolation, label, raw)
	}
	return nil
}

func hasDotDotSegment(raw string) bool {
	s := stripExtendedPrefixForScan(raw)
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '/' || s[i] == '\\' {
			if s[start:i] == ".." {
				return true
			}
			start = i + 1
		}
	}
	return false
}

func splitDeepestExistingAncestor(normPath string) (existing string, missingTail []string, err error) {
	cur := normPath
	var revTail []string
	for {
		_, statErr := os.Lstat(fixLongPlatformPath(cur))
		if statErr == nil {
			reverseStrings(revTail)
			return cur, revTail, nil
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return "", nil, statErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", nil, statErr
		}
		base := filepath.Base(cur)
		revTail = append(revTail, base)
		cur = parent
	}
}

func resolveLongOnExistingPrefix(normPath string) (string, error) {
	anc, missing, err := splitDeepestExistingAncestor(normPath)
	if err != nil {
		return "", err
	}
	return joinSegments(resolveLongPlatformPath(anc), missing), nil
}

func joinSegments(base string, segs []string) string {
	cur := base
	for _, s := range segs {
		cur = filepath.Join(cur, s)
	}
	return normalizeComparablePath(cur)
}

func reverseStrings(s []string) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

func isStrictLexicalDescendant(canonRoot, canonTarget string) bool {
	rNorm := normalizeComparablePath(canonRoot)
	tNorm := normalizeComparablePath(canonTarget)
	if !sameVolumeFold(rNorm, tNorm) {
		return false
	}
	rel, err := filepath.Rel(rNorm, tNorm)
	if err != nil {
		return false
	}
	if rel == "" || rel == "." || rel == ".." {
		return false
	}
	sep := string(os.PathSeparator)
	if strings.HasPrefix(rel, ".."+sep) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func isUnsafeLinkOrSpecial(info os.FileInfo) bool {
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return true
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return true
	}
	return false
}
