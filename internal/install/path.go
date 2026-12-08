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

// typedPathStore is an optional internal extension implemented by Windows
// registry PathStores so REG_SZ values preserve literal '%' characters while
// REG_EXPAND_SZ values expand environment variable tokens per entry (INS-P1-7).
type typedPathStore interface {
	PathStore
	getWithExpandMode() (value string, expandVars bool, err error)
}

func readStoreWithExpandMode(store PathStore) (string, bool, error) {
	if ts, ok := store.(typedPathStore); ok {
		return ts.getWithExpandMode()
	}
	val, err := store.Get()
	return val, true, err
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
		cur, expandStoreVars, err := readStoreWithExpandMode(store)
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
			if !containsPathWithMode(parts, clean, expandStoreVars) && !containsPathWithMode(toPrepend, clean, true) {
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
		if !containsPathWithMode(procParts, clean, true) && !containsPathWithMode(procToPrepend, clean, true) {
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
	cur, expandStoreVars, err := readStoreWithExpandMode(store)
	if err != nil {
		return err
	}
	parts := splitPathList(cur, sep)
	kept := make([]string, 0, len(parts))
	removedAny := false
	for _, p := range parts {
		if matchesAnyTargetEntry(p, expandStoreVars, entries) {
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

// splitPathList splits raw on sep while respecting double-quoted segments on
// Windows (e.g. `"C:\Program Files\Foo;Bar";C:\Tools`).
func splitPathList(raw, sep string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if sep != ";" {
		rawParts := strings.Split(raw, sep)
		out := make([]string, 0, len(rawParts))
		for _, p := range rawParts {
			if t := strings.TrimSpace(p); t != "" {
				out = append(out, t)
			}
		}
		return out
	}

	var out []string
	inQuotes := false
	start := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			inQuotes = !inQuotes
		case ';':
			if !inQuotes {
				if t := strings.TrimSpace(raw[start:i]); t != "" {
					out = append(out, t)
				}
				start = i + 1
			}
		}
	}
	if t := strings.TrimSpace(raw[start:]); t != "" {
		out = append(out, t)
	}
	return out
}

func unquotePathToken(raw string) string {
	s := raw
	for {
		next := strings.TrimSpace(s)
		next = strings.Trim(next, `"`)
		next = strings.TrimSpace(next)
		if next == s {
			return next
		}
		s = next
	}
}

func normalizePathEntry(raw string) string {
	return normalizePathEntryWithMode(raw, true)
}

func normalizePathEntryWithMode(raw string, expandVars bool) string {
	trimmed := unquotePathToken(raw)
	if trimmed == "" {
		return ""
	}
	val := trimmed
	if expandVars {
		val = strings.TrimSpace(expandPathEntry(trimmed))
		if val == "" {
			return ""
		}
	}
	return normalizeDirPath(val)
}

func containsPath(list []string, target string) bool {
	return containsPathWithMode(list, target, true)
}

func containsPathWithMode(list []string, target string, expandListVars bool) bool {
	normTarget := normalizePathEntryWithMode(target, true)
	if normTarget == "" {
		return false
	}
	for _, item := range list {
		normItem := normalizePathEntryWithMode(item, expandListVars)
		if normItem == "" {
			continue
		}
		if sameDirPath(normItem, normTarget) {
			return true
		}
	}
	return false
}

func matchesAnyTargetEntry(storeItem string, expandStoreItem bool, targets []string) bool {
	normItem := normalizePathEntryWithMode(storeItem, expandStoreItem)
	if normItem == "" {
		return false
	}
	for _, target := range targets {
		normTarget := normalizePathEntryWithMode(target, true)
		if normTarget != "" && sameDirPath(normItem, normTarget) {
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

	type dirWithMode struct {
		raw    string
		expand bool
	}
	sep := string(os.PathListSeparator)
	var dirs []dirWithMode
	if machineRaw, machineExpand, err := readStoreWithExpandMode(machineStore); err == nil {
		for _, p := range splitPathList(machineRaw, sep) {
			dirs = append(dirs, dirWithMode{raw: p, expand: machineExpand})
		}
	}
	if userRaw, userExpand, err := readStoreWithExpandMode(userStore); err == nil {
		for _, p := range splitPathList(userRaw, sep) {
			dirs = append(dirs, dirWithMode{raw: p, expand: userExpand})
		}
	}

	wantDir := normalizePathEntryWithMode(expectedDir, true)
	if wantDir == "" || wantDir == "." {
		return "", false
	}
	candidates := commandFileCandidates(cmdName)
	for _, entry := range dirs {
		cleanDir := normalizePathEntryWithMode(entry.raw, entry.expand)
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
		ext := strings.ToLower(filepath.Ext(cmdName))
		switch ext {
		case ".exe", ".cmd", ".bat", ".com", ".ps1":
			return []string{cmdName}
		}
		var out []string
		if ext != "" {
			out = append(out, cmdName)
		}
		return append(out, cmdName+".exe", cmdName+".cmd", cmdName+".bat", cmdName+".ps1")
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
