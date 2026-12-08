package cmdutil

import (
	"bytes"
	"context"
	"os"
	"runtime"
	"strings"
	"time"
)

const defaultCommandWaitDelay = 3 * time.Second

// MergeEnv merges extra environment entries on top of base, deduplicating keys
// (case-insensitively on Windows, case-sensitively on Unix) with later values winning.
func MergeEnv(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	indexByKey := make(map[string]int, len(base)+len(extra))

	apply := func(entries []string) {
		for _, entry := range entries {
			key, _, ok := splitEnvEntry(entry)
			if !ok {
				continue
			}
			norm := normalizeEnvKey(key)
			if idx, exists := indexByKey[norm]; exists {
				out[idx] = entry
			} else {
				indexByKey[norm] = len(out)
				out = append(out, entry)
			}
		}
	}

	apply(base)
	apply(extra)
	return out
}

// UnsetEnv returns a copy of env with all entries matching any of names removed
// (case-insensitively on Windows, case-sensitively on Unix).
func UnsetEnv(env []string, names ...string) []string {
	if len(env) == 0 || len(names) == 0 {
		out := make([]string, len(env))
		copy(out, env)
		return out
	}
	drop := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		drop[normalizeEnvKey(name)] = struct{}{}
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := splitEnvEntry(entry)
		if !ok {
			continue
		}
		if _, remove := drop[normalizeEnvKey(key)]; remove {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// ScrubEnvPrefixExcept returns a copy of env with all entries whose key starts
// with prefix removed (matched case-insensitively across all OSes), except keys
// matching any entry in allow (also case-insensitively). Windows drive-letter
// pseudo-vars (e.g. "=C:=C:\dir") are preserved via splitEnvEntry.
func ScrubEnvPrefixExcept(env []string, prefix string, allow ...string) []string {
	if len(env) == 0 || prefix == "" {
		out := make([]string, len(env))
		copy(out, env)
		return out
	}
	lowerPrefix := strings.ToLower(prefix)
	allowed := make(map[string]struct{}, len(allow))
	for _, name := range allow {
		if name == "" {
			continue
		}
		allowed[strings.ToLower(name)] = struct{}{}
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := splitEnvEntry(entry)
		if !ok {
			continue
		}
		lowerKey := strings.ToLower(key)
		if strings.HasPrefix(lowerKey, lowerPrefix) {
			if _, keep := allowed[lowerKey]; !keep {
				continue
			}
		}
		out = append(out, entry)
	}
	return out
}

// FirstVersionLine returns the first non-empty trimmed line from stdout,
// falling back to stderr only when stdout contains no non-empty line.
func FirstVersionLine(stdout, stderr []byte) string {
	if line := firstNonEmptyLine(stdout); line != "" {
		return line
	}
	return firstNonEmptyLine(stderr)
}

// RunVersionProbe runs a version-check command with NODE_OPTIONS unset and
// separate stdout/stderr buffers. On success it returns the first non-empty
// trimmed line from stdout (falling back to stderr only if stdout is empty).
// On error it returns combined stdout/stderr diagnostics and the error.
func RunVersionProbe(ctx context.Context, name string, args []string, extraEnv []string) (string, error) {
	cmd, err := PrepareCommandWithBaseEnv(ctx, name, args, UnsetEnv(os.Environ(), "NODE_OPTIONS"), extraEnv)
	if err != nil {
		return "", err
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if err := Run(cmd); err != nil {
		return combineDiagnostics(stdoutBuf.Bytes(), stderrBuf.Bytes()), err
	}
	return FirstVersionLine(stdoutBuf.Bytes(), stderrBuf.Bytes()), nil
}

func firstNonEmptyLine(b []byte) string {
	text := strings.TrimPrefix(string(b), "\xef\xbb\xbf")
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimPrefix(raw, "\xef\xbb\xbf"))
		if line != "" {
			return line
		}
	}
	return ""
}

func combineDiagnostics(stdout, stderr []byte) string {
	out := strings.TrimSpace(string(stdout))
	errOut := strings.TrimSpace(string(stderr))
	switch {
	case out != "" && errOut != "":
		return out + "\n" + errOut
	case errOut != "":
		return errOut
	default:
		return out
	}
}

func splitEnvEntry(entry string) (key, val string, ok bool) {
	if entry == "" {
		return "", "", false
	}
	// Preserve Windows drive-letter pseudo-vars like "=C:=C:\dir" without
	// misparsing them as empty-key entries.
	searchFrom := 0
	if entry[0] == '=' {
		searchFrom = 1
	}
	idx := strings.IndexByte(entry[searchFrom:], '=')
	if idx < 0 {
		return "", "", false
	}
	splitAt := searchFrom + idx
	return entry[:splitAt], entry[splitAt+1:], true
}

func normalizeEnvKey(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

// LookupEnv searches env from last to first for name (case-insensitively on
// Windows, case-sensitively on Unix) and returns its value and whether it existed.
func LookupEnv(env []string, name string) (string, bool) {
	return lookupEnv(env, name)
}

func lookupEnv(env []string, name string) (string, bool) {
	target := normalizeEnvKey(name)
	for i := len(env) - 1; i >= 0; i-- {
		key, val, ok := splitEnvEntry(env[i])
		if ok && normalizeEnvKey(key) == target {
			return val, true
		}
	}
	return "", false
}
