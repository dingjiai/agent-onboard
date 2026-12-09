//go:build windows

package msstore

import (
	"os/exec"
)

func defaultLookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func defaultOpenStoreURI(uri string) error {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", uri).Start()
}
