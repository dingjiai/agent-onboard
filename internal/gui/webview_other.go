//go:build !windows

package gui

import "errors"

func canRunNativeWebView() bool {
	return false
}

func runNativeWebView(_ string, _ func(nativeWindow), _ func(), _ func()) error {
	return errors.New("native webview2 window is only supported on Windows")
}

func spawnRestartedNativeGUIWorker(exePath string, _, _ int, _ bool) error {
	return spawnRestartedGUIWorker(exePath, "", "", "")
}
