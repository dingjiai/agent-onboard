package install

import (
	"archive/zip"
	"bytes"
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

func buildFlatPwshZip(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range map[string]string{
		"pwsh.exe":           "mock-pwsh-binary",
		"pwsh.dll":           "mock-pwsh-dll",
		"Modules/README.txt": "ok",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func TestPwshInstallerMirrorFailoverSHA256FlatExtractAndState(t *testing.T) {
	zipBytes, validSHA := buildFlatPwshZip(t)

	var deadHits, tamperedHits, liveHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/dead/"):
			deadHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		case strings.HasPrefix(r.URL.Path, "/tampered/"):
			tamperedHits.Add(1)
			_, _ = w.Write([]byte("tampered-zip-bytes"))
		case r.URL.Path == "/mirror/v7.7.1/PowerShell-7.7.1-win-x64.zip":
			liveHits.Add(1)
			_, _ = w.Write(zipBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	appHome := t.TempDir()
	st := state.New("0.3.0-test")
	store := &spyPathStore{val: `C:\Windows\System32`}

	// 1. Tampered-only mirror must fail closed on SHA-256 mismatch.
	badInst := &PwshInstaller{
		AppHome:        appHome,
		State:          st,
		MirrorBaseURL:  srv.URL + "/tampered",
		ExpectedSHA256: validSHA,
		HTTPClient:     srv.Client(),
		PathStore:      store,
		TargetOS:       "windows",
		TargetArch:     "amd64",
	}
	if err := badInst.Install(context.Background()); err == nil {
		t.Fatal("expected SHA-256 mismatch to fail closed")
	}
	if _, err := os.Stat(RuntimeDir(appHome, "pwsh")); !os.IsNotExist(err) {
		t.Fatal("expected no runtimes/pwsh after SHA-256 mismatch")
	}

	// 2. Failover from dead + tampered mirror to healthy mirror, flat extraction (StripTopDir=false), self-check, PATH & state.
	var probedBin string
	inst := &PwshInstaller{
		AppHome:        appHome,
		State:          st,
		Mirrors:        []string{srv.URL + "/dead", srv.URL + "/tampered", srv.URL + "/mirror"},
		ExpectedSHA256: validSHA,
		HTTPClient:     srv.Client(),
		PathStore:      store,
		TargetOS:       "windows",
		TargetArch:     "amd64",
		Runner: func(_ context.Context, name string, args []string, _ []string) (string, error) {
			probedBin = name
			return "7.7.1\n", nil
		},
	}
	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("PwshInstaller.Install failed: %v", err)
	}
	if deadHits.Load() == 0 || tamperedHits.Load() == 0 || liveHits.Load() != 1 {
		t.Fatalf("unexpected mirror hit counts: dead=%d tampered=%d live=%d", deadHits.Load(), tamperedHits.Load(), liveHits.Load())
	}
	if !strings.HasSuffix(strings.ToLower(probedBin), "pwsh.exe") {
		t.Fatalf("expected self-check to probe pwsh.exe, got %q", probedBin)
	}
	if _, err := os.Stat(PwshExePath(appHome)); err != nil {
		t.Fatalf("expected managed pwsh.exe at %s: %v", PwshExePath(appHome), err)
	}
	if _, err := os.Stat(filepath.Join(RuntimeDir(appHome, "pwsh"), "Modules", "README.txt")); err != nil {
		t.Fatalf("expected flat extraction to preserve Modules/README.txt: %v", err)
	}
	rt := st.Runtimes["pwsh"]
	if rt == nil || rt.Version != "7.7.1" {
		t.Fatalf("unexpected state runtime record: %+v", rt)
	}
	if !strings.Contains(strings.ToLower(store.val), strings.ToLower(RuntimeDir(appHome, "pwsh"))) {
		t.Fatalf("expected user PATH to contain %s, got %q", RuntimeDir(appHome, "pwsh"), store.val)
	}
}
