//go:build windows

package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sync"
	"unsafe"

	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

const utf8CodePage = 65001

var (
	kernel32               = windows.NewLazySystemDLL("kernel32.dll")
	user32                 = windows.NewLazySystemDLL("user32.dll")
	procGetConsoleProcList = kernel32.NewProc("GetConsoleProcessList")
	procGetConsoleOutputCP = kernel32.NewProc("GetConsoleOutputCP")
	procSetConsoleOutputCP = kernel32.NewProc("SetConsoleOutputCP")
	procMessageBoxW        = user32.NewProc("MessageBoxW")

	getStdInputHandleFn  = func() (windows.Handle, error) { return windows.GetStdHandle(windows.STD_INPUT_HANDLE) }
	getStdOutputHandleFn = func() (windows.Handle, error) { return windows.GetStdHandle(windows.STD_OUTPUT_HANDLE) }
	getStdErrorHandleFn  = func() (windows.Handle, error) { return windows.GetStdHandle(windows.STD_ERROR_HANDLE) }
	getConsoleModeFn     = windows.GetConsoleMode
	setConsoleModeFn     = windows.SetConsoleMode
	getConsoleOutputCPFn = defaultGetConsoleOutputCP
	setConsoleOutputCPFn = defaultSetConsoleOutputCP

	quickEditMu             sync.Mutex
	quickEditDisabledActive bool
	quickEditOrigEnabled    bool
	quickEditDisableDepth   int
	quickEditTempDepth      int
	quickEditHandle         windows.Handle
)

func defaultGetConsoleOutputCP() (uint32, bool) {
	if procGetConsoleOutputCP.Find() != nil || procSetConsoleOutputCP.Find() != nil {
		return 0, false
	}
	cp, _, _ := procGetConsoleOutputCP.Call()
	return uint32(cp), cp != 0
}

func defaultSetConsoleOutputCP(cp uint32) bool {
	if procSetConsoleOutputCP.Find() != nil {
		return false
	}
	ok, _, _ := procSetConsoleOutputCP.Call(uintptr(cp))
	return ok != 0
}

func computeDisableQuickEditMode(orig uint32) (uint32, bool) {
	if (orig & windows.ENABLE_QUICK_EDIT_MODE) == 0 {
		return orig, false
	}
	return (orig &^ windows.ENABLE_QUICK_EDIT_MODE) | windows.ENABLE_EXTENDED_FLAGS, true
}

func computeRestoreQuickEditMode(orig uint32) uint32 {
	return orig | windows.ENABLE_EXTENDED_FLAGS
}

// DisableQuickEdit turns off Windows console QuickEdit mode so an accidental
// mouse click does not freeze downloads or npm installs.
func DisableQuickEdit() func() {
	h, err := getStdInputHandleFn()
	if err != nil || h == 0 || h == windows.InvalidHandle {
		return func() {}
	}
	quickEditMu.Lock()
	if quickEditDisabledActive && quickEditHandle == h {
		quickEditDisableDepth++
		quickEditMu.Unlock()
		return sync.OnceFunc(func() {
			quickEditMu.Lock()
			if quickEditDisableDepth > 0 {
				quickEditDisableDepth--
			}
			quickEditMu.Unlock()
		})
	}
	quickEditMu.Unlock()

	var origMode uint32
	if err := getConsoleModeFn(h, &origMode); err != nil {
		return func() {}
	}
	newMode, shouldChange := computeDisableQuickEditMode(origMode)
	if !shouldChange {
		return sync.OnceFunc(func() {
			var curMode uint32
			if err := getConsoleModeFn(h, &curMode); err == nil && curMode != origMode {
				_ = setConsoleModeFn(h, computeRestoreQuickEditMode(origMode))
			}
		})
	}
	if err := setConsoleModeFn(h, newMode); err != nil {
		return func() {}
	}

	quickEditMu.Lock()
	quickEditDisabledActive = true
	quickEditOrigEnabled = true
	quickEditDisableDepth = 1
	quickEditTempDepth = 0
	quickEditHandle = h
	quickEditMu.Unlock()

	return sync.OnceFunc(func() {
		quickEditMu.Lock()
		if quickEditDisableDepth > 1 {
			quickEditDisableDepth--
			quickEditMu.Unlock()
			return
		}
		quickEditDisabledActive = false
		quickEditOrigEnabled = false
		quickEditDisableDepth = 0
		quickEditTempDepth = 0
		quickEditHandle = 0
		quickEditMu.Unlock()
		_ = setConsoleModeFn(h, computeRestoreQuickEditMode(origMode))
	})
}

// TemporarilyRestoreQuickEdit re-enables QuickEdit while waiting for interactive user input.
func TemporarilyRestoreQuickEdit() func() {
	quickEditMu.Lock()
	if !quickEditDisabledActive || !quickEditOrigEnabled || quickEditHandle == 0 || quickEditHandle == windows.InvalidHandle {
		quickEditMu.Unlock()
		return func() {}
	}
	h := quickEditHandle
	if quickEditTempDepth == 0 {
		var curMode uint32
		if err := getConsoleModeFn(h, &curMode); err != nil {
			quickEditMu.Unlock()
			return func() {}
		}
		if err := setConsoleModeFn(h, curMode|windows.ENABLE_QUICK_EDIT_MODE|windows.ENABLE_EXTENDED_FLAGS); err != nil {
			quickEditMu.Unlock()
			return func() {}
		}
	}
	quickEditTempDepth++
	quickEditMu.Unlock()

	return sync.OnceFunc(func() {
		quickEditMu.Lock()
		defer quickEditMu.Unlock()
		if quickEditTempDepth > 0 {
			quickEditTempDepth--
		}
		if quickEditTempDepth == 0 && quickEditDisabledActive && quickEditHandle == h {
			var curMode uint32
			if err := getConsoleModeFn(h, &curMode); err == nil {
				_ = setConsoleModeFn(h, (curMode&^windows.ENABLE_QUICK_EDIT_MODE)|windows.ENABLE_EXTENDED_FLAGS)
			}
		}
	})
}

// EnableUTF8Console switches the Windows console output code page to UTF-8 (65001).
func EnableUTF8Console() func() {
	origCP, ok := getConsoleOutputCPFn()
	if !ok || origCP == 0 || origCP == utf8CodePage || !setConsoleOutputCPFn(utf8CodePage) {
		return func() {}
	}
	return sync.OnceFunc(func() { _ = setConsoleOutputCPFn(origCP) })
}

// EnableVirtualTerminal enables ANSI SGR processing on stdout and stderr handles.
func EnableVirtualTerminal() func() {
	type savedHandle struct {
		h    windows.Handle
		mode uint32
	}
	var saved []savedHandle
	for _, getFn := range []func() (windows.Handle, error){getStdOutputHandleFn, getStdErrorHandleFn} {
		h, err := getFn()
		if err != nil || h == 0 || h == windows.InvalidHandle {
			continue
		}
		var mode uint32
		if err := getConsoleModeFn(h, &mode); err != nil || (mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) != 0 {
			continue
		}
		if setConsoleModeFn(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil {
			saved = append(saved, savedHandle{h: h, mode: mode})
		}
	}
	if len(saved) == 0 {
		return func() {}
	}
	return sync.OnceFunc(func() {
		for _, s := range saved {
			_ = setConsoleModeFn(s.h, s.mode)
		}
	})
}

func isOutputVTEnabled() bool {
	h, err := getStdOutputHandleFn()
	if err != nil || h == 0 || h == windows.InvalidHandle {
		return false
	}
	var mode uint32
	if err := getConsoleModeFn(h, &mode); err != nil {
		return false
	}
	return (mode & windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) != 0
}

// ShowErrorMessageBox displays a native Windows modal error dialog (MB_OK | MB_ICONERROR).
// Used by the console-less GUI worker when startup fails before the browser window opens.
func ShowErrorMessageBox(title, message string) {
	if procMessageBoxW.Find() != nil {
		return
	}
	titlePtr, err1 := windows.UTF16PtrFromString(title)
	msgPtr, err2 := windows.UTF16PtrFromString(message)
	if err1 != nil || err2 != nil {
		return
	}
	const mbOKIconError = 0x00000010 // MB_OK | MB_ICONERROR
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(msgPtr)), uintptr(unsafe.Pointer(titlePtr)), mbOKIconError)
}

// ShouldPauseOnExit detects whether the executable was launched in its own dedicated console window.
func ShouldPauseOnExit() bool {
	if os.Getenv("AGENT_ONBOARD_NO_PAUSE") == "1" {
		return false
	}
	stdinTTY := term.IsTerminal(int(os.Stdin.Fd()))
	stdoutTTY := term.IsTerminal(int(os.Stdout.Fd()))
	if !stdinTTY || !stdoutTTY || procGetConsoleProcList.Find() != nil {
		return false
	}
	var pids [4]uint32
	count, _, _ := procGetConsoleProcList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	procCount := uint32(count)
	if procCount <= 1 {
		return shouldPauseForConsole(procCount, "", stdinTTY, stdoutTTY)
	}
	return shouldPauseForConsole(procCount, parentProcessExeName(uint32(os.Getpid())), stdinTTY, stdoutTTY)
}

func parentProcessExeName(pid uint32) string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		return ""
	}
	var parentPID uint32
	exeByPID := make(map[uint32]string)
	for {
		exeByPID[entry.ProcessID] = windows.UTF16ToString(entry.ExeFile[:])
		if entry.ProcessID == pid {
			parentPID = entry.ParentProcessID
		}
		if windows.Process32Next(snap, &entry) != nil {
			break
		}
	}
	if parentPID == 0 {
		return ""
	}
	return exeByPID[parentPID]
}

// PauseBeforeExit keeps a double-clicked console open so novices can read the output.
func PauseBeforeExit(in io.Reader, out io.Writer) {
	if in == nil || out == nil || !ShouldPauseOnExit() {
		return
	}
	fmt.Fprint(out, i18n.T("\n按回车键关闭窗口...", "\nPress Enter to close this window..."))
	_, _ = bufio.NewReader(in).ReadString('\n')
}
