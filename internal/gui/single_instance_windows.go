//go:build windows

package gui

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"github.com/dingjiai/agent-onboard/internal/state"
	"golang.org/x/sys/windows"
)

const (
	swRestore         = 9
	mbOK              = 0x00000000
	mbIconInformation = 0x00000040
	mbSetForeground   = 0x00010000
	mbTopMost         = 0x00040000
)

var (
	procFindWindowW = modUser32.NewProc("FindWindowW")
	procMessageBoxW = modUser32.NewProc("MessageBoxW")
)

func guiMutexName(appHome string) string {
	h := strings.TrimSpace(appHome)
	if h == "" {
		if resolved, err := state.AppHome(); err == nil {
			h = strings.TrimSpace(resolved)
		}
	}
	key := "default"
	if h != "" {
		abs, err := filepath.Abs(h)
		if err != nil {
			abs = filepath.Clean(h)
		}
		key = strings.ToLower(filepath.Clean(abs))
	}
	sum := sha256.Sum256([]byte(key))
	return `Local\agent-onboard-gui-` + hex.EncodeToString(sum[:8])
}

func acquireGUIInstanceLock(appHome string) (release func(), alreadyRunning bool, err error) {
	namePtr, err := windows.UTF16PtrFromString(guiMutexName(appHome))
	if err != nil {
		return nil, false, err
	}
	h, createErr := windows.CreateMutex(nil, false, namePtr)
	runtime.KeepAlive(namePtr)
	if errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, true, nil
	}
	if createErr != nil {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, false, createErr
	}
	return sync.OnceFunc(func() {
		_ = windows.CloseHandle(h)
	}), false, nil
}

func activateExistingGUIWindow() {
	classPtr, err := windows.UTF16PtrFromString(nativeWindowClass)
	if err == nil {
		defer runtime.KeepAlive(classPtr)
		for attempt := 0; attempt < 3; attempt++ {
			hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
			if hwnd != 0 {
				if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
					_, _, _ = procShowWindow.Call(hwnd, swRestore)
				} else {
					_, _, _ = procShowWindow.Call(hwnd, swShow)
				}
				_, _, _ = procSetForegroundWindow.Call(hwnd)
				return
			}
			if attempt < 2 {
				time.Sleep(150 * time.Millisecond)
			}
		}
	}

	msg := i18n.T(
		"agent-onboard 图形工作台已在运行，请切换到已打开的窗口。",
		"agent-onboard workbench is already running; please switch to the open window.",
	)
	msgPtr, err1 := windows.UTF16PtrFromString(msg)
	titlePtr, err2 := windows.UTF16PtrFromString(nativeWindowTitle)
	if err1 == nil && err2 == nil {
		_, _, _ = procMessageBoxW.Call(
			0,
			uintptr(unsafe.Pointer(msgPtr)),
			uintptr(unsafe.Pointer(titlePtr)),
			mbOK|mbIconInformation|mbSetForeground|mbTopMost,
		)
		runtime.KeepAlive(msgPtr)
		runtime.KeepAlive(titlePtr)
	}
}
