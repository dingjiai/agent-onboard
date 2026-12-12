package agent

import (
	"path/filepath"
	"testing"
)

func TestRegistryAliasAndAuthScopeLookup(t *testing.T) {
	codexCLI := &stubAdapter{meta: Meta{ID: "codex-cli", AuthScope: "codex", DisplayName: "Codex CLI"}}
	codexApp := &stubAdapter{meta: Meta{ID: "codex-app", AuthScope: "codex", DisplayName: "Codex App"}}
	claudeCLI := &stubAdapter{meta: Meta{ID: "claude-cli", AuthScope: "claude-cli", DisplayName: "Claude Code"}}
	reg := NewRegistry(codexCLI, codexApp, claudeCLI)

	if got, ok := reg.Get("codex"); !ok || got != codexCLI {
		t.Fatalf("Get(codex) = (%v, %v), want codex-cli", got, ok)
	}
	if got, ok := reg.Get(" CODEX-APP "); !ok || got != codexApp {
		t.Fatalf("Get(codex-app) = (%v, %v), want codex-app", got, ok)
	}
	if got, ok := reg.Get("claude"); !ok || got != claudeCLI {
		t.Fatalf("Get(claude) = (%v, %v), want claude-cli", got, ok)
	}
	if got, ok := reg.Get("unknown"); ok || got != nil {
		t.Fatalf("Get(unknown) = (%v, %v), want (nil, false)", got, ok)
	}

	codexScope := reg.ByAuthScope("codex")
	if len(codexScope) != 2 || codexScope[0] != codexCLI || codexScope[1] != codexApp {
		t.Fatalf("ByAuthScope(codex) = %v, want [codex-cli, codex-app]", codexScope)
	}
	claudeScope := reg.ByAuthScope("claude-cli")
	if len(claudeScope) != 1 || claudeScope[0] != claudeCLI {
		t.Fatalf("ByAuthScope(claude-cli) = %v, want [claude-cli]", claudeScope)
	}
}

func TestManagedInstallDirAndResolveConfigHome(t *testing.T) {
	if got := ManagedInstallDir("  ", "agents/codex-cli/npm"); got != "" {
		t.Fatalf("ManagedInstallDir(blank) = %q, want empty", got)
	}
	home := t.TempDir()
	want := filepath.Join(home, "agents", "codex-cli", "npm")
	if got := ManagedInstallDir(home, "agents/codex-cli/npm"); got != want {
		t.Fatalf("ManagedInstallDir = %q, want %q", got, want)
	}

	override := filepath.Join(home, "custom-home")
	got, err := ResolveConfigHome(RuntimeDeps{ConfigHomeOverride: " " + override + " "}, func() (string, error) {
		return filepath.Join(home, "default-home"), nil
	})
	if err != nil || got != override {
		t.Fatalf("ResolveConfigHome(override) = (%q, %v), want (%q, nil)", got, err, override)
	}

	def := filepath.Join(home, "default-home")
	got, err = ResolveConfigHome(RuntimeDeps{}, func() (string, error) { return def, nil })
	if err != nil || got != def {
		t.Fatalf("ResolveConfigHome(default) = (%q, %v), want (%q, nil)", got, err, def)
	}
}

func TestIsNonCodingModel(t *testing.T) {
	nonCoding := []string{
		"gemini-nano-banana-3",
		"models/veo-2.0",
		"imagen-3.0-generate-002",
		"gemini-3.1-flash-image",
	}
	for _, m := range nonCoding {
		if !IsNonCodingModel(m) {
			t.Fatalf("IsNonCodingModel(%q) = false, want true", m)
		}
	}

	coding := []string{
		"gemini-3.1-pro-preview",
		"gemma-3-27b-it",
		"gpt-6.3-astra",
	}
	for _, m := range coding {
		if IsNonCodingModel(m) {
			t.Fatalf("IsNonCodingModel(%q) = true, want false", m)
		}
	}
}
