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
	"time"

	"github.com/dingjiai/agent-onboard/internal/download"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/state"
)

func TestRankedMirrorFailoverWhenFastestReturns404OnDownload(t *testing.T) {
	netutil.ResetMirrorRankCache()
	t.Cleanup(netutil.ResetMirrorRankCache)

	payload := []byte("portable-git-sfx-payload-verified")
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	var fastGetHits, secondGetHits atomic.Int32
	// Fastest mirror passes HEAD probe (200) quickly, but returns 404 on full GET download.
	fastFlaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		fastGetHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer fastFlaky.Close()

	// Second mirror is slightly slower on HEAD probe, but serves valid payload on GET.
	secondHealthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			time.Sleep(80 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			return
		}
		secondGetHits.Add(1)
		_, _ = w.Write(payload)
	}))
	defer secondHealthy.Close()

	origDefaults := DefaultGitMirrors
	DefaultGitMirrors = []string{secondHealthy.URL, fastFlaky.URL}
	t.Cleanup(func() { DefaultGitMirrors = origDefaults })

	prevRetryDelay := download.RetryBaseDelay
	download.RetryBaseDelay = time.Millisecond
	t.Cleanup(func() { download.RetryBaseDelay = prevRetryDelay })

	appHome := t.TempDir()
	st := state.New("0.1.0-test")
	inst := &GitInstaller{
		AppHome:        appHome,
		State:          st,
		UsedByAgent:    "claude",
		ExpectedSHA256: wantSHA,
		HTTPClient:     fastFlaky.Client(),
		PathStore:      &spyPathStore{val: ""},
		TargetOS:       "windows",
		TargetArch:     "amd64",
		ExtractFn: func(_ context.Context, _ string, stageDir string) error {
			for _, rel := range []string{
				filepath.Join("bin", "bash.exe"),
				filepath.Join("usr", "bin", "bash.exe"),
				filepath.Join("cmd", "git.exe"),
			} {
				p := filepath.Join(stageDir, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(p, []byte("ok"), 0o755); err != nil {
					return err
				}
			}
			return nil
		},
		Runner: func(_ context.Context, _ string, _ []string, _ []string) (string, error) {
			return "git version 2.56.1.windows.2", nil
		},
	}

	if err := inst.Install(context.Background()); err != nil {
		t.Fatalf("GitInstaller.Install failed: %v", err)
	}
	if fastGetHits.Load() < 1 || secondGetHits.Load() != 1 {
		t.Fatalf("expected fastest mirror tried first then failover to second: fastGets=%d secondGets=%d", fastGetHits.Load(), secondGetHits.Load())
	}

	// Verify state.json contains zero persisted mirror URLs.
	rawState, err := os.ReadFile(filepath.Join(appHome, "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	if strings.Contains(string(rawState), fastFlaky.URL) || strings.Contains(string(rawState), secondHealthy.URL) {
		t.Fatalf("state.json must not persist mirror URLs, got: %s", string(rawState))
	}
}
