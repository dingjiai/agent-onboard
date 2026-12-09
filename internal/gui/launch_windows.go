//go:build windows

package gui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// LaunchAppWindow opens targetURL in a standalone Microsoft Edge app window (--app=...)
// with an isolated temporary profile that is automatically reaped and deleted when Edge exits.
func LaunchAppWindow(targetURL string) (func(), error) {
	sweepStaleGUIProfiles(os.TempDir(), 24*time.Hour)
	if edgePath := findMicrosoftEdge(); edgePath != "" {
		if tmpProfile, err := os.MkdirTemp("", "agent-onboard-gui-*"); err == nil {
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
				go func() {
					_ = cmd.Wait()
					removeDirBestEffort(tmpProfile)
				}()
				return func() { removeDirBestEffort(tmpProfile) }, nil
			}
			removeDirBestEffort(tmpProfile)
		}
	}

	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("无法打开浏览器窗口（%w），请手动访问：%s", err, targetURL)
	}
	go func() { _ = cmd.Wait() }()
	return func() {}, nil
}

func sweepStaleGUIProfiles(tempDir string, maxAge time.Duration) {
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "agent-onboard-gui-") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(tempDir, e.Name()))
		}
	}
}

func findMicrosoftEdge() string {
	for _, envName := range []string{"ProgramFiles(x86)", "ProgramFiles", "LocalAppData"} {
		if base := strings.TrimSpace(os.Getenv(envName)); base != "" {
			p := filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe")
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	if p, err := exec.LookPath("msedge.exe"); err == nil {
		return p
	}
	return ""
}
