//go:build !windows

package gui

import "errors"

func canRunNativeWebView() bool {
	return false
}

func runNativeWebView(_ string, _ func(nativeWindow), _ func(), _ func()) error {
	return errors.New("native webview2 window is only supported on Windows")
}

func acquireGUIInstanceLock(string) (func(), bool, error) { return func() {}, false, nil }
func activateExistingGUIWindow()                          {}
