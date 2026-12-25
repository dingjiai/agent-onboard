//go:build !windows

package gui

import "errors"

func canRunNativeWebView() bool {
	return false
}

func runNativeWebView(_ nativeWindowOpts) error {
	return errors.New("native webview2 window is only supported on Windows")
}

func acquireGUIInstanceLock(string) (func(), bool, error)         { return func() {}, false, nil }
func activateExistingGUIWindow() bool                             { return false }
func startGUIBrowserReopenWatcher(string, func()) (func(), error) { return func() {}, nil }
func signalExistingGUIBrowserReopen(string) bool                  { return false }
