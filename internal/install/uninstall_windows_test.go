//go:build windows

package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
	if !strings.Contains(cmdLine, `"%AO_PING%"`) {
		t.Fatalf("expected full AO_PING env var in cmdLine: %s", cmdLine)
	}
	if strings.Contains(cmdLine, `ping -n`) {
		t.Fatalf("bare ping must not be used in cmdLine: %s", cmdLine)
	}
	if !strings.Contains(cmdLine, `%AO_DEL_EXE%`) || !strings.Contains(cmdLine, `%AO_DEL_OLD%`) || !strings.Contains(cmdLine, `%AO_DEL_BIN%`) || !strings.Contains(cmdLine, `%AO_DEL_HOME%`) {
		t.Fatalf("expected env var placeholders in cmdLine: %s", cmdLine)
	}
	// Raw user paths must NOT be interpolated directly into cmdLine (passed via env vars instead).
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

	if !isSameOrSubDir(foo, foo) {
		t.Fatalf("expected foo to be inside foo")
	}
	if !isSameOrSubDir(fooSub, foo) {
		t.Fatalf("expected foo\\sub to be inside foo")
	}
	if !isSameOrSubDir(strings.ToUpper(fooSub), foo) {
		t.Fatalf("expected case-insensitive match for foo\\sub inside foo")
	}
	if isSameOrSubDir(foobar, foo) {
		t.Fatalf("prefix-collision dir %q must NOT be treated as inside %q", foobar, foo)
	}

	got := resolveDeferredWorkDirFrom(foo, fooBin, []string{foo, fooBin, fooSub, foobar})
	if !sameDirPath(got, foobar) {
		t.Fatalf("resolveDeferredWorkDirFrom = %q, want %q", got, foobar)
	}

	live := resolveDeferredWorkDir(foo, fooBin)
	if isSameOrSubDir(live, foo) || isSameOrSubDir(live, fooBin) {
		t.Fatalf("resolveDeferredWorkDir returned unsafe target dir %q", live)
	}
	if info, err := os.Stat(live); err != nil || !info.IsDir() {
		t.Fatalf("resolveDeferredWorkDir returned non-existent dir %q: %v", live, err)
	}
}

func runDeferredSelfDeleteHelper(t *testing.T, exePath, binDir, appHome string, emptyPath bool) time.Duration {
	t.Helper()
	cmdExe := resolveSystemExe("cmd.exe")
	pingExe := resolveSystemExe("ping.exe")
	cmdLine, extraEnv := buildDeferredSelfDeleteSpec(cmdExe, pingExe, exePath, binDir, appHome)

	cmd := exec.Command(cmdExe)
	cmd.Dir = resolveDeferredWorkDir(appHome, binDir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil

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

func openDirLockWindows(t *testing.T, dir string) windows.Handle {
	t.Helper()
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Opening without FILE_SHARE_DELETE prevents rmdir until closed, mimicking a transient CWD/handle lock.
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		t.Fatalf("openDirLockWindows(%q): %v", dir, err)
	}
	return h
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

	t.Run("TransientBinDirLock2s", func(t *testing.T) {
		exePath, oldPath, binDir, appHome := setupTarget(t)
		lockHandle := openDirLockWindows(t, binDir)
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			time.Sleep(2 * time.Second)
			_ = windows.CloseHandle(lockHandle)
		}()
		t.Cleanup(func() { <-closed })

		_ = runDeferredSelfDeleteHelper(t, exePath, binDir, appHome, true)

		for _, p := range []string{exePath, oldPath, binDir, appHome} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("expected %q removed after transient 2s lock, stat err=%v", p, err)
			}
		}
	})

	t.Run("PreservesUserFileAndExitsFast", func(t *testing.T) {
		exePath, oldPath, binDir, appHome := setupTarget(t)
		keepPath := filepath.Join(binDir, "keep.txt")
		if err := os.WriteFile(keepPath, []byte("user-data"), 0o644); err != nil {
			t.Fatal(err)
		}

		elapsed := runDeferredSelfDeleteHelper(t, exePath, binDir, appHome, true)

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
		if elapsed > 15*time.Second {
			t.Fatalf("expected helper to exit quickly (~5-7s) when user file remains, took %v", elapsed)
		}
	})
}
