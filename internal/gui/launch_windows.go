//go:build windows

package gui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// LaunchAppWindow opens targetURL in a standalone borderless Microsoft Edge
// app window (--app=...) using an isolated temporary profile so window size and
// lifecycle stay completely independent of the user's normal Edge browser.
// If Edge is not installed, it falls back cleanly to the system default browser.
func LaunchAppWindow(targetURL string) (func(), error) {
	if edgePath := findMicrosoftEdge(); edgePath != "" {
		tmpProfile, err := os.MkdirTemp("", "agent-onboard-gui-*")
		if err == nil {
			args := []string{
				"--app=" + targetURL,
				"--window-size=880,680",
				"--new-window",
				"--no-first-run",
				"--no-default-browser-check",
				"--user-data-dir=" + tmpProfile,
			}
			cmd := exec.Command(edgePath, args...)
			if startErr := cmd.Start(); startErr == nil {
				return func() {
					removeDirBestEffort(tmpProfile)
				}, nil
			}
			removeDirBestEffort(tmpProfile)
		}
	}

	// Fallback: open in system default browser via rundll32.
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("无法打开浏览器窗口（%w），请手动访问：%s", err, targetURL)
	}
	return func() {}, nil
}

func findMicrosoftEdge() string {
	candidates := []string{}
	for _, envName := range []string{"ProgramFiles(x86)", "ProgramFiles", "LocalAppData"} {
		if base := strings.TrimSpace(os.Getenv(envName)); base != "" {
			candidates = append(candidates, filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"))
		}
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("msedge.exe"); err == nil {
		return p
	}
	return ""
}
