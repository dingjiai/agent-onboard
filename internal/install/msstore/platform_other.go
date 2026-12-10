//go:build !windows

package msstore

import (
	"errors"
	"os/exec"

	"github.com/dingjiai/agent-onboard/internal/i18n"
)

func defaultLookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func defaultOpenStoreURI(_ string) error {
	return errors.New(i18n.T("Microsoft Store 仅支持 Windows", "Microsoft Store is only supported on Windows"))
}
