//go:build windows

package gui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// LaunchAppWindow opens targetURL in a standalone Microsoft Edge app window (--app=...)
// with an isolated temporary profile that is automatically reaped and deleted when Edge exits.
func LaunchAppWindow(targetURL string) (func(), error) {
	_, cleanup, err := launchAppWindowWithProfile(targetURL)
	return cleanup, err
}

func launchAppWindowWithProfile(targetURL string) (string, func(), error) {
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
				return tmpProfile, func() { removeDirBestEffort(tmpProfile) }, nil
			}
			removeDirBestEffort(tmpProfile)
		}
	}

	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	if err := cmd.Start(); err != nil {
		return "", nil, fmt.Errorf("无法打开浏览器窗口（%w），请手动访问：%s", err, targetURL)
	}
	go func() { _ = cmd.Wait() }()
	return "", func() {}, nil
}

func spawnRestartedGUIWorker(exePath, addr, token, profileDir string) error {
	extraEnv := []string{
		"AGENT_ONBOARD_GUI_WORKER=1",
		envGUIAddr + "=" + addr,
		envGUIToken + "=" + token,
		envGUIReattach + "=1",
	}
	if strings.TrimSpace(profileDir) != "" {
		extraEnv = append(extraEnv, envGUIProfileDir+"="+profileDir)
	}
	cmd := exec.Command(exePath, "gui")
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

func sweepStaleGUIProfiles(tempDir string, maxAge time.Duration) {
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "agent-onboard-gui-") && name != "agent-onboard-wv2" {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(tempDir, name))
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
