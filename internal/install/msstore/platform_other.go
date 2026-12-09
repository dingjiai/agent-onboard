//go:build !windows

package msstore

import (
	"errors"
	"os/exec"
)

func defaultLookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func defaultOpenStoreURI(_ string) error {
	return errors.New("Microsoft Store 仅支持 Windows")
}
