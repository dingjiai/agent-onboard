package codex

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestCodexWriterNetworkZeroTraceAndNoConfigTOMLPollution(t *testing.T) {
	home := t.TempDir()
	w := NewCodexWriter(home)

	// SOCKS5 / SOCKS5H must be rejected with bilingual UserError to avoid Node 22/24 crash.
	for _, bad := range []string{"socks5://127.0.0.1:10808", "socks5h://bob:s3cr%40t@127.0.0.1:10808"} {
		_, err := w.WriteNetwork(config.NetworkOptions{Mode: config.NetworkModeProxy, ProxyURL: bad})
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected UserError rejecting %s, got %v", bad, err)
		}
	}

	// Write HTTP proxy with credentials -> must NOT create or touch config.toml.
	if _, err := w.WriteNetwork(config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://bob:s3cr%40t@127.0.0.1:7897",
	}); err != nil {
		t.Fatalf("WriteNetwork(proxy) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, configFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config.toml must not be created by WriteNetwork, err=%v", err)
	}
	st, err := w.ReadNetwork()
	if err != nil || st.Mode != config.NetworkModeProxy || strings.Contains(st.ProxyURL, "s3cr") || st.RawProxyURL != "http://bob:s3cr%40t@127.0.0.1:7897" {
		t.Fatalf("unexpected ReadNetwork status: %+v err=%v", st, err)
	}

	// Proxy -> Inherit -> Restore() must be idempotent and leave zero trace.
	if _, err := w.WriteNetwork(config.NetworkOptions{Mode: config.NetworkModeInherit}); err != nil {
		t.Fatalf("WriteNetwork(inherit) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, networkFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected sidecar removed on inherit, err=%v", err)
	}
	if err := w.Restore(config.RestoreOptions{}); err != nil {
		t.Fatalf("Restore after Proxy->Inherit failed: %v", err)
	}
	if _, err := os.Stat(w.BackupDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected backup dir removed on Restore, err=%v", err)
	}
}
