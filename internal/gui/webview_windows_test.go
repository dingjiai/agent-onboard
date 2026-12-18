//go:build windows

package gui

import "testing"

func TestGUIInstanceLockAcquireConflictAndRestartRelease(t *testing.T) {
	appHome := t.TempDir()

	release1, already1, err := acquireGUIInstanceLock(appHome)
	if err != nil || already1 || release1 == nil {
		t.Fatalf("first acquireGUIInstanceLock: already=%v err=%v", already1, err)
	}
	defer release1()

	// Second acquisition for the same AppHome must detect already-running instance.
	release2, already2, err := acquireGUIInstanceLock(appHome)
	if err != nil || !already2 || release2 != nil {
		t.Fatalf("second acquireGUIInstanceLock: already=%v err=%v", already2, err)
	}

	// Releasing the first lock (as Server.Close does before spawning restarted worker)
	// must allow immediate re-acquisition without conflict.
	release1()
	release3, already3, err := acquireGUIInstanceLock(appHome)
	if err != nil || already3 || release3 == nil {
		t.Fatalf("re-acquire after release: already=%v err=%v", already3, err)
	}
	defer release3()
}

func TestComputeExpandedWindowRect(t *testing.T) {
	t.Run("desktop_1080p_100pct_audit_and_max", func(t *testing.T) {
		work := winRect{Left: 0, Top: 0, Right: 1920, Bottom: 1032}
		cur := winRect{Left: 715, Top: 236, Right: 1205, Bottom: 796} // centered 490x560

		x, y, w, h := computeExpandedWindowRect(cur, work, 96, false)
		if w != 1020 || h != 720 {
			t.Fatalf("audit size = %dx%d, want 1020x720", w, h)
		}
		if x != 450 || y != 156 {
			t.Fatalf("audit origin = (%d,%d), want (450,156)", x, y)
		}

		mx, my, mw, mh := computeExpandedWindowRect(cur, work, 96, true)
		if mw != 1920*96/100 || mh != 1032*96/100 {
			t.Fatalf("max zoom size = %dx%d, want %dx%d", mw, mh, 1920*96/100, 1032*96/100)
		}
		if mx < int(work.Left) || my < int(work.Top) || mx+mw > int(work.Right) || my+mh > int(work.Bottom) {
			t.Fatalf("max zoom rect (%d,%d,%dx%d) overflows work area %+v", mx, my, mw, mh, work)
		}
	})

	t.Run("laptop_1080p_150pct_caps_height_at_94pct", func(t *testing.T) {
		work := winRect{Left: 0, Top: 0, Right: 1920, Bottom: 1008}
		cur := winRect{Left: 600, Top: 120, Right: 1290, Bottom: 930}

		x, y, w, h := computeExpandedWindowRect(cur, work, 144, false)
		wantW := scaleLogical(1020, 144) // 1530 <= 1920*94/100 (1804)
		wantH := 1008 * 94 / 100         // 947 < scaleLogical(720, 144) (1080)
		if w != wantW || h != wantH {
			t.Fatalf("150%% DPI audit size = %dx%d, want %dx%d", w, h, wantW, wantH)
		}
		if x < int(work.Left) || y < int(work.Top) || x+w > int(work.Right) || y+h > int(work.Bottom) {
			t.Fatalf("150%% DPI audit rect (%d,%d,%dx%d) overflows work area %+v", x, y, w, h, work)
		}
	})

	t.Run("left_secondary_negative_coords_clamped_on_same_monitor", func(t *testing.T) {
		work := winRect{Left: -1920, Top: 0, Right: 0, Bottom: 1040}
		// Near top-left corner of left secondary monitor.
		curLeft := winRect{Left: -1880, Top: 10, Right: -1420, Bottom: 550}
		x, y, w, h := computeExpandedWindowRect(curLeft, work, 96, false)
		if w != 1020 || h != 720 {
			t.Fatalf("left monitor size = %dx%d, want 1020x720", w, h)
		}
		if x != -1920 || y != 0 {
			t.Fatalf("left edge clamp = (%d,%d), want (-1920,0)", x, y)
		}
		// Near bottom-right corner of left secondary monitor: must NOT bleed into primary monitor (>= 0).
		curRight := winRect{Left: -480, Top: 480, Right: -20, Bottom: 1020}
		rx, ry, rw, rh := computeExpandedWindowRect(curRight, work, 96, false)
		if rx+rw > int(work.Right) || ry+rh > int(work.Bottom) || rx < int(work.Left) || ry < int(work.Top) {
			t.Fatalf("right edge clamp (%d,%d,%dx%d) bled outside left monitor %+v", rx, ry, rw, rh, work)
		}
		if rx != -1020 || ry != 320 {
			t.Fatalf("right edge clamp = (%d,%d), want (-1020,320)", rx, ry)
		}
	})
}

func TestWin32NativeWindowPosPreservesCompactOriginWhileExpanded(t *testing.T) {
	const fakeHWND uintptr = 0x7A0B1234
	st := &win32WindowState{
		hwnd:            fakeHWND,
		mode:            winModeAudit,
		hasSavedCompact: true,
		savedCompactX:   -1440,
		savedCompactY:   180,
	}
	win32StateMu.Lock()
	win32States[fakeHWND] = st
	win32StateMu.Unlock()
	t.Cleanup(func() {
		win32StateMu.Lock()
		delete(win32States, fakeHWND)
		win32StateMu.Unlock()
	})

	win := &win32NativeWindow{}
	win.hwnd.Store(fakeHWND)

	x, y, ok := win.Pos()
	if !ok || x != -1440 || y != 180 {
		t.Fatalf("Pos() in winModeAudit = (%d,%d,%v), want (-1440,180,true)", x, y, ok)
	}

	// Switching between winModeAudit and winModeAuditMax must still report the saved compact origin.
	st.modeMu.Lock()
	st.mode = winModeAuditMax
	st.modeMu.Unlock()
	x2, y2, ok2 := win.Pos()
	if !ok2 || x2 != -1440 || y2 != 180 {
		t.Fatalf("Pos() in winModeAuditMax = (%d,%d,%v), want (-1440,180,true)", x2, y2, ok2)
	}
}

func TestWin32WindowStateAllowClose(t *testing.T) {
	var nilSt *win32WindowState
	if !nilSt.allowClose() {
		t.Fatalf("nil state must allow close")
	}
	if !(&win32WindowState{}).allowClose() {
		t.Fatalf("nil canClose callback must allow close")
	}
	busy := true
	st := &win32WindowState{canClose: func() bool { return !busy }}
	if st.allowClose() {
		t.Fatalf("expected allowClose() == false when busy")
	}
	busy = false
	if !st.allowClose() {
		t.Fatalf("expected allowClose() == true when idle")
	}
}

func TestCompactWindowDimensions(t *testing.T) {
	if nativeLogicalWidth != 490 || nativeLogicalHeight != 588 {
		t.Fatalf("compact logical window size = %dx%d, want 490x588", nativeLogicalWidth, nativeLogicalHeight)
	}
}
