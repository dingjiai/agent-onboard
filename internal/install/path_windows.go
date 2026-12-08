//go:build windows

package install

import (
	"errors"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

const (
	hwndBroadcast              = 0xffff
	wmSettingChange            = 0x001a
	smtoAbortIfHung            = 0x0002
	broadcastPerWindowTimeoutM = 500
)

var (
	user32                 = syscall.NewLazyDLL("user32.dll")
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

func (windowsMachinePathStore) Get() (string, error) {
	k, err := registry.OpenKey(
		registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Control\Session Manager\Environment`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	defer k.Close()

	val, _, err := k.GetStringValue("Path")
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return expandPathEntry(val), nil
}

func (windowsMachinePathStore) Set(string) error {
	return errors.New("系统级 PATH（HKLM）为只读，不支持写入")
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

func (windowsUserPathStore) Get() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	defer k.Close()

	val, _, err := k.GetStringValue("Path")
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return val, nil
}

func chooseWindowsPathRegType(origType uint32, origExists bool, value string) uint32 {
	if origExists && origType == registry.SZ && !strings.Contains(value, "%") {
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
