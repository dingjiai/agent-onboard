//go:build !windows

package ui

import "io"

func DisableQuickEdit() func()                 { return func() {} }
func TemporarilyRestoreQuickEdit() func()      { return func() {} }
func EnableUTF8Console() func()                { return func() {} }
func EnableVirtualTerminal() func()            { return func() {} }
func HideConsoleWindow() bool                  { return false }
func ShowConsoleWindow() bool                  { return false }
func ShouldPauseOnExit() bool                  { return false }
func PauseBeforeExit(_ io.Reader, _ io.Writer) {}
