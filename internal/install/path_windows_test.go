//go:build windows

package install

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/state"
	"golang.org/x/sys/windows/registry"
)

func TestChooseWindowsPathRegType(t *testing.T) {
	cases := []struct {
		name       string
		origType   uint32
		origExists bool
		value      string
		want       uint32
	}{
		{
			name:       "existing_REG_SZ_without_percent_preserves_REG_SZ",
			origType:   registry.SZ,
			origExists: true,
			value:      `C:\Users\Alice\bin;C:\Tools`,
			want:       registry.SZ,
		},
		{
			name:       "existing_REG_SZ_with_percent_upgrades_to_EXPAND_SZ",
			origType:   registry.SZ,
			origExists: true,
			value:      `%LOCALAPPDATA%\agent-onboard\node;C:\Tools`,
			want:       registry.EXPAND_SZ,
		},
		{
			name:       "existing_EXPAND_SZ_stays_EXPAND_SZ",
			origType:   registry.EXPAND_SZ,
			origExists: true,
			value:      `C:\Users\Alice\bin;C:\Tools`,
			want:       registry.EXPAND_SZ,
		},
		{
			name:       "missing_value_defaults_to_EXPAND_SZ",
			origType:   0,
			origExists: false,
			value:      `C:\Users\Alice\bin`,
			want:       registry.EXPAND_SZ,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := chooseWindowsPathRegType(tc.origType, tc.origExists, tc.value); got != tc.want {
				t.Fatalf("chooseWindowsPathRegType(%d, %v, %q) = %d, want %d",
					tc.origType, tc.origExists, tc.value, got, tc.want)
			}
		})
	}
}

func TestBroadcastEnvChangeCapsHungWait(t *testing.T) {
	origCallFn := broadcastEnvCallFn
	origTimeout := broadcastEnvTimeout
	t.Cleanup(func() {
		broadcastEnvCallFn = origCallFn
		broadcastEnvTimeout = origTimeout
	})

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	broadcastEnvTimeout = 50 * time.Millisecond
	broadcastEnvCallFn = func() {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}

	start := time.Now()
	broadcastEnvChange()
	elapsed := time.Since(start)
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("broadcastEnvChange waited %v, expected <= 250ms cap on hung window", elapsed)
	}

	// Fast completion returns immediately without waiting for timeout.
	broadcastEnvTimeout = 2 * time.Second
	broadcastEnvCallFn = func() {}
	startFast := time.Now()
	broadcastEnvChange()
	if fastElapsed := time.Since(startFast); fastElapsed >= 250*time.Millisecond {
		t.Fatalf("fast broadcastEnvChange took %v, expected immediate return", fastElapsed)
	}
}

func TestSameDirAndFilePathHandlesShortPathAndJunction(t *testing.T) {
	origProcPath := os.Getenv("PATH")
	t.Cleanup(func() { _ = os.Setenv("PATH", origProcPath) })

	base := t.TempDir()

	// Empty path guard and drive root safety.
	if samePath("", base) || samePath(base, "") || samePath("", "") {
		t.Fatalf("samePath must return false when either input is empty")
	}
	if got := normalizeDirPath(`C:\`); got != `C:\` {
		t.Fatalf("normalizeDirPath(`C:\\`) = %q, want `C:\\`", got)
	}
	if !samePath(`C:\`, `c:\`) {
		t.Fatalf("expected drive root case-insensitive match")
	}

	appHome := filepath.Join(base, "Long App Home Folder Name")
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realExe := filepath.Join(binDir, "agent-onboard.exe")
	if err := os.WriteFile(realExe, []byte("self-binary-v1"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. NTFS Junction equivalence (dir, file, EnsureSelfInstalled skip, and CleanUninstall runningFromBinDir).
	junctionDir := filepath.Join(base, "bin-junction")
	cmd := exec.Command(resolveSystemExe("cmd.exe"), "/d", "/c", "mklink", "/J", junctionDir, binDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}
	t.Cleanup(func() { _ = os.Remove(junctionDir) })

	junctionExe := filepath.Join(junctionDir, "agent-onboard.exe")
	if !sameDirPath(junctionDir, binDir) {
		t.Fatalf("expected sameDirPath(%q, %q) == true for NTFS junction", junctionDir, binDir)
	}
	if !sameFilePath(junctionExe, realExe) {
		t.Fatalf("expected sameFilePath(%q, %q) == true for file inside NTFS junction", junctionExe, realExe)
	}

	// Self-install via junction path must recognize it is the same file and skip copy/swap.
	st := state.New("0.1.0")
	pathStore := &memPathStore{val: filepath.Join(base, "existing")}
	if err := EnsureSelfInstalledExplicit(appHome, junctionExe, st, pathStore); err != nil {
		t.Fatalf("EnsureSelfInstalledExplicit via junction: %v", err)
	}
	if got, err := os.ReadFile(realExe); err != nil || string(got) != "self-binary-v1" {
		t.Fatalf("expected binary untouched when running via junction, err=%v got=%q", err, string(got))
	}

	// CleanUninstallWithOptions must detect runningFromBinDir via junction and invoke DeferredSelfDelete.
	var deferredCalled bool
	if err := CleanUninstallWithOptions(context.Background(), appHome, st, UninstallOptions{
		PathStore:  pathStore,
		CurrentExe: junctionExe,
		DeferredSelfDelete: func(_, _, _ string) error {
			deferredCalled = true
			return nil
		},
	}); err != nil {
		t.Fatalf("CleanUninstallWithOptions via junction: %v", err)
	}
	if !deferredCalled {
		t.Fatalf("expected DeferredSelfDelete invoked when CurrentExe is inside NTFS junction to binDir")
	}

	// 2. Windows 8.3 short path equivalence (when 8.3 names are enabled on the temp volume).
	if shortDir, ok := tryWindowsShortPath(binDir); ok && shortDir != "" && !strings.EqualFold(shortDir, binDir) {
		if !sameDirPath(shortDir, binDir) {
			t.Fatalf("expected sameDirPath(%q, %q) == true for 8.3 short path", shortDir, binDir)
		}
		shortExe := filepath.Join(shortDir, "agent-onboard.exe")
		if !sameFilePath(shortExe, realExe) {
			t.Fatalf("expected sameFilePath(%q, %q) == true for 8.3 short file path", shortExe, realExe)
		}
	}
}
