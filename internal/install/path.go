package install

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// PathStore abstracts persistent user-level PATH storage (Windows HKCU\Environment).
type PathStore interface {
	Get() (string, error)
	Set(value string) error
}

// AddUserPathEntries idempotently prepends entries to user PATH and current process PATH.
// Returns the list of entries newly added to the persistent store.
func AddUserPathEntries(store PathStore, entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	sep := string(os.PathListSeparator)
	var added []string

	if store != nil {
		cur, err := store.Get()
		if err != nil {
			return nil, err
		}
		parts := splitPathList(cur, sep)
		var toPrepend []string

		for _, entry := range entries {
			clean := filepath.Clean(strings.TrimSpace(entry))
			if clean == "" || clean == "." {
				continue
			}
			if !containsPath(parts, clean) && !containsPath(toPrepend, clean) {
				toPrepend = append(toPrepend, clean)
			}
		}
		if len(toPrepend) > 0 {
			updated := make([]string, 0, len(toPrepend)+len(parts))
			updated = append(updated, toPrepend...)
			updated = append(updated, parts...)
			if err := store.Set(strings.Join(updated, sep)); err != nil {
				return nil, err
			}
			added = toPrepend
		}
	}

	// Also update current process PATH so subsequent steps immediately find newly installed binaries.
	procParts := splitPathList(os.Getenv("PATH"), sep)
	var procToPrepend []string
	for _, entry := range entries {
		clean := filepath.Clean(strings.TrimSpace(entry))
		if clean == "" || clean == "." {
			continue
		}
		if !containsPath(procParts, clean) && !containsPath(procToPrepend, clean) {
			procToPrepend = append(procToPrepend, clean)
		}
	}
	if len(procToPrepend) > 0 {
		updatedProc := make([]string, 0, len(procToPrepend)+len(procParts))
		updatedProc = append(updatedProc, procToPrepend...)
		updatedProc = append(updatedProc, procParts...)
		_ = os.Setenv("PATH", strings.Join(updatedProc, sep))
	}
	return added, nil
}

// RemoveUserPathEntries removes only the specified entries from user PATH.
func RemoveUserPathEntries(store PathStore, entries []string) error {
	if store == nil || len(entries) == 0 {
		return nil
	}
	sep := string(os.PathListSeparator)
	cur, err := store.Get()
	if err != nil {
		return err
	}
	parts := splitPathList(cur, sep)
	kept := make([]string, 0, len(parts))
	removedAny := false
	for _, p := range parts {
		if containsPath(entries, p) {
			removedAny = true
			continue
		}
		kept = append(kept, p)
	}
	if !removedAny {
		return nil
	}
	return store.Set(strings.Join(kept, sep))
}

func splitPathList(raw, sep string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	rawParts := strings.Split(raw, sep)
	out := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		t := strings.TrimSpace(p)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

func normalizePathEntry(raw string) string {
	trimmed := strings.Trim(strings.TrimSpace(raw), `"`)
	if trimmed == "" {
		return ""
	}
	expanded := strings.TrimSpace(expandPathEntry(trimmed))
	if expanded == "" {
		return ""
	}
	return normalizeDirPath(expanded)
}

func containsPath(list []string, target string) bool {
	normTarget := normalizePathEntry(target)
	if normTarget == "" {
		return false
	}
	for _, item := range list {
		normItem := normalizePathEntry(item)
		if normItem == "" {
			continue
		}
		if sameDirPath(normItem, normTarget) {
			return true
		}
	}
	return false
}

// CheckPathShadowing simulates a brand-new shell's effective PATH (Machine PATH
// followed by User PATH on Windows, or process PATH on Unix) and reports whether
// an executable outside expectedDir takes precedence over expectedDir.
func CheckPathShadowing(cmdName, expectedDir string) (shadowPath string, shadowed bool) {
	return CheckPathShadowingWithStores(cmdName, expectedDir, DefaultMachinePathStore(), DefaultUserPathStore())
}

// CheckPathShadowingWithStores checks whether an executable matching cmdName in an
// earlier directory than expectedDir will shadow expectedDir in a newly opened shell
// whose effective PATH is machineStore followed by userStore.
func CheckPathShadowingWithStores(cmdName, expectedDir string, machineStore, userStore PathStore) (shadowPath string, shadowed bool) {
	cmdName = strings.TrimSpace(cmdName)
	expectedDir = strings.TrimSpace(expectedDir)
	if cmdName == "" || expectedDir == "" {
		return "", false
	}
	if machineStore == nil {
		machineStore = DefaultMachinePathStore()
	}
	if userStore == nil {
		userStore = DefaultUserPathStore()
	}

	sep := string(os.PathListSeparator)
	var dirs []string
	if machineRaw, err := machineStore.Get(); err == nil {
		dirs = append(dirs, splitPathList(machineRaw, sep)...)
	}
	if userRaw, err := userStore.Get(); err == nil {
		dirs = append(dirs, splitPathList(userRaw, sep)...)
	}
	return checkPathShadowingInDirs(cmdName, expectedDir, dirs)
}

func checkPathShadowingInDirs(cmdName, expectedDir string, dirs []string) (string, bool) {
	wantDir := normalizePathEntry(expectedDir)
	if wantDir == "" || wantDir == "." {
		return "", false
	}

	candidates := commandFileCandidates(cmdName)
	for _, rawDir := range dirs {
		cleanDir := normalizePathEntry(rawDir)
		if cleanDir == "" || cleanDir == "." {
			continue
		}
		if sameDirPath(cleanDir, wantDir) {
			return "", false
		}
		for _, cand := range candidates {
			p := filepath.Join(cleanDir, cand)
			info, err := os.Stat(p)
			if err != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
				continue
			}
			return p, true
		}
	}
	return "", false
}

func commandFileCandidates(cmdName string) []string {
	if runtime.GOOS == "windows" {
		if filepath.Ext(cmdName) != "" {
			return []string{cmdName}
		}
		return []string{cmdName + ".exe", cmdName + ".cmd", cmdName + ".bat", cmdName + ".ps1"}
	}
	return []string{cmdName}
}

func normalizeDirPath(dir string) string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return ""
	}
	clean := filepath.Clean(trimmed)
	if runtime.GOOS == "windows" {
		if vol := filepath.VolumeName(clean); vol != "" && clean == vol+string(os.PathSeparator) {
			return clean
		}
	}
	if len(clean) > 1 {
		clean = strings.TrimRight(clean, string(os.PathSeparator))
	}
	return clean
}

func samePath(a, b string) bool {
	ta := strings.TrimSpace(a)
	tb := strings.TrimSpace(b)
	if ta == "" || tb == "" {
		return false
	}
	ca := filepath.Clean(ta)
	cb := filepath.Clean(tb)
	if sameCleanedPathString(ca, cb) {
		return true
	}

	infoA, errA := os.Stat(ca)
	infoB, errB := os.Stat(cb)
	if errA == nil && errB == nil && os.SameFile(infoA, infoB) {
		return true
	}
	if (errA != nil && errors.Is(errA, os.ErrNotExist)) || (errB != nil && errors.Is(errB, os.ErrNotExist)) {
		return false
	}

	evalA, evalErrA := filepath.EvalSymlinks(ca)
	evalB, evalErrB := filepath.EvalSymlinks(cb)
	if evalErrA == nil && evalErrB == nil {
		return sameCleanedPathString(filepath.Clean(evalA), filepath.Clean(evalB))
	}
	return false
}

func sameCleanedPathString(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func sameDirPath(a, b string) bool {
	return samePath(a, b)
}

func sameFilePath(a, b string) bool {
	return samePath(a, b)
}
