//go:build !darwin

package install

import (
	"context"
	"errors"
	"os"
	"runtime"
)

func extractMacAppArchive(context.Context, string, string) error {
	return errors.New("macOS .app extraction is only supported on macOS")
}

func verifyMacAppCodeSignature(context.Context, string, string, string) error {
	return errors.New("macOS code signature verification is only supported on macOS")
}

func dirHasWriteExec(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	return runtime.GOOS == "windows" || info.Mode().Perm()&0o300 == 0o300
}
