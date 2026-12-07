//go:build !windows

package install

import (
	"errors"
	"os"
)

type noopPathStore struct{}

// DefaultUserPathStore returns a no-op persistent store on Unix (v1 targets Windows;
// Unix shells are handled via process PATH and future v1.1 profile integration).
func DefaultUserPathStore() PathStore {
	return noopPathStore{}
}

func (noopPathStore) Get() (string, error) { return "", nil }
func (noopPathStore) Set(string) error     { return nil }

type unixMachinePathStore struct{}

// DefaultMachinePathStore returns a read-only PathStore backed by the process PATH on Unix.
func DefaultMachinePathStore() PathStore {
	return unixMachinePathStore{}
}

func (unixMachinePathStore) Get() (string, error) { return os.Getenv("PATH"), nil }
func (unixMachinePathStore) Set(string) error     { return errors.New("machine PATH store is read-only") }

func expandPathEntry(entry string) string {
	return entry
}
