//go:build windows

package gui

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/engine"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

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
	if nativeLogicalWidth != 1020 || nativeLogicalHeight != 710 {
		t.Fatalf("compact logical window size = %dx%d, want 1020x710", nativeLogicalWidth, nativeLogicalHeight)
	}
}

func TestGUIBrowserReopenWatcherSignalCloseAndIdempotentStop(t *testing.T) {
	appHome := t.TempDir()

	// No watcher yet -> signaling must return false and must not create the event.
	if signalExistingGUIBrowserReopen(appHome) {
		t.Fatalf("expected signalExistingGUIBrowserReopen == false before watcher starts")
	}

	hitCh := make(chan struct{}, 8)
	stop, err := startGUIBrowserReopenWatcher(appHome, func() {
		select {
		case hitCh <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("startGUIBrowserReopenWatcher: %v", err)
	}

	for i := 0; i < 2; i++ {
		if !signalExistingGUIBrowserReopen(appHome) {
			t.Fatalf("signal #%d returned false", i+1)
		}
		select {
		case <-hitCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for reopen callback #%d", i+1)
		}
	}

	// Concurrently hammer signals while stopping watcher: must exit cleanly with no deadlock.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = signalExistingGUIBrowserReopen(appHome)
		}
	}()
	stop()
	// Repeated stop() must be idempotent and never double-close handles.
	stop()
	stop()
	wg.Wait()

	// Once stopped, kernel event handle is closed so subsequent signals return false.
	if signalExistingGUIBrowserReopen(appHome) {
		t.Fatalf("expected signalExistingGUIBrowserReopen == false after stop()")
	}
}

func TestServeBrowserFallbackWindowsReopenEndToEnd(t *testing.T) {
	appHome := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(appHome, 0o700); err != nil {
		t.Fatal(err)
	}
	newSrv := func() *Server {
		eng := &engine.Engine{
			AppHome: appHome,
			UI:      ui.NewPrinter(strings.NewReader(""), io.Discard, io.Discard),
		}
		auto := false
		s, err := NewServer(Options{
			Engine:              eng,
			ListenAddr:          "127.0.0.1:0",
			IdleShutdownTimeout: -1,
			NoOpen:              false,
			EnableAutoUpdate:    &auto,
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		return s
	}

	srv1 := newSrv()
	srv1.canRunNativeFn = func() bool { return false }
	launchedCh := make(chan string, 4)
	watcherReady := make(chan struct{})
	var cleanCount atomic.Int32
	srv1.launchBrowserFn = func(u string) (func(), error) {
		launchedCh <- u
		return func() { cleanCount.Add(1) }, nil
	}
	srv1.startReopenWatchFn = func(home string, onReopen func()) (func(), error) {
		stop, err := startGUIBrowserReopenWatcher(home, onReopen)
		if err == nil {
			close(watcherReady)
		}
		return stop, err
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	err1Ch := make(chan error, 1)
	go func() { err1Ch <- srv1.Serve(ctx1) }()

	// Wait for instance 1 initial browser launch AND real Win32 reopen event creation.
	var initialURL string
	select {
	case initialURL = <-launchedCh:
	case <-time.After(3 * time.Second):
		cancel1()
		t.Fatalf("timed out waiting for instance 1 browser launch")
	}
	select {
	case <-watcherReady:
	case <-time.After(3 * time.Second):
		cancel1()
		t.Fatalf("timed out waiting for instance 1 reopen event watcher")
	}

	// Consume instance 1 initial nonce (simulating browser logged in, then closed).
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Get(initialURL)
	if err != nil {
		cancel1()
		t.Fatalf("GET initialURL: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		cancel1()
		t.Fatalf("initial login status = %d, want 303", resp.StatusCode)
	}

	// Start instance 2 on the same AppHome using real Windows Mutex + Named Event.
	// It must NOT call launchBrowserFn; instead it must wake instance 1 to launch a fresh nonce URL.
	srv2 := newSrv()
	srv2.activateNativeFn = func() bool { return false }
	srv2.launchBrowserFn = func(u string) (func(), error) {
		t.Fatalf("instance 2 must not launch browser directly (got %q)", u)
		return nil, nil
	}
	if err := srv2.Serve(context.Background()); err != nil {
		cancel1()
		t.Fatalf("instance 2 Serve: %v", err)
	}

	var reopenURL string
	select {
	case reopenURL = <-launchedCh:
	case <-time.After(3 * time.Second):
		cancel1()
		t.Fatalf("timed out waiting for instance 1 to reopen after instance 2 IPC signal")
	}
	if reopenURL == initialURL {
		cancel1()
		t.Fatalf("reopenURL reused initialURL %q", initialURL)
	}

	// The reopened URL must authenticate cleanly (303, never 401).
	resp2, err := client.Get(reopenURL)
	if err != nil {
		cancel1()
		t.Fatalf("GET reopenURL: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusSeeOther {
		cancel1()
		t.Fatalf("reopen login status = %d, want 303", resp2.StatusCode)
	}

	cancel1()
	if err := <-err1Ch; err != nil {
		t.Fatalf("instance 1 Serve returned error: %v", err)
	}
	// Both the initial and reopened browser cleanups must have executed on Close().
	if got := cleanCount.Load(); got != 2 {
		t.Fatalf("accumulated browser cleanups = %d, want 2", got)
	}
	// After Close(), instance 1 must have released both the named event and instance lock.
	if signalExistingGUIBrowserReopen(appHome) {
		t.Fatalf("named reopen event still open after instance 1 Close()")
	}
}
