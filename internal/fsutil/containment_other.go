//go:build !windows

package fsutil

import (
	"path/filepath"
	"strings"
)

func stripExtendedPrefixForScan(p string) string {
	return p
}

func isStrictAbsPath(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	return strings.HasPrefix(raw, "/") && filepath.IsAbs(raw)
}

func normalizeComparablePath(path string) string {
	return filepath.Clean(path)
}

func resolveLongPlatformPath(existingPath string) string {
	return filepath.Clean(existingPath)
}

func evalAndLongPath(existingPath string) (string, error) {
	resolved, err := filepath.EvalSymlinks(existingPath)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func samePathFold(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

func sameVolumeFold(_, _ string) bool {
	return true
}

func splitPathPrefixesAndSegments(normPath string) (prefixes []string, segments []string) {
	clean := filepath.Clean(normPath)
	if clean == "/" {
		return []string{"/"}, nil
	}
	rest := strings.TrimPrefix(clean, "/")
	segments = strings.Split(rest, "/")
	prefixes = make([]string, 0, len(segments)+1)
	prefixes = append(prefixes, "/")
	cur := "/"
	for _, seg := range segments {
		cur = filepath.Join(cur, seg)
		prefixes = append(prefixes, cur)
	}
	return prefixes, segments
}
