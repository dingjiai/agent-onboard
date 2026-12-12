//go:build !windows

package install

import (
	"errors"
	"os"
	"runtime"
)

func DefaultUserPathStore() PathStore {
	return unixUserPathStore{ShellEnv: os.Getenv("SHELL"), GOOS: runtime.GOOS}
}

type unixMachinePathStore struct{}

func DefaultMachinePathStore() PathStore          { return unixMachinePathStore{} }
func (unixMachinePathStore) Get() (string, error) { return os.Getenv("PATH"), nil }
func (unixMachinePathStore) Set(string) error     { return errors.New("machine PATH store is read-only") }
func expandPathEntry(entry string) string         { return entry }
