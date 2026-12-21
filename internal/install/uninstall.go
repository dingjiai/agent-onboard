package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/dingjiai/agent-onboard/internal/catalog"
	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/state"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

// ErrElevationCanceled indicates the user declined the OS administrator elevation prompt (UAC).
var ErrElevationCanceled = errors.New("administrator elevation canceled by user")

// WindowsUninstallerSpec describes a verified Windows registry uninstaller (MSI or Inno Setup).
type WindowsUninstallerSpec struct {
	DisplayName string
	InstallDir  string
	Kind        string // "msi" or "inno"
	Exe         string
	Args        []string
	NeedsAdmin  bool
}

var (
	deferredExitMu       sync.Mutex
	deferredExitRegister func(fn func())
	pendingSelfDeleteFn  func()
)

// SetDeferredExitHook registers an optional process-exit callback collector
// (intended for cmd/agent-onboard/main.go) so the detached Windows `.exe`
// self-delete reaper is spawned AFTER interactive `PauseBeforeExit` completes.
func SetDeferredExitHook(register func(fn func())) {
	deferredExitMu.Lock()
	deferredExitRegister = register
	if register == nil {
		pendingSelfDeleteFn = nil
	}
	deferredExitMu.Unlock()
}

// TakePendingSelfDelete pops and returns any queued post-pause self-delete reaper closure.
func TakePendingSelfDelete() func() {
	deferredExitMu.Lock()
	fn := pendingSelfDeleteFn
	pendingSelfDeleteFn = nil
	deferredExitMu.Unlock()
	return fn
}

func queueOrRunSelfDelete(spawnFn func() error) error {
	if spawnFn == nil {
		return nil
	}
	deferredExitMu.Lock()
	reg := deferredExitRegister
	if reg == nil {
		deferredExitMu.Unlock()
		return spawnFn()
	}
	onceFn := sync.OnceFunc(func() {
		deferredExitMu.Lock()
		pendingSelfDeleteFn = nil
		deferredExitMu.Unlock()
		_ = spawnFn()
	})
	pendingSelfDeleteFn = onceFn
	deferredExitMu.Unlock()
	reg(onceFn)
	return nil
}

type UninstallOptions struct {
	PathStore          PathStore
	CurrentExe         string
	TargetOS           string
	DeferredSelfDelete func(exePath, binDir, appHome string) error
}

func removeManagedRuntimeDir(appHome, runtimeID, rtDir string) error {
	rtDir = strings.TrimSpace(rtDir)
	if rtDir == "" {
		return nil
	}
	if err := fsutil.RemoveStrictDescendant(appHome, rtDir); err != nil {
		return fmt.Errorf(i18n.T("删除托管运行时 %s 目录失败：%w", "failed to remove managed runtime %s directory: %w"), runtimeID, err)
	}
	_ = fsutil.RemoveStrictDescendant(appHome, rtDir+".old")
	_ = fsutil.RemoveStrictDescendant(appHome, rtDir+".staging")
	runtimesRoot := filepath.Join(appHome, "runtimes")
	if _, rErr := fsutil.EnsureStrictDescendant(appHome, runtimesRoot); rErr == nil {
		_ = os.Remove(runtimesRoot)
	}
	return nil
}

func uninstallTargetCore(appHome, targetID string, st *state.State, pathStore PathStore) error {
	if tg := st.Targets[targetID]; tg != nil && tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, strings.TrimSpace(tg.InstallDir)); err != nil {
			return fmt.Errorf(i18n.T("拒绝删除越界托管 %s 目录：%w", "refusing to delete out-of-bounds managed %s directory: %w"), targetID, err)
		}
	}

	if tg := st.Targets[targetID]; tg != nil {
		if tg.ManagedInstall && strings.TrimSpace(tg.InstallDir) != "" {
			targetDir := strings.TrimSpace(tg.InstallDir)
			if err := fsutil.RemoveStrictDescendant(appHome, targetDir); err != nil {
				return fmt.Errorf(i18n.T("删除托管 %s 目录失败：%w", "failed to remove managed %s directory: %w"), targetID, err)
			}
			parentDir := filepath.Dir(targetDir)
			if _, pErr := fsutil.EnsureStrictDescendant(appHome, parentDir); pErr == nil {
				_ = os.Remove(parentDir)
			}
			agentsRoot := filepath.Join(appHome, "agents")
			if _, aErr := fsutil.EnsureStrictDescendant(appHome, agentsRoot); aErr == nil {
				_ = os.Remove(agentsRoot)
			}
		}
	}

	exclusiveTargetPaths := st.ExclusivePathEntriesForTarget(targetID)
	if len(exclusiveTargetPaths) > 0 {
		if err := RemoveUserPathEntries(pathStore, exclusiveTargetPaths); err != nil {
			return fmt.Errorf(i18n.T("清理 %s 独占用户级 PATH 失败：%w", "failed to clean up exclusive user PATH entries for %s: %w"), targetID, err)
		}
	}
	return nil
}

// UninstallTargetOnly removes only a single managed target's binary prefix and exclusive PATH entries
// without removing shared runtimes or triggering a full self-deleting teardown.
// When st is nil, it cleans managed disk directories and PATH using an ephemeral disk scan
// without ever writing or overwriting state.json on disk.
func UninstallTargetOnly(appHome, targetID string, st *state.State, opts UninstallOptions) error {
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return fmt.Errorf(i18n.T("未指定要卸载的目标 ID", "no target ID specified for uninstall"))
	}
	workSt := st
	if workSt == nil {
		workSt = state.FallbackFromDiskForOS(appHome, opts.TargetOS, "", []string{targetID})
	}
	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}
	if err := uninstallTargetCore(appHome, targetID, workSt, pathStore); err != nil {
		return err
	}
	if st != nil {
		st.RemoveTarget(targetID)
		if err := state.Save(appHome, st); err != nil {
			return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save post-uninstall state: %w"), err)
		}
	}
	return nil
}

// UninstallRuntimeOnly removes only a single managed runtime directory and its exclusive PATH entries
// without triggering a full self-deleting teardown. When state lacks a record for runtimeID,
// fallbackDir and fallbackPathEntries allow idempotent disk/PATH cleanup under appHome.
func UninstallRuntimeOnly(appHome, runtimeID, fallbackDir string, fallbackPathEntries []string, st *state.State, opts UninstallOptions) error {
	runtimeID = strings.TrimSpace(runtimeID)
	if runtimeID == "" {
		return fmt.Errorf(i18n.T("未指定要卸载的运行时 ID", "no runtime ID specified for uninstall"))
	}

	var rtDir string
	if st != nil {
		if rt := st.Runtimes[runtimeID]; rt != nil {
			rtDir = strings.TrimSpace(rt.InstallDir)
		}
	}
	if rtDir == "" {
		rtDir = strings.TrimSpace(fallbackDir)
	}

	if rtDir != "" {
		if _, err := fsutil.EnsureStrictDescendant(appHome, rtDir); err != nil {
			return fmt.Errorf(i18n.T("拒绝删除越界托管运行时 %s 目录：%w", "refusing to delete out-of-bounds managed runtime %s directory: %w"), runtimeID, err)
		}
	}

	pathStore := opts.PathStore
	if pathStore == nil {
		pathStore = DefaultUserPathStore()
	}

	if err := removeManagedRuntimeDir(appHome, runtimeID, rtDir); err != nil {
		return err
	}

	var exclusivePaths []string
	if st != nil {
		exclusivePaths = st.ExclusivePathEntriesForRuntime(runtimeID)
		if len(exclusivePaths) == 0 && len(fallbackPathEntries) > 0 {
			for _, fp := range fallbackPathEntries {
				if fp = strings.TrimSpace(fp); fp != "" && !containsPath(st.AllTrackedPathEntries(), fp) {
					exclusivePaths = append(exclusivePaths, fp)
				}
			}
		}
	} else {
		for _, fp := range fallbackPathEntries {
			if fp = strings.TrimSpace(fp); fp != "" {
				exclusivePaths = append(exclusivePaths, fp)
			}
		}
	}

	if len(exclusivePaths) > 0 {
		if err := RemoveUserPathEntries(pathStore, exclusivePaths); err != nil {
			return fmt.Errorf(i18n.T("清理运行时 %s 独占用户级 PATH 失败：%w", "failed to clean up exclusive user PATH entries for runtime %s: %w"), runtimeID, err)
		}
	}

	if st != nil {
		st.RemoveRuntime(runtimeID)
		if err := state.Save(appHome, st); err != nil {
			return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save post-uninstall state: %w"), err)
		}
	}
	return nil
}

func allCatalogTargetIDs() []string {
	comps := catalog.AllComponents()
	ids := make([]string, 0, len(comps))
	for _, c := range comps {
		if c.Role == catalog.RoleApp {
			ids = append(ids, c.ID)
		}
	}
	return ids
}

func resolvedBinDir(appHome string, st *state.State) string {
	binDir := filepath.Join(appHome, "bin")
	if st != nil && strings.TrimSpace(st.SelfBinDir) != "" {
		binDir = strings.TrimSpace(st.SelfBinDir)
	}
	return binDir
}

func isSelfBinaryFile(exePath string) bool {
	clean := strings.TrimSpace(exePath)
	base := strings.ToLower(filepath.Base(clean))
	if clean == "" || strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") || !strings.Contains(base, "agent-onboard") {
		return false
	}
	info, err := os.Stat(clean)
	return err == nil && !info.IsDir()
}

// HasRemovableSelf reports whether a managed bin binary or running standalone agent-onboard executable exists on disk.
func HasRemovableSelf(appHome, currentExe string) bool {
	home := strings.TrimSpace(appHome)
	return isSelfBinaryFile(currentExe) ||
		(home != "" && (isSelfBinaryFile(filepath.Join(home, "bin", "agent-onboard.exe")) || isSelfBinaryFile(filepath.Join(home, "bin", "agent-onboard"))))
}

func removeSelfFileOrDefer(cleanExe, rmdirBin, rmdirHome string, deferredFn func(string, string, string) error) error {
	if deferredFn != nil {
		return deferredFn(cleanExe, rmdirBin, rmdirHome)
	}
	if err := os.Remove(cleanExe); err == nil || os.IsNotExist(err) {
		_ = os.Remove(cleanExe + ".old")
		if rmdirBin != "" {
			_ = os.Remove(rmdirBin)
		}
		if rmdirHome != "" {
			_ = os.Remove(rmdirHome)
		}
		return nil
	}
	if err := defaultDeferredSelfDelete(cleanExe, rmdirBin, rmdirHome); err != nil {
		return fmt.Errorf(i18n.T("安排延迟清理程序目录失败：%w", "failed to schedule deferred cleanup of application directory: %w"), err)
	}
	return nil
}

// UninstallSelfOnly removes only agent-onboard's own binary (managed bin and/or standalone running exe),
// its exclusive user PATH entries, and temporary WebView2 cache, while preserving all installed clients,
// runtimes, sibling files, user configs, backups, and saved profiles.
func UninstallSelfOnly(appHome string, st *state.State, opts UninstallOptions) error {
	workSt := st
	if workSt == nil {
		workSt = state.FallbackFromDiskForOS(appHome, opts.TargetOS, "", allCatalogTargetIDs())
	}
	binDir := ""
	if strings.TrimSpace(appHome) != "" {
		binDir = resolvedBinDir(appHome, workSt)
		if _, err := fsutil.EnsureStrictDescendant(appHome, binDir); err != nil {
			return fmt.Errorf(i18n.T("拒绝清理越界托管 bin 目录：%w", "refusing to clean up out-of-bounds managed bin directory: %w"), err)
		}
	}

	candPaths := append(append([]string(nil), workSt.SelfPathEntries...), workSt.SelfBinDir, binDir)
	savedDir, savedPaths := workSt.SelfBinDir, workSt.SelfPathEntries
	workSt.SelfBinDir, workSt.SelfPathEntries = "", nil
	kept := workSt.AllTrackedPathEntries()
	var selfPaths []string
	for _, p := range candPaths {
		if p = strings.TrimSpace(p); p != "" && !containsPath(kept, p) && !containsPath(selfPaths, p) {
			selfPaths = append(selfPaths, p)
		}
	}
	if len(selfPaths) > 0 {
		pathStore := opts.PathStore
		if pathStore == nil {
			pathStore = DefaultUserPathStore()
		}
		if err := RemoveUserPathEntries(pathStore, selfPaths); err != nil {
			workSt.SelfBinDir, workSt.SelfPathEntries = savedDir, savedPaths
			return fmt.Errorf(i18n.T("清理用户级 PATH 失败：%w", "failed to clean up user PATH entries: %w"), err)
		}
	}

	if st != nil && strings.TrimSpace(appHome) != "" {
		st.SelfBinDir, st.SelfPathEntries = "", nil
		statePath := filepath.Join(appHome, "state.json")
		if _, err := os.Stat(statePath); err == nil {
			if len(st.Targets) == 0 && len(st.Runtimes) == 0 && len(st.PresetPrefs) == 0 && len(st.ManagedPresets) == 0 && strings.TrimSpace(st.WorkspaceDir) == "" {
				_ = os.Remove(statePath)
			} else if err := state.Save(appHome, st); err != nil {
				return fmt.Errorf(i18n.T("保存卸载后状态失败：%w", "failed to save post-uninstall state: %w"), err)
			}
		}
	}

	_ = fsutil.RemoveAllWithRetry(filepath.Join(os.TempDir(), "agent-onboard-wv2"))
	currentExe := strings.TrimSpace(opts.CurrentExe)
	if currentExe == "" {
		if exe, err := os.Executable(); err == nil {
			currentExe = exe
		}
	}
	runningFromBin := binDir != "" && currentExe != "" && fsutil.SamePath(filepath.Dir(currentExe), binDir)
	if binDir != "" {
		sweepStaleManagedBinDir(appHome, binDir)
		for _, name := range []string{"agent-onboard.exe", "agent-onboard"} {
			cand := filepath.Join(binDir, name)
			if runningFromBin && fsutil.SamePath(cand, currentExe) {
				continue
			}
			if err := os.Remove(cand); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf(i18n.T("清理托管程序文件失败：%w", "failed to remove managed binary: %w"), err)
			}
		}
		if !runningFromBin {
			_ = os.Remove(binDir)
		}
	}
	if runningFromBin {
		return removeSelfFileOrDefer(filepath.Clean(currentExe), filepath.Clean(binDir), filepath.Clean(appHome), opts.DeferredSelfDelete)
	}
	if isSelfBinaryFile(currentExe) {
		cleanExe := filepath.Clean(currentExe)
		sweepStaleDir(filepath.Dir(cleanExe), strings.ToLower(filepath.Base(cleanExe)), false)
		if err := removeSelfFileOrDefer(cleanExe, "", "", opts.DeferredSelfDelete); err != nil {
			return err
		}
	}
	if strings.TrimSpace(appHome) != "" {
		_ = os.Remove(appHome)
	}
	return nil
}

// CleanupStaleOldBinaries performs best-effort cleanup of leftover .old/.new/.part/.tmp/.stage artifacts.
func CleanupStaleOldBinaries(appHome, currentExe string) {
	cleanHome := strings.TrimSpace(appHome)
	if cleanExe := strings.TrimSpace(currentExe); cleanExe != "" {
		p := filepath.Clean(cleanExe)
		exeDir := filepath.Dir(p)
		sweepStaleDir(exeDir, strings.ToLower(filepath.Base(p)), isManagedBinDir(cleanHome, exeDir))
	}
	if cleanHome != "" {
		for _, rtID := range []string{"node", "git", "pwsh"} {
			if rtDir := RuntimeDir(cleanHome, rtID); rtDir != "" {
				_ = fsutil.RemoveStrictDescendant(cleanHome, rtDir+".old")
				_ = fsutil.RemoveStrictDescendant(cleanHome, rtDir+".staging")
			}
		}
		_ = fsutil.RemoveStrictDescendant(cleanHome, filepath.Join(cleanHome, "cache", "npm-cache"))
		sweepStaleInstallerCaches(cleanHome, 24*time.Hour)
		agentsRoot := filepath.Join(cleanHome, "agents")
		if agents, err := os.ReadDir(agentsRoot); err == nil {
			for _, ag := range agents {
				if !ag.IsDir() {
					continue
				}
				agDir := filepath.Join(agentsRoot, ag.Name())
				if entries, rErr := os.ReadDir(agDir); rErr == nil {
					for _, e := range entries {
						if strings.HasSuffix(strings.ToLower(e.Name()), ".staging") {
							_ = fsutil.RemoveStrictDescendant(cleanHome, filepath.Join(agDir, e.Name()))
						}
					}
				}
			}
		}
		sweepStaleManagedBinDir(cleanHome, filepath.Join(cleanHome, "bin"))
	}
}

func sweepStaleInstallerCaches(appHome string, maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	cacheRoot := filepath.Join(appHome, "cache")
	if fi, err := os.Lstat(cacheRoot); err != nil || fi.Mode()&os.ModeType != os.ModeDir {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, slug := range []string{"codex-app", "wt"} {
		subDir := filepath.Join(cacheRoot, slug)
		if fi, err := os.Lstat(subDir); err != nil || fi.Mode()&os.ModeType != os.ModeDir {
			continue
		}
		if _, err := fsutil.EnsureStrictDescendant(appHome, subDir); err != nil {
			continue
		}
		entries, err := os.ReadDir(subDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			low := strings.ToLower(e.Name())
			if !strings.HasSuffix(low, ".msix") && !strings.HasSuffix(low, ".msixbundle") &&
				!strings.HasSuffix(low, ".appx") && !strings.HasSuffix(low, ".appxbundle") &&
				!strings.HasSuffix(low, ".zip") && !strings.HasSuffix(low, ".part") &&
				!strings.HasSuffix(low, ".tmp") {
				continue
			}
			fullPath := filepath.Join(subDir, e.Name())
			info, statErr := os.Lstat(fullPath)
			if statErr != nil || !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
				continue
			}
			_ = fsutil.RemoveStrictDescendant(appHome, fullPath)
		}
	}
}

func isManagedBinDir(appHome, binDir string) bool {
	cleanHome, cleanBin := strings.TrimSpace(appHome), strings.TrimSpace(binDir)
	if cleanHome == "" || cleanBin == "" || !filepath.IsAbs(cleanHome) || !filepath.IsAbs(cleanBin) {
		return false
	}
	if strings.Contains("/"+strings.ReplaceAll(cleanBin, `\`, "/")+"/", "/../") {
		return false
	}
	cleanHome, cleanBin = filepath.Clean(cleanHome), filepath.Clean(cleanBin)
	if fi, err := os.Lstat(cleanBin); err != nil || fi.Mode()&os.ModeType != os.ModeDir {
		return false
	}
	realHome, err := filepath.EvalSymlinks(cleanHome)
	if err != nil {
		return false
	}
	realBin, err := filepath.EvalSymlinks(cleanBin)
	if err != nil {
		return false
	}
	return fsutil.SamePath(realBin, filepath.Join(realHome, "bin"))
}

func sweepStaleManagedBinDir(appHome, binDir string) {
	if !isManagedBinDir(appHome, binDir) {
		return
	}
	sweepStaleDir(binDir, "agent-onboard.exe", true)
	sweepStaleDir(binDir, "agent-onboard", true)
}

func sweepStaleDir(dir, baseLower string, managedBin bool) {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(baseLower) == "" || baseLower == "." {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		l := strings.ToLower(name)
		if l == baseLower {
			continue
		}
		isExactStale := l == baseLower+".old" || l == baseLower+".new" || l == baseLower+".new.part" || l == baseLower+".part" ||
			strings.HasPrefix(l, baseLower+".tmp.") || strings.HasPrefix(l, "."+baseLower+".stage-")
		if !managedBin {
			if !isExactStale || e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			fullPath := filepath.Join(dir, name)
			info, statErr := os.Lstat(fullPath)
			if statErr != nil || !info.Mode().IsRegular() {
				continue
			}
			_ = os.Remove(fullPath)
			continue
		}
		if isExactStale || strings.HasPrefix(l, ".agent-onboard-") {
			_ = fsutil.RemoveAllWithRetry(filepath.Join(dir, name))
		}
	}
}

func assertExternalNotUnderAppHome(appHome, extLoc string) error {
	cleanLoc := strings.TrimSpace(extLoc)
	if cleanLoc == "" {
		return errors.New(i18n.T("外部组件路径为空", "external component path is empty"))
	}
	if strings.TrimSpace(appHome) != "" && fsutil.IsSameOrDescendant(appHome, cleanLoc) {
		return fmt.Errorf(i18n.T("拒绝将托管目录内路径作为外部旧版清理：%s", "refusing to treat managed AppHome path as external copy: %s"), cleanLoc)
	}
	return nil
}

// ExternalUninstallNeedsAdmin reports whether uninstalling an external component at location
// requires administrator / root privileges (always false for per-user Store apps).
func ExternalUninstallNeedsAdmin(componentID, driver, location string) bool {
	if strings.EqualFold(strings.TrimSpace(driver), "msstore") || strings.TrimSpace(location) == "" {
		return false
	}
	return externalUninstallNeedsAdminOS(componentID, driver, location)
}

// DeriveExternalNpmPrefix derives the global npm prefix and shim bin directory from a probed CLI binary path.
func DeriveExternalNpmPrefix(location, targetOS string) (prefix, binDir string) {
	clean := filepath.Clean(strings.TrimSpace(location))
	if clean == "" || clean == "." {
		return "", ""
	}
	binDir = filepath.Dir(clean)
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		return binDir, binDir
	}
	if strings.EqualFold(filepath.Base(binDir), "bin") {
		return filepath.Dir(binDir), binDir
	}
	return binDir, binDir
}

func isSafeSingleName(name string) bool {
	s := strings.TrimSpace(name)
	return s != "" && !strings.ContainsAny(s, `/\:*?"<>|`) && s != "." && s != ".."
}

func isSafeNpmPackageName(pkg string) bool {
	s := strings.TrimSpace(pkg)
	if s == "" || strings.Contains(s, "..") || strings.ContainsAny(s, `\:*?"<>| `) {
		return false
	}
	if strings.HasPrefix(s, "@") {
		parts := strings.Split(s, "/")
		return len(parts) == 2 && len(parts[0]) > 1 && len(parts[1]) > 0
	}
	return !strings.Contains(s, "/")
}

func externalNpmPackageDirs(extPrefix, npmPackage, targetOS string) []string {
	pkgRel := filepath.FromSlash(npmPackage)
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		return []string{filepath.Join(extPrefix, "node_modules", pkgRel)}
	}
	return []string{
		filepath.Join(extPrefix, "lib", "node_modules", pkgRel),
		filepath.Join(extPrefix, "node_modules", pkgRel),
	}
}

func externalNpmShimPaths(binDir, binaryName, npmPackage, externalLocation, targetOS string) []string {
	base := strings.TrimSuffix(strings.TrimSpace(binaryName), ".exe")
	cleanExt := filepath.Clean(strings.TrimSpace(externalLocation))
	extMatches := cleanExt != "" && cleanExt != "." && strings.EqualFold(strings.TrimSuffix(filepath.Base(cleanExt), ".exe"), base)

	var out []string
	addUnique := func(p string) {
		for _, prev := range out {
			if fsutil.SamePath(prev, p) {
				return
			}
		}
		out = append(out, p)
	}
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		for _, suffix := range []string{".cmd", ".ps1"} {
			addUnique(filepath.Join(binDir, base+suffix))
		}
		if stem := filepath.Join(binDir, base); isWindowsNpmPosixShim(stem, npmPackage) {
			addUnique(stem)
		}
		if extMatches {
			addUnique(cleanExt)
		}
		return out
	}
	cand := filepath.Join(binDir, base)
	if fi, err := os.Lstat(cand); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if target, rErr := os.Readlink(cand); rErr == nil {
			low := strings.ToLower(filepath.ToSlash(target))
			pkgLow := strings.ToLower(npmPackage)
			if (pkgLow != "" && strings.Contains(low, pkgLow)) || strings.Contains(low, "node_modules/") {
				addUnique(cand)
			}
		}
	}
	if extMatches {
		addUnique(cleanExt)
	}
	return out
}

func isWindowsNpmPosixShim(path, npmPackage string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	pkgLow := strings.ToLower(npmPackage)
	if fi.Mode()&os.ModeSymlink != 0 {
		target, rErr := os.Readlink(path)
		if rErr != nil {
			return false
		}
		low := strings.ToLower(filepath.ToSlash(target))
		return (pkgLow != "" && strings.Contains(low, pkgLow)) || strings.Contains(low, "node_modules/")
	}
	if !fi.Mode().IsRegular() || fi.Size() > 16*1024 {
		return false
	}
	raw, rErr := os.ReadFile(path)
	if rErr != nil {
		return false
	}
	low := strings.ToLower(string(raw))
	return strings.HasPrefix(low, "#!") && ((pkgLow != "" && strings.Contains(low, pkgLow)) || strings.Contains(low, "node_modules/"))
}

// UninstallExternalNpmPackage uninstalls a single external global npm package (or standalone
// native CLI binary such as claude.exe / claude) without touching sibling packages in the same directory.
func UninstallExternalNpmPackage(ctx context.Context, appHome, npmPackage, binaryName, externalLocation, targetOS string, runner CommandRunner) error {
	if err := assertExternalNotUnderAppHome(appHome, externalLocation); err != nil {
		return err
	}
	if !isSafeNpmPackageName(npmPackage) || !isSafeSingleName(binaryName) {
		return fmt.Errorf(i18n.T("非法的外部 npm 包或可执行文件名：%s / %s", "invalid external npm package or binary name: %s / %s"), npmPackage, binaryName)
	}
	if strings.TrimSpace(targetOS) == "" {
		targetOS = runtime.GOOS
	}
	extPrefix, binDir := DeriveExternalNpmPrefix(externalLocation, targetOS)
	if extPrefix == "" || binDir == "" {
		return errors.New(i18n.T("无法推导外部 npm 安装前缀目录", "unable to derive external npm prefix"))
	}

	pkgDirs := externalNpmPackageDirs(extPrefix, npmPackage, targetOS)
	shimPaths := externalNpmShimPaths(binDir, binaryName, npmPackage, externalLocation, targetOS)
	allPaths := append(append([]string(nil), pkgDirs...), shimPaths...)

	if isProtectedWindowsDir(extPrefix) || isProtectedWindowsDir(binDir) {
		return removePathsElevated(ctx, allPaths)
	}

	if npmBin := findAvailableNpmForExternalUninstall(appHome, binDir, targetOS); npmBin != "" {
		run := runner
		if run == nil {
			run = DefaultCommandRunner
		}
		_, _ = run(ctx, npmBin, []string{"uninstall", "-g", "--prefix", extPrefix, npmPackage}, nil)
	}

	var needElev []string
	for _, d := range pkgDirs {
		if _, err := os.Stat(d); err == nil {
			if rmErr := fsutil.RemoveAllWithRetry(d); rmErr != nil {
				if errors.Is(rmErr, os.ErrPermission) {
					needElev = append(needElev, d)
					continue
				}
				return fmt.Errorf(i18n.T("清理外部 npm 包目录失败：%w", "failed to remove external npm package directory: %w"), rmErr)
			}
		}
	}
	for _, s := range shimPaths {
		if _, err := os.Lstat(s); err == nil {
			if rmErr := os.Remove(s); rmErr != nil && !os.IsNotExist(rmErr) {
				if errors.Is(rmErr, os.ErrPermission) {
					needElev = append(needElev, s)
					continue
				}
				return fmt.Errorf(i18n.T("清理外部命令入口失败：%w", "failed to remove external shim: %w"), rmErr)
			}
		}
	}
	if len(needElev) > 0 {
		return removePathsElevated(ctx, needElev)
	}
	return nil
}

func findAvailableNpmForExternalUninstall(appHome, extBinDir, targetOS string) string {
	npmName := "npm"
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		npmName = "npm.cmd"
	}
	if strings.TrimSpace(appHome) != "" {
		managedNpm := filepath.Join(NodeBinDir(RuntimeDir(appHome, "node"), targetOS), npmName)
		if info, err := os.Stat(managedNpm); err == nil && !info.IsDir() {
			return managedNpm
		}
	}
	if extBinDir != "" {
		sibling := filepath.Join(extBinDir, npmName)
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() {
			return sibling
		}
	}
	if p, err := exec.LookPath(npmName); err == nil {
		return p
	}
	return ""
}

// UninstallExternalSingleBinary removes a single standalone external binary (e.g. agy / agy.exe)
// without ever deleting shared parent directories such as ~/.local/bin.
func UninstallExternalSingleBinary(ctx context.Context, appHome, expectedBase, externalLocation, targetOS string, pathStore PathStore) error {
	if err := assertExternalNotUnderAppHome(appHome, externalLocation); err != nil {
		return err
	}
	clean := filepath.Clean(strings.TrimSpace(externalLocation))
	baseStem := strings.TrimSuffix(strings.ToLower(filepath.Base(clean)), ".exe")
	wantStem := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(expectedBase)), ".exe")
	if wantStem == "" || baseStem != wantStem {
		return fmt.Errorf(i18n.T("外部文件路径与预期可执行文件名 %q 不匹配：%s", "external binary path does not match expected executable %q: %s"), expectedBase, clean)
	}
	parentDir := filepath.Dir(clean)
	if isProtectedWindowsDir(parentDir) {
		return removePathsElevated(ctx, []string{clean})
	}
	if err := os.Remove(clean); err != nil && !os.IsNotExist(err) {
		if errors.Is(err, os.ErrPermission) {
			return removePathsElevated(ctx, []string{clean})
		}
		return fmt.Errorf(i18n.T("删除外部可执行文件失败：%w", "failed to remove external binary: %w"), err)
	}
	// On Windows, remove dedicated %LOCALAPPDATA%\agy\bin and its User PATH only if now empty.
	if strings.EqualFold(strings.TrimSpace(targetOS), "windows") {
		for _, defDir := range AntigravityDefaultDirs("windows") {
			if fsutil.SamePath(parentDir, defDir) {
				if err := os.Remove(parentDir); err == nil || os.IsNotExist(err) {
					if pathStore != nil {
						_ = RemoveUserPathEntries(pathStore, []string{parentDir})
					}
				}
				break
			}
		}
	}
	return nil
}

// UninstallExternalRuntime uninstalls an external runtime (node, git, pwsh) via verified OS uninstaller
// mechanisms and refuses to blindly delete unknown directories.
func UninstallExternalRuntime(ctx context.Context, appHome, componentID, displayName, externalLocation string, runner CommandRunner) error {
	if err := assertExternalNotUnderAppHome(appHome, externalLocation); err != nil {
		return err
	}
	return uninstallExternalRuntimeOS(ctx, componentID, displayName, externalLocation, runner)
}

func externalManualUninstallErr(displayName, location, hint string) error {
	return &ui.UserError{
		Title: i18n.Tf("无法自动安全卸载电脑原有的 %s", "Cannot automatically remove existing PC %s safely", displayName),
		Cause: i18n.Tf("未找到与 %s 匹配的原厂注册表卸载器（可能为绿色便携目录、包管理器或系统内置目录），为防误删已中止自动清理。", "No verified vendor uninstaller matched %s (may be a portable folder, package manager, or system directory); aborted to prevent accidental deletion.", location),
		Fix:   []string{hint},
	}
}
