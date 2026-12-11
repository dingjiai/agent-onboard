//go:build windows

package launch

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// applyHiddenWindowAttr ensures background helper commands (such as `codex app-server daemon stop`)
// never flash a console window on Windows, even outside AGENT_ONBOARD_GUI_WORKER=1.
func applyHiddenWindowAttr(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
