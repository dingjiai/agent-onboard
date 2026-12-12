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
