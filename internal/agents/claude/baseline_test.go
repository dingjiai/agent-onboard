package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestClaudeWriterEnsureBaselineIdempotentAndSetIfAbsent(t *testing.T) {
	t.Run("creates baseline on Windows and is idempotent on repeat", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, ".claude")
		statePath := filepath.Join(root, ".claude.json")
		w := &ClaudeWriter{Home: home, StatePath: statePath}

		bashPath := filepath.Join(root, "git", "usr", "bin", "bash.exe")
		res, err := w.EnsureBaseline(config.BaselineOptions{
			TargetOS:    "windows",
			GitBashPath: bashPath,
		})
		if err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}
		if len(res.WrittenPaths) != 2 || res.BackupDir == "" {
			t.Fatalf("expected 2 written paths and BackupDir, got %+v", res)
		}

		// Second call must be a complete no-op.
		res2, err := w.EnsureBaseline(config.BaselineOptions{
			TargetOS:    "windows",
			GitBashPath: filepath.Join(root, "other", "bash.exe"),
		})
		if err != nil {
			t.Fatalf("second EnsureBaseline failed: %v", err)
		}
		if len(res2.WrittenPaths) != 0 || res2.BackupDir != "" {
			t.Fatalf("expected zero-side-effect no-op on second EnsureBaseline, got %+v", res2)
		}

		// User adds custom field to settings.json; Restore(Force: false) removes only created keys.
		settingsPath := filepath.Join(home, settingsFileName)
		raw, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := config.ParseJSONObject(raw, settingsFileName)
		if err != nil {
			t.Fatal(err)
		}
		obj["theme"] = "dark"
		updated, err := config.MarshalJSONObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settingsPath, updated, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}

		// .claude.json had no user keys -> removed completely.
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, err=%v", statePath, err)
		}
		// settings.json had user "theme" -> kept, with env.CLAUDE_CODE_GIT_BASH_PATH and empty env pruned.
		afterRaw, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatalf("expected settings.json with user key to remain: %v", err)
		}
		afterStr := string(afterRaw)
		if strings.Contains(afterStr, "CLAUDE_CODE_GIT_BASH_PATH") || strings.Contains(afterStr, `"env"`) {
			t.Fatalf("expected env.CLAUDE_CODE_GIT_BASH_PATH and empty env to be pruned, got:\n%s", afterStr)
		}
		if !strings.Contains(afterStr, `"theme": "dark"`) {
			t.Fatalf("expected user theme key to be preserved, got:\n%s", afterStr)
		}
	})

	t.Run("zero side effects when all baseline values already exist", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, ".claude")
		statePath := filepath.Join(root, ".claude.json")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, []byte(`{"hasCompletedOnboarding":false}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, settingsFileName), []byte(`{"env":{"CLAUDE_CODE_GIT_BASH_PATH":"C:\\custom\\bash.exe"}}`), 0o600); err != nil {
			t.Fatal(err)
		}

		w := &ClaudeWriter{Home: home, StatePath: statePath}
		res, err := w.EnsureBaseline(config.BaselineOptions{
			TargetOS:    "windows",
			GitBashPath: `C:\managed\bash.exe`,
		})
		if err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}
		if len(res.WrittenPaths) != 0 || res.BackupDir != "" {
			t.Fatalf("expected empty result on no-op, got %+v", res)
		}
		if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
			t.Fatalf("expected no backup directory created on no-op, stat err=%v", err)
		}
	})

	t.Run("EnsureBaseline followed by Write followed by Restore restores completely to pre-baseline state", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, ".claude")
		statePath := filepath.Join(root, ".claude.json")
		w := &ClaudeWriter{Home: home, StatePath: statePath}

		if _, err := w.EnsureBaseline(config.BaselineOptions{
			TargetOS:    "windows",
			GitBashPath: `C:\managed\usr\bin\bash.exe`,
		}); err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}

		if _, err := w.Write(config.WriteOptions{
			BaseURL:     "https://api.anthropic.com",
			APIKey:      "sk-ant-test-key-12345678901234567890",
			Model:       "claude-sonnet-4-5",
			TargetOS:    "windows",
			AuthMode:    config.AuthModeXAPIKey,
			GitBashPath: `C:\managed\usr\bin\bash.exe`,
		}); err != nil {
			t.Fatalf("Write failed: %v", err)
		}

		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}

		if _, err := os.Stat(filepath.Join(home, settingsFileName)); !os.IsNotExist(err) {
			t.Fatalf("expected settings.json to be completely deleted after Restore, err=%v", err)
		}
		if _, err := os.Stat(statePath); !os.IsNotExist(err) {
			t.Fatalf("expected .claude.json to be completely deleted after Restore, err=%v", err)
		}
		if _, err := os.Stat(w.BackupDir()); !os.IsNotExist(err) {
			t.Fatalf("expected backup dir to be removed after Restore, err=%v", err)
		}
	})

	t.Run("EnsureBaseline preserves first-touch bak snapshot across subsequent Write and Restore", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, ".claude")
		statePath := filepath.Join(root, ".claude.json")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		origSettings := "{\"theme\":\"solarized\"}\n"
		if err := os.WriteFile(filepath.Join(home, settingsFileName), []byte(origSettings), 0o600); err != nil {
			t.Fatal(err)
		}
		w := &ClaudeWriter{Home: home, StatePath: statePath}

		if _, err := w.EnsureBaseline(config.BaselineOptions{
			TargetOS:    "windows",
			GitBashPath: `C:\managed\usr\bin\bash.exe`,
		}); err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}
		if _, err := w.Write(config.WriteOptions{
			BaseURL:  "https://api.anthropic.com",
			APIKey:   "sk-ant-test-key-12345678901234567890",
			Model:    "claude-sonnet-4-5",
			TargetOS: "windows",
		}); err != nil {
			t.Fatalf("Write failed: %v", err)
		}
		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(home, settingsFileName))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != origSettings {
			t.Fatalf("expected exact original settings.json %q, got %q", origSettings, string(got))
		}
	})

	t.Run("EnsureBaseline then user custom theme then Write then Restore preserves user theme and removes all managed keys", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, ".claude")
		statePath := filepath.Join(root, ".claude.json")
		w := &ClaudeWriter{Home: home, StatePath: statePath}

		if _, err := w.EnsureBaseline(config.BaselineOptions{
			TargetOS:    "windows",
			GitBashPath: `C:\managed\usr\bin\bash.exe`,
		}); err != nil {
			t.Fatalf("EnsureBaseline failed: %v", err)
		}

		// User adds custom theme to the baseline-created settings.json before running Write.
		settingsPath := filepath.Join(home, settingsFileName)
		raw, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := config.ParseJSONObject(raw, settingsFileName)
		if err != nil {
			t.Fatal(err)
		}
		obj["theme"] = "nord"
		withUser, err := config.MarshalJSONObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settingsPath, withUser, 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := w.Write(config.WriteOptions{
			BaseURL:     "https://api.anthropic.com",
			APIKey:      "sk-ant-test-key-12345678901234567890",
			Model:       "claude-sonnet-4-5",
			TargetOS:    "windows",
			AuthMode:    config.AuthModeXAPIKey,
			GitBashPath: `C:\managed\usr\bin\bash.exe`,
		}); err != nil {
			t.Fatalf("Write failed: %v", err)
		}

		if err := w.Restore(config.RestoreOptions{Force: false}); err != nil {
			t.Fatalf("Restore failed: %v", err)
		}

		afterRaw, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatalf("expected settings.json with user theme to be preserved: %v", err)
		}
		after := string(afterRaw)
		if !strings.Contains(after, `"theme": "nord"`) {
			t.Fatalf("expected user theme to be preserved, got:\n%s", after)
		}
		for _, forbidden := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL", "CLAUDE_CODE_GIT_BASH_PATH", `"model"`, `"env"`} {
			if strings.Contains(after, forbidden) {
				t.Fatalf("expected managed key %s to be removed, got:\n%s", forbidden, after)
			}
		}
	})
}
