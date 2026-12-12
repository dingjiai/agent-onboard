//go:build !windows

package gui

func acquireGUIInstanceLock(string) (func(), bool, error) {
	return func() {}, false, nil
}

func activateExistingGUIWindow() {}
