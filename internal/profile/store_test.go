package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dingjiai/agent-onboard/internal/config"
)

func TestProfileStoreSaveLoadSummaryDeleteAndCanonicalization(t *testing.T) {
	appHome := t.TempDir()

	if AuthScopeForTarget("codex-app") != "codex" || AuthScopeForTarget("  Codex-CLI ") != "codex" || AuthScopeForTarget("codex") != "codex" {
		t.Fatalf("expected codex targets mapped to codex auth_scope")
	}
	if AuthScopeForTarget("claude") != "claude-cli" || AuthScopeForTarget("claude-cli") != "claude-cli" {
		t.Fatalf("expected claude targets mapped to claude-cli auth_scope")
	}
	if HasAny(appHome) {
		t.Fatalf("expected HasAny=false on empty appHome")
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

	if !HasAny(appHome) {
		t.Fatalf("expected HasAny=true after Save")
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
	if loaded.AgentID != "codex" || loaded.APIKey != secretKey || loaded.Model != "" || !loaded.AllowInsecureHTTP {
		t.Fatalf("unexpected loaded profile: %+v", loaded)
	}

	sum, err := LoadSummary(appHome, "codex-app")
	if err != nil || sum == nil {
		t.Fatalf("LoadSummary(codex-app) failed: sum=%+v err=%v", sum, err)
	}
	if !sum.HasKey || sum.BaseURL != "http://192.168.1.50:8080/v1" || !sum.AllowInsecureHTTP {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	rawSum, _ := json.Marshal(sum)
	if strings.Contains(string(rawSum), secretKey) || strings.Contains(string(rawSum), "987654321") {
		t.Fatalf("Summary leaked secret key: %s", string(rawSum))
	}

	if err := Delete(appHome, "codex-app"); err != nil {
		t.Fatalf("Delete() failed: %v", err)
	}
	if HasAny(appHome) {
		t.Fatalf("expected HasAny=false after Delete")
	}
	if _, err := os.Stat(filepath.Join(appHome, "profiles")); !os.IsNotExist(err) {
		t.Fatalf("expected empty profiles/ dir pruned after Delete, err=%v", err)
	}
}
