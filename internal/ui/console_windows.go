//go:build windows

package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sync"
	"unsafe"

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
	procGetConsoleWindow   = kernel32.NewProc("GetConsoleWindow")
	procShowWindow         = user32.NewProc("ShowWindow")

	consoleHooksMu       sync.RWMutex
	getStdInputHandleFn  = defaultGetStdInputHandle
	getStdOutputHandleFn = defaultGetStdOutputHandle
	getStdErrorHandleFn  = defaultGetStdErrorHandle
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

func defaultGetStdInputHandle() (windows.Handle, error) {
	return windows.GetStdHandle(windows.STD_INPUT_HANDLE)
}

func defaultGetStdOutputHandle() (windows.Handle, error) {
	return windows.GetStdHandle(windows.STD_OUTPUT_HANDLE)
}

func defaultGetStdErrorHandle() (windows.Handle, error) {
	return windows.GetStdHandle(windows.STD_ERROR_HANDLE)
}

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

func callGetStdInputHandle() (windows.Handle, error) {
	consoleHooksMu.RLock()
	fn := getStdInputHandleFn
	consoleHooksMu.RUnlock()
	return fn()
}

func callGetStdOutputHandle() (windows.Handle, error) {
	consoleHooksMu.RLock()
	fn := getStdOutputHandleFn
	consoleHooksMu.RUnlock()
	return fn()
}

func callGetStdErrorHandle() (windows.Handle, error) {
	consoleHooksMu.RLock()
	fn := getStdErrorHandleFn
	consoleHooksMu.RUnlock()
	return fn()
}

func callGetConsoleMode(h windows.Handle, mode *uint32) error {
	consoleHooksMu.RLock()
	fn := getConsoleModeFn
	consoleHooksMu.RUnlock()
	return fn(h, mode)
}

func callSetConsoleMode(h windows.Handle, mode uint32) error {
	consoleHooksMu.RLock()
	fn := setConsoleModeFn
	consoleHooksMu.RUnlock()
	return fn(h, mode)
}

func callGetConsoleOutputCP() (uint32, bool) {
	consoleHooksMu.RLock()
	fn := getConsoleOutputCPFn
	consoleHooksMu.RUnlock()
	return fn()
}

func callSetConsoleOutputCP(cp uint32) bool {
	consoleHooksMu.RLock()
	fn := setConsoleOutputCPFn
	consoleHooksMu.RUnlock()
	return fn(cp)
}

// stubConsoleHooksForTest replaces Win32 console mode and output code page syscalls
// with an isolated in-memory state machine so unit tests never mutate the host console.
func stubConsoleHooksForTest() func() {
	const (
		fakeHandle    = windows.Handle(0x7ace)
		fakeOutHandle = windows.Handle(0x7acf)
		fakeErrHandle = windows.Handle(0x7ad0)
	)
	var (
		stateMu    sync.Mutex
		curMode    = uint32(windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_ECHO_INPUT | windows.ENABLE_QUICK_EDIT_MODE | windows.ENABLE_EXTENDED_FLAGS)
		curOutMode = uint32(windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_WRAP_AT_EOL_OUTPUT)
		curErrMode = uint32(windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_WRAP_AT_EOL_OUTPUT)
		curCP      = uint32(936)
	)

	quickEditMu.Lock()
	quickEditDisabledActive = false
	quickEditOrigEnabled = false
	quickEditDisableDepth = 0
	quickEditTempDepth = 0
	quickEditHandle = 0
	quickEditMu.Unlock()

	consoleHooksMu.Lock()
	origGetHandle := getStdInputHandleFn
	origGetOutHandle := getStdOutputHandleFn
	origGetErrHandle := getStdErrorHandleFn
	origGetMode := getConsoleModeFn
	origSetMode := setConsoleModeFn
	origGetCP := getConsoleOutputCPFn
	origSetCP := setConsoleOutputCPFn

	getStdInputHandleFn = func() (windows.Handle, error) {
		return fakeHandle, nil
	}
	getStdOutputHandleFn = func() (windows.Handle, error) {
		return fakeOutHandle, nil
	}
	getStdErrorHandleFn = func() (windows.Handle, error) {
		return fakeErrHandle, nil
	}
	getConsoleModeFn = func(h windows.Handle, mode *uint32) error {
		stateMu.Lock()
		defer stateMu.Unlock()
		switch h {
		case fakeHandle:
			*mode = curMode
		case fakeOutHandle:
			*mode = curOutMode
		case fakeErrHandle:
			*mode = curErrMode
		default:
			return windows.ERROR_INVALID_HANDLE
		}
		return nil
	}
	setConsoleModeFn = func(h windows.Handle, mode uint32) error {
		stateMu.Lock()
		defer stateMu.Unlock()
		switch h {
		case fakeHandle:
			curMode = mode
		case fakeOutHandle:
			curOutMode = mode
		case fakeErrHandle:
			curErrMode = mode
		default:
			return windows.ERROR_INVALID_HANDLE
		}
		return nil
	}
	getConsoleOutputCPFn = func() (uint32, bool) {
		stateMu.Lock()
		defer stateMu.Unlock()
		return curCP, true
	}
	setConsoleOutputCPFn = func(cp uint32) bool {
		stateMu.Lock()
		curCP = cp
		stateMu.Unlock()
		return true
	}
	consoleHooksMu.Unlock()

	return func() {
		quickEditMu.Lock()
		quickEditDisabledActive = false
		quickEditOrigEnabled = false
		quickEditTempDepth = 0
		quickEditHandle = 0
		quickEditMu.Unlock()

		consoleHooksMu.Lock()
		getStdInputHandleFn = origGetHandle
		getStdOutputHandleFn = origGetOutHandle
		getStdErrorHandleFn = origGetErrHandle
		getConsoleModeFn = origGetMode
		setConsoleModeFn = origSetMode
		getConsoleOutputCPFn = origGetCP
		setConsoleOutputCPFn = origSetCP
		consoleHooksMu.Unlock()
	}
}

func computeDisableQuickEditMode(orig uint32) (newMode uint32, shouldChange bool) {
	if (orig & windows.ENABLE_QUICK_EDIT_MODE) == 0 {
		return orig, false
	}
	return (orig &^ windows.ENABLE_QUICK_EDIT_MODE) | windows.ENABLE_EXTENDED_FLAGS, true
}

func computeRestoreQuickEditMode(orig uint32) uint32 {
	return orig | windows.ENABLE_EXTENDED_FLAGS
}

// DisableQuickEdit turns off Windows console QuickEdit mode so an accidental
// mouse click inside the terminal window does not freeze ongoing downloads or
// npm installs. The returned function restores the original console mode
// (including stdin echo if interrupted during password input).
func DisableQuickEdit() func() {
	h, err := callGetStdInputHandle()
	if err != nil || h == 0 || h == windows.InvalidHandle {
		return func() {}
	}
	quickEditMu.Lock()
	if quickEditDisabledActive && quickEditHandle == h {
		quickEditDisableDepth++
		quickEditMu.Unlock()
		var nestedOnce sync.Once
		return func() {
			nestedOnce.Do(func() {
				quickEditMu.Lock()
				if quickEditDisableDepth > 0 {
					quickEditDisableDepth--
				}
				quickEditMu.Unlock()
			})
		}
	}
	quickEditMu.Unlock()

	var origMode uint32
	if err := callGetConsoleMode(h, &origMode); err != nil {
		return func() {}
	}
	newMode, shouldChange := computeDisableQuickEditMode(origMode)
	if !shouldChange {
		// QuickEdit is already off: skip SetConsoleMode now, but retain origMode so
		// forced exit during ReadPassword still restores echo and input flags.
		var once sync.Once
		return func() {
			once.Do(func() {
				var curMode uint32
				if err := callGetConsoleMode(h, &curMode); err == nil && curMode != origMode {
					_ = callSetConsoleMode(h, computeRestoreQuickEditMode(origMode))
				}
			})
		}
	}
	if err := callSetConsoleMode(h, newMode); err != nil {
		return func() {}
	}

	quickEditMu.Lock()
	quickEditDisabledActive = true
	quickEditOrigEnabled = true
	quickEditDisableDepth = 1
	quickEditTempDepth = 0
	quickEditHandle = h
	quickEditMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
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
			_ = callSetConsoleMode(h, computeRestoreQuickEditMode(origMode))
		})
	}
}

// TemporarilyRestoreQuickEdit re-enables Windows console QuickEdit mode while
// waiting for interactive user input (such as pasting a BaseURL or API Key in
// classic conhost) when DisableQuickEdit cleared an originally-enabled setting.
// The returned function immediately disables QuickEdit again.
func TemporarilyRestoreQuickEdit() func() {
	quickEditMu.Lock()
	if !quickEditDisabledActive || !quickEditOrigEnabled || quickEditHandle == 0 || quickEditHandle == windows.InvalidHandle {
		quickEditMu.Unlock()
		return func() {}
	}
	h := quickEditHandle
	if quickEditTempDepth == 0 {
		var curMode uint32
		if err := callGetConsoleMode(h, &curMode); err != nil {
			quickEditMu.Unlock()
			return func() {}
		}
		restoredMode := curMode | windows.ENABLE_QUICK_EDIT_MODE | windows.ENABLE_EXTENDED_FLAGS
		if err := callSetConsoleMode(h, restoredMode); err != nil {
			quickEditMu.Unlock()
			return func() {}
		}
	}
	quickEditTempDepth++
	quickEditMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			quickEditMu.Lock()
			defer quickEditMu.Unlock()
			if quickEditTempDepth > 0 {
				quickEditTempDepth--
			}
			if quickEditTempDepth == 0 && quickEditDisabledActive && quickEditHandle == h {
				var curMode uint32
				if err := callGetConsoleMode(h, &curMode); err == nil {
					disabledMode := (curMode &^ windows.ENABLE_QUICK_EDIT_MODE) | windows.ENABLE_EXTENDED_FLAGS
					_ = callSetConsoleMode(h, disabledMode)
				}
			}
		})
	}
}

// EnableUTF8Console switches the Windows console output code page to UTF-8
// (65001) so Chinese output renders cleanly on legacy conhost sessions.
// The returned function restores the original output code page on exit.
func EnableUTF8Console() func() {
	origCP, ok := callGetConsoleOutputCP()
	if !ok || origCP == 0 || origCP == utf8CodePage {
		return func() {}
	}
	if !callSetConsoleOutputCP(utf8CodePage) {
		return func() {}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = callSetConsoleOutputCP(origCP)
		})
	}
}

// EnableVirtualTerminal enables ANSI SGR color & cursor processing
// (ENABLE_VIRTUAL_TERMINAL_PROCESSING) on stdout and stderr handles in Windows
// conhost / PowerShell 5.1 / Windows Terminal, restoring the original modes on exit.
func EnableVirtualTerminal() func() {
	type savedHandle struct {
		h    windows.Handle
		mode uint32
	}
	var saved []savedHandle
	enableOne := func(getFn func() (windows.Handle, error)) {
		h, err := getFn()
		if err != nil || h == 0 || h == windows.InvalidHandle {
			return
		}
		var mode uint32
		if err := callGetConsoleMode(h, &mode); err != nil {
			return
		}
		if (mode & windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) != 0 {
			return
		}
		if err := callSetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING); err != nil {
			return
		}
		saved = append(saved, savedHandle{h: h, mode: mode})
	}
	enableOne(callGetStdOutputHandle)
	enableOne(callGetStdErrorHandle)
	if len(saved) == 0 {
		return func() {}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for _, s := range saved {
				_ = callSetConsoleMode(s.h, s.mode)
			}
		})
	}
}

// HideConsoleWindow hides the dedicated console window created when double-clicking
// the executable on classic Windows conhost so the user only sees the lightweight GUI.
func HideConsoleWindow() bool {
	if procGetConsoleWindow.Find() != nil || procShowWindow.Find() != nil {
		return false
	}
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return false
	}
	const swHide = 0
	procShowWindow.Call(hwnd, swHide)
	return true
}

// ShouldPauseOnExit detects whether the executable was launched in its own
// dedicated console window (for example, double-clicked in Windows Explorer on
// classic conhost or Windows 11 default Windows Terminal).
func ShouldPauseOnExit() bool {
	if os.Getenv("AGENT_ONBOARD_NO_PAUSE") == "1" {
		return false
	}
	stdinTTY := term.IsTerminal(int(os.Stdin.Fd()))
	stdoutTTY := term.IsTerminal(int(os.Stdout.Fd()))
	if !stdinTTY || !stdoutTTY {
		return false
	}
	if procGetConsoleProcList.Find() != nil {
		return false
	}
	var pids [4]uint32
	count, _, _ := procGetConsoleProcList.Call(
		uintptr(unsafe.Pointer(&pids[0])),
		uintptr(len(pids)),
	)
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
	var foundSelf bool
	exeByPID := make(map[uint32]string)
	for {
		exeByPID[entry.ProcessID] = windows.UTF16ToString(entry.ExeFile[:])
		if entry.ProcessID == pid {
			parentPID = entry.ParentProcessID
			foundSelf = true
		}
		if err := windows.Process32Next(snap, &entry); err != nil {
			break
		}
	}
	if !foundSelf || parentPID == 0 {
		return ""
	}
	return exeByPID[parentPID]
}

// PauseBeforeExit keeps a double-clicked console open so novices can read the output.
func PauseBeforeExit(in io.Reader, out io.Writer) {
	if in == nil || out == nil {
		return
	}
	if !ShouldPauseOnExit() {
		return
	}
	defer TemporarilyRestoreQuickEdit()()
	fmt.Fprint(out, "\n按回车键退出...")
	_, _ = bufio.NewReader(in).ReadString('\n')
}
