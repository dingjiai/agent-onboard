//go:build windows

package install

import (
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

const (
	hwndBroadcast    = 0xffff
	wmSettingChange  = 0x001a
	smtoAbortIfHung  = 0x0002
)

var (
	user32                 = syscall.NewLazyDLL("user32.dll")
	procSendMessageTimeout = user32.NewProc("SendMessageTimeoutW")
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

func (windowsUserPathStore) Set(value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Environment`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if err := k.SetExpandStringValue("Path", value); err != nil {
		return err
	}
	broadcastEnvChange()
	return nil
}

func broadcastEnvChange() {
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
		uintptr(3000),
		uintptr(unsafe.Pointer(&result)),
	)
}
