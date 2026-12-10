package claude

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
	"github.com/dingjiai/agent-onboard/internal/netutil"
	"github.com/dingjiai/agent-onboard/internal/ui"
)

func TestClaudeWriterNetworkLifecycleAndSOCKSReject(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	w.StatePath = filepath.Join(home, ".claude.json")

	// Initial inherit on nonexistent settings.json must be no-op (no empty file or backup).
	if _, err := w.WriteNetwork(config.NetworkOptions{Mode: config.NetworkModeInherit}); err != nil {
		t.Fatalf("initial inherit failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, settingsFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inherit on missing settings.json should not create file, err=%v", err)
	}

	// SOCKS5 / SOCKS5H must be rejected with bilingual UserError.
	for _, bad := range []string{"socks5://127.0.0.1:10808", "socks5h://u:p@127.0.0.1:1080"} {
		_, err := w.WriteNetwork(config.NetworkOptions{Mode: config.NetworkModeProxy, ProxyURL: bad})
		var ue *ui.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("expected UserError rejecting %s, got %v", bad, err)
		}
	}

	// Write proxy with credentials -> verify redaction on ReadNetwork & preservation of user keys.
	if _, err := w.WriteNetwork(config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://alice:p%40ss@127.0.0.1:7897",
	}); err != nil {
		t.Fatalf("WriteNetwork(proxy) failed: %v", err)
	}
	st, err := w.ReadNetwork()
	if err != nil {
		t.Fatalf("ReadNetwork failed: %v", err)
	}
	if st.Mode != config.NetworkModeProxy || st.NoProxy != netutil.DefaultLoopbackNoProxy {
		t.Fatalf("unexpected proxy status: %+v", st)
	}
	if strings.Contains(st.ProxyURL, "p%40ss") || st.RawProxyURL != "http://alice:p%40ss@127.0.0.1:7897" {
		t.Fatalf("credential redaction/raw split broken: %+v", st)
	}
	jBytes, _ := json.Marshal(st)
	if strings.Contains(string(jBytes), "p%40ss") || strings.Contains(string(jBytes), "alice") {
		t.Fatalf("JSON serialization leaked proxy credentials: %s", string(jBytes))
	}

	// Switch to direct with OfflineTuning=true -> NO_PROXY="*" + skipWebFetchPreflight=true
	if _, err := w.WriteNetwork(config.NetworkOptions{Mode: config.NetworkModeDirect, OfflineTuning: true}); err != nil {
		t.Fatalf("WriteNetwork(direct) failed: %v", err)
	}
	st, err = w.ReadNetwork()
	if err != nil || st.Mode != config.NetworkModeDirect || st.NoProxy != "*" || !st.OfflineTuning {
		t.Fatalf("expected symmetric direct+offline status, got %+v err=%v", st, err)
	}

	// Switch to direct with OfflineTuning=false -> still symmetric direct via NO_PROXY="*"
	if _, err := w.WriteNetwork(config.NetworkOptions{Mode: config.NetworkModeDirect, OfflineTuning: false}); err != nil {
		t.Fatalf("WriteNetwork(direct no-offline) failed: %v", err)
	}
	st, err = w.ReadNetwork()
	if err != nil || st.Mode != config.NetworkModeDirect || st.NoProxy != "*" || st.OfflineTuning {
		t.Fatalf("expected direct without offline tuning, got %+v err=%v", st, err)
	}

	// Switch back to inherit -> immediately unbinds newly created settings.json and backup dir with zero trace.
	if _, err := w.WriteNetwork(config.NetworkOptions{Mode: config.NetworkModeInherit}); err != nil {
		t.Fatalf("WriteNetwork(inherit) failed: %v", err)
	}
	if st, err := w.ReadNetwork(); err != nil || st.Mode != config.NetworkModeInherit {
		t.Fatalf("expected inherit status, got %+v err=%v", st, err)
	}
	if _, err := os.Stat(filepath.Join(home, settingsFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected settings.json removed immediately on zero-trace Inherit, err=%v", err)
	}
	if _, err := os.Stat(w.BackupDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected backup dir removed immediately on zero-trace Inherit, err=%v", err)
	}
}

func TestClaudeWriterWriteNetworkPreservesUserSkipWebFetchPreflight(t *testing.T) {
	home := t.TempDir()
	w := NewClaudeWriter(home)
	w.StatePath = filepath.Join(home, ".claude.json")
	settingsPath := filepath.Join(home, settingsFileName)
	if err := os.WriteFile(settingsPath, []byte(`{"skipWebFetchPreflight":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteNetwork(config.NetworkOptions{
		Mode:     config.NetworkModeProxy,
		ProxyURL: "http://127.0.0.1:7897",
	}); err != nil {
		t.Fatalf("WriteNetwork(proxy) failed: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := config.ParseJSONObject(raw, settingsFileName)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := obj["skipWebFetchPreflight"].(bool); !ok || !v {
		t.Fatalf("user-configured skipWebFetchPreflight was deleted by WriteNetwork(proxy): %v", obj)
	}
}
