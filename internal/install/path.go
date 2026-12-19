package install

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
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

// PromoteUserPathEntries ensures every entry in entries appears at the very front of
// persistent user PATH and current process PATH in the given order. Existing matching
// entries located later in PATH are hoisted to the front so managed tools shadow older
// system/global installs. Returns only entries that were newly added to the store.
func PromoteUserPathEntries(store PathStore, entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	var desired []string
	for _, entry := range entries {
		clean := filepath.Clean(strings.TrimSpace(entry))
		if clean == "" || clean == "." {
			continue
		}
		if !containsPathWithMode(desired, clean, true) {
			desired = append(desired, clean)
		}
	}
	if len(desired) == 0 {
		return nil, nil
	}

	sep := string(os.PathListSeparator)
	var added []string

	if store != nil {
		cur, expandStoreVars, err := readStoreWithExpandMode(store)
		if err != nil {
			return nil, err
		}
		parts := SplitPathList(cur, sep)
		rest := make([]string, 0, len(parts))
		for _, p := range parts {
			if matchesAnyTargetEntry(p, expandStoreVars, desired) {
				continue
			}
			rest = append(rest, p)
		}
		for _, d := range desired {
			if !containsPathWithMode(parts, d, expandStoreVars) {
				added = append(added, d)
			}
		}
		updated := make([]string, 0, len(desired)+len(rest))
		updated = append(updated, desired...)
		updated = append(updated, rest...)

		changed := len(updated) != len(parts)
		if !changed {
			for i := range updated {
				if !sameDirPath(normalizePathEntryWithMode(updated[i], true), normalizePathEntryWithMode(parts[i], expandStoreVars)) {
					changed = true
					break
				}
			}
		}
		if changed {
			if err := store.Set(joinPathList(updated, sep)); err != nil {
				return nil, err
			}
		}
	}

	// Also hoist in current process PATH so subsequent steps immediately resolve managed binaries first.
	procParts := SplitPathList(os.Getenv("PATH"), sep)
	procRest := make([]string, 0, len(procParts))
	for _, p := range procParts {
		if matchesAnyTargetEntry(p, true, desired) {
			continue
		}
		procRest = append(procRest, p)
	}
	updatedProc := make([]string, 0, len(desired)+len(procRest))
	updatedProc = append(updatedProc, desired...)
	updatedProc = append(updatedProc, procRest...)
	procChanged := len(updatedProc) != len(procParts)
	if !procChanged {
		for i := range updatedProc {
			if !sameDirPath(normalizePathEntryWithMode(updatedProc[i], true), normalizePathEntryWithMode(procParts[i], true)) {
				procChanged = true
				break
			}
		}
	}
	if procChanged {
		_ = os.Setenv("PATH", joinPathList(updatedProc, sep))
	}
	return added, nil
}

// AddUserPathEntries idempotently prepends (and hoists to front) entries in user PATH
// and current process PATH. Returns the list of entries newly added to the persistent store.
func AddUserPathEntries(store PathStore, entries []string) ([]string, error) {
	return PromoteUserPathEntries(store, entries)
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
	parts := SplitPathList(cur, sep)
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
	return store.Set(joinPathList(kept, sep))
}

func joinPathList(parts []string, sep string) string {
	if sep != ";" || len(parts) == 0 {
		return strings.Join(parts, sep)
	}
	quoted := make([]string, len(parts))
	for i, p := range parts {
		if strings.ContainsRune(p, ';') && !strings.HasPrefix(p, `"`) {
			p = `"` + p + `"`
		}
		quoted[i] = p
	}
	return strings.Join(quoted, sep)
}

// SplitPathList splits raw on sep while respecting double-quoted segments on
// Windows (e.g. `"C:\Program Files\Foo;Bar";C:\Tools`).
func SplitPathList(raw, sep string) []string {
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

// CheckPathShadowingWithStores checks whether an executable matching cmdName in an
// earlier directory than expectedDir will shadow expectedDir in a newly opened shell.
// On Windows, effective PATH is machineStore followed by userStore; on Unix,
// user rc files prepend userStore ahead of machineStore.
func CheckPathShadowingWithStores(cmdName, expectedDir string, machineStore, userStore PathStore) (shadowPath string, shadowed bool) {
	return CheckPathShadowingForOS(runtime.GOOS, cmdName, expectedDir, machineStore, userStore)
}

// CheckPathShadowingForOS behaves like CheckPathShadowingWithStores using targetOS
// (falling back to runtime.GOOS when empty) to determine store precedence, executable
// candidate suffixes, and Unix +x permission checks.
func CheckPathShadowingForOS(targetOS, cmdName, expectedDir string, machineStore, userStore PathStore) (shadowPath string, shadowed bool) {
	cmdName = strings.TrimSpace(cmdName)
	expectedDir = strings.TrimSpace(expectedDir)
	if cmdName == "" || expectedDir == "" {
		return "", false
	}
	targetOS = strings.ToLower(strings.TrimSpace(targetOS))
	if targetOS == "" {
		targetOS = runtime.GOOS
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
	appendStore := func(store PathStore) {
		if raw, expand, err := readStoreWithExpandMode(store); err == nil {
			for _, p := range SplitPathList(raw, sep) {
				dirs = append(dirs, dirWithMode{raw: p, expand: expand})
			}
		}
	}
	if targetOS == "windows" {
		appendStore(machineStore)
		appendStore(userStore)
	} else {
		appendStore(userStore)
		appendStore(machineStore)
	}

	wantDir := normalizePathEntryWithMode(expectedDir, true)
	if wantDir == "" || wantDir == "." {
		return "", false
	}
	candidates := commandFileCandidatesForOS(targetOS, cmdName)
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
			if targetOS != "windows" && info.Mode()&0o111 == 0 {
				continue
			}
			return p, true
		}
	}
	return "", false
}

func commandFileCandidatesForOS(targetOS, cmdName string) []string {
	targetOS = strings.ToLower(strings.TrimSpace(targetOS))
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	if targetOS == "windows" {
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

func normalizeDirPath(dir string) string { return fsutil.NormalizePath(dir) }
func sameDirPath(a, b string) bool       { return fsutil.SamePath(a, b) }
