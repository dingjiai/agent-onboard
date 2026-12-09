//go:build windows

package ui

import (
	"sync"
	"testing"

	"golang.org/x/sys/windows"
)

// stubConsoleHooksForTest replaces Win32 console syscalls with an isolated in-memory
// state machine so unit tests never mutate the host console.
func stubConsoleHooksForTest() func() {
	const (
		fakeHandle    = windows.Handle(0x7ace)
		fakeOutHandle = windows.Handle(0x7acf)
		fakeErrHandle = windows.Handle(0x7ad0)
	)
	var (
		stateMu    sync.Mutex
		curMode    = uint32(windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_ECHO_INPUT | windows.ENABLE_QUICK_EDIT_MODE | windows.ENABLE_EXTENDED_FLAGS)
		curOutMode = uint32(windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_WRAP_AT_EOL_OUTPUT)
		curErrMode = uint32(windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_WRAP_AT_EOL_OUTPUT)
		curCP      = uint32(936)
	)

	quickEditMu.Lock()
	quickEditDisabledActive, quickEditOrigEnabled, quickEditDisableDepth, quickEditTempDepth, quickEditHandle = false, false, 0, 0, 0
	quickEditMu.Unlock()

	origIn, origOut, origErr := getStdInputHandleFn, getStdOutputHandleFn, getStdErrorHandleFn
	origGetMode, origSetMode := getConsoleModeFn, setConsoleModeFn
	origGetCP, origSetCP := getConsoleOutputCPFn, setConsoleOutputCPFn

	getStdInputHandleFn = func() (windows.Handle, error) { return fakeHandle, nil }
	getStdOutputHandleFn = func() (windows.Handle, error) { return fakeOutHandle, nil }
	getStdErrorHandleFn = func() (windows.Handle, error) { return fakeErrHandle, nil }
	getConsoleModeFn = func(h windows.Handle, mode *uint32) error {
		stateMu.Lock()
		defer stateMu.Unlock()
		switch h {
		case fakeHandle:
			*mode = curMode
		case fakeOutHandle:
			*mode = curOutMode
		case fakeErrHandle:
			*mode = curErrMode
		default:
			return windows.ERROR_INVALID_HANDLE
		}
		return nil
	}
	setConsoleModeFn = func(h windows.Handle, mode uint32) error {
		stateMu.Lock()
		defer stateMu.Unlock()
		switch h {
		case fakeHandle:
			curMode = mode
		case fakeOutHandle:
			curOutMode = mode
		case fakeErrHandle:
			curErrMode = mode
		default:
			return windows.ERROR_INVALID_HANDLE
		}
		return nil
	}
	getConsoleOutputCPFn = func() (uint32, bool) {
		stateMu.Lock()
		defer stateMu.Unlock()
		return curCP, true
	}
	setConsoleOutputCPFn = func(cp uint32) bool {
		stateMu.Lock()
		curCP = cp
		stateMu.Unlock()
		return true
	}

	return func() {
		quickEditMu.Lock()
		quickEditDisabledActive, quickEditOrigEnabled, quickEditDisableDepth, quickEditTempDepth, quickEditHandle = false, false, 0, 0, 0
		quickEditMu.Unlock()
		getStdInputHandleFn, getStdOutputHandleFn, getStdErrorHandleFn = origIn, origOut, origErr
		getConsoleModeFn, setConsoleModeFn = origGetMode, origSetMode
		getConsoleOutputCPFn, setConsoleOutputCPFn = origGetCP, origSetCP
	}
}

func TestComputeQuickEditModes(t *testing.T) {
	baseFlags := uint32(windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_ECHO_INPUT)

	t.Run("quickedit already off skips SetConsoleMode", func(t *testing.T) {
		orig := baseFlags
		newMode, shouldChange := computeDisableQuickEditMode(orig)
		if shouldChange {
			t.Fatalf("shouldChange = true, want false when ENABLE_QUICK_EDIT_MODE is already clear")
		}
		if newMode != orig {
			t.Fatalf("newMode = 0x%x, want 0x%x", newMode, orig)
		}
		restore := computeRestoreQuickEditMode(orig)
		if (restore & windows.ENABLE_EXTENDED_FLAGS) == 0 {
			t.Fatalf("restore = 0x%x must include ENABLE_EXTENDED_FLAGS", restore)
		}
		if (restore & windows.ENABLE_QUICK_EDIT_MODE) != 0 {
			t.Fatalf("restore = 0x%x must not enable QuickEdit when originally off", restore)
		}
		if (restore & baseFlags) != baseFlags {
			t.Fatalf("restore = 0x%x lost original base flags 0x%x", restore, baseFlags)
		}
	})

	t.Run("quickedit on without extended flags clears on disable and sets both on restore", func(t *testing.T) {
		orig := baseFlags | windows.ENABLE_QUICK_EDIT_MODE
		newMode, shouldChange := computeDisableQuickEditMode(orig)
		if !shouldChange {
			t.Fatalf("shouldChange = false, want true when ENABLE_QUICK_EDIT_MODE is set")
		}
		if (newMode & windows.ENABLE_QUICK_EDIT_MODE) != 0 {
			t.Fatalf("newMode = 0x%x still has ENABLE_QUICK_EDIT_MODE set", newMode)
		}
		if (newMode & windows.ENABLE_EXTENDED_FLAGS) == 0 {
			t.Fatalf("newMode = 0x%x missing ENABLE_EXTENDED_FLAGS", newMode)
		}

		restore := computeRestoreQuickEditMode(orig)
		if (restore & windows.ENABLE_QUICK_EDIT_MODE) == 0 {
			t.Fatalf("restore = 0x%x missing ENABLE_QUICK_EDIT_MODE", restore)
		}
		if (restore & windows.ENABLE_EXTENDED_FLAGS) == 0 {
			t.Fatalf("restore = 0x%x missing ENABLE_EXTENDED_FLAGS (required by Win32 SetConsoleMode)", restore)
		}
		if (restore & baseFlags) != baseFlags {
			t.Fatalf("restore = 0x%x lost original base flags 0x%x", restore, baseFlags)
		}
	})

	t.Run("quickedit on with extended flags preserves all flags on restore", func(t *testing.T) {
		orig := baseFlags | windows.ENABLE_QUICK_EDIT_MODE | windows.ENABLE_EXTENDED_FLAGS
		newMode, shouldChange := computeDisableQuickEditMode(orig)
		if !shouldChange {
			t.Fatalf("shouldChange = false, want true")
		}
		if newMode != (baseFlags | windows.ENABLE_EXTENDED_FLAGS) {
			t.Fatalf("newMode = 0x%x, want 0x%x", newMode, baseFlags|windows.ENABLE_EXTENDED_FLAGS)
		}
		if restore := computeRestoreQuickEditMode(orig); restore != orig {
			t.Fatalf("restore = 0x%x, want 0x%x", restore, orig)
		}
	})
}
