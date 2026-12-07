//go:build windows

package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleProcList = kernel32.NewProc("GetConsoleProcessList")
)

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
