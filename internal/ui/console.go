package ui

import "strings"

// shouldPauseForConsole decides whether the current Windows console window was
// launched by double-clicking the executable (and would otherwise vanish on
// exit) based on the attached console process count, parent executable name,
// and whether both stdin and stdout are attached to an interactive terminal.
func shouldPauseForConsole(procCount uint32, parentExe string, stdinTTY, stdoutTTY bool) bool {
	if !stdinTTY || !stdoutTTY {
		return false
	}
	if procCount == 0 {
		return false
	}
	if procCount == 1 {
		return true
	}
	name := strings.TrimSpace(parentExe)
	if name == "" {
		return false
	}
	if idx := strings.LastIndexAny(name, `\/`); idx >= 0 {
		name = name[idx+1:]
	}
	return strings.EqualFold(name, "explorer.exe")
}
