package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestCodexWriterEnsureBaselineAndZeroTraceRestore(t *testing.T) {
	t.Run("no-op on Linux creates neither config.toml nor backup dir", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), ".codex")
		w := NewCodexWriter(home)
		res, err := w.EnsureBaseline(config.BaselineOptions{TargetOS: "linux"})
		if err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}
		if len(res.WrittenPaths) != 0 || res.BackupDir != "" {
			t.Fatalf("expected empty result on linux, got %+v", res)
		}
		if _, err := os.Stat(home); !os.IsNotExist(err) {
			t.Fatalf("expected %s not to be created on linux no-op, err=%v", home, err)
		}
	})

	t.Run("writes windows.sandbox without touching auth.json and preserves user keys on Restore", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), ".codex")
		w := NewCodexWriter(home)

		res, err := w.EnsureBaseline(config.BaselineOptions{TargetOS: "windows"})
		if err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}
		if len(res.WrittenPaths) != 1 || res.BackupDir == "" {
			t.Fatalf("expected 1 written path and BackupDir, got %+v", res)
		}
		if _, err := os.Stat(filepath.Join(home, authFileName)); !os.IsNotExist(err) {
			t.Fatalf("EnsureBaseline must never create auth.json, stat err=%v", err)
		}

		// Second call is a pure no-op.
		res2, err := w.EnsureBaseline(config.BaselineOptions{TargetOS: "windows"})
		if err != nil {
			t.Fatalf("second EnsureBaseline failed: %v", err)
		}
		if len(res2.WrittenPaths) != 0 || res2.BackupDir != "" {
			t.Fatalf("expected no-op on second EnsureBaseline, got %+v", res2)
		}

		// User adds custom TOML key; Restore(Force: false) removes windows.sandbox & empty [windows] while keeping user key.
		cfgPath := filepath.Join(home, configFileName)
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, append(raw, []byte("\n[projects.\"/demo\"]\ntrust_level = \"trusted\"\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}
		after, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("expected config.toml with user keys to remain: %v", err)
		}
		if strings.Contains(string(after), "windows") || strings.Contains(string(after), "sandbox") {
			t.Fatalf("expected windows.sandbox and empty [windows] to be removed, got:\n%s", string(after))
		}
		if !strings.Contains(string(after), "trust_level") {
			t.Fatalf("expected user projects section to remain, got:\n%s", string(after))
		}
	})

	t.Run("EnsureBaseline followed by Write followed by Restore leaves zero files when none existed", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), ".codex")
		w := NewCodexWriter(home)

		if _, err := w.EnsureBaseline(config.BaselineOptions{TargetOS: "windows"}); err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.openai.com/v1",
			APIKey:   "sk-test-codex-1234567890",
			Model:    "gpt-5-codex",
			TargetOS: "windows",
		}); err != nil {
			t.Fatalf("Write failed: %v", err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}

		if _, err := os.Stat(filepath.Join(home, configFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected config.toml to be deleted after Restore, err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(home, authFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected auth.json to be deleted after Restore, err=%v", err)
		}
		if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
			t.Fatalf("expected backup dir to be removed, err=%v", err)
		}
	})

	t.Run("EnsureBaseline preserves first-touch bak snapshot across subsequent Write and Restore", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), ".codex")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		origTOML := "approval_policy = \"on-request\"\n"
		if err := os.WriteFile(filepath.Join(home, configFileName), []byte(origTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		w := NewCodexWriter(home)

		if _, err := w.EnsureBaseline(config.BaselineOptions{TargetOS: "windows"}); err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.openai.com/v1",
			APIKey:   "sk-test-codex-1234567890",
			Model:    "gpt-5-codex",
			TargetOS: "windows",
		}); err != nil {
			t.Fatalf("Write failed: %v", err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(home, configFileName))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != origTOML {
			t.Fatalf("expected original config.toml %q, got %q", origTOML, string(got))
		}
		if _, err := os.Stat(filepath.Join(home, authFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected newly created auth.json to be removed on Restore, err=%v", err)
		}
	})

	t.Run("EnsureBaseline then user mcp_servers then Write then Restore preserves mcp_servers and removes all managed keys", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), ".codex")
		w := NewCodexWriter(home)

		if _, err := w.EnsureBaseline(config.BaselineOptions{TargetOS: "windows"}); err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}

		// User adds custom mcp_servers to the baseline-created config.toml before running Write.
		cfgPath := filepath.Join(home, configFileName)
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		withUser := append(raw, []byte("\n[mcp_servers.local]\ncommand = \"npx\"\n")...)
		if err := os.WriteFile(cfgPath, withUser, 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.openai.com/v1",
			APIKey:   "sk-test-codex-1234567890",
			Model:    "gpt-5-codex",
			TargetOS: "windows",
		}); err != nil {
			t.Fatalf("Write failed: %v", err)
		}

		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}

		afterRaw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("expected config.toml with user mcp_servers to be preserved: %v", err)
		}
		after := string(afterRaw)
		if !strings.Contains(after, "mcp_servers") || !strings.Contains(after, "npx") {
			t.Fatalf("expected user mcp_servers to be preserved, got:\n%s", after)
		}
		for _, forbidden := range []string{"model_provider", "model_providers", "gpt-5-codex", "windows", "sandbox"} {
			if strings.Contains(after, forbidden) {
				t.Fatalf("expected managed key %s to be removed, got:\n%s", forbidden, after)
			}
		}
		if _, err := os.Stat(filepath.Join(home, authFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected newly created auth.json with only OPENAI_API_KEY to be removed on Restore, err=%v", err)
		}
	})
}
