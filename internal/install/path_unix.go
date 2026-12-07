//go:build !windows

package install

type noopPathStore struct{}

// DefaultUserPathStore returns a no-op persistent store on Unix (v1 targets Windows;
// Unix shells are handled via process PATH and future v1.1 profile integration).
func DefaultUserPathStore() PathStore {
	return noopPathStore{}
}

func (noopPathStore) Get() (string, error) { return "", nil }
func (noopPathStore) Set(string) error     { return nil }
