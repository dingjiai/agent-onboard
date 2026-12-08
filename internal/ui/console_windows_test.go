//go:build windows

package ui

import (
	"testing"

	"golang.org/x/sys/windows"
)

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
