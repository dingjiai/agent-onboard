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

func TestRestorePreExistingFileKeyLevelPreservesAdditionsAndTOMLComments(t *testing.T) {
	t.Run("preserves user additions after first touch when Force=false", func(t *testing.T) {
		home := t.TempDir()
		settingsPath := filepath.Join(home, "settings.json")
		backupDir := filepath.Join(home, config.BackupDirName)

		orig := []byte("{\n  \"theme\": \"dark\"\n}\n")
		if err := os.WriteFile(settingsPath, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		updated, err := config.MarshalJSONObject(map[string]any{
			"theme": "dark",
			"model": "deepseek-chat",
			"env":   map[string]any{"ANTHROPIC_API_KEY": "sk-test"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Claude Code",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:         "settings.json",
				TargetPath:  settingsPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    orig,
				OrigExisted: true,
				NewData:     updated,
				CreatedKeys: []string{"model", "env.ANTHROPIC_API_KEY"},
			}},
		}); err != nil {
			t.Fatalf("CommitFiles failed: %v", err)
		}

		// User later adds mcpServers into the pre-existing file.
		afterUser, _ := config.MarshalJSONObject(map[string]any{
			"theme":      "dark",
			"model":      "deepseek-chat",
			"env":        map[string]any{"ANTHROPIC_API_KEY": "sk-test"},
			"mcpServers": map[string]any{"github": map[string]any{"command": "npx"}},
		})
		if err := os.WriteFile(settingsPath, afterUser, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := config.RestoreFiles(config.RestoreRequest{
			ClientDisplayName: "Claude Code",
			ConfigHome:        home,
			BackupDir:         backupDir,
			Force:             false,
		}); err != nil {
			t.Fatalf("RestoreFiles(Force:false) failed: %v", err)
		}
		raw, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := config.ParseJSONObject(raw, "settings.json")
		if err != nil {
			t.Fatal(err)
		}
		if obj["theme"] != "dark" {
			t.Fatalf("original theme lost: %v", obj)
		}
		if _, exists := obj["model"]; exists {
			t.Fatalf("managed model key should be removed: %v", obj)
		}
		if _, exists := obj["env"]; exists {
			t.Fatalf("managed env should be pruned: %v", obj)
		}
		if _, ok := obj["mcpServers"].(map[string]any); !ok {
			t.Fatalf("user-added mcpServers should be preserved: %v", obj)
		}
	})

	t.Run("preserves exact original TOML comments when no non-managed keys changed", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.toml")
		backupDir := filepath.Join(home, config.BackupDirName)

		origTOML := []byte("# My personal Codex config\napproval_policy = \"on-request\"\n")
		if err := os.WriteFile(cfgPath, origTOML, 0o600); err != nil {
			t.Fatal(err)
		}
		newTOML, err := config.MarshalTOMLDoc(map[string]any{
			"approval_policy": "on-request",
			"model":           "gpt-5.4",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Codex",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:         "config.toml",
				TargetPath:  cfgPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    origTOML,
				OrigExisted: true,
				NewData:     newTOML,
				CreatedKeys: []string{"model"},
			}},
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
		restored, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(restored) != string(origTOML) {
			t.Fatalf("expected exact original TOML with comments preserved:\ngot:  %q\nwant: %q", string(restored), string(origTOML))
		}
	})

	t.Run("cross-phase CreatedKeys does not claim user-added keys on newly created file", func(t *testing.T) {
		home := t.TempDir()
		settingsPath := filepath.Join(home, "settings.json")
		backupDir := filepath.Join(home, config.BackupDirName)

		phase1, _ := config.MarshalJSONObject(map[string]any{
			"env": map[string]any{"CLAUDE_CODE_GIT_BASH_PATH": `C:\git\bin\bash.exe`},
		})
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Claude Code",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:         "settings.json",
				TargetPath:  settingsPath,
				Scope:       config.ScopeConfigHome,
				OrigExisted: false,
				NewData:     phase1,
				CreatedKeys: []string{"env.CLAUDE_CODE_GIT_BASH_PATH"},
			}},
		}); err != nil {
			t.Fatal(err)
		}

		// User manually adds "model" before phase 2 runs.
		withUserModel, _ := config.MarshalJSONObject(map[string]any{
			"env":   map[string]any{"CLAUDE_CODE_GIT_BASH_PATH": `C:\git\bin\bash.exe`},
			"model": "claude-opus-4-6",
		})
		if err := os.WriteFile(settingsPath, withUserModel, 0o600); err != nil {
			t.Fatal(err)
		}
		phase2, _ := config.MarshalJSONObject(map[string]any{
			"env": map[string]any{
				"CLAUDE_CODE_GIT_BASH_PATH": `C:\git\bin\bash.exe`,
				"ANTHROPIC_API_KEY":         "sk-relay",
			},
			"model": "deepseek-chat",
		})
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Claude Code",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:         "settings.json",
				TargetPath:  settingsPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    withUserModel,
				OrigExisted: true,
				NewData:     phase2,
				CreatedKeys: []string{"env.ANTHROPIC_API_KEY", "model"},
			}},
		}); err != nil {
			t.Fatal(err)
		}

		if err := config.RestoreFiles(config.RestoreRequest{
			ClientDisplayName: "Claude Code",
			ConfigHome:        home,
			BackupDir:         backupDir,
			Force:             false,
		}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(settingsPath)
		if err != nil {
			t.Fatalf("settings.json should remain with user-owned model key: %v", err)
		}
		obj, _ := config.ParseJSONObject(raw, "settings.json")
		if _, exists := obj["model"]; !exists {
			t.Fatalf("user-added model key was wrongly claimed and deleted: %v", obj)
		}
		if _, exists := obj["env"]; exists {
			t.Fatalf("managed env keys should have been deleted: %v", obj)
		}
	})

	t.Run("StagedWrite Delete unbinds newly created file and removes empty BackupDir", func(t *testing.T) {
		home := t.TempDir()
		netPath := filepath.Join(home, "agent-onboard-network.json")
		backupDir := filepath.Join(home, config.BackupDirName)

		data := []byte("{\"mode\":\"proxy\"}\n")
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Codex",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:         "agent-onboard-network.json",
				TargetPath:  netPath,
				Scope:       config.ScopeConfigHome,
				OrigExisted: false,
				NewData:     data,
			}},
		}); err != nil {
			t.Fatal(err)
		}
		res, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Codex",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:         "agent-onboard-network.json",
				TargetPath:  netPath,
				Scope:       config.ScopeConfigHome,
				OrigData:    data,
				OrigExisted: true,
				Delete:      true,
			}},
		})
		if err != nil {
			t.Fatalf("CommitFiles(Delete:true) failed: %v", err)
		}
		if res.BackupDir != "" {
			t.Fatalf("expected empty BackupDir after unbinding last file, got %q", res.BackupDir)
		}
		if _, err := os.Stat(netPath); !os.IsNotExist(err) {
			t.Fatalf("expected target file removed, err=%v", err)
		}
		if _, err := os.Stat(backupDir); !os.IsNotExist(err) {
			t.Fatalf("expected empty backupDir removed, err=%v", err)
		}
	})
}
