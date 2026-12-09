package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/state"
)

func TestBuildPortableGitSFXArgsEscapesBackslashes(t *testing.T) {
	args := BuildPortableGitSFXArgs(`C:\Users\Alice\AppData\Local\agent-onboard\runtimes\git.staging`)
	if len(args) != 3 || args[0] != "-y" || args[1] != "-gm2" {
		t.Fatalf("unexpected SFX flags: %v", args)
	}
	if !strings.HasPrefix(args[2], "-InstallPath=") {
		t.Fatalf("missing -InstallPath= prefix: %v", args)
	}
}

func TestGitInstallerMirrorFailoverSHA256AndUninstallGC(t *testing.T) {
	payload := []byte("fake-portable-git-7z-sfx-payload-v2.56.1.2")
	sum := sha256.Sum256(payload)
	validSHA := hex.EncodeToString(sum[:])

	var deadHits, liveHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/dead/"):
			deadHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case strings.HasPrefix(r.URL.Path, "/mirror/v2.56.1.windows.2/PortableGit-2.56.1.2-64-bit.7z.exe"):
			liveHits.Add(1)
			_, _ = w.Write(payload)
		case strings.HasPrefix(r.URL.Path, "/tampered/"):
			_, _ = w.Write([]byte("corrupted-bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	st := state.New("0.2.0-test")
	store := &spyPathStore{val: `C:\Windows\System32`}

	populateStage := func(stageDir string) error {
		for _, rel := range []string{
			filepath.Join("bin", "bash.exe"),
			filepath.Join("usr", "bin", "bash.exe"),
			filepath.Join("usr", "bin", "cygpath.exe"),
			filepath.Join("cmd", "git.exe"),
		} {
			p := filepath.Join(stageDir, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte("exe"), 0o755); err != nil {
				return err
			}
		}
		return nil
	}

	// 1. Tampered SHA-256 must fail closed and leave no runtimes/git directory.
	badInst := &GitInstaller{
		AppHome:        appHome,
		State:          st,
		UsedByAgent:    "claude",
		MirrorBaseURL:  srv.URL + "/tampered",
		ExpectedSHA256: validSHA,
		HTTPClient:     srv.Client(),
		PathStore:      store,
		TargetOS:       "windows",
		TargetArch:     "amd64",
	}
	if err := badInst.Install(context.Background()); err == nil {
		t.Fatalf("expected SHA-256 mismatch to fail closed")
	}
	if _, err := os.Stat(RuntimeDir(appHome, "git")); !os.IsNotExist(err) {
		t.Fatalf("expected no runtimes/git after SHA-256 mismatch")
	}

	// 2. Primary mirror 502 -> secondary mirror succeeds, verifies SHA-256, runs SFX via Runner, registers PATH & state.
	var seenSFXArgs []string
	inst := &GitInstaller{
		AppHome:        appHome,
		State:          st,
		UsedByAgent:    "claude",
		Mirrors:        []string{srv.URL + "/dead", srv.URL + "/mirror"},
		ExpectedSHA256: validSHA,
		HTTPClient:     srv.Client(),
		PathStore:      store,
		TargetOS:       "windows",
		TargetArch:     "amd64",
		Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
			if len(args) == 3 && args[0] == "-y" && args[1] == "-gm2" {
				seenSFXArgs = append([]string(nil), args...)
				if err := populateStage(RuntimeDir(appHome, "git") + ".staging"); err != nil {
					return "", err
				}
				return "", nil
			}
			if strings.HasSuffix(name, "git.exe") {
				return "git version 2.56.1.windows.2\n", nil
			}
			return "GNU bash, version 5.2.37(1)-release\n", nil
		},
	}

	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("GitInstaller.Install failed: %v", err)
	}
	if deadHits.Load() == 0 || liveHits.Load() != 1 {
		t.Fatalf("expected failover from dead mirror to live mirror, got dead=%d live=%d", deadHits.Load(), liveHits.Load())
	}
	if len(seenSFXArgs) != 3 || seenSFXArgs[0] != "-y" || seenSFXArgs[1] != "-gm2" {
		t.Fatalf("expected silent 7zsfx flags, got %v", seenSFXArgs)
	}
	bashPath := GitBashPath(appHome)
	if _, err := os.Stat(bashPath); err != nil {
		t.Fatalf("expected managed bash.exe at %s: %v", bashPath, err)
	}
	gitCmdDir := GitCmdDir(appHome)
	if !strings.Contains(store.val, gitCmdDir) {
		t.Fatalf("expected %s added to user PATH, got %q", gitCmdDir, store.val)
	}
	rt := st.Runtimes["git"]
	if rt == nil || len(rt.UsedBy) != 1 || rt.UsedBy[0] != "claude" {
		t.Fatalf("expected state runtimes[git].UsedBy=[claude], got %+v", rt)
	}

	// 3. Uninstalling Claude garbage-collects runtimes/git and removes gitCmdDir from user PATH!
	st.EnsureAgent("claude").RequiredRuntimes = []string{"git"}
	if _, err := UninstallAgent(context.Background(), appHome, "claude", st, UninstallOptions{PathStore: store}); err != nil {
		t.Fatalf("UninstallAgent(claude): %v", err)
	}
	if _, err := os.Stat(RuntimeDir(appHome, "git")); !os.IsNotExist(err) {
		t.Fatalf("expected runtimes/git removed on Claude uninstall")
	}
	if strings.Contains(store.val, gitCmdDir) {
		t.Fatalf("expected %s removed from user PATH after uninstall, got %q", gitCmdDir, store.val)
	}
}
