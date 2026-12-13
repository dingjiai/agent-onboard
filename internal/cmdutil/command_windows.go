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

var (
	requiredPathExts     = []string{".COM", ".EXE", ".BAT", ".CMD"}
	createJobObjectFn    = defaultCreateKillOnCloseJob
	assignProcessToJobFn = windows.AssignProcessToJobObject
)

func PrepareCommand(ctx context.Context, name string, args, extraEnv []string) (*exec.Cmd, error) {
	return PrepareCommandWithBaseEnv(ctx, name, args, nil, extraEnv)
}

func PrepareCommandWithBaseEnv(ctx context.Context, name string, args, baseEnv, extraEnv []string) (*exec.Cmd, error) {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	env := MergeEnv(baseEnv, extraEnv)
	cmdExe := ResolveSystemExe(env, "cmd.exe")
	env = ensureWindowsBaseEnv(env, cmdExe)
	resolved := resolveTargetWindows(unquoteTrim(name), env)

	hideWindow := os.Getenv("AGENT_ONBOARD_GUI_WORKER") == "1"
	if ext := filepath.Ext(resolved); strings.EqualFold(ext, ".cmd") || strings.EqualFold(ext, ".bat") {
		if err := validateBatchArg(resolved); err != nil {
			return nil, err
		}
		parts := make([]string, 0, len(args)+1)
		parts = append(parts, quoteBatchArg(resolved))
		for _, a := range args {
			if err := validateBatchArg(a); err != nil {
				return nil, err
			}
			parts = append(parts, quoteBatchArg(a))
		}
		cmd := exec.CommandContext(ctx, cmdExe)
		cmd.Env = env
		cmd.WaitDelay = defaultCommandWaitDelay
		attr := &syscall.SysProcAttr{CmdLine: fmt.Sprintf(`"%s" /d /s /c "%s"`, cmdExe, strings.Join(parts, " "))}
		if hideWindow {
			attr.CreationFlags = windows.CREATE_NO_WINDOW
		}
		cmd.SysProcAttr = attr
		return cmd, nil
	}

	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.Env = env
	cmd.WaitDelay = defaultCommandWaitDelay
	if hideWindow {
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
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
	s.job, s.assigned = 0, false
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
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func Run(cmd *exec.Cmd) error {
	if cmd == nil {
		return errors.New("cmdutil: nil command")
	}
	var st winJobState
	if createJobObjectFn != nil {
		if job, err := createJobObjectFn(); err == nil && job != 0 {
			st.job = job
		}
	}
	defer st.close()

	if st.job != 0 && cmd.Cancel != nil {
		origCancel := cmd.Cancel
		cmd.Cancel = func() error {
			st.mu.Lock()
			st.canceled = true
			h, assigned := st.job, st.assigned
			st.mu.Unlock()
			if h != 0 && assigned && windows.TerminateJobObject(h, 1) == nil {
				return nil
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
	if st.job != 0 && cmd.Process != nil {
		assigned := false
		if ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); err == nil {
			assigned = assignProcessToJobFn != nil && assignProcessToJobFn(st.job, ph) == nil
			_ = windows.CloseHandle(ph)
		}
		if assigned {
			st.mu.Lock()
			st.assigned = true
			canceled, h := st.canceled, st.job
			st.mu.Unlock()
			if canceled && h != 0 {
				_ = windows.TerminateJobObject(h, 1)
			}
		} else {
			st.close()
		}
	}
	return cmd.Wait()
}

func Output(cmd *exec.Cmd) ([]byte, error) {
	if cmd == nil {
		return nil, errors.New("cmdutil: nil command")
	}
	if cmd.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	captureErr := cmd.Stderr == nil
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

func CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	if cmd == nil {
		return nil, errors.New("cmdutil: nil command")
	}
	if cmd.Stdout != nil || cmd.Stderr != nil {
		return nil, errors.New("exec: Stdout/Stderr already set")
	}
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := Run(cmd)
	return b.Bytes(), err
}

func ResolveSystemExe(env []string, exeName string) string {
	if env == nil {
		env = os.Environ()
	}
	sysRoot := resolveSystemRoot(env)
	for _, cand := range []string{filepath.Join(sysRoot, "System32", exeName), filepath.Join(`C:\Windows\System32`, exeName)} {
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
	sys32Dir := filepath.Join(resolveSystemRoot(env), "System32")
	if filepath.IsAbs(cmdExe) {
		sys32Dir = filepath.Dir(cmdExe)
	}
	var overrides []string
	pathVal, _ := lookupEnv(env, "PATH")
	if !pathHasExactDir(pathVal, sys32Dir) && !pathHasExactDir(pathVal, `%SystemRoot%\System32`) {
		if strings.TrimSpace(pathVal) == "" {
			overrides = append(overrides, "PATH="+sys32Dir)
		} else {
			overrides = append(overrides, "PATH="+strings.TrimRight(pathVal, ";")+";"+sys32Dir)
		}
	}
	if comSpec, _ := lookupEnv(env, "ComSpec"); !isRegularFile(unquoteTrim(comSpec)) {
		overrides = append(overrides, "ComSpec="+cmdExe)
	}
	if rawExt, _ := lookupEnv(env, "PATHEXT"); !hasRequiredExts(rawExt) {
		overrides = append(overrides, "PATHEXT="+mergePathExt(rawExt))
	}
	return MergeEnv(env, overrides)
}

func pathHasExactDir(pathVal, targetDir string) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(strings.Trim(strings.TrimSpace(s), `"`))
		s = strings.ReplaceAll(s, "/", `\`)
		return strings.ToLower(strings.TrimRight(s, `\`))
	}
	want := norm(targetDir)
	if want == "" {
		return false
	}
	for _, seg := range strings.Split(pathVal, ";") {
		if norm(seg) == want {
			return true
		}
	}
	return false
}

func resolveTargetWindows(name string, env []string) string {
	if name == "" {
		return ""
	}
	rawExt, _ := lookupEnv(env, "PATHEXT")
	exts := strings.Split(mergePathExt(rawExt), ";")
	ext := filepath.Ext(name)
	tryInDir := func(base string) string {
		if ext != "" && isRegularFile(base) {
			return base
		}
		for _, ce := range exts {
			if isRegularFile(base + ce) {
				return base + ce
			}
		}
		return ""
	}
	if strings.ContainsAny(name, `\/:`) {
		if hit := tryInDir(name); hit != "" {
			return hit
		}
		return name
	}
	pathVal, _ := lookupEnv(env, "PATH")
	for _, rawDir := range strings.Split(pathVal, ";") {
		if dir := unquoteTrim(rawDir); dir != "" {
			if hit := tryInDir(filepath.Join(dir, name)); hit != "" {
				return hit
			}
		}
	}
	return name
}

func hasRequiredExts(raw string) bool {
	seen := map[string]bool{}
	for _, p := range strings.Split(raw, ";") {
		if p = strings.ToUpper(strings.TrimSpace(p)); len(p) >= 2 && p[0] == '.' {
			seen[p] = true
		}
	}
	for _, r := range requiredPathExts {
		if !seen[r] {
			return false
		}
	}
	return true
}

func mergePathExt(raw string) string {
	var extra []string
	seen := map[string]bool{}
	for _, r := range requiredPathExts {
		seen[r] = true
	}
	for _, p := range strings.Split(raw, ";") {
		if p = strings.ToUpper(strings.TrimSpace(p)); len(p) >= 2 && p[0] == '.' && !seen[p] {
			seen[p] = true
			extra = append(extra, p)
		}
	}
	if len(extra) == 0 && strings.TrimSpace(raw) == "" {
		return defaultPathExt
	}
	return strings.Join(append(append([]string{}, requiredPathExts...), extra...), ";")
}

func unquoteTrim(s string) string { return strings.TrimSpace(strings.Trim(strings.TrimSpace(s), `"`)) }

func validateBatchArg(s string) error {
	if strings.ContainsAny(s, "\r\n\x00\"%") {
		return errors.New("cmdutil: batch argument contains disallowed character")
	}
	return nil
}

func quoteBatchArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"=,;<>|&()^%!") {
		return s
	}
	if escaped := windows.EscapeArg(s); len(escaped) >= 2 && escaped[0] == '"' && escaped[len(escaped)-1] == '"' {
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
