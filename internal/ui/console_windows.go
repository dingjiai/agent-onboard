//go:build windows

package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleProcList = kernel32.NewProc("GetConsoleProcessList")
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
	return func() {
		_ = windows.SetConsoleMode(h, origMode)
	}
}

// ShouldPauseOnExit detects whether the executable was launched in its own
// dedicated console window (for example, double-clicked in Windows Explorer).
func ShouldPauseOnExit() bool {
	if os.Getenv("AGENT_ONBOARD_NO_PAUSE") == "1" {
		return false
	}
	var pids [4]uint32
	count, _, _ := procGetConsoleProcList.Call(
		uintptr(unsafe.Pointer(&pids[0])),
		uintptr(len(pids)),
	)
	return count == 1
}

// PauseBeforeExit keeps a double-clicked console open so novices can read the output.
func PauseBeforeExit(in io.Reader, out io.Writer) {
	if !ShouldPauseOnExit() {
		return
	}
	fmt.Fprint(out, "\n按回车键退出...")
	_, _ = bufio.NewReader(in).ReadString('\n')
}
