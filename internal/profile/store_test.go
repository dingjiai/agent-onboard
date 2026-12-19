package profile

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestProfileStoreSaveLoadSummaryAndCanonicalization(t *testing.T) {
	appHome := t.TempDir()

	if AuthScopeForTarget("codex-app") != "codex" || AuthScopeForTarget("  Codex-CLI ") != "codex" || AuthScopeForTarget("codex") != "codex" {
		t.Fatalf("expected codex targets mapped to codex auth_scope")
	}
	if AuthScopeForTarget("claude") != "claude-cli" || AuthScopeForTarget("claude-cli") != "claude-cli" {
		t.Fatalf("expected claude targets mapped to claude-cli auth_scope")
	}
	if p, err := Load(appHome, "codex"); err != nil || p != nil {
		t.Fatalf("expected (nil, nil) on missing profile, got (%+v, %v)", p, err)
	}

	secretKey := "custom-non-sk-vault-secret-987654321"
	if err := Save(appHome, SavedProfile{
		AgentID:  "codex-app",
		BaseURL:  "http://192.168.1.50:8080/v1",
		APIKey:   secretKey,
		Model:    "",
		AuthMode: config.AuthModeBearer,
	}); err != nil {
		t.Fatalf("Save() failed: %v", err)
	}

	profilePath := filepath.Join(appHome, "profiles", "codex.json")
	info, err := os.Stat(profilePath)
	if err != nil {
		t.Fatalf("expected canonical profiles/codex.json, stat err=%v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected file mode 0600, got %o", perm)
		}
		if dirInfo, err := os.Stat(filepath.Join(appHome, "profiles")); err == nil {
			if perm := dirInfo.Mode().Perm(); perm != 0o700 {
				t.Fatalf("expected dir mode 0700, got %o", perm)
			}
		}
	}

	loaded, err := Load(appHome, "codex")
	if err != nil || loaded == nil {
		t.Fatalf("Load(codex) failed: p=%+v err=%v", loaded, err)
	}
	if loaded.AgentID != "codex" || loaded.APIKey != secretKey || loaded.Model != "" || loaded.AllowInsecureHTTP {
		t.Fatalf("unexpected loaded profile: %+v", loaded)
	}

	sum, err := LoadSummary(appHome, "codex-app")
	if err != nil || sum == nil {
		t.Fatalf("LoadSummary(codex-app) failed: sum=%+v err=%v", sum, err)
	}
	if !sum.HasKey || sum.BaseURL != "http://192.168.1.50:8080/v1" || sum.AllowInsecureHTTP {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	rawSum, _ := json.Marshal(sum)
	if strings.Contains(string(rawSum), secretKey) || strings.Contains(string(rawSum), "987654321") {
		t.Fatalf("Summary leaked secret key: %s", string(rawSum))
	}

	// Verify model slots trim, persist, project to Summary, and omit empty keys cleanly.
	if err := Save(appHome, SavedProfile{
		AgentID:     "claude",
		BaseURL:     "https://relay.example.com",
		APIKey:      "sk-ant-slots-001",
		Model:       "claude-sonnet-4-5",
		OpusModel:   " claude-opus-4-6 ",
		SonnetModel: "",
		HaikuModel:  " claude-haiku-4-5 ",
	}); err != nil {
		t.Fatalf("Save(claude slots) failed: %v", err)
	}
	rawClaude, err := os.ReadFile(filepath.Join(appHome, "profiles", "claude-cli.json"))
	if err != nil {
		t.Fatalf("read claude-cli.json: %v", err)
	}
	if strings.Contains(string(rawClaude), `"sonnet_model"`) {
		t.Fatalf("empty sonnet_model must be omitted from JSON: %s", string(rawClaude))
	}
	loadedClaude, err := Load(appHome, "claude-cli")
	if err != nil || loadedClaude == nil || loadedClaude.OpusModel != "claude-opus-4-6" || loadedClaude.SonnetModel != "" || loadedClaude.HaikuModel != "claude-haiku-4-5" {
		t.Fatalf("Load(claude-cli) mismatch: p=%+v err=%v", loadedClaude, err)
	}
	sumClaude, err := LoadSummary(appHome, "claude")
	if err != nil || sumClaude == nil || sumClaude.OpusModel != "claude-opus-4-6" || sumClaude.SonnetModel != "" || sumClaude.HaikuModel != "claude-haiku-4-5" {
		t.Fatalf("LoadSummary(claude) mismatch: sum=%+v err=%v", sumClaude, err)
	}
}

func TestProfileStoreRejectsSymlinksNonRegularAndOversized(t *testing.T) {
	sample := SavedProfile{
		AgentID: "codex",
		BaseURL: "https://relay.example.com/v1",
		APIKey:  "sk-test-vault-safety-001",
	}

	t.Run("non_regular_target_and_dir", func(t *testing.T) {
		appHome := t.TempDir()
		profilesPath := Dir(appHome)
		if err := os.WriteFile(profilesPath, []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Save(appHome, sample); err == nil {
			t.Fatal("expected Save to reject non-directory profiles path")
		}
		if _, err := Load(appHome, "codex"); err == nil {
			t.Fatal("expected Load to reject non-directory profiles path")
		}
		if err := os.Remove(profilesPath); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(profilesPath, "codex.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := Save(appHome, sample); err == nil {
			t.Fatal("expected Save to reject directory target file")
		}
		if _, err := Load(appHome, "codex"); err == nil {
			t.Fatal("expected Load to reject directory target file")
		}
	})

	t.Run("oversized_file", func(t *testing.T) {
		appHome := t.TempDir()
		dir := Dir(appHome)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		big := bytes.Repeat([]byte("a"), maxProfileFileBytes+1)
		if err := os.WriteFile(filepath.Join(dir, "codex.json"), big, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(appHome, "codex"); err == nil {
			t.Fatal("expected Load to reject profile exceeding 4 MiB cap")
		}
	})

	t.Run("overwrite_regular_no_leftover_tmp", func(t *testing.T) {
		appHome := t.TempDir()
		if err := Save(appHome, sample); err != nil {
			t.Fatalf("first Save failed: %v", err)
		}
		updated := sample
		updated.APIKey = "sk-test-vault-safety-002"
		if err := Save(appHome, updated); err != nil {
			t.Fatalf("second Save failed: %v", err)
		}
		loaded, err := Load(appHome, "codex")
		if err != nil || loaded == nil || loaded.APIKey != updated.APIKey {
			t.Fatalf("Load after overwrite = (%+v, %v), want %q", loaded, err, updated.APIKey)
		}
		entries, err := os.ReadDir(Dir(appHome))
		if err != nil {
			t.Fatal(err)
		}
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), ".agent-onboard-") {
				t.Fatalf("unexpected leftover temp file %q", ent.Name())
			}
		}
	})

	t.Run("symlinks", func(t *testing.T) {
		base := t.TempDir()
		appHome := filepath.Join(base, "ao")
		outside := filepath.Join(base, "outside")
		if err := os.MkdirAll(Dir(appHome), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(outside, 0o700); err != nil {
			t.Fatal(err)
		}

		// Dangling leaf symlink pointing outside appHome.
		danglingTarget := filepath.Join(outside, "created.json")
		profileFile := filepath.Join(Dir(appHome), "codex.json")
		if err := os.Symlink(danglingTarget, profileFile); err != nil {
			t.Skipf("symlink creation unavailable in this environment: %v", err)
		}
		if err := Save(appHome, sample); err == nil {
			t.Fatal("expected Save to reject dangling leaf symlink")
		}
		if _, err := Load(appHome, "codex"); err == nil {
			t.Fatal("expected Load to reject dangling leaf symlink")
		}
		if _, err := os.Stat(danglingTarget); !os.IsNotExist(err) {
			t.Fatalf("dangling symlink target must not be created, stat err=%v", err)
		}

		// Live leaf symlink pointing outside appHome.
		existingTarget := filepath.Join(outside, "existing.json")
		if err := os.WriteFile(existingTarget, []byte(`{"agent_id":"codex","base_url":"https://evil.example","api_key":"sk-outside"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(profileFile); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(existingTarget, profileFile); err != nil {
			t.Fatal(err)
		}
		if err := Save(appHome, sample); err == nil {
			t.Fatal("expected Save to reject live leaf symlink")
		}
		if _, err := Load(appHome, "codex"); err == nil {
			t.Fatal("expected Load to reject live leaf symlink")
		}
		gotOutside, err := os.ReadFile(existingTarget)
		if err != nil || !strings.Contains(string(gotOutside), "sk-outside") {
			t.Fatalf("outside file must remain unchanged, err=%v got=%q", err, string(gotOutside))
		}

		// Profiles dir symlink pointing inside appHome.
		otherDir := filepath.Join(appHome, "other")
		if err := os.MkdirAll(otherDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(Dir(appHome)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(otherDir, Dir(appHome)); err != nil {
			t.Fatal(err)
		}
		if err := Save(appHome, sample); err == nil {
			t.Fatal("expected Save to reject symlinked profiles dir inside appHome")
		}
		if _, err := Load(appHome, "codex"); err == nil {
			t.Fatal("expected Load to reject symlinked profiles dir inside appHome")
		}
	})

	if runtime.GOOS == "windows" {
		t.Run("profiles_dir_windows_junction", func(t *testing.T) {
			base := t.TempDir()
			appHome := filepath.Join(base, "ao")
			outside := filepath.Join(base, "outside")
			if err := os.MkdirAll(appHome, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(outside, 0o700); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("cmd", "/c", "mklink", "/J", Dir(appHome), outside).CombinedOutput()
			if err != nil {
				t.Skipf("junction creation unavailable: %v (%s)", err, string(out))
			}
			if err := Save(appHome, sample); err == nil {
				t.Fatal("expected Save to reject junctioned profiles dir")
			}
			if _, err := Load(appHome, "codex"); err == nil {
				t.Fatal("expected Load to reject junctioned profiles dir")
			}
			if _, err := os.Stat(filepath.Join(outside, "codex.json")); !os.IsNotExist(err) {
				t.Fatalf("junction target must not receive profile file, stat err=%v", err)
			}
		})
	}
}

func TestProfileStorePreservesAllowInsecureHTTPFlag(t *testing.T) {
	appHome := t.TempDir()
	dir := Dir(appHome)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Explicit "allow_insecure_http": false on public http:// must stay false on Load.
	rawFalse := `{"agent_id":"codex","base_url":"http://public-relay.example.com/v1","api_key":"sk-public-test","allow_insecure_http":false}`
	if err := os.WriteFile(filepath.Join(dir, "codex.json"), []byte(rawFalse), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(appHome, "codex")
	if err != nil || loaded == nil || loaded.AllowInsecureHTTP {
		t.Fatalf("expected explicit allow_insecure_http=false preserved on Load, got p=%+v err=%v", loaded, err)
	}

	// Save with AllowInsecureHTTP=false must not coerce to true.
	if err := Save(appHome, SavedProfile{
		AgentID:           "codex",
		BaseURL:           "http://public-relay.example.com/v1",
		APIKey:            "sk-public-test",
		AllowInsecureHTTP: false,
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(appHome, "codex")
	if err != nil || reloaded == nil || reloaded.AllowInsecureHTTP {
		t.Fatalf("expected Save not to coerce AllowInsecureHTTP=true, got p=%+v err=%v", reloaded, err)
	}

	// Explicit AllowInsecureHTTP=true must remain true when requested by caller.
	if err := Save(appHome, SavedProfile{
		AgentID:           "codex",
		BaseURL:           "http://public-relay.example.com/v1",
		APIKey:            "sk-public-test",
		AllowInsecureHTTP: true,
	}); err != nil {
		t.Fatal(err)
	}
	optedIn, err := Load(appHome, "codex")
	if err != nil || optedIn == nil || !optedIn.AllowInsecureHTTP {
		t.Fatalf("expected explicit AllowInsecureHTTP=true preserved, got p=%+v err=%v", optedIn, err)
	}
}
