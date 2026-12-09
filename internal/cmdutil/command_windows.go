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

const defaultPathExt = ".COM;.EXE;.BAT;.CMD;.VBS;.VBE;.JS;.JSE;.WSF;.WSH;.MSC"

var requiredPathExts = []string{".COM", ".EXE", ".BAT", ".CMD"}

var (
	createJobObjectFn    = defaultCreateKillOnCloseJob
	assignProcessToJobFn = windows.AssignProcessToJobObject
)

// PrepareCommand constructs an exec.Cmd for Windows with repaired baseline environment variables.
func PrepareCommand(ctx context.Context, name string, args []string, extraEnv []string) (*exec.Cmd, error) {
	return PrepareCommandWithBaseEnv(ctx, name, args, nil, extraEnv)
}

// PrepareCommandWithBaseEnv constructs an exec.Cmd starting from baseEnv, repairing baseline
// System32/ComSpec/PATHEXT invariants and resolving the executable against the merged PATH.
func PrepareCommandWithBaseEnv(ctx context.Context, name string, args []string, baseEnv, extraEnv []string) (*exec.Cmd, error) {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	env := MergeEnv(baseEnv, extraEnv)
	cmdExe := ResolveSystemExe(env, "cmd.exe")
	env = ensureWindowsBaseEnv(env, cmdExe)
	resolved := resolveTargetWindows(unquoteTrim(name), env)

	if ext := filepath.Ext(resolved); strings.EqualFold(ext, ".cmd") || strings.EqualFold(ext, ".bat") {
		parts := make([]string, 0, len(args)+1)
		parts = append(parts, quoteBatchArg(resolved))
		for _, a := range args {
			parts = append(parts, quoteBatchArg(a))
		}
		cmd := exec.CommandContext(ctx, cmdExe)
		cmd.Env = env
		cmd.WaitDelay = defaultCommandWaitDelay
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CmdLine: fmt.Sprintf(`"%s" /d /s /c "%s"`, cmdExe, strings.Join(parts, " ")),
		}
		return cmd, nil
	}

	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.Env = env
	cmd.WaitDelay = defaultCommandWaitDelay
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

// Run executes cmd inside a Windows JobObject so context cancellation kills the entire child tree.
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
			state.close()
		}
	}

	return cmd.Wait()
}

// Output runs cmd via Run and returns stdout.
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

// CombinedOutput runs cmd via Run and returns combined stdout and stderr.
func CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	if cmd == nil {
		return nil, errors.New("cmdutil: nil command")
	}
	if cmd.Stdout != nil || cmd.Stderr != nil {
		return nil, errors.New("exec: Stdout/Stderr already set")
	}
	var b bytes.Buffer
	cmd.Stdout = &b
	cmd.Stderr = &b
	err := Run(cmd)
	return b.Bytes(), err
}

// ResolveSystemExe locates a Windows System32 executable using SystemRoot/WINDIR.
func ResolveSystemExe(env []string, exeName string) string {
	if env == nil {
		env = os.Environ()
	}
	sysRoot := resolveSystemRoot(env)
	for _, cand := range []string{
		filepath.Join(sysRoot, "System32", exeName),
		filepath.Join(`C:\Windows\System32`, exeName),
	} {
		if isRegularFile(cand) {
			return cand
		}
	}
	return exeName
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
	if !strings.Contains(strings.ToLower(pathVal), strings.ToLower(sys32Dir)) &&
		!strings.Contains(strings.ToLower(pathVal), `%systemroot%\system32`) {
		if strings.TrimSpace(pathVal) == "" {
			overrides = append(overrides, "PATH="+sys32Dir)
		} else {
			overrides = append(overrides, "PATH="+strings.TrimRight(pathVal, ";")+";"+sys32Dir)
		}
	}
	if comSpec, _ := lookupEnv(env, "ComSpec"); !isRegularFile(unquoteTrim(comSpec)) {
		overrides = append(overrides, "ComSpec="+cmdExe)
	}
	rawExt, _ := lookupEnv(env, "PATHEXT")
	if exts, canonical, ok := canonicalPathExts(rawExt); !ok || len(exts) == 0 {
		overrides = append(overrides, "PATHEXT="+canonical)
	}
	return MergeEnv(env, overrides)
}

func resolveTargetWindows(name string, env []string) string {
	if name == "" {
		return ""
	}
	rawExt, _ := lookupEnv(env, "PATHEXT")
	exts, _, _ := canonicalPathExts(rawExt)
	ext := filepath.Ext(name)

	if strings.ContainsAny(name, `\/:`) {
		if ext != "" && isRegularFile(name) {
			return name
		}
		for _, ce := range exts {
			if isRegularFile(name + ce) {
				return name + ce
			}
		}
		return name
	}

	pathVal, _ := lookupEnv(env, "PATH")
	for _, rawDir := range strings.Split(pathVal, ";") {
		dir := unquoteTrim(rawDir)
		if dir == "" {
			continue
		}
		if ext != "" {
			if cand := filepath.Join(dir, name); isRegularFile(cand) {
				return cand
			}
		}
		for _, ce := range exts {
			if cand := filepath.Join(dir, name+ce); isRegularFile(cand) {
				return cand
			}
		}
	}
	return name
}

func canonicalPathExts(raw string) ([]string, string, bool) {
	var exts []string
	seen := map[string]struct{}{}
	for _, p := range strings.Split(raw, ";") {
		p = strings.ToUpper(strings.TrimSpace(p))
		if len(p) >= 2 && p[0] == '.' {
			if _, dup := seen[p]; !dup {
				seen[p] = struct{}{}
				exts = append(exts, p)
			}
		}
	}
	hasReq := len(exts) > 0
	for _, r := range requiredPathExts {
		if _, ok := seen[r]; !ok {
			hasReq = false
			break
		}
	}
	if hasReq {
		return exts, raw, true
	}
	merged := append([]string{}, requiredPathExts...)
	for _, e := range exts {
		if _, ok := map[string]struct{}{".COM": {}, ".EXE": {}, ".BAT": {}, ".CMD": {}}[e]; !ok {
			merged = append(merged, e)
		}
	}
	if len(exts) == 0 {
		return strings.Split(defaultPathExt, ";"), defaultPathExt, false
	}
	return merged, strings.Join(merged, ";"), false
}

func unquoteTrim(s string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(s), `"`))
}

func quoteBatchArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"=,;<>|&()^%!") {
		return s
	}
	escaped := windows.EscapeArg(s)
	if len(escaped) >= 2 && escaped[0] == '"' && escaped[len(escaped)-1] == '"' {
		return escaped
	}
	bs := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		bs++
	}
	return `"` + s + strings.Repeat(`\`, bs) + `"`
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
