//go:build windows

package cmdutil

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	defaultPathExt    = ".COM;.EXE;.BAT;.CMD;.VBS;.VBE;.JS;.JSE;.WSF;.WSH;.MSC"
	batchBinEnvKey    = "__AO_CMD_BIN"
	batchArgEnvPrefix = "__AO_CMD_ARG_"
)

var requiredPathExts = []string{".COM", ".EXE", ".BAT", ".CMD"}

// PrepareCommand constructs an exec.Cmd for Windows using the inherited process
// environment. When the resolved target is a .cmd or .bat script, it routes
// execution through `%SystemRoot%\System32\cmd.exe /d /v:off /s /c` with
// env-var argument smuggling so CMD AutoRun, DelayedExpansion, broken ComSpec,
// and batch metacharacters (&, ^, (, ), %, !, =, spaces, non-ASCII) cannot
// corrupt it.
func PrepareCommand(ctx context.Context, name string, args []string, extraEnv []string) (*exec.Cmd, error) {
	return PrepareCommandWithBaseEnv(ctx, name, args, nil, extraEnv)
}

// PrepareCommandWithBaseEnv constructs an exec.Cmd for Windows starting from
// baseEnv (defaulting to os.Environ() when nil), merging extraEnv, repairing
// baseline Windows environment invariants (System32 in PATH, canonical ComSpec
// and PATHEXT) for both executables and batch scripts, and setting WaitDelay.
func PrepareCommandWithBaseEnv(ctx context.Context, name string, args []string, baseEnv, extraEnv []string) (*exec.Cmd, error) {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	env := MergeEnv(baseEnv, extraEnv)
	cmdExe := resolveSystemCmdExe(env)
	env = ensureWindowsBaseEnv(env, cmdExe)
	resolved := resolveTargetWindows(name, env)

	if !isBatchScript(resolved) {
		cmd := exec.CommandContext(ctx, resolved, args...)
		cmd.Env = env
		cmd.WaitDelay = defaultCommandWaitDelay
		return cmd, nil
	}

	if err := validateBatchValue("target path", resolved); err != nil {
		return nil, err
	}
	for i, arg := range args {
		if err := validateBatchValue(fmt.Sprintf("argument %d", i), arg); err != nil {
			return nil, err
		}
	}

	childEnv := scrubBatchSmuggleEnv(env)
	childEnv = MergeEnv(childEnv, []string{batchBinEnvKey + "=" + resolved})

	var (
		argExprs strings.Builder
		argEnvs  []string
	)
	for i, arg := range args {
		if arg == "" {
			// Windows env vars cannot hold empty values (an empty assignment deletes
			// the variable), so pass empty arguments as a literal "".
			argExprs.WriteString(` ""`)
			continue
		}
		key := fmt.Sprintf("%s%d", batchArgEnvPrefix, i)
		argEnvs = append(argEnvs, key+"="+arg)
		if isSafeBatchToken(arg) {
			argExprs.WriteByte(' ')
			argExprs.WriteByte('%')
			argExprs.WriteString(key)
			argExprs.WriteByte('%')
		} else {
			argExprs.WriteString(` "%`)
			argExprs.WriteString(key)
			argExprs.WriteString(`%"`)
		}
	}
	if len(argEnvs) > 0 {
		childEnv = MergeEnv(childEnv, argEnvs)
	}

	cmd := exec.CommandContext(ctx, cmdExe)
	cmd.Env = childEnv
	cmd.WaitDelay = defaultCommandWaitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: fmt.Sprintf(`"%s" /d /v:off /s /c ""%%%s%%"%s"`, cmdExe, batchBinEnvKey, argExprs.String()),
	}
	return cmd, nil
}

func isBatchScript(path string) bool {
	ext := filepath.Ext(strings.TrimSpace(path))
	return strings.EqualFold(ext, ".cmd") || strings.EqualFold(ext, ".bat")
}

func validateBatchValue(label, val string) error {
	if strings.ContainsAny(val, "\r\n\x00\"") {
		return fmt.Errorf("cmdutil: unsupported control or quote character in batch %s", label)
	}
	return nil
}

// isSafeBatchToken reports whether s can be expanded unquoted in cmd.exe without
// splitting or shell interpretation. '=' is strictly excluded because cmd.exe
// treats unquoted '=' as an argument delimiter in batch scripts.
func isSafeBatchToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		isPunct := c == '.' || c == '_' || c == ':' || c == '/' || c == '\\' || c == '-'
		if !isAlphaNum && !isPunct {
			return false
		}
	}
	return true
}

func resolveTargetWindows(name string, env []string) string {
	hasSep := strings.ContainsAny(name, `/\`)
	ext := filepath.Ext(name)

	rawPathExt, _ := lookupEnv(env, "PATHEXT")
	exts, _, _ := canonicalPathExts(rawPathExt)

	if hasSep {
		if ext != "" {
			return name
		}
		for _, candidateExt := range exts {
			p := name + candidateExt
			if isRegularFile(p) {
				return p
			}
		}
		return name
	}

	pathVal, _ := lookupEnv(env, "PATH")
	for _, dir := range filepath.SplitList(pathVal) {
		dir = strings.TrimSpace(strings.Trim(dir, `"`))
		if dir == "" {
			continue
		}
		if ext != "" {
			p := filepath.Join(dir, name)
			if isRegularFile(p) {
				return p
			}
			continue
		}
		for _, candidateExt := range exts {
			p := filepath.Join(dir, name+candidateExt)
			if isRegularFile(p) {
				return p
			}
		}
	}

	return name
}

func resolveSystemCmdExe(env []string) string {
	sysRoot := resolveSystemRoot(env)
	candidates := []string{
		filepath.Join(sysRoot, "System32", "cmd.exe"),
		`C:\Windows\System32\cmd.exe`,
	}
	for _, candidate := range candidates {
		if isRegularFile(candidate) {
			return candidate
		}
	}
	return "cmd.exe"
}

func resolveSystemRoot(env []string) string {
	for _, key := range []string{"SystemRoot", "WINDIR"} {
		if v, ok := lookupEnv(env, key); ok {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return `C:\Windows`
}

func ensureWindowsBaseEnv(env []string, cmdExe string) []string {
	sysRoot := resolveSystemRoot(env)
	sys32Dir := filepath.Join(sysRoot, "System32")
	if filepath.IsAbs(cmdExe) {
		sys32Dir = filepath.Dir(cmdExe)
	}

	var overrides []string

	pathVal, _ := lookupEnv(env, "PATH")
	if !hasDirInWindowsPath(pathVal, sys32Dir, sysRoot) {
		if strings.TrimSpace(pathVal) == "" {
			overrides = append(overrides, "PATH="+sys32Dir)
		} else {
			sep := ";"
			if strings.HasSuffix(pathVal, ";") {
				sep = ""
			}
			overrides = append(overrides, "PATH="+pathVal+sep+sys32Dir)
		}
	}

	comSpec, _ := lookupEnv(env, "ComSpec")
	if !isCanonicalComSpec(comSpec, cmdExe) {
		overrides = append(overrides, "ComSpec="+cmdExe)
	}

	rawPathExt, _ := lookupEnv(env, "PATHEXT")
	if _, canonical, valid := canonicalPathExts(rawPathExt); !valid {
		overrides = append(overrides, "PATHEXT="+canonical)
	}

	return MergeEnv(env, overrides)
}

func scrubBatchSmuggleEnv(env []string) []string {
	return UnsetEnv(ScrubEnvPrefixExcept(env, batchArgEnvPrefix), batchBinEnvKey)
}

func isCanonicalComSpec(comSpec, cmdExe string) bool {
	trimmed := strings.TrimSpace(strings.Trim(comSpec, `"`))
	if trimmed == "" || !isRegularFile(trimmed) {
		return false
	}
	if filepath.IsAbs(cmdExe) {
		return normalizeWinDir(trimmed) == normalizeWinDir(cmdExe)
	}
	return strings.EqualFold(filepath.Base(trimmed), "cmd.exe")
}

func hasDirInWindowsPath(pathVal, targetDir, sysRoot string) bool {
	want := normalizeWinDir(targetDir)
	for _, raw := range strings.Split(pathVal, ";") {
		entry := strings.TrimSpace(strings.Trim(raw, `"`))
		if entry == "" {
			continue
		}
		if normalizeWinDir(entry) == want {
			return true
		}
		expanded := expandSystemRootToken(entry, sysRoot)
		if expanded != entry && normalizeWinDir(expanded) == want {
			return true
		}
	}
	return false
}

func expandSystemRootToken(entry, sysRoot string) string {
	lower := strings.ToLower(entry)
	for _, tok := range []string{"%systemroot%", "%windir%"} {
		if strings.HasPrefix(lower, tok) {
			return sysRoot + entry[len(tok):]
		}
	}
	return entry
}

func normalizeWinDir(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "/", `\`)
	p = filepath.Clean(p)
	if len(p) > 3 {
		p = strings.TrimRight(p, `\`)
	}
	return strings.ToLower(p)
}

func canonicalPathExts(raw string) ([]string, string, bool) {
	var exts []string
	seen := make(map[string]struct{})
	for _, part := range strings.Split(raw, ";") {
		p := strings.ToUpper(strings.TrimSpace(part))
		if len(p) < 2 || p[0] != '.' {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		exts = append(exts, p)
	}

	if len(exts) == 0 {
		return splitCanonicalExts(defaultPathExt), defaultPathExt, false
	}

	hasRequired := true
	for _, req := range []string{".EXE", ".BAT", ".CMD"} {
		if _, ok := seen[req]; !ok {
			hasRequired = false
			break
		}
	}
	if hasRequired {
		return exts, raw, true
	}

	merged := make([]string, 0, len(requiredPathExts)+len(exts))
	mergedSeen := make(map[string]struct{}, len(requiredPathExts)+len(exts))
	for _, req := range requiredPathExts {
		mergedSeen[req] = struct{}{}
		merged = append(merged, req)
	}
	for _, e := range exts {
		if _, ok := mergedSeen[e]; ok {
			continue
		}
		mergedSeen[e] = struct{}{}
		merged = append(merged, e)
	}
	return merged, strings.Join(merged, ";"), false
}

func splitCanonicalExts(s string) []string {
	parts := strings.Split(s, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
