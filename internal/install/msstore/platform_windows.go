//go:build windows

package msstore

import (
	"context"
	"os/exec"

	"github.com/dingjiai/agent-onboard/internal/install"
	"golang.org/x/sys/windows"
)

func defaultLookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func defaultIsElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func defaultRunElevatedWait(ctx context.Context, exePath string, args []string) (uint32, error) {
	return install.RunElevatedWait(ctx, exePath, args)
}
