//go:build windows

package gui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dingjiai/agent-onboard/internal/fsutil"
	"github.com/dingjiai/agent-onboard/internal/i18n"
	"golang.org/x/sys/windows"
)

// LaunchAppWindow opens targetURL in a standalone Edge/Chrome app window (--app=...)
// with an isolated temporary profile that is automatically reaped and deleted when it exits.
func LaunchAppWindow(targetURL string) (func(), error) {
	sweepStaleGUIProfiles(os.TempDir(), 24*time.Hour)
	if browserPath := findChromiumAppBrowser(); browserPath != "" {
		if tmpProfile, err := os.MkdirTemp("", "agent-onboard-gui-*"); err == nil {
			args := []string{
				"--app=" + targetURL,
				"--window-size=510,628",
				"--new-window",
				"--no-first-run",
				"--no-default-browser-check",
				"--user-data-dir=" + tmpProfile,
			}
			cmd := exec.Command(browserPath, args...)
			if startErr := cmd.Start(); startErr == nil {
				go func() {
					_ = cmd.Wait()
					_ = fsutil.RemoveAllWithRetry(tmpProfile)
				}()
				return func() {
					ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
					defer cancel()
					_ = fsutil.RemoveAllWithRetryContext(ctx, tmpProfile)
				}, nil
			}
			_ = fsutil.RemoveAllWithRetry(tmpProfile)
		}
	}

	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf(i18n.T("无法打开浏览器窗口（%w），请改用命令行模式：agent-onboard --cli", "failed to open browser window (%w); use CLI mode instead: agent-onboard --cli"), err)
	}
	go func() { _ = cmd.Wait() }()
	return func() {}, nil
}

func spawnRestartedGUIWorker(exePath string, x, y int, hasPos bool) error {
	extraEnv := []string{
		"AGENT_ONBOARD_GUI_WORKER=1",
	}
	if hasPos {
		extraEnv = append(extraEnv, fmt.Sprintf("%s=%d,%d", envGUIPos, x, y))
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
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "agent-onboard-gui-") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(tempDir, e.Name()))
		}
	}
}

func findChromiumAppBrowser() string {
	if p := findMicrosoftEdge(); p != "" {
		return p
	}
	for _, envName := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
		if base := strings.TrimSpace(os.Getenv(envName)); base != "" {
			p := filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe")
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	if p, err := exec.LookPath("chrome.exe"); err == nil {
		return p
	}
	return ""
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
