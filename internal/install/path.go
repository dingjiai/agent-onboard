package install

import (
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
		updated := append([]string{}, parts...)

		for _, entry := range entries {
			clean := filepath.Clean(strings.TrimSpace(entry))
			if clean == "" || clean == "." {
				continue
			}
			if !containsPath(updated, clean) {
				updated = append([]string{clean}, updated...)
				added = append(added, clean)
			}
		}
		if len(added) > 0 {
			if err := store.Set(strings.Join(updated, sep)); err != nil {
				return nil, err
			}
		}
	}

	// Also update current process PATH so subsequent steps immediately find newly installed binaries.
	procParts := splitPathList(os.Getenv("PATH"), sep)
	procChanged := false
	for _, entry := range entries {
		clean := filepath.Clean(strings.TrimSpace(entry))
		if clean == "" || clean == "." {
			continue
		}
		if !containsPath(procParts, clean) {
			procParts = append([]string{clean}, procParts...)
			procChanged = true
		}
	}
	if procChanged {
		_ = os.Setenv("PATH", strings.Join(procParts, sep))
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

func containsPath(list []string, target string) bool {
	cleanTarget := strings.TrimRight(filepath.Clean(target), string(os.PathSeparator))
	for _, item := range list {
		cleanItem := strings.TrimRight(filepath.Clean(item), string(os.PathSeparator))
		if runtime.GOOS == "windows" {
			if strings.EqualFold(cleanItem, cleanTarget) {
				return true
			}
		} else if cleanItem == cleanTarget {
			return true
		}
	}
	return false
}
