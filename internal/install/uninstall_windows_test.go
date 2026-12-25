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

		if err := UninstallSelfOnly(appHome, st, UninstallOptions{
			PathStore:          store,
			CurrentExe:         exePath,
			DeferredSelfDelete: defaultDeferredSelfDelete,
		}); err != nil {
			t.Fatalf("UninstallSelfOnly: %v", err)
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

func TestMatchWindowsRegistryEntryAndAntiDestruction(t *testing.T) {
	root := t.TempDir()
	nodeDir := filepath.Join(root, "nodejs")
	gitDir := filepath.Join(root, "Git")
	uninsExe := filepath.Join(gitDir, "unins000.exe")
	for _, d := range []string{nodeDir, filepath.Join(gitDir, "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(uninsExe, []byte("fake-inno"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. MSI Node.js matches both identity and InstallLocation.
	nodeSpec, ok := matchWindowsRegistryEntry("node", filepath.Join(nodeDir, "node.exe"), regUninstallEntry{
		HiveHKLM:         true,
		SubKey:           "{12345678-1234-1234-1234-1234567890AB}",
		DisplayName:      "Node.js",
		InstallLocation:  nodeDir,
		UninstallString:  "MsiExec.exe /I{12345678-1234-1234-1234-1234567890AB}",
		WindowsInstaller: 1,
	})
	if !ok || nodeSpec.Kind != "msi" || !nodeSpec.NeedsAdmin || len(nodeSpec.Args) != 4 || nodeSpec.Args[1] != "{12345678-1234-1234-1234-1234567890AB}" {
		t.Fatalf("unexpected MSI node match: ok=%v spec=%+v", ok, nodeSpec)
	}

	// 2. Inno Git matches Git_is1 with nested bin\bash.exe.
	gitSpec, ok := matchWindowsRegistryEntry("git", filepath.Join(gitDir, "bin", "bash.exe"), regUninstallEntry{
		HiveHKLM:             false,
		SubKey:               "Git_is1",
		DisplayName:          "Git",
		Publisher:            "The Git Development Community",
		InstallLocation:      gitDir,
		QuietUninstallString: `"` + uninsExe + `" /VERYSILENT`,
	})
	if !ok || gitSpec.Kind != "inno" || gitSpec.NeedsAdmin || gitSpec.Exe != uninsExe {
		t.Fatalf("unexpected Inno git match: ok=%v spec=%+v", ok, gitSpec)
	}

	// 3. Rejects mismatched InstallLocation and forged out-of-tree uninstaller path.
	if _, ok := matchWindowsRegistryEntry("node", filepath.Join(root, "other", "node.exe"), regUninstallEntry{
		SubKey:           "{12345678-1234-1234-1234-1234567890AB}",
		DisplayName:      "Node.js",
		InstallLocation:  nodeDir,
		WindowsInstaller: 1,
	}); ok {
		t.Fatal("expected mismatched InstallLocation rejected")
	}
	forgedExe := filepath.Join(root, "evil.exe")
	_ = os.WriteFile(forgedExe, []byte("evil"), 0o755)
	if _, ok := matchWindowsRegistryEntry("git", filepath.Join(gitDir, "bin", "bash.exe"), regUninstallEntry{
		SubKey:          "Git_is1",
		DisplayName:     "Git",
		InstallLocation: gitDir,
		UninstallString: `"` + forgedExe + `"`,
	}); ok {
		t.Fatal("expected non-uninsXXX.exe / out-of-tree uninstaller rejected")
	}

	// 4. Unknown portable directory must NOT be deleted by UninstallExternalRuntime.
	unknownDir := filepath.Join(root, "portable-node")
	_ = os.MkdirAll(unknownDir, 0o755)
	unknownBin := filepath.Join(unknownDir, "node.exe")
	_ = os.WriteFile(unknownBin, []byte("keep-me"), 0o755)
	if err := UninstallExternalRuntime(context.Background(), filepath.Join(root, "app"), "node", "Node.js", unknownBin, nil); err == nil {
		t.Fatal("expected UserError refusing blind deletion of unknown runtime directory")
	}
	if _, err := os.Stat(unknownBin); err != nil {
		t.Fatalf("unknown runtime file must remain untouched: %v", err)
	}
}

func TestUninstallExternalNpmPackageAndSingleBinarySafety(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	extNpm := filepath.Join(root, "ext-npm")
	codexPkgDir := filepath.Join(extNpm, "node_modules", "@openai", "codex")
	otherPkgDir := filepath.Join(extNpm, "node_modules", "other-pkg")
	for _, d := range []string{appHome, codexPkgDir, otherPkgDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	codexCmd := filepath.Join(extNpm, "codex.cmd")
	codexPS1 := filepath.Join(extNpm, "codex.ps1")
	otherCmd := filepath.Join(extNpm, "other.cmd")
	for _, f := range []string{codexCmd, codexPS1, otherCmd, filepath.Join(codexPkgDir, "package.json"), filepath.Join(otherPkgDir, "package.json")} {
		if err := os.WriteFile(f, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Guard: refuses any path inside AppHome.
	if err := UninstallExternalNpmPackage(context.Background(), appHome, "@openai/codex", "codex", filepath.Join(appHome, "agents", "codex-cli", "npm", "codex.cmd"), "windows", nil); err == nil {
		t.Fatal("expected AppHome path rejected by UninstallExternalNpmPackage")
	}

	// 2. Even with PATH empty (no npm binary available), surgical fallback removes @openai/codex + shims while keeping sibling packages!
	t.Setenv("PATH", "")
	if err := UninstallExternalNpmPackage(context.Background(), appHome, "@openai/codex", "codex", codexCmd, "windows", nil); err != nil {
		t.Fatalf("UninstallExternalNpmPackage fallback failed: %v", err)
	}
	for _, gone := range []string{codexPkgDir, codexCmd, codexPS1} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, stat err=%v", gone, err)
		}
	}
	for _, kept := range []string{otherPkgDir, otherCmd} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected sibling %s preserved, err=%v", kept, err)
		}
	}

	// 3. Single-binary agy removal preserves sibling files in shared dir.
	sharedBin := filepath.Join(root, "shared-bin")
	_ = os.MkdirAll(sharedBin, 0o755)
	agyExe := filepath.Join(sharedBin, "agy.exe")
	keepExe := filepath.Join(sharedBin, "keep.exe")
	_ = os.WriteFile(agyExe, []byte("agy"), 0o755)
	_ = os.WriteFile(keepExe, []byte("keep"), 0o755)
	if err := UninstallExternalSingleBinary(context.Background(), appHome, "agy", agyExe, "windows", nil); err != nil {
		t.Fatalf("UninstallExternalSingleBinary failed: %v", err)
	}
	if _, err := os.Stat(agyExe); !os.IsNotExist(err) {
		t.Fatalf("expected agy.exe removed, err=%v", err)
	}
	if _, err := os.Stat(keepExe); err != nil {
		t.Fatalf("expected sibling keep.exe preserved, err=%v", err)
	}
}

func TestExternalUninstallNeedsAdminZeroDiskWriteAndNativeClaudeRemoval(t *testing.T) {
	// 1. ExternalUninstallNeedsAdmin must perform ZERO disk writes (no temp files, ModTime unchanged).
	probeDir := t.TempDir()
	keepFile := filepath.Join(probeDir, "claude.exe")
	if err := os.WriteFile(keepFile, []byte("native-claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	infoBefore, err := os.Stat(probeDir)
	if err != nil {
		t.Fatal(err)
	}
	entriesBefore, err := os.ReadDir(probeDir)
	if err != nil {
		t.Fatal(err)
	}

	if ExternalUninstallNeedsAdmin("claude-cli", "npm", keepFile) {
		t.Fatalf("expected user temp dir to not require admin")
	}
	if !ExternalUninstallNeedsAdmin("node", "portable-zip", `C:\Program Files\nodejs\node.exe`) {
		t.Fatalf("expected Program Files path to require admin")
	}
	if !ExternalUninstallNeedsAdmin("git", "portable-git", `C:\ProgramData\chocolatey\bin\git.exe`) {
		t.Fatalf("expected ProgramData path to require admin")
	}
	if ExternalUninstallNeedsAdmin("codex-app", "msstore", `C:\Program Files\WindowsApps\OpenAI.Codex`) {
		t.Fatalf("expected msstore app to never require admin")
	}

	infoAfter, _ := os.Stat(probeDir)
	entriesAfter, _ := os.ReadDir(probeDir)
	if !infoAfter.ModTime().Equal(infoBefore.ModTime()) || len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("ExternalUninstallNeedsAdmin must not write to disk: before=%d (%v) after=%d (%v)",
			len(entriesBefore), infoBefore.ModTime(), len(entriesAfter), infoAfter.ModTime())
	}

	// 2. Native standalone claude.exe (no node_modules, no npm) is removed cleanly without touching siblings.
	appHome := filepath.Join(t.TempDir(), "app")
	sibling := filepath.Join(probeDir, "other-tool.exe")
	if err := os.WriteFile(sibling, []byte("keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	if err := UninstallExternalNpmPackage(context.Background(), appHome, "@anthropic-ai/claude-code", "claude", keepFile, "windows", nil); err != nil {
		t.Fatalf("UninstallExternalNpmPackage(native claude.exe) failed: %v", err)
	}
	if _, err := os.Stat(keepFile); !os.IsNotExist(err) {
		t.Fatalf("expected native claude.exe removed, stat err=%v", err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatalf("expected sibling other-tool.exe preserved, err=%v", err)
	}

	// 3. Unix standalone claude binary (no node_modules) is also removed cleanly without touching siblings.
	unixBinDir := filepath.Join(t.TempDir(), ".local", "bin")
	_ = os.MkdirAll(unixBinDir, 0o755)
	unixClaude := filepath.Join(unixBinDir, "claude")
	unixSibling := filepath.Join(unixBinDir, "other")
	_ = os.WriteFile(unixClaude, []byte("#!/bin/sh\n"), 0o755)
	_ = os.WriteFile(unixSibling, []byte("#!/bin/sh\n"), 0o755)
	if err := UninstallExternalNpmPackage(context.Background(), appHome, "@anthropic-ai/claude-code", "claude", unixClaude, "linux", nil); err != nil {
		t.Fatalf("UninstallExternalNpmPackage(unix native claude) failed: %v", err)
	}
	if _, err := os.Stat(unixClaude); !os.IsNotExist(err) {
		t.Fatalf("expected unix native claude removed, stat err=%v", err)
	}
	if _, err := os.Stat(unixSibling); err != nil {
		t.Fatalf("expected unix sibling preserved, err=%v", err)
	}
}

func TestRemovePathsElevatedPinsPSModulePathAndEscapesSmartQuotes(t *testing.T) {
	orig := runElevatedWaitFn
	t.Cleanup(func() { runElevatedWaitFn = orig })
	var gotScript string
	runElevatedWaitFn = func(_ context.Context, _ string, args []string) (uint32, error) {
		gotScript = args[len(args)-1]
		return 0, nil
	}
	weird := `C:\O’'Brien\$(Write-Output PWNED)\dir`
	if err := removePathsElevated(context.Background(), []string{weird}); err != nil {
		t.Fatalf("removePathsElevated: %v", err)
	}
	if !strings.HasPrefix(gotScript, `$env:PSModulePath = [IO.Path]::Combine([Environment]::GetFolderPath('Windows'),'System32\WindowsPowerShell\v1.0\Modules'); `) {
		t.Fatalf("removePathsElevated missing PSModulePath pin:\n%s", gotScript)
	}
	if !strings.Contains(gotScript, `'C:\O’’''Brien\$(Write-Output PWNED)\dir'`) {
		t.Fatalf("removePathsElevated must double Unicode smart quotes:\n%s", gotScript)
	}
	if strings.Contains(gotScript, "Remove-Item") {
		t.Fatalf("removePathsElevated must not use PS 5.1 Remove-Item -Recurse (follows nested junctions):\n%s", gotScript)
	}
	if !strings.Contains(gotScript, `[IO.FileAttributes]::ReparsePoint`) ||
		!strings.Contains(gotScript, `[IO.Directory]::Delete($t)`) ||
		!strings.Contains(gotScript, `[IO.File]::Delete($t)`) {
		t.Fatalf("removePathsElevated must recursively guard ReparsePoint and unlink non-recursively:\n%s", gotScript)
	}

	// Execute the generated PowerShell script non-elevated against a real temp tree
	// containing a nested NTFS junction and a ReadOnly file to prove PS 5.1 does not
	// traverse into the junction target.
	root := t.TempDir()
	victimDir := filepath.Join(root, "victim")
	victimFile := filepath.Join(victimDir, "keep.txt")
	targetDir := filepath.Join(root, "pkg")
	nestedSub := filepath.Join(targetDir, "sub")
	roFile := filepath.Join(nestedSub, "readonly.txt")
	nestedJunction := filepath.Join(nestedSub, "link-to-victim")
	for _, d := range []string{victimDir, nestedSub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(victimFile, []byte("must-survive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roFile, []byte("ro"), 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roFile, 0o600) })
	if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", nestedJunction, victimDir).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}

	var capturedExe string
	var capturedArgs []string
	runElevatedWaitFn = func(_ context.Context, exe string, args []string) (uint32, error) {
		capturedExe = exe
		capturedArgs = append([]string(nil), args...)
		return 0, nil
	}
	if err := removePathsElevated(context.Background(), []string{targetDir}); err != nil {
		t.Fatalf("removePathsElevated(targetDir): %v", err)
	}
	if out, err := exec.Command(capturedExe, capturedArgs...).CombinedOutput(); err != nil {
		t.Fatalf("PS 5.1 Remove-SafePath execution failed: %v\n%s", err, string(out))
	}
	if _, err := os.Stat(targetDir); !os.IsNotExist(err) {
		t.Fatalf("expected targetDir %s removed, stat err=%v", targetDir, err)
	}
	data, err := os.ReadFile(victimFile)
	if err != nil || string(data) != "must-survive" {
		t.Fatalf("nested junction target was corrupted or deleted! data=%q err=%v", string(data), err)
	}
}

func TestIsProtectedWindowsDirStripsExtendedPrefix(t *testing.T) {
	for _, protected := range []string{
		`\\?\D:\Program Files\nodejs`,
		`\\?\D:\Program Files (x86)\Git`,
		`\\?\C:\Windows\System32`,
		`\\?\E:\ProgramData\chocolatey`,
	} {
		if !isProtectedWindowsDir(protected) {
			t.Fatalf("expected %q treated as protected Windows dir", protected)
		}
	}
	for _, unprotected := range []string{
		`\\?\`,
		`\\?\D:\Users\alice\tools`,
	} {
		if isProtectedWindowsDir(unprotected) {
			t.Fatalf("expected %q NOT treated as protected Windows dir", unprotected)
		}
	}
}

func TestExternalNpmShimPathsWindowsPreservesUnrelatedSiblings(t *testing.T) {
	root := t.TempDir()
	appHome := filepath.Join(root, "app")
	extNpm := filepath.Join(root, "ext-npm")
	if err := os.MkdirAll(extNpm, 0o755); err != nil {
		t.Fatal(err)
	}
	codexCmd := filepath.Join(extNpm, "codex.cmd")
	codexPS1 := filepath.Join(extNpm, "codex.ps1")
	unrelatedExe := filepath.Join(extNpm, "codex.exe")
	unrelatedStem := filepath.Join(extNpm, "codex")
	for _, f := range []struct {
		path string
		body string
	}{
		{codexCmd, "@echo off\n"},
		{codexPS1, "# ps1\n"},
		{unrelatedExe, "not-an-npm-shim"},
		{unrelatedStem, "not-a-posix-shim"},
	} {
		if err := os.WriteFile(f.path, []byte(f.body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", "")
	if err := UninstallExternalNpmPackage(context.Background(), appHome, "@openai/codex", "codex", codexCmd, "windows", nil); err != nil {
		t.Fatalf("UninstallExternalNpmPackage: %v", err)
	}
	for _, gone := range []string{codexCmd, codexPS1} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", gone, err)
		}
	}
	for _, kept := range []string{unrelatedExe, unrelatedStem} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected unrelated sibling %s preserved, err=%v", kept, err)
		}
	}

	// Genuine extensionless npm POSIX shim IS removed alongside .cmd/.ps1.
	extNpm2 := filepath.Join(root, "ext-npm-posix")
	if err := os.MkdirAll(extNpm2, 0o755); err != nil {
		t.Fatal(err)
	}
	codexCmd2 := filepath.Join(extNpm2, "codex.cmd")
	codexShim2 := filepath.Join(extNpm2, "codex")
	_ = os.WriteFile(codexCmd2, []byte("@echo off\n"), 0o755)
	_ = os.WriteFile(codexShim2, []byte("#!/bin/sh\nexec node \"$basedir/node_modules/@openai/codex/bin/codex.js\" \"$@\"\n"), 0o755)
	if err := UninstallExternalNpmPackage(context.Background(), appHome, "@openai/codex", "codex", codexCmd2, "windows", nil); err != nil {
		t.Fatalf("UninstallExternalNpmPackage with POSIX shim: %v", err)
	}
	if _, err := os.Stat(codexShim2); !os.IsNotExist(err) {
		t.Fatalf("expected genuine npm POSIX shim %s removed, err=%v", codexShim2, err)
	}
}
