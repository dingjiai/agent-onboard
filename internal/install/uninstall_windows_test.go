//go:build windows

package install

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dingjiai/agent-onboard/internal/state"
	"golang.org/x/sys/windows"
)

func TestBuildDeferredSelfDeleteSpecUsesRetryLoopAndEnvVars(t *testing.T) {
	weirdHome := `C:\Users\alice %OS% & (1) !bang!\AppData\Local\agent-onboard`
	weirdBin := weirdHome + `\bin`
	weirdExe := weirdBin + `\agent-onboard.exe`
	pingExe := `C:\Windows\System32\ping.exe`

	cmdLine, extraEnv := buildDeferredSelfDeleteSpec(`C:\Windows\System32\cmd.exe`, pingExe, weirdExe, weirdBin, weirdHome)

	if !strings.Contains(cmdLine, `/d /v:off /s /c`) {
		t.Fatalf("expected /d /v:off /s /c in cmdLine: %s", cmdLine)
	}
	if !strings.Contains(cmdLine, `for /L %i in (1,1,60)`) {
		t.Fatalf("expected 60-attempt outer retry loop in cmdLine: %s", cmdLine)
	}
	if !strings.Contains(cmdLine, `((for /L %j in (1,1,5) do @(`) || !strings.Contains(cmdLine, `)) & exit 0)`) {
		t.Fatalf("expected wrapped 5-attempt inner rmdir loop with trailing exit 0 in cmdLine: %s", cmdLine)
	}
	if !strings.Contains(cmdLine, `"%AO_PING%"`) || !strings.Contains(cmdLine, `"%AO_WAITFOR%"`) {
		t.Fatalf("expected full AO_PING and AO_WAITFOR env vars in cmdLine: %s", cmdLine)
	}
	if !strings.Contains(cmdLine, `%AO_DEL_EXE%`) || !strings.Contains(cmdLine, `%AO_DEL_OLD%`) || !strings.Contains(cmdLine, `%AO_DEL_BIN%`) || !strings.Contains(cmdLine, `%AO_DEL_HOME%`) {
		t.Fatalf("expected env var placeholders in cmdLine: %s", cmdLine)
	}
	if strings.Contains(cmdLine, `alice`) {
		t.Fatalf("user path must not be embedded raw in cmdLine: %s", cmdLine)
	}

	envJoined := strings.Join(extraEnv, "\n")
	for _, want := range []string{
		"AO_PING=" + pingExe,
		"AO_DEL_EXE=" + weirdExe,
		"AO_DEL_OLD=" + weirdExe + ".old",
		"AO_DEL_BIN=" + weirdBin,
		"AO_DEL_HOME=" + weirdHome,
	} {
		if !strings.Contains(envJoined, want) {
			t.Fatalf("missing expected env var %q in:\n%s", want, envJoined)
		}
	}
}

func TestResolveDeferredWorkDirPrefixBoundary(t *testing.T) {
	base := t.TempDir()
	foo := filepath.Join(base, "foo")
	fooBin := filepath.Join(foo, "bin")
	fooSub := filepath.Join(foo, "sub")
	foobar := filepath.Join(base, "foobar")

	for _, d := range []string{foo, fooBin, fooSub, foobar} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if !isSameOrSubDir(foo, foo) || !isSameOrSubDir(fooSub, foo) || !isSameOrSubDir(strings.ToUpper(fooSub), foo) {
		t.Fatalf("expected foo and foo\\sub to be treated as inside foo")
	}
	if isSameOrSubDir(foobar, foo) {
		t.Fatalf("prefix-collision dir %q must NOT be treated as inside %q", foobar, foo)
	}

	got := resolveDeferredWorkDirFrom(foo, fooBin, []string{foo, fooBin, fooSub, foobar})
	if !sameDirPath(got, foobar) {
		t.Fatalf("resolveDeferredWorkDirFrom = %q, want %q", got, foobar)
	}
}

func runDeferredSelfDeleteHelper(t *testing.T, exePath, binDir, appHome string, emptyPath bool) time.Duration {
	t.Helper()
	cmdExe := resolveSystemExe("cmd.exe")
	pingExe := resolveSystemExe("ping.exe")
	cmdLine, extraEnv := buildDeferredSelfDeleteSpec(cmdExe, pingExe, exePath, binDir, appHome)

	cmd := exec.Command(cmdExe)
	cmd.Dir = resolveDeferredWorkDir(appHome, binDir)
	baseEnv := os.Environ()
	if emptyPath {
		filtered := make([]string, 0, len(baseEnv)+1)
		for _, kv := range baseEnv {
			if len(kv) >= 5 && strings.EqualFold(kv[:5], "PATH=") {
				continue
			}
			filtered = append(filtered, kv)
		}
		baseEnv = append(filtered, "PATH=")
	}
	cmd.Env = append(baseEnv, extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
		CmdLine:       cmdLine,
	}

	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("deferred self-delete helper failed: %v", err)
	}
	return time.Since(start)
}

func TestDeferredSelfDeleteSubprocessWindows(t *testing.T) {
	setupTarget := func(t *testing.T) (exePath, oldPath, binDir, appHome string) {
		t.Helper()
		appHome = filepath.Join(t.TempDir(), "测试 & (1) ^a !OS! 100%", "agent-onboard")
		binDir = filepath.Join(appHome, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		exePath = filepath.Join(binDir, "agent-onboard.exe")
		oldPath = exePath + ".old"
		if err := os.WriteFile(exePath, []byte("fake-exe"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(oldPath, []byte("fake-old"), 0o755); err != nil {
			t.Fatal(err)
		}
		return exePath, oldPath, binDir, appHome
	}

	t.Run("CleanDeleteWithEmptyPATH", func(t *testing.T) {
		exePath, oldPath, binDir, appHome := setupTarget(t)
		_ = runDeferredSelfDeleteHelper(t, exePath, binDir, appHome, true)
		for _, p := range []string{exePath, oldPath, binDir, appHome} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("expected %q to be deleted, stat err=%v", p, err)
			}
		}
	})

	t.Run("PreservesUserFileAndExitsFast", func(t *testing.T) {
		exePath, oldPath, binDir, appHome := setupTarget(t)
		keepPath := filepath.Join(binDir, "keep.txt")
		if err := os.WriteFile(keepPath, []byte("user-data"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = runDeferredSelfDeleteHelper(t, exePath, binDir, appHome, true)
		if _, err := os.Stat(exePath); !os.IsNotExist(err) {
			t.Fatalf("expected exe removed, stat err=%v", err)
		}
		if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
			t.Fatalf("expected .old removed, stat err=%v", err)
		}
		got, err := os.ReadFile(keepPath)
		if err != nil || string(got) != "user-data" {
			t.Fatalf("expected user file keep.txt preserved intact, err=%v got=%q", err, string(got))
		}
	})
}

func TestDefaultDeferredSelfDeletePostPauseHookAndRelocation(t *testing.T) {
	origTempDirFn := selfDeleteTempDirFn
	origRenameFn := selfDeleteRenameFn
	origChdirFn := selfDeleteChdirFn
	t.Cleanup(func() {
		selfDeleteTempDirFn = origTempDirFn
		selfDeleteRenameFn = origRenameFn
		selfDeleteChdirFn = origChdirFn
		SetDeferredExitHook(nil)
	})

	t.Run("SameVolumeTempRelocationAndPostPauseCmdReaper", func(t *testing.T) {
		isolatedTemp := filepath.Join(t.TempDir(), "isolated-temp")
		if err := os.MkdirAll(isolatedTemp, 0o755); err != nil {
			t.Fatal(err)
		}
		selfDeleteTempDirFn = func() string { return isolatedTemp }
		selfDeleteRenameFn = os.Rename
		var chdirTarget string
		selfDeleteChdirFn = func(dir string) error {
			chdirTarget = dir
			return nil
		}

		root := t.TempDir()
		appHome := filepath.Join(root, "agent-onboard")
		binDir := filepath.Join(appHome, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		exePath := filepath.Join(binDir, "agent-onboard.exe")
		for _, p := range []string{exePath, exePath + ".old", exePath + ".new"} {
			if err := os.WriteFile(p, []byte("self-exe"), 0o755); err != nil {
				t.Fatal(err)
			}
		}

		var hooked bool
		SetDeferredExitHook(func(fn func()) { hooked = fn != nil })
		defer SetDeferredExitHook(nil)

		st := state.New("0.2.0")
		st.SelfBinDir = binDir
		store := &spyPathStore{val: binDir}

		if err := CleanUninstallWithOptions(context.Background(), appHome, st, UninstallOptions{
			PathStore:  store,
			CurrentExe: exePath,
		}); err != nil {
			t.Fatalf("CleanUninstallWithOptions: %v", err)
		}

		if !hooked {
			t.Fatalf("expected SetDeferredExitHook callback invoked")
		}
		if chdirTarget == "" || isSameOrSubDir(chdirTarget, appHome) || isSameOrSubDir(chdirTarget, binDir) {
			t.Fatalf("expected safe chdir target outside appHome/binDir, got %q", chdirTarget)
		}
		for _, p := range []string{binDir, appHome} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("expected %q synchronously removed BEFORE post-pause hook runs, stat err=%v", p, err)
			}
		}
		entries, err := os.ReadDir(isolatedTemp)
		if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "agent-onboard-cleanup-") {
			t.Fatalf("expected 1 relocated agent-onboard-cleanup-*.exe in isolatedTemp before hook runs, got err=%v entries=%v", err, entries)
		}
		relocatedExe := filepath.Join(isolatedTemp, entries[0].Name())

		pending := TakePendingSelfDelete()
		if pending == nil {
			t.Fatalf("expected pending self-delete closure queued")
		}
		pending()

		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(relocatedExe); os.IsNotExist(err) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if _, err := os.Stat(relocatedExe); !os.IsNotExist(err) {
			t.Fatalf("expected post-pause cmd reaper to delete %q, stat err=%v", relocatedExe, err)
		}
	})

	t.Run("CrossVolumeTempRenameFallsBackToParentDir", func(t *testing.T) {
		isolatedTemp := filepath.Join(t.TempDir(), "cross-vol-temp")
		if err := os.MkdirAll(isolatedTemp, 0o755); err != nil {
			t.Fatal(err)
		}
		selfDeleteTempDirFn = func() string { return isolatedTemp }
		selfDeleteChdirFn = func(string) error { return nil }
		selfDeleteRenameFn = func(oldpath, newpath string) error {
			if isSameOrSubDir(newpath, isolatedTemp) {
				return errors.New("simulated ERROR_NOT_SAME_DEVICE")
			}
			return os.Rename(oldpath, newpath)
		}

		parentRoot := t.TempDir()
		appHome := filepath.Join(parentRoot, "agent-onboard")
		binDir := filepath.Join(appHome, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		exePath := filepath.Join(binDir, "agent-onboard.exe")
		if err := os.WriteFile(exePath, []byte("exe"), 0o755); err != nil {
			t.Fatal(err)
		}

		reapExe, relocated := relocateRunningExeForSelfDelete(exePath, binDir, appHome)
		if !relocated {
			t.Fatalf("expected fallback relocation to parentDir to succeed")
		}
		t.Cleanup(func() { _ = os.Remove(reapExe) })
		if filepath.Dir(reapExe) != filepath.Clean(parentRoot) || !strings.HasPrefix(filepath.Base(reapExe), ".ao-del-") {
			t.Fatalf("expected fallback path <parent>\\.ao-del-<pid>.exe, got %q", reapExe)
		}
	})
}

func TestCmdFallbackBlockedPingSleepsViaWaitFor(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "agent-onboard")
	binDir := filepath.Join(appHome, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(binDir, "agent-onboard.exe")
	if err := os.WriteFile(exePath, []byte("locked-exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	p, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		t.Fatal(err)
	}
	lockH, err := windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("CreateFile lock on exePath: %v", err)
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		time.Sleep(350 * time.Millisecond)
		_ = windows.CloseHandle(lockH)
	}()
	t.Cleanup(func() { <-closed })

	cmdExe := resolveSystemExe("cmd.exe")
	blockedPing := filepath.Join(root, "nonexistent-blocked-ping.exe")
	waitForExe := resolveSystemExe("waitfor.exe")
	cmdLine, extraEnv := buildDeferredSelfDeleteCmd(cmdExe, blockedPing, waitForExe, exePath, exePath+".old", binDir, appHome)

	cmd := exec.Command(cmdExe)
	cmd.Dir = resolveDeferredWorkDir(appHome, binDir)
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
		CmdLine:       cmdLine,
	}

	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatalf("cmd fallback with blocked ping failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond {
		t.Fatalf("expected waitfor /t 1 backoff (~1s) when ping is blocked, finished too fast in %v", elapsed)
	}
	for _, target := range []string{exePath, binDir, appHome} {
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("expected %q deleted after lock release via waitfor backoff, stat err=%v", target, err)
		}
	}
}

func TestBatch3DeferredSelfDeleteIncludesWV2Cleanup(t *testing.T) {
	tmpRoot := t.TempDir()
	origTemp := selfDeleteTempDirFn
	selfDeleteTempDirFn = func() string { return tmpRoot }
	t.Cleanup(func() { selfDeleteTempDirFn = origTemp })

	cmdLine, extraEnv := buildDeferredSelfDeleteSpec(
		`C:\Windows\System32\cmd.exe`,
		`C:\Windows\System32\ping.exe`,
		`C:\Users\u\AppData\Local\agent-onboard\bin\agent-onboard.exe`,
		`C:\Users\u\AppData\Local\agent-onboard\bin`,
		`C:\Users\u\AppData\Local\agent-onboard`,
	)
	if !strings.Contains(cmdLine, `rmdir /s /q "%AO_DEL_WV2%"`) {
		t.Fatalf("expected deferred self-delete cmdLine to clean AO_DEL_WV2, got: %s", cmdLine)
	}
	wantEnv := "AO_DEL_WV2=" + filepath.Join(tmpRoot, "agent-onboard-wv2")
	found := false
	for _, kv := range extraEnv {
		if kv == wantEnv {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected %q in extraEnv, got: %v", wantEnv, extraEnv)
	}
}
