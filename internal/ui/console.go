package ui

import "strings"

// shouldPauseForConsole decides whether the current Windows console window was
// launched by double-clicking the executable (in Windows Explorer or a GUI
// archive manager preview window, which on Windows 11 default Windows Terminal
// attaches OpenConsole.exe + agent-onboard.exe with procCount == 2) and would
// otherwise vanish on exit before the user can read the output (DU-P1-5).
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
	return isDoubleClickGuiLauncher(name)
}

func isDoubleClickGuiLauncher(exeBase string) bool {
	switch strings.ToLower(strings.TrimSpace(exeBase)) {
	case "explorer.exe",
		"7zfm.exe",
		"nanazip.exe",
		"nanazip.modern.exe",
		"nanazip.classic.exe",
		"winrar.exe",
		"bandizip.exe",
		"bdzip.exe",
		"360zip.exe",
		"peazip.exe",
		"winzip32.exe",
		"winzip64.exe",
		"haozip.exe":
		return true
	default:
		return false
	}
}
