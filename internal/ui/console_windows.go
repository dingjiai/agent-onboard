//go:build windows

package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const utf8CodePage = 65001

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleProcList = kernel32.NewProc("GetConsoleProcessList")
	procGetConsoleOutputCP = kernel32.NewProc("GetConsoleOutputCP")
	procSetConsoleOutputCP = kernel32.NewProc("SetConsoleOutputCP")

	quickEditMu             sync.Mutex
	quickEditDisabledActive bool
	quickEditOrigEnabled    bool
	quickEditTempDepth      int
	quickEditHandle         windows.Handle
)

// DisableQuickEdit turns off Windows console QuickEdit mode so an accidental
// mouse click inside the terminal window does not freeze ongoing downloads or
// npm installs. The returned function restores the original console mode.
func DisableQuickEdit() func() {
	h, err := windows.GetStdHandle(windows.STD_INPUT_HANDLE)
	if err != nil || h == 0 || h == windows.InvalidHandle {
		return func() {}
	}
	var origMode uint32
	if err := windows.GetConsoleMode(h, &origMode); err != nil {
		return func() {}
	}
	newMode := (origMode &^ windows.ENABLE_QUICK_EDIT_MODE) | windows.ENABLE_EXTENDED_FLAGS
	if newMode == origMode {
		return func() {}
	}
	if err := windows.SetConsoleMode(h, newMode); err != nil {
		return func() {}
	}

	origEnabled := (origMode & windows.ENABLE_QUICK_EDIT_MODE) != 0
	quickEditMu.Lock()
	quickEditDisabledActive = true
	quickEditOrigEnabled = origEnabled
	quickEditTempDepth = 0
	quickEditHandle = h
	quickEditMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			quickEditMu.Lock()
			quickEditDisabledActive = false
			quickEditOrigEnabled = false
			quickEditTempDepth = 0
			quickEditHandle = 0
			quickEditMu.Unlock()
			_ = windows.SetConsoleMode(h, origMode)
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
		if err := windows.GetConsoleMode(h, &curMode); err != nil {
			quickEditMu.Unlock()
			return func() {}
		}
		restoredMode := curMode | windows.ENABLE_QUICK_EDIT_MODE | windows.ENABLE_EXTENDED_FLAGS
		if err := windows.SetConsoleMode(h, restoredMode); err != nil {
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
				if err := windows.GetConsoleMode(h, &curMode); err == nil {
					disabledMode := (curMode &^ windows.ENABLE_QUICK_EDIT_MODE) | windows.ENABLE_EXTENDED_FLAGS
					_ = windows.SetConsoleMode(h, disabledMode)
				}
			}
		})
	}
}

// EnableUTF8Console switches the Windows console output code page to UTF-8
// (65001) so Chinese output renders cleanly on legacy conhost sessions.
// The returned function restores the original output code page on exit.
func EnableUTF8Console() func() {
	if procGetConsoleOutputCP.Find() != nil || procSetConsoleOutputCP.Find() != nil {
		return func() {}
	}
	cp, _, _ := procGetConsoleOutputCP.Call()
	origCP := uint32(cp)
	if origCP == 0 || origCP == utf8CodePage {
		return func() {}
	}
	ok, _, _ := procSetConsoleOutputCP.Call(uintptr(utf8CodePage))
	if ok == 0 {
		return func() {}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_, _, _ = procSetConsoleOutputCP.Call(uintptr(origCP))
		})
	}
}

// ShouldPauseOnExit detects whether the executable was launched in its own
// dedicated console window (for example, double-clicked in Windows Explorer on
// classic conhost or Windows 11 default Windows Terminal).
func ShouldPauseOnExit() bool {
	if os.Getenv("AGENT_ONBOARD_NO_PAUSE") == "1" {
		return false
	}
	var pids [4]uint32
	count, _, _ := procGetConsoleProcList.Call(
		uintptr(unsafe.Pointer(&pids[0])),
		uintptr(len(pids)),
	)
	procCount := uint32(count)
	if procCount <= 1 {
		return shouldPauseForConsole(procCount, "")
	}
	return shouldPauseForConsole(procCount, parentProcessExeName(uint32(os.Getpid())))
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
	if !ShouldPauseOnExit() {
		return
	}
	fmt.Fprint(out, "\n按回车键退出...")
	_, _ = bufio.NewReader(in).ReadString('\n')
}
