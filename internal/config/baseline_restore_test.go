package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestRestoreFilesRejectsUnsafeChangesBeforeWriting(t *testing.T) {
	for _, test := range []struct {
		name, key, original, current string
		force                        bool
	}{
		{"existing TOML", "config.toml", "user = 1", "user_added = 42\n[unfinished", false},
		{"new TOML", "config.toml", "", "user_added = 42\n[unfinished", false},
		{"existing JSON", "settings.json", `{}`, `{"secret":"private-value",`, false},
		{"new JSON", "settings.json", "", `{"user_added":42,`, false},
		{"existing TOML directory", "config.toml", "user = 1", "", false},
		{"new TOML directory", "config.toml", "", "", false},
		{"existing JSON directory", "settings.json", `{}`, "", false},
		{"new JSON directory", "settings.json", "", "", false},
		{"incompatible current", "settings.json", `{}`, `{"managed":42}`, false},
		{"incompatible backup", "settings.json", `{"managed":42}`, `{}`, false},
		{"invalid backup", "config.toml", "[unfinished", "user = 1", false},
		{"Claude runtime", ".claude.json", `{}`, `{"projects":`, false},
		{"forced Claude runtime", ".claude.json", "", `{"projects":`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			target := filepath.Join(home, test.key)
			other := filepath.Join(home, "other.json")
			backup := filepath.Join(home, config.BackupDirName)
			if _, err := config.CommitFiles(config.CommitRequest{
				BackupDir: backup,
				Files: []config.StagedWrite{
					{Key: "other.json", TargetPath: other, NewData: []byte(`{"managed":true}`), CreatedPaths: [][]string{{"managed"}}},
					{Key: test.key, TargetPath: target, OrigExisted: test.original != "", OrigData: []byte(test.original), NewData: []byte(test.current), CreatedPaths: [][]string{{"managed", "key"}}},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if test.current == "" {
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			err := config.RestoreFiles(config.RestoreRequest{ConfigHome: home, BackupDir: backup, Force: test.force})
			if err == nil || !strings.Contains(err.Error(), test.key) || strings.Contains(err.Error(), "private-value") {
				t.Errorf("expected safe error identifying %s, got %v", test.key, err)
			}
			if test.current == "" {
				if info, err := os.Stat(target); err != nil || !info.IsDir() {
					t.Errorf("target directory not preserved: %v", err)
				}
			} else if data, err := os.ReadFile(target); err != nil || string(data) != test.current {
				t.Errorf("current file changed: %v", err)
			}
			if data, err := os.ReadFile(other); err != nil || string(data) != `{"managed":true}` {
				t.Errorf("unrelated target changed: %v", err)
			}
			if _, err := config.ReadBackupIndex(backup); err != nil {
				t.Errorf("backup lost: %v", err)
			}
			if test.original != "" {
				if data, err := os.ReadFile(filepath.Join(backup, test.key+".bak")); err != nil || string(data) != test.original {
					t.Errorf("original snapshot changed: %v", err)
				}
			}
		})
	}
}

func TestRestoreFilesMissingTargetAndExplicitForce(t *testing.T) {
	home := t.TempDir()
	backup := filepath.Join(home, config.BackupDirName)
	missing := filepath.Join(home, "config.toml")
	target := filepath.Join(home, "settings.json")
	if _, err := config.CommitFiles(config.CommitRequest{
		BackupDir: backup,
		Files: []config.StagedWrite{
			{Key: "config.toml", TargetPath: missing, OrigExisted: true, OrigData: []byte("user = 1"), NewData: []byte("managed = true"), CreatedPaths: [][]string{{"managed"}}},
			{Key: "settings.json", TargetPath: target, NewData: []byte(`{"managed":true}`), CreatedPaths: [][]string{{"managed"}}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	req := config.RestoreRequest{ConfigHome: home, BackupDir: backup, ValidateOnly: true}
	if err := config.RestoreFiles(req); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("validation recreated a missing file: %v", err)
	}
	if err := os.WriteFile(target, []byte(`{"unfinished":`), 0o600); err != nil {
		t.Fatal(err)
	}
	req.ValidateOnly = false
	if err := config.RestoreFiles(req); err == nil {
		t.Fatal("restore must recheck files modified since validation")
	}
	req.Force = true
	if err := config.RestoreFiles(req); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(missing); err != nil || string(data) != "user = 1" {
		t.Fatalf("missing original not restored: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("explicit force did not remove new file: %v", err)
	}
}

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
					Key:          "config.toml",
					TargetPath:   cfgPath,
					Scope:        config.ScopeConfigHome,
					OrigExisted:  false,
					NewData:      newData,
					CreatedPaths: [][]string{{"windows", "sandbox"}},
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
					Key:          "config.toml",
					TargetPath:   cfgPath,
					Scope:        config.ScopeConfigHome,
					OrigExisted:  false,
					NewData:      initData,
					CreatedPaths: [][]string{{"windows", "sandbox"}},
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
				Key:          "settings.json",
				TargetPath:   settingsPath,
				Scope:        config.ScopeConfigHome,
				OrigExisted:  false,
				NewData:      initData,
				CreatedPaths: [][]string{{"env", "CLAUDE_CODE_GIT_BASH_PATH"}},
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
				Key:          "settings.json",
				TargetPath:   settingsPath,
				Scope:        config.ScopeConfigHome,
				OrigData:     orig,
				OrigExisted:  true,
				NewData:      updated,
				CreatedPaths: [][]string{{"model"}, {"env", "ANTHROPIC_API_KEY"}},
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
				Key:          "config.toml",
				TargetPath:   cfgPath,
				Scope:        config.ScopeConfigHome,
				OrigData:     origTOML,
				OrigExisted:  true,
				NewData:      newTOML,
				CreatedPaths: [][]string{{"model"}},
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

	t.Run("cross-phase CreatedPaths does not claim user-added keys on newly created file", func(t *testing.T) {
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
				Key:          "settings.json",
				TargetPath:   settingsPath,
				Scope:        config.ScopeConfigHome,
				OrigExisted:  false,
				NewData:      phase1,
				CreatedPaths: [][]string{{"env", "CLAUDE_CODE_GIT_BASH_PATH"}},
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
				Key:          "settings.json",
				TargetPath:   settingsPath,
				Scope:        config.ScopeConfigHome,
				OrigData:     withUserModel,
				OrigExisted:  true,
				NewData:      phase2,
				CreatedPaths: [][]string{{"env", "ANTHROPIC_API_KEY"}, {"model"}},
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
		sidecarPath := filepath.Join(home, "custom-sidecar.json")
		backupDir := filepath.Join(home, config.BackupDirName)

		data := []byte("{\"enabled\":true}\n")
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Codex",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:         "custom-sidecar.json",
				TargetPath:  sidecarPath,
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
				Key:         "custom-sidecar.json",
				TargetPath:  sidecarPath,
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
		if _, err := os.Stat(sidecarPath); !os.IsNotExist(err) {
			t.Fatalf("expected target file removed, err=%v", err)
		}
		if _, err := os.Stat(backupDir); !os.IsNotExist(err) {
			t.Fatalf("expected empty backupDir removed, err=%v", err)
		}
	})
}

func TestRestoreFilesDottedTOMLTableAndClaudeStateForceSafety(t *testing.T) {
	t.Run("restores dotted TOML table name cleanly via CreatedPaths", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, "config.toml")
		backupDir := filepath.Join(home, config.BackupDirName)

		orig := []byte("[model_providers.\"api.openai.com\"]\nbase_url = \"https://api.openai.com/v1\"\n")
		if err := os.WriteFile(cfgPath, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		updated, err := config.MarshalTOMLDoc(map[string]any{
			"model_providers": map[string]any{
				"api.openai.com": map[string]any{"base_url": "https://relay.example.com/v1"},
			},
			"user_extra": true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Codex",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:          "config.toml",
				TargetPath:   cfgPath,
				Scope:        config.ScopeConfigHome,
				OrigData:     orig,
				OrigExisted:  true,
				NewData:      updated,
				CreatedPaths: [][]string{{"model_providers", "api.openai.com"}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := config.RestoreFiles(config.RestoreRequest{
			ClientDisplayName: "Codex",
			ConfigHome:        home,
			BackupDir:         backupDir,
			Force:             false,
		}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := config.ParseTOMLDoc(raw, "config.toml")
		if err != nil {
			t.Fatal(err)
		}
		val, ok, _ := config.GetMapPath(doc, []string{"model_providers", "api.openai.com", "base_url"})
		if !ok || val != "https://api.openai.com/v1" {
			t.Fatalf("dotted TOML table not restored properly: val=%v ok=%v doc=%v", val, ok, doc)
		}
		if doc["user_extra"] != true {
			t.Fatalf("expected user_extra preserved: %v", doc)
		}
	})

	t.Run("claude.json never whole-file overwritten even with Force=true", func(t *testing.T) {
		userHome := t.TempDir()
		cfgHome := filepath.Join(userHome, ".claude")
		if err := os.MkdirAll(cfgHome, 0o700); err != nil {
			t.Fatal(err)
		}
		statePath := filepath.Join(userHome, ".claude.json")
		backupDir := filepath.Join(cfgHome, config.BackupDirName)

		orig := []byte(`{"customApiKeyResponses":{"approved":["user-existing-tail20"]},"numStartups":1}` + "\n")
		if err := os.WriteFile(statePath, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		written, _ := config.MarshalJSONObject(map[string]any{
			"hasCompletedOnboarding": true,
			"customApiKeyResponses":  map[string]any{"approved": []string{"user-existing-tail20", "ao-added-tail20"}},
			"numStartups":            1,
		})
		if _, err := config.CommitFiles(config.CommitRequest{
			ClientDisplayName: "Claude Code",
			BackupDir:         backupDir,
			Files: []config.StagedWrite{{
				Key:                     ".claude.json",
				TargetPath:              statePath,
				Scope:                   config.ScopeUserHome,
				OrigData:                orig,
				OrigExisted:             true,
				NewData:                 written,
				CreatedPaths:            [][]string{{"hasCompletedOnboarding"}},
				ApprovedKeyFingerprints: []string{"ao-added-tail20"},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		// Simulate Claude Code writing oauthAccount, mcpServers, and projects after our write.
		runtimeUpdated, _ := config.MarshalJSONObject(map[string]any{
			"hasCompletedOnboarding": true,
			"customApiKeyResponses":  map[string]any{"approved": []any{"user-existing-tail20", "ao-added-tail20", "later-user-tail20", true}},
			"oauthAccount":           map[string]any{"emailAddress": "dev@example.com"},
			"mcpServers":             map[string]any{"github": map[string]any{"command": "npx"}},
			"projects":               map[string]any{"/repo": map[string]any{"hasTrustDialogAccepted": true}},
		})
		if err := os.WriteFile(statePath, runtimeUpdated, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := config.RestoreFiles(config.RestoreRequest{
			ClientDisplayName: "Claude Code",
			ConfigHome:        cfgHome,
			UserHome:          userHome,
			BackupDir:         backupDir,
			Force:             true,
		}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := config.ParseJSONObject(raw, ".claude.json")
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := obj["hasCompletedOnboarding"]; exists {
			t.Fatalf("expected hasCompletedOnboarding retracted: %v", obj)
		}
		if _, ok := obj["oauthAccount"].(map[string]any); !ok {
			t.Fatalf("oauthAccount must be preserved even under Force=true: %v", obj)
		}
		if _, ok := obj["mcpServers"].(map[string]any); !ok {
			t.Fatalf("mcpServers must be preserved even under Force=true: %v", obj)
		}
		if _, ok := obj["projects"].(map[string]any); !ok {
			t.Fatalf("projects must be preserved even under Force=true: %v", obj)
		}
		approved, ok, _ := config.GetMapPath(obj, []string{"customApiKeyResponses", "approved"})
		if !ok {
			t.Fatalf("expected user fingerprints preserved: %v", obj)
		}
		slice, _ := approved.([]any)
		if len(slice) != 3 || slice[0] != "user-existing-tail20" || slice[1] != "later-user-tail20" || slice[2] != true {
			t.Fatalf("expected only ao-added-tail20 removed, got %v", slice)
		}
	})
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://api.example.com", "https://api.example.com/v1", true},
		{"https://API.EXAMPLE.COM:443/v1", "https://api.example.com/v2", true},
		{"http://localhost:80/a", "http://localhost/b", true},
		{"http://[::1]:8080/v1", "http://[::1]:8080/v2", true},
		{"http://api.example.com/v1", "https://api.example.com/v1", false},
		{"https://api.example.com:8443/v1", "https://api.example.com/v1", false},
		{"https://a.example.com/v1", "https://b.example.com/v1", false},
		{"https://user:pass@api.example.com/v1", "https://api.example.com/v1", false},
		{"", "https://api.example.com", false},
		{"", "", false},
		{"api.example.com/v1", "https://api.example.com/v1", false},
	}
	for _, tc := range cases {
		if got := config.SameOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("SameOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
