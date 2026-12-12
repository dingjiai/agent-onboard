//go:build windows

package install

import (
	"errors"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	hwndBroadcast              = 0xffff
	wmSettingChange            = 0x001a
	smtoAbortIfHung            = 0x0002
	broadcastPerWindowTimeoutM = 500
)

var (
	user32                 = windows.NewLazySystemDLL("user32.dll")
	procSendMessageTimeout = user32.NewProc("SendMessageTimeoutW")

	// broadcastEnvTimeout bounds total wall-clock wait for WM_SETTINGCHANGE; exposed for tests.
	broadcastEnvTimeout = 2 * time.Second
	// broadcastEnvCallFn invokes the underlying Win32 broadcast; exposed for isolated tests.
	broadcastEnvCallFn = sendEnvSettingChangeMessage
)

type windowsUserPathStore struct{}

// DefaultUserPathStore returns the Windows HKCU\Environment PathStore (no admin required).
func DefaultUserPathStore() PathStore {
	return windowsUserPathStore{}
}

type windowsMachinePathStore struct{}

// DefaultMachinePathStore returns a read-only PathStore backed by Windows
// HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment\Path.
func DefaultMachinePathStore() PathStore {
	return windowsMachinePathStore{}
}

func (windowsMachinePathStore) getWithExpandMode() (string, bool, error) {
	k, err := registry.OpenKey(
		registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Control\Session Manager\Environment`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer k.Close()

	val, valType, err := k.GetStringValue("Path")
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, valType == registry.EXPAND_SZ, nil
}

func (s windowsMachinePathStore) Get() (string, error) {
	val, expandVars, err := s.getWithExpandMode()
	if err != nil {
		return "", err
	}
	return expandRegistryPathList(val, expandVars), nil
}

func (windowsMachinePathStore) Set(string) error {
	return errors.New(i18n.T("系统级 PATH（HKLM）为只读，不支持写入", "System-level PATH (HKLM) is read-only and cannot be modified"))
}

// expandRegistryPathList expands environment variables entry-by-entry ONLY when
// expandVars is true (REG_EXPAND_SZ), preventing cross-semicolon `%...%`
// corruption (e.g. `C:\a%1;C:\b%2`) and preserving literal `%` in REG_SZ (INS-P1-7).
func expandRegistryPathList(raw string, expandVars bool) string {
	if raw == "" || !expandVars {
		return raw
	}
	parts := splitPathList(raw, ";")
	if len(parts) == 0 {
		return ""
	}
	expanded := make([]string, 0, len(parts))
	for _, p := range parts {
		unquoted := unquotePathToken(p)
		if unquoted == "" {
			continue
		}
		exp := expandPathEntry(unquoted)
		if strings.ContainsRune(exp, ';') && !strings.HasPrefix(exp, `"`) {
			exp = `"` + exp + `"`
		}
		expanded = append(expanded, exp)
	}
	return strings.Join(expanded, ";")
}

func expandPathEntry(entry string) string {
	if entry == "" {
		return ""
	}
	expanded, err := registry.ExpandString(entry)
	if err != nil {
		return entry
	}
	return expanded
}

func (windowsUserPathStore) getWithExpandMode() (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", true, nil
		}
		return "", true, err
	}
	defer k.Close()

	val, valType, err := k.GetStringValue("Path")
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", true, nil
		}
		return "", true, err
	}
	return val, valType == registry.EXPAND_SZ, nil
}

func (s windowsUserPathStore) Get() (string, error) {
	val, _, err := s.getWithExpandMode()
	return val, err
}

// hasWindowsEnvVarReference reports whether any individual `;`-separated PATH
// entry contains a well-formed `%VAR%` reference (e.g. `%LOCALAPPDATA%` or
// `%ProgramFiles(x86)%`), ignoring literal single `%` characters (such as
// `C:\Users\100%dev\bin`) and never pairing `%` across `;` or path separators (INS-P1-7).
func hasWindowsEnvVarReference(pathList string) bool {
	if !strings.ContainsRune(pathList, '%') {
		return false
	}
	for _, entry := range splitPathList(pathList, ";") {
		if entryHasEnvVarToken(unquotePathToken(entry)) {
			return true
		}
	}
	return false
}

func entryHasEnvVarToken(entry string) bool {
	for i := 0; i < len(entry); i++ {
		if entry[i] != '%' {
			continue
		}
		closeIdx := strings.IndexByte(entry[i+1:], '%')
		if closeIdx < 0 {
			return false
		}
		name := entry[i+1 : i+1+closeIdx]
		if isValidWindowsEnvVarName(name) {
			return true
		}
		// Advance to the second '%' so `100%foo\%TEMP%` still inspects `%TEMP%`.
		i = i + closeIdx
	}
	return false
}

func isValidWindowsEnvVarName(name string) bool {
	if name == "" {
		return false
	}
	first := name[0]
	if !((first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || first == '_') {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		isWord := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '(' || c == ')'
		if !isWord {
			return false
		}
	}
	return true
}

func chooseWindowsPathRegType(origType uint32, origExists bool, value string) uint32 {
	if origExists && origType == registry.SZ && !hasWindowsEnvVarReference(value) {
		return registry.SZ
	}
	return registry.EXPAND_SZ
}

func (windowsUserPathStore) Set(value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	_, origType, getErr := k.GetStringValue("Path")
	if chooseWindowsPathRegType(origType, getErr == nil, value) == registry.SZ {
		if err := k.SetStringValue("Path", value); err != nil {
			return err
		}
	} else {
		if err := k.SetExpandStringValue("Path", value); err != nil {
			return err
		}
	}
	broadcastEnvChange()
	return nil
}

func sendEnvSettingChangeMessage() {
	if err := procSendMessageTimeout.Find(); err != nil {
		return
	}
	envPtr, err := syscall.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var result uintptr
	_, _, _ = procSendMessageTimeout.Call(
		uintptr(hwndBroadcast),
		uintptr(wmSettingChange),
		0,
		uintptr(unsafe.Pointer(envPtr)),
		uintptr(smtoAbortIfHung),
		uintptr(broadcastPerWindowTimeoutM),
		uintptr(unsafe.Pointer(&result)),
	)
	runtime.KeepAlive(envPtr)
	runtime.KeepAlive(&result)
}

func broadcastEnvChange() {
	BroadcastEnvChange()
}

// BroadcastEnvChange notifies top-level Windows processes that HKCU\Environment changed.
func BroadcastEnvChange() {
	callFn := broadcastEnvCallFn
	if callFn == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		callFn()
	}()

	timeout := broadcastEnvTimeout
	if timeout <= 0 {
		<-done
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// GetUserEnvValue reads a string value from HKCU\Environment.
func GetUserEnvValue(name string) (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer k.Close()
	val, _, err := k.GetStringValue(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, true, nil
}

// SetUserEnvValue writes a string value to HKCU\Environment.
func SetUserEnvValue(name, value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, value)
}

// DeleteUserEnvValue removes a value from HKCU\Environment if present.
func DeleteUserEnvValue(name string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}
