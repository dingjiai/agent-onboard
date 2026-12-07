package ui

import "strings"

// shouldPauseForConsole decides whether the current Windows console window was
// launched by double-clicking the executable (and would otherwise vanish on
// exit) based on the attached console process count and parent executable name.
func shouldPauseForConsole(procCount uint32, parentExe string) bool {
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
