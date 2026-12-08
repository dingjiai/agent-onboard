package install

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/dingjiai/agent-onboard/internal/cmdutil"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// probeSelfVersionFn probes `<exePath> --version` with a short bounded timeout
// so EnsureSelfInstalled can prevent older binaries from downgrading a newer
// self-updated `<appHome>/bin/agent-onboard[.exe]` (INS-P1-8). Injectable for tests.
var probeSelfVersionFn = defaultProbeSelfVersion

// IsGoTestBinary reports whether exePath looks like a `go test` binary (`*.test` or `*.test.exe`).
func IsGoTestBinary(exePath string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(exePath)))
	return strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe")
}

// EnsureSelfInstalled copies currentExe into <appHome>\bin\agent-onboard[.exe] (if different
// and not a downgrade over a newer self-updated binary), registers <appHome>\bin in the
// user's persistent PATH, and records it in st.
// It skips empty paths and Go test binaries (`*.test` / `*.test.exe`).
func EnsureSelfInstalled(appHome, currentExe string, st *state.State, pathStore PathStore) error {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(currentExe) == "" {
		return nil
	}
	if IsGoTestBinary(currentExe) {
		return nil
	}
	return ensureSelfInstalled(appHome, currentExe, "", st, pathStore)
}

// EnsureSelfInstalledWithVersion behaves like EnsureSelfInstalled while supplying
// currentVersion directly (avoiding an extra subprocess probe on currentExe).
func EnsureSelfInstalledWithVersion(appHome, currentExe, currentVersion string, st *state.State, pathStore PathStore) error {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(currentExe) == "" {
		return nil
	}
	if IsGoTestBinary(currentExe) {
		return nil
	}
	return ensureSelfInstalled(appHome, currentExe, currentVersion, st, pathStore)
}

// EnsureSelfInstalledExplicit performs the same self-install as EnsureSelfInstalled
// without skipping Go test binary names (intended for explicit Engine.SelfExePath injection).
func EnsureSelfInstalledExplicit(appHome, currentExe string, st *state.State, pathStore PathStore) error {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(currentExe) == "" {
		return nil
	}
	return ensureSelfInstalled(appHome, currentExe, "", st, pathStore)
}

func resolveSelfTargetBinaryName(currentExe string) string {
	if runtime.GOOS == "windows" || strings.HasSuffix(strings.ToLower(strings.TrimSpace(currentExe)), ".exe") {
		return "agent-onboard.exe"
	}
	return "agent-onboard"
}

func ensureSelfInstalled(appHome, currentExe, currentVersion string, st *state.State, pathStore PathStore) error {
	cleanHome := strings.TrimSpace(appHome)
	binDir := filepath.Join(cleanHome, "bin")
	if _, err := fsutil.EnsureStrictDescendant(cleanHome, binDir); err != nil {
		return fmt.Errorf("校验程序安装目录安全边界失败：%w", err)
	}
	targetExe := filepath.Join(binDir, resolveSelfTargetBinaryName(currentExe))
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("创建程序安装目录失败：%w", err)
	}

	cleanCur := filepath.Clean(currentExe)
	cleanTarget := filepath.Clean(targetExe)
	if !samePath(cleanCur, cleanTarget) {
		skipSwap := false
		if targetInfo, statErr := os.Stat(cleanTarget); statErr == nil && targetInfo.Mode().IsRegular() {
			if filesHaveSameSHA256(cleanCur, cleanTarget) {
				skipSwap = true
			} else if shouldSkipSelfInstallDowngrade(cleanCur, currentVersion, cleanTarget, st) {
				skipSwap = true
			}
		}
		if !skipSwap {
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
		st.ManagedBinDir = binDir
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
		// Always track managed binDir so uninstall cleanly removes it from user PATH
		// even if it had already been added during an earlier interrupted run.
		st.AddSelfPathEntry(binDir)
	}
	return nil
}

func filesHaveSameSHA256(pathA, pathB string) bool {
	infoA, errA := os.Stat(pathA)
	infoB, errB := os.Stat(pathB)
	if errA != nil || errB != nil || !infoA.Mode().IsRegular() || !infoB.Mode().IsRegular() {
		return false
	}
	if infoA.Size() != infoB.Size() {
		return false
	}
	sumA, okA := fileSHA256(pathA)
	sumB, okB := fileSHA256(pathB)
	return okA && okB && sumA == sumB
}

func fileSHA256(path string) ([sha256.Size]byte, bool) {
	var zero [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return zero, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, false
	}
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out, true
}

func defaultProbeSelfVersion(exePath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := cmdutil.RunVersionProbe(ctx, exePath, []string{"--version"}, nil)
	if err != nil {
		return ""
	}
	return extractVersionTokenFromOutput(out)
}

func extractVersionTokenFromOutput(line string) string {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return ""
	}
	if len(fields) >= 2 && strings.EqualFold(strings.TrimSuffix(fields[0], ".exe"), "agent-onboard") {
		return fields[1]
	}
	return fields[0]
}

// shouldSkipSelfInstallDowngrade returns true when cleanTarget already holds a
// strictly newer valid SemVer 2.0.0 binary than cleanCur (or when cleanCur is an
// unversioned "dev" build while cleanTarget is a valid release binary, INS-P1-8).
func shouldSkipSelfInstallDowngrade(cleanCur, currentVersion, cleanTarget string, st *state.State) bool {
	probeFn := probeSelfVersionFn
	srcVer := strings.TrimSpace(currentVersion)
	if srcVer == "" && probeFn != nil {
		srcVer = strings.TrimSpace(probeFn(cleanCur))
	}
	if srcVer == "" {
		return false
	}

	var dstVer string
	if probeFn != nil {
		dstVer = strings.TrimSpace(probeFn(cleanTarget))
	}
	if dstVer == "" && st != nil {
		dstVer = strings.TrimSpace(st.ToolVersion)
	}
	if dstVer == "" {
		return false
	}

	dstSem, dstOK := parseStrictInstallSemVer(dstVer)
	if !dstOK {
		return false
	}
	if srcVer == "dev" {
		return !strings.HasSuffix(dstVer, "-dev")
	}
	srcSem, srcOK := parseStrictInstallSemVer(srcVer)
	if !srcOK {
		return false
	}
	return srcSem.compare(dstSem) < 0
}

type installSemVer struct {
	major      uint64
	minor      uint64
	patch      uint64
	prerelease string
}

func (v installSemVer) compare(other installSemVer) int {
	if c := cmp.Compare(v.major, other.major); c != 0 {
		return c
	}
	if c := cmp.Compare(v.minor, other.minor); c != 0 {
		return c
	}
	if c := cmp.Compare(v.patch, other.patch); c != 0 {
		return c
	}
	if v.prerelease == other.prerelease {
		return 0
	}
	if v.prerelease == "" {
		return 1
	}
	if other.prerelease == "" {
		return -1
	}
	sa := strings.Split(v.prerelease, ".")
	sb := strings.Split(other.prerelease, ".")
	for i := 0; i < len(sa) && i < len(sb); i++ {
		if sa[i] == sb[i] {
			continue
		}
		numA := isAllDigits(sa[i])
		numB := isAllDigits(sb[i])
		switch {
		case numA && numB:
			if c := cmp.Compare(len(sa[i]), len(sb[i])); c != 0 {
				return c
			}
			return cmp.Compare(sa[i], sb[i])
		case numA && !numB:
			return -1
		case !numA && numB:
			return 1
		default:
			return cmp.Compare(sa[i], sb[i])
		}
	}
	return cmp.Compare(len(sa), len(sb))
}

func parseStrictInstallSemVer(raw string) (installSemVer, bool) {
	if raw == "" {
		return installSemVer{}, false
	}
	s := strings.TrimPrefix(raw, "v")
	if s == "" {
		return installSemVer{}, false
	}
	beforeBuild, build, hasBuild := strings.Cut(s, "+")
	if hasBuild && !isValidDotSeparatedIdents(build, false) {
		return installSemVer{}, false
	}
	core, pre, hasPre := strings.Cut(beforeBuild, "-")
	if hasPre && !isValidDotSeparatedIdents(pre, true) {
		return installSemVer{}, false
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return installSemVer{}, false
	}
	var nums [3]uint64
	for i, p := range parts {
		if !isAllDigits(p) || (len(p) > 1 && p[0] == '0') {
			return installSemVer{}, false
		}
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return installSemVer{}, false
		}
		nums[i] = n
	}
	return installSemVer{
		major:      nums[0],
		minor:      nums[1],
		patch:      nums[2],
		prerelease: pre,
	}, true
}

func isValidDotSeparatedIdents(s string, forbidNumericLeadingZero bool) bool {
	if s == "" {
		return false
	}
	for _, seg := range strings.Split(s, ".") {
		if seg == "" {
			return false
		}
		allDigits := true
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			isIdent := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-'
			if !isIdent {
				return false
			}
			if c < '0' || c > '9' {
				allDigits = false
			}
		}
		if forbidNumericLeadingZero && allDigits && len(seg) > 1 && seg[0] == '0' {
			return false
		}
	}
	return true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func copyAndSwapBinary(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("读取当前程序失败：%w", err)
	}
	defer src.Close()

	dstDir := filepath.Dir(dstPath)
	tmpFile, err := os.CreateTemp(dstDir, filepath.Base(dstPath)+".tmp.*")
	if err != nil {
		return fmt.Errorf("创建临时程序文件失败：%w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = fsutil.RemoveAllWithRetry(tmpPath)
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
		_ = fsutil.RemoveAllWithRetry(oldPath)
		if err := fsutil.RenameWithRetry(dstPath, oldPath); err != nil {
			return fmt.Errorf("备份旧版程序失败：%w", err)
		}
	}
	if err := fsutil.ReplaceFile(tmpPath, dstPath); err != nil {
		if hadExisting {
			if rbErr := fsutil.RenameWithRetry(oldPath, dstPath); rbErr != nil {
				_ = fsutil.ReplaceFile(oldPath, dstPath)
			}
		}
		return fmt.Errorf("写入目标程序失败：%w", err)
	}
	cleanupTmp = false
	if hadExisting {
		_ = fsutil.RemoveAllWithRetry(oldPath)
	}
	return nil
}

func isStaleManagedBinEntryName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" || lower == "agent-onboard.exe" || lower == "agent-onboard" {
		return false
	}
	switch lower {
	case "agent-onboard.exe.old", "agent-onboard.old",
		"agent-onboard.exe.new", "agent-onboard.new",
		"agent-onboard.exe.new.part", "agent-onboard.new.part",
		"agent-onboard.exe.part", "agent-onboard.part":
		return true
	}
	for _, prefix := range []string{
		"agent-onboard.exe.tmp.",
		"agent-onboard.tmp.",
		".agent-onboard.exe.stage-",
		".agent-onboard.stage-",
		".agent-onboard-",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func sweepStaleManagedBinDir(appHome, binDir string) {
	if strings.TrimSpace(appHome) == "" || strings.TrimSpace(binDir) == "" {
		return
	}
	exists, err := fsutil.EnsureStrictDescendant(appHome, binDir)
	if err != nil || !exists {
		return
	}
	entries, err := os.ReadDir(binDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if isStaleManagedBinEntryName(e.Name()) {
			_ = fsutil.RemoveStrictDescendant(appHome, filepath.Join(binDir, e.Name()))
		}
	}
}

func sweepStaleExeSiblingArtifacts(cleanExe string) {
	for _, suffix := range []string{".old", ".new", ".new.part", ".part"} {
		target := cleanExe + suffix
		if _, err := os.Lstat(target); err == nil {
			_ = fsutil.RemoveAllWithRetry(target)
		}
	}
	dir := filepath.Dir(cleanExe)
	baseLower := strings.ToLower(filepath.Base(cleanExe))
	if baseLower == "" || baseLower == "." {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	tmpPrefix := baseLower + ".tmp."
	stagePrefix := "." + baseLower + ".stage-"
	for _, e := range entries {
		lower := strings.ToLower(e.Name())
		if strings.HasPrefix(lower, tmpPrefix) || strings.HasPrefix(lower, stagePrefix) {
			_ = fsutil.RemoveAllWithRetry(filepath.Join(dir, e.Name()))
		}
	}
}

// CleanupStaleOldBinaries performs best-effort cleanup of leftover .old, .new,
// .new.part, .part, .tmp.*, .stage-*, and node.staging artifacts from previous
// self-updates, bootstrap runs, or interrupted atomic Node swaps (INS-P1-4, RT-NEW-6).
func CleanupStaleOldBinaries(appHome, currentExe string) {
	if cleanExe := strings.TrimSpace(currentExe); cleanExe != "" {
		sweepStaleExeSiblingArtifacts(filepath.Clean(cleanExe))
	}
	if cleanHome := strings.TrimSpace(appHome); cleanHome != "" {
		_ = fsutil.RemoveStrictDescendant(cleanHome, filepath.Join(cleanHome, "node.old"))
		_ = fsutil.RemoveStrictDescendant(cleanHome, filepath.Join(cleanHome, "node.staging"))
		sweepStaleManagedBinDir(cleanHome, filepath.Join(cleanHome, "bin"))
	}
}
