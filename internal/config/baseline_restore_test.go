package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestRestoreFilesTOMLCreatedKeysPrunesEmptyParentsAndPreservesUserKeys(t *testing.T) {
	t.Run("deletes newly created TOML when only created keys exist", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.toml")
		backupDir := filepath.Join(home, config.BackupDirName)

		doc := map[string]any{
			"windows": map[string]any{
				"sandbox": "unelevated",
			},
		}
		newData, err := config.MarshalTOMLDoc(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Codex",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{
				{
					Key:         "config.toml",
					TargetPath:  cfgPath,
					Scope:       config.ScopeConfigHome,
					OrigExisted: false,
					NewData:     newData,
					CreatedKeys: []string{"windows.sandbox"},
				},
			},
		}); err != nil {
			t.Fatalf("CommitFiles failed: %v", err)
		}

		if err := config.RestoreFiles(config.RestoreRequest{
			ClientDisplayName: "Codex",
			ConfigHome:        home,
			BackupDir:         backupDir,
			Force:             false,
		}); err != nil {
			t.Fatalf("RestoreFiles failed: %v", err)
		}

		if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be deleted after removing all created keys, stat err=%v", cfgPath, err)
		}
		if _, err := os.Stat(backupDir); !os.IsNotExist(err) {
			t.Fatalf("expected backupDir %s to be removed, stat err=%v", backupDir, err)
		}
	})

	t.Run("removes created nested keys and prunes empty parent table while keeping user TOML keys", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.toml")
		backupDir := filepath.Join(home, config.BackupDirName)

		initData, err := config.MarshalTOMLDoc(map[string]any{
			"windows": map[string]any{"sandbox": "unelevated"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Codex",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{
				{
					Key:         "config.toml",
					TargetPath:  cfgPath,
					Scope:       config.ScopeConfigHome,
					OrigExisted: false,
					NewData:     initData,
					CreatedKeys: []string{"windows.sandbox"},
				},
			},
		}); err != nil {
			t.Fatalf("CommitFiles failed: %v", err)
		}

		// User later adds custom TOML settings into the newly created file.
		userMerged := string(initData) + "\n[mcp_servers.demo]\ncommand = \"npx\"\n"
		if err := os.WriteFile(cfgPath, []byte(userMerged), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := config.RestoreFiles(config.RestoreRequest{
			ClientDisplayName: "Codex",
			ConfigHome:        home,
			BackupDir:         backupDir,
			Force:             false,
		}); err != nil {
			t.Fatalf("RestoreFiles failed: %v", err)
		}

		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("expected config.toml to be preserved with user keys: %v", err)
		}
		content := string(raw)
		if strings.Contains(content, "windows") || strings.Contains(content, "sandbox") {
			t.Fatalf("expected windows.sandbox and empty [windows] table to be pruned, got:\n%s", content)
		}
		if !strings.Contains(content, "mcp_servers") || !strings.Contains(content, "npx") {
			t.Fatalf("expected user mcp_servers section to be preserved, got:\n%s", content)
		}
	})
}

func TestRestoreFilesJSONCreatedKeysPrunesEmptyParentMap(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, "settings.json")
	backupDir := filepath.Join(home, config.BackupDirName)

	initData, err := config.MarshalJSONObject(map[string]any{
		"env": map[string]any{"CLAUDE_CODE_GIT_BASH_PATH": `C:\git\usr\bin\bash.exe`},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.CommitFiles(config.CommitRequest{
		ClientDisplayName: "Claude Code",
		BackupDir:         backupDir,
		Files: []config.StagedWrite{
			{
				Key:         "settings.json",
				TargetPath:  settingsPath,
				Scope:       config.ScopeConfigHome,
				OrigExisted: false,
				NewData:     initData,
				CreatedKeys: []string{"env.CLAUDE_CODE_GIT_BASH_PATH"},
			},
		},
	}); err != nil {
		t.Fatalf("CommitFiles failed: %v", err)
	}

	if err := config.RestoreFiles(config.RestoreRequest{
		ClientDisplayName: "Claude Code",
		ConfigHome:        home,
		BackupDir:         backupDir,
		Force:             false,
	}); err != nil {
		t.Fatalf("RestoreFiles failed: %v", err)
	}

	if _, err := os.Stat(settingsPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted after pruning empty env parent map, stat err=%v", settingsPath, err)
	}
}
