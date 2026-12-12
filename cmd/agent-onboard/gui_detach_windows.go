//go:build windows

package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dingjiai/agent-onboard/internal/detect"
	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/gui"
	"golang.org/x/sys/windows"
)

const zipRunPrefix = "agent-onboard-ziprun-"

func runGUIWorkbench(ctx context.Context, eng *engine.Engine) error {
	return gui.Run(ctx, gui.Options{Engine: eng})
}

// detachGUIWorker relaunches the current executable as a console-less background
// GUI worker (CREATE_NO_WINDOW) so the parent launcher can exit 0 immediately,
// closing any double-clicked Windows Terminal / conhost window or returning the
// shell prompt right away.
func detachGUIWorker() (bool, error) {
	if os.Getenv(envGUIWorker) == "1" {
		return false, nil
	}
	exePath, err := os.Executable()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return false, err
	}

	sweepStaleZipRunCopies(os.TempDir(), 24*time.Hour)

	launchExe := exePath
	extraEnv := []string{envGUIWorker + "=1"}

	if zp := detect.DetectZipPreviewLaunch(exePath, detect.DefaultTempRoots()...); zp.Detected {
		tmpCopy, copyErr := copyExeToTempZipRun(exePath)
		if copyErr != nil {
			return false, copyErr
		}
		launchExe = tmpCopy
		extraEnv = append(extraEnv, detect.EnvOrigExe+"="+exePath)
	}

	cmd := exec.Command(launchExe, "gui")
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	if err := cmd.Start(); err != nil {
		if launchExe != exePath {
			_ = os.Remove(launchExe)
		}
		return false, err
	}
	_ = cmd.Process.Release()
	return true, nil
}

func copyExeToTempZipRun(srcPath string) (string, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer src.Close()

	dst, err := os.CreateTemp(os.TempDir(), zipRunPrefix+"*.exe")
	if err != nil {
		return "", err
	}
	dstPath := dst.Name()
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return "", err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return "", err
	}
	return dstPath, nil
}

func sweepStaleZipRunCopies(tempDir string, maxAge time.Duration) {
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), zipRunPrefix) || !strings.HasSuffix(strings.ToLower(e.Name()), ".exe") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(tempDir, e.Name()))
		}
	}
}

// cleanupStaleOldBinary removes a leftover <currentExe>.old backup created by a
// previous Windows self-update once the new binary is running.
func cleanupStaleOldBinary() {
	exePath, err := os.Executable()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return
	}
	oldPath := exePath + ".old"
	if info, err := os.Stat(oldPath); err == nil && info.Mode().IsRegular() {
		_ = os.Remove(oldPath)
	}
}
