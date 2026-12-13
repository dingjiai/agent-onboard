//go:build !windows

package ui

import "io"

func DisableQuickEdit() func()                 { return func() {} }
func TemporarilyRestoreQuickEdit() func()      { return func() {} }
func EnableUTF8Console() func()                { return func() {} }
func EnableVirtualTerminal() func()            { return func() {} }
func isOutputVTEnabled() bool                  { return true }
func ShowErrorMessageBox(_, _ string)          {}
func ShouldPauseOnExit() bool                  { return false }
func PauseBeforeExit(_ io.Reader, _ io.Writer) {}
