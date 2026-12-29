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

func TestParseModelVersionHyphenatedAndCompactDates(t *testing.T) {
	tests := []struct {
		id        string
		wantMajor int
		wantMinor int
		wantDate  int
	}{
		{"gpt-4o-mini-2024-07-18", 0, 0, 20240718},
		{"gpt-4o-2024-11-20", 0, 0, 20241120},
		{"gpt-5-2025-08-07", 5, 0, 20250807},
		{"gpt-5-codex-2025-09-01", 5, 0, 20250901},
		{"openai/gpt-6.2-sol", 6, 2, 0},
		{"anthropic/claude-sonnet-4-5-20250929", 4, 5, 20250929},
		{"claude-3-5-sonnet-latest", 3, 5, 99999999},
		{"custom-2025-v1-02", 1, 2, 0},
	}
	for _, tc := range tests {
		maj, min, dt := ParseModelVersion(tc.id)
		if maj != tc.wantMajor || min != tc.wantMinor || dt != tc.wantDate {
			t.Fatalf("ParseModelVersion(%q) = (%d, %d, %d), want (%d, %d, %d)",
				tc.id, maj, min, dt, tc.wantMajor, tc.wantMinor, tc.wantDate)
		}
	}
}
