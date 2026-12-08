//go:build windows

package cmdutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	defaultPathExt    = ".COM;.EXE;.BAT;.CMD;.VBS;.VBE;.JS;.JSE;.WSF;.WSH;.MSC"
	batchBinEnvKey    = "__AO_CMD_BIN"
	batchArgEnvPrefix = "__AO_CMD_ARG_"
)

var requiredPathExts = []string{".COM", ".EXE", ".BAT", ".CMD"}

// createJobObjectFn and assignProcessToJobFn are package-internal seams so unit
// tests can deterministically exercise graceful degradation when JobObject
// creation or assignment is unavailable.
var (
	createJobObjectFn    = defaultCreateKillOnCloseJob
	assignProcessToJobFn = windows.AssignProcessToJobObject
)

// PrepareCommand constructs an exec.Cmd for Windows using the inherited process
// environment. When the resolved target is a .cmd or .bat script, it routes
// execution through `%SystemRoot%\System32\cmd.exe /d /v:off /s /c` with
// env-var argument smuggling so CMD AutoRun, DelayedExpansion, broken ComSpec,
// and batch metacharacters (&, ^, (, ), %, !, =, spaces, non-ASCII, trailing \)
// cannot corrupt it.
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
	cleanName := unwrapCommandName(name)
	resolved := resolveTargetWindows(cleanName, env)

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
			// Double any trailing backslashes immediately preceding the closing
			// quote (INS-P1-2) so MSVCRT / CommandLineToArgvW children forwarded
			// via `%*` (such as node.exe) receive exact trailing backslashes and
			// never interpret `\"` as an escaped literal quote swallowing next args.
			argExprs.WriteString(` "%`)
			argExprs.WriteString(key)
			argExprs.WriteByte('%')
			if n := countTrailingBackslashes(arg); n > 0 {
				argExprs.WriteString(strings.Repeat(`\`, n))
			}
			argExprs.WriteByte('"')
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

type winJobState struct {
	mu       sync.Mutex
	job      windows.Handle
	assigned bool
	canceled bool
}

func (s *winJobState) close() {
	s.mu.Lock()
	h := s.job
	s.job = 0
	s.assigned = false
	s.mu.Unlock()
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
}

func defaultCreateKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// Run executes cmd inside a Windows JobObject configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE and terminates the entire child process
// tree via TerminateJobObject when cmd's context is canceled or times out
// (degrading gracefully to Process.Kill() if JobObject creation or assignment
// is unavailable).
func Run(cmd *exec.Cmd) error {
	if cmd == nil {
		return errors.New("cmdutil: nil command")
	}

	var state winJobState
	if createJobObjectFn != nil {
		if job, err := createJobObjectFn(); err == nil && job != 0 {
			state.job = job
		}
	}
	defer state.close()

	if state.job != 0 && cmd.Cancel != nil {
		origCancel := cmd.Cancel
		cmd.Cancel = func() error {
			state.mu.Lock()
			state.canceled = true
			h := state.job
			assigned := state.assigned
			state.mu.Unlock()

			if h != 0 && assigned {
				if err := windows.TerminateJobObject(h, 1); err == nil {
					return nil
				}
			}
			if origCancel != nil {
				return origCancel()
			}
			if cmd.Process != nil {
				return cmd.Process.Kill()
			}
			return os.ErrProcessDone
		}
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	if state.job != 0 && cmd.Process != nil {
		assigned := false
		procHandle, openErr := windows.OpenProcess(
			windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE,
			false,
			uint32(cmd.Process.Pid),
		)
		if openErr == nil {
			if assignProcessToJobFn != nil && assignProcessToJobFn(state.job, procHandle) == nil {
				assigned = true
			}
			_ = windows.CloseHandle(procHandle)
		}

		if assigned {
			state.mu.Lock()
			state.assigned = true
			alreadyCanceled := state.canceled
			h := state.job
			state.mu.Unlock()
			if alreadyCanceled && h != 0 {
				_ = windows.TerminateJobObject(h, 1)
			}
		} else {
			// Graceful degradation: release unused job handle; Process.Kill() remains active.
			state.close()
		}
	}

	return cmd.Wait()
}

// Output runs cmd via Run (with JobObject process-tree containment) and returns
// its standard output.
func Output(cmd *exec.Cmd) ([]byte, error) {
	if cmd == nil {
		return nil, errors.New("cmdutil: nil command")
	}
	if cmd.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	captureErr := cmd.Stderr == nil
	var stderr bytes.Buffer
	if captureErr {
		cmd.Stderr = &stderr
	}
	err := Run(cmd)
	if err != nil && captureErr {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			ee.Stderr = stderr.Bytes()
		}
	}
	return stdout.Bytes(), err
}

// CombinedOutput runs cmd via Run (with JobObject process-tree containment) and
// returns its combined standard output and standard error.
func CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	if cmd == nil {
		return nil, errors.New("cmdutil: nil command")
	}
	if cmd.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	if cmd.Stderr != nil {
		return nil, errors.New("exec: Stderr already set")
	}
	var b bytes.Buffer
	cmd.Stdout = &b
	cmd.Stderr = &b
	err := Run(cmd)
	return b.Bytes(), err
}

func countTrailingBackslashes(s string) int {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n
}

// unquoteTrim strips outer whitespace and outer double quotes in any nesting
// order (e.g. ` "C:\path\tool.exe" ` and `" C:\path\tool.exe "`, INS-P1-1).
func unquoteTrim(s string) string {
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

// unwrapCommandName strips outer whitespace and matching outer double quotes
// from a command path/name in both orders while leaving unmatched interior
// quotes intact so validateBatchValue can still reject malformed quotes.
func unwrapCommandName(s string) string {
	for {
		trimmed := strings.TrimSpace(s)
		if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
			s = trimmed[1 : len(trimmed)-1]
			continue
		}
		return trimmed
	}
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

func isRecognizedPathExt(ext string, pathExts []string) bool {
	if ext == "" {
		return false
	}
	for _, pe := range pathExts {
		if strings.EqualFold(ext, pe) {
			return true
		}
	}
	return false
}

func splitWindowsPathEntries(pathVal string) []string {
	if strings.TrimSpace(pathVal) == "" {
		return nil
	}
	var out []string
	inQuotes := false
	start := 0
	for i := 0; i < len(pathVal); i++ {
		switch pathVal[i] {
		case '"':
			inQuotes = !inQuotes
		case ';':
			if !inQuotes {
				if dir := unquoteTrim(pathVal[start:i]); dir != "" {
					out = append(out, dir)
				}
				start = i + 1
			}
		}
	}
	if dir := unquoteTrim(pathVal[start:]); dir != "" {
		out = append(out, dir)
	}
	return out
}

func resolveTargetWindows(name string, env []string) string {
	if name == "" {
		return ""
	}
	hasSep := strings.ContainsAny(name, `/\`)
	ext := filepath.Ext(name)

	rawPathExt, _ := lookupEnv(env, "PATHEXT")
	exts, _, _ := canonicalPathExts(rawPathExt)
	recognizedExt := isRecognizedPathExt(ext, exts)

	if hasSep {
		if recognizedExt {
			return name
		}
		if ext != "" && isRegularFile(name) {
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
	for _, dir := range splitWindowsPathEntries(pathVal) {
		if recognizedExt {
			p := filepath.Join(dir, name)
			if isRegularFile(p) {
				return p
			}
			continue
		}
		if ext != "" {
			p := filepath.Join(dir, name)
			if isRegularFile(p) {
				return p
			}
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

// ResolveSystemExe locates a trusted Windows System32 executable (such as
// cmd.exe, ping.exe, waitfor.exe) using SystemRoot/WINDIR from env (falling
// back to os.Environ() when env is nil and C:\Windows\System32).
func ResolveSystemExe(env []string, exeName string) string {
	if env == nil {
		env = os.Environ()
	}
	sysRoot := resolveSystemRoot(env)
	candidates := []string{
		filepath.Join(sysRoot, "System32", exeName),
		filepath.Join(`C:\Windows\System32`, exeName),
	}
	for _, candidate := range candidates {
		if isRegularFile(candidate) {
			return candidate
		}
	}
	return exeName
}

func resolveSystemCmdExe(env []string) string {
	return ResolveSystemExe(env, "cmd.exe")
}

func resolveSystemRoot(env []string) string {
	for _, key := range []string{"SystemRoot", "WINDIR"} {
		if v, ok := lookupEnv(env, key); ok {
			if trimmed := unquoteTrim(v); trimmed != "" {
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
	trimmed := unquoteTrim(comSpec)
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
	for _, entry := range splitWindowsPathEntries(pathVal) {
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
