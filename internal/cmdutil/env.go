package cmdutil

import (
	"bytes"
	"context"
	"os"
	"path"
	"runtime"
	"strings"
	"time"
)

const defaultCommandWaitDelay = 3 * time.Second

// PSModulePathPin resets PSModulePath to the Windows system modules directory
// before invoking cmdlets in elevated PowerShell scripts.
const PSModulePathPin = `$env:PSModulePath = [IO.Path]::Combine([Environment]::GetFolderPath('Windows'),'System32\WindowsPowerShell\v1.0\Modules'); `

var psSingleQuoteReplacer = strings.NewReplacer(
	"'", "''",
	"\u2018", "\u2018\u2018",
	"\u2019", "\u2019\u2019",
	"\u201a", "\u201a\u201a",
	"\u201b", "\u201b\u201b",
)

// QuotePowerShellLiteral wraps s in ASCII single quotes, doubling all five
// PowerShell single-quote delimiters (' and U+2018..U+201B) in place to
// prevent breakout while preserving exact literal characters.
func QuotePowerShellLiteral(s string) string {
	return "'" + psSingleQuoteReplacer.Replace(s) + "'"
}

func MergeEnv(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	idxByKey := make(map[string]int, len(base)+len(extra))
	for _, list := range [][]string{base, extra} {
		for _, entry := range list {
			key, _, ok := splitEnvEntry(entry)
			if !ok {
				continue
			}
			norm := normalizeEnvKey(key)
			if idx, exists := idxByKey[norm]; exists {
				out[idx] = entry
			} else {
				idxByKey[norm] = len(out)
				out = append(out, entry)
			}
		}
	}
	return out
}

func UnsetEnv(env []string, names ...string) []string {
	drop := make(map[string]bool, len(names))
	for _, n := range names {
		if n != "" {
			drop[normalizeEnvKey(n)] = true
		}
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if key, _, ok := splitEnvEntry(entry); ok && !drop[normalizeEnvKey(key)] {
			out = append(out, entry)
		}
	}
	return out
}

func ScrubEnvPrefixExcept(env []string, prefix string, allow ...string) []string {
	if prefix == "" {
		return append([]string{}, env...)
	}
	lowerPrefix := strings.ToLower(prefix)
	allowed := make(map[string]bool, len(allow))
	for _, n := range allow {
		if n != "" {
			allowed[strings.ToLower(n)] = true
		}
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := splitEnvEntry(entry)
		if !ok {
			continue
		}
		lk := strings.ToLower(key)
		if strings.HasPrefix(lk, lowerPrefix) && !allowed[lk] {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func FirstVersionLine(stdout, stderr []byte) string {
	if line := firstNonEmptyLine(stdout); line != "" {
		return line
	}
	return firstNonEmptyLine(stderr)
}

func isCodexProbeBinary(name string) bool {
	norm := strings.ReplaceAll(strings.TrimSpace(name), `\`, "/")
	base := path.Base(norm)
	if base == "" || base == "." || base == "/" {
		return false
	}
	ext := path.Ext(base)
	return strings.EqualFold(strings.TrimSuffix(base, ext), "codex")
}

func RunVersionProbe(ctx context.Context, name string, args, extraEnv []string) (string, error) {
	probeEnv := extraEnv
	if isCodexProbeBinary(name) {
		if _, explicit := lookupEnv(extraEnv, "CODEX_HOME"); !explicit {
			// Isolate CODEX_HOME so `codex --version` cannot create tmp/arg0-macos
			// symlinks or lock files inside the user's real ~/.codex directory.
			if tmpHome, tErr := os.MkdirTemp("", "agent-onboard-codex-probe-*"); tErr == nil {
				defer os.RemoveAll(tmpHome)
				probeEnv = append(append([]string(nil), extraEnv...), "CODEX_HOME="+tmpHome)
			}
		}
	}
	cmd, err := PrepareCommandWithBaseEnv(ctx, name, args, UnsetEnv(os.Environ(), "NODE_OPTIONS"), probeEnv)
	if err != nil {
		return "", err
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdoutBuf, &stderrBuf
	if err := Run(cmd); err != nil {
		out, errOut := strings.TrimSpace(stdoutBuf.String()), strings.TrimSpace(stderrBuf.String())
		if out != "" && errOut != "" {
			return out + "\n" + errOut, err
		}
		if errOut != "" {
			return errOut, err
		}
		return out, err
	}
	return FirstVersionLine(stdoutBuf.Bytes(), stderrBuf.Bytes()), nil
}

func firstNonEmptyLine(b []byte) string {
	for _, raw := range strings.Split(strings.TrimPrefix(string(b), "\xef\xbb\xbf"), "\n") {
		if line := strings.TrimSpace(strings.TrimPrefix(raw, "\xef\xbb\xbf")); line != "" {
			return line
		}
	}
	return ""
}

func splitEnvEntry(entry string) (string, string, bool) {
	if entry == "" {
		return "", "", false
	}
	start := 0
	if entry[0] == '=' {
		start = 1
	}
	idx := strings.IndexByte(entry[start:], '=')
	if idx < 0 {
		return "", "", false
	}
	return entry[:start+idx], entry[start+idx+1:], true
}

func normalizeEnvKey(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

func LookupEnv(env []string, name string) (string, bool) { return lookupEnv(env, name) }

func lookupEnv(env []string, name string) (string, bool) {
	target := normalizeEnvKey(name)
	for i := len(env) - 1; i >= 0; i-- {
		if key, val, ok := splitEnvEntry(env[i]); ok && normalizeEnvKey(key) == target {
			return val, true
		}
	}
	return "", false
}
